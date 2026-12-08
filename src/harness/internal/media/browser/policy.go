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
	Text   string `json:"text"`
	Key    string `json:"key"`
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
func (s *Seam) Policy(ctx context.Context, c tools.Call) tools.Decision {
	tool := c.Name()
	if !strings.HasPrefix(tool, tools.BrowserToolPrefix) {
		return tools.Allow()
	}
	a := argsOf(c)
	e, stale := s.current(ctx, c.Agent(), a.Tab)
	o := ""
	if tool == ToolNavigate {
		var err error
		if o, err = origin(a.URL); err != nil {
			return tools.Allow() // the guard refuses it
		}
	} else if stale != nil {
		// The page could not be read, so its origin is unknown: no decision
		// rests on the facts the last call left. A launched browser's call
		// that does not act needs none; any other asks, with no subject a
		// grant could be made of.
		if s.cfg.Mode != ModeAttach && !acts(tool, a) {
			return tools.Allow()
		}
		return tools.Ask("use the browser on a page that could not be read ("+stale.Error()+")", "")
	} else if e != nil {
		o = e.origin(a.Tab)
	}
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
// typing into a credential field, in every mode. Typing covers a key that
// could enter a character on a page with a credential field, since a click
// may have focused the field.
func (s *Seam) Guard(ctx context.Context, c tools.Call) *tools.Denial {
	a := argsOf(c)
	var err error
	switch c.Name() {
	case ToolNavigate:
		err = s.CheckURL(ctx, a.URL)
	case ToolType:
		// Typing is refused when the page cannot be read: whether the target
		// is a credential field is not known.
		e, stale := s.current(ctx, c.Agent(), a.Tab)
		if stale != nil {
			err = herr.Wrap(ReasonCredentialField, stale, "the page could not be read to check for a credential field; take a snapshot and try again")
		} else if e != nil {
			err = s.credentialField(e, a.Tab, Target{Ref: a.Ref}, a.Text)
		}
	case ToolPressKey:
		if !printable(a.Key) {
			break
		}
		e, stale := s.current(ctx, c.Agent(), a.Tab)
		if stale != nil {
			err = herr.Wrap(ReasonCredentialField, stale, "the page could not be read to check for a credential field; take a snapshot and try again")
		} else if e != nil {
			err = s.credentialKey(e, a.Tab, a.Key)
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

// guardFor is session's NavigationGuard, which a provider calls for every
// document request: CheckURL, then the submission rule.
func (s *Seam) guardFor(session agent.Ref) NavigationGuard {
	return func(ctx context.Context, r DocumentRequest) error {
		if err := s.CheckURL(ctx, r.URL); err != nil {
			return err
		}
		return s.checkSubmission(session, r)
	}
}

// checkSubmission refuses a form submission from a signed-in origin (every
// origin of an attached browser) to another origin the session holds no
// website grant of and the operator has not pre-granted (§6.2).
func (s *Seam) checkSubmission(session agent.Ref, r DocumentRequest) error {
	if !r.Form || r.Initiator == "" {
		return nil
	}
	dest, err := origin(r.URL)
	if err != nil {
		return herr.Newf(ReasonNavigationRefused, "%q is not an http or https URL; the browser opens web pages only", r.URL)
	}
	if dest == r.Initiator {
		return nil
	}
	signedIn := s.cfg.Mode == ModeAttach
	if !signedIn {
		e := s.entryOf(session)
		signedIn = e != nil && e.isSignedIn(r.Initiator)
	}
	if !signedIn || slices.Contains(s.cfg.PreGrantedOrigins, dest) || (s.granted != nil && s.granted(session, dest)) {
		return nil
	}
	return herr.Newf(ReasonNavigationRefused, "a form on %s, where you are signed in, submits to %s, which has no website grant; navigate to %s first so the user can grant it", r.Initiator, dest, dest)
}

// credentialField refuses typing into a credential field of tab: a ref the
// last snapshot marked, a point on a page that has one, or text holding a Tab
// on such a page, which could move focus into the field mid-text.
func (s *Seam) credentialField(e *entry, tab string, t Target, text string) error {
	e.st.Lock()
	defer e.st.Unlock()
	id := e.tab(tab)
	has := e.pages[id].HasCredentialField
	if (t.Ref != "" && e.cred[id][t.Ref]) || (t.Ref == "" && has) {
		return herr.New(ReasonCredentialField, "typing into a password or one-time-code field is refused; ask the user to sign in by hand in the browser window")
	}
	if has && strings.ContainsRune(text, '\t') {
		return herr.New(ReasonCredentialField, "typing a Tab on a page with a password or one-time-code field is refused, as it could move into that field; type into each field by its ref")
	}
	return nil
}

// nonPrinting are the keys that may be pressed on a page with a credential
// field: each moves focus, scrolls, edits or submits, and enters no character.
var nonPrinting = []string{
	"Enter", "Escape", "Tab", "Shift+Tab",
	"ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight",
	"Home", "End", "PageUp", "PageDown", "Backspace", "Delete",
}

// printable reports whether key could enter a character: anything that is not
// one of the named non-printing keys, including chords such as Control+V.
func printable(key string) bool {
	return !slices.ContainsFunc(nonPrinting, func(k string) bool { return strings.EqualFold(k, strings.TrimSpace(key)) })
}

// credentialKey refuses a printable key on a page of tab with a credential
// field: a click may have focused the field, and the page does not say which
// element has focus, so pressing keys one at a time could type a secret into it.
func (s *Seam) credentialKey(e *entry, tab, key string) error {
	if !printable(key) {
		return nil
	}
	e.st.Lock()
	defer e.st.Unlock()
	if e.pages[e.tab(tab)].HasCredentialField {
		return herr.Newf(ReasonCredentialField, "pressing %q on a page with a password or one-time-code field is refused, as it could type into that field; only named keys such as Enter, Tab, Escape or the arrows may be pressed there; ask the user to sign in by hand in the browser window", key)
	}
	return nil
}

// entryOf is r's browser in use, nil if none or it is retired.
func (s *Seam) entryOf(r agent.Ref) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.open[r]; e != nil && !e.retired {
		return e
	}
	return nil
}

// current is r's browser after asking its provider what tab shows now, so a
// decision never rests on a page a click, a key or the site replaced. A lost
// browser is none (the next call opens a fresh one); any other failure to read
// the page is returned, and the cached facts must not be used.
func (s *Seam) current(ctx context.Context, r agent.Ref, tab string) (*entry, error) {
	e := s.entryOf(r)
	if e == nil {
		return nil, nil
	}
	h := handle{s, e}
	err := h.do(func(b Browser) error { return h.look(ctx, b, tab) })
	if herr.Kind(err) == ReasonLost {
		return nil, nil
	}
	return e, err
}

// origin is the origin tab showed last, "" if unknown.
func (e *entry) origin(tab string) string {
	e.st.Lock()
	defer e.st.Unlock()
	return e.pages[e.tab(tab)].Origin
}

func (e *entry) isSignedIn(o string) bool {
	e.st.Lock()
	defer e.st.Unlock()
	return e.signedIn[o]
}
