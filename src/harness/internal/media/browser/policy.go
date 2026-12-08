package browser

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// PolicyName and GuardName name the seam's listeners in tool results.
const (
	PolicyName = "browser.service"
	GuardName  = "browser.service"
)

func origin(raw string) (string, error) { return tools.WebOrigin(raw) }

// args is what the listeners read of a browser call's arguments; the tools'
// schemas name these fields.
type args struct {
	URL    string `json:"url"`
	Tab    string `json:"tab"`
	Action string `json:"action"`
	Ref    string `json:"ref"`
}

func argsOf(c tools.Call) args {
	var a args
	_ = json.Unmarshal(c.Arguments(), &a)
	return a
}

// acts reports whether a call of tool acts on a page (§6.2 approval table):
// navigating, clicking, typing, pressing a key, or opening or closing a tab.
func acts(tool string, a args) bool {
	switch tool {
	case ToolNavigate, ToolClick, ToolType, ToolPressKey:
		return true
	case ToolTabs:
		return a.Action == string(TabNew) || a.Action == string(TabClose)
	}
	return false
}

// Policy is the seam's listener on tools.Decide (§6.2 approval table). In
// launch mode a call is the session's ordinary policy, except that acting on a
// signed-in origin (one whose page showed a credential field) asks for a
// website grant of it. In attach mode every call asks: the first one, before
// the session's browser is attached, also asks to attach, and is granted, if
// at all, for its origin. A navigation's origin is its destination's.
func (s *Seam) Policy(_ context.Context, c tools.Call) tools.Decision {
	tool := c.Name()
	if !strings.HasPrefix(tool, tools.BrowserToolPrefix) {
		return tools.Allow()
	}
	a := argsOf(c)
	o := ""
	if tool == ToolNavigate {
		var err error
		if o, err = origin(a.URL); err != nil {
			return tools.Allow() // the guard refuses it
		}
	} else {
		o = s.pageOrigin(c.Agent(), a.Tab)
	}
	e := s.entryOf(c.Agent())
	if s.cfg.Mode == ModeAttach {
		reason := "use your own browser"
		if e == nil {
			reason = "attach to your own browser at " + s.cfg.AttachEndpoint
		}
		if o == "" {
			return tools.Ask(reason, "")
		}
		return tools.AskFor(reason+" on "+o, "", website(o))
	}
	if !acts(tool, a) || o == "" || slices.Contains(s.cfg.PreGrantedOrigins, o) {
		return tools.Allow()
	}
	if e != nil && e.isSignedIn(o) {
		return tools.AskFor("act on "+o+", where you are signed in", "", website(o))
	}
	return tools.Allow()
}

func website(o string) tools.Subject {
	return tools.Subject{Kind: tools.SubjectWebsite, Name: o, Label: "browser-origin:" + o}
}

// Guard is the seam's deny-only guard: a navigation the guard refuses, and
// typing into a credential field, in every mode.
func (s *Seam) Guard(ctx context.Context, c tools.Call) *tools.Denial {
	a := argsOf(c)
	var err error
	switch c.Name() {
	case ToolNavigate:
		err = s.CheckURL(ctx, a.URL)
	case ToolType:
		if e := s.entryOf(c.Agent()); e != nil {
			err = s.credentialField(e, a.Tab, Target{Ref: a.Ref})
		}
	}
	if err == nil {
		return nil
	}
	r, _ := herr.ReasonOf(err)
	return &tools.Denial{Code: tools.Code(r), Reason: err.Error()}
}

// CheckURL is the navigation guard: only http and https, and, unless
// allowPrivateAddresses, no loopback, link-local, private or metadata address,
// whether literal or what the host name resolves to.
func (s *Seam) CheckURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return herr.Newf(ReasonNavigationRefused, "%q is not an http or https URL; the browser opens web pages only", raw)
	}
	if s.cfg.AllowPrivateAddresses {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	refuse := func() error {
		return herr.Newf(ReasonNavigationRefused, "%q is a loopback, link-local, private or metadata address, which the browser may not reach", u.Host)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return refuse()
	}
	deny := egress.DenyPrivate(egress.PrivatePolicy{})
	if ip, err := netip.ParseAddr(host); err == nil {
		if deny(netip.AddrPortFrom(ip, 0)) != nil {
			return refuse()
		}
		return nil
	}
	if s.resolve == nil {
		return nil
	}
	ips, err := s.resolve(ctx, host)
	if err != nil {
		return herr.Wrap(ReasonNavigationRefused, err, "cannot resolve "+host)
	}
	for _, ip := range ips {
		if deny(netip.AddrPortFrom(ip, 0)) != nil {
			return refuse()
		}
	}
	return nil
}

// credentialField refuses typing into a credential field of tab: a ref the
// last snapshot marked, or a point on a page that has one.
func (s *Seam) credentialField(e *entry, tab string, t Target) error {
	e.st.Lock()
	defer e.st.Unlock()
	id := e.tab(tab)
	if (t.Ref != "" && e.cred[id][t.Ref]) || (t.Ref == "" && e.pages[id].HasCredentialField) {
		return herr.New(ReasonCredentialField, "typing into a password or one-time-code field is refused; ask the user to sign in by hand in the browser window")
	}
	return nil
}

func (s *Seam) entryOf(r agent.Ref) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[r]
}

// pageOrigin is the origin tab of r's browser showed last, "" if unknown.
func (s *Seam) pageOrigin(r agent.Ref, tab string) string {
	e := s.entryOf(r)
	if e == nil {
		return ""
	}
	e.st.Lock()
	defer e.st.Unlock()
	return e.pages[e.tab(tab)].Origin
}

func (e *entry) isSignedIn(o string) bool {
	e.st.Lock()
	defer e.st.Unlock()
	return e.signedIn[o]
}
