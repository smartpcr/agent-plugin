// Package term is the terminal side tab (ui/term, DH-D-UISIDE-7;
// ui-sidebar-workspace.md §6.2 "Terminal"): a side kind whose tabs are the
// session's user terminals (host/userterm), drawn by the framed island
// <dsh-terminal> over the vendored xterm family. The island fits the terminal
// to its pane, sends its size, and reattaches after a drop or a reload; the
// snapshot each attach begins with restores the screen.
//
// A user terminal is a shell with the owner's own permissions, so, as on the
// terminal API, only the owner opens, sees or closes one here.
package term

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/vendor"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Tag is the island's element.
const Tag = "dsh-terminal"

// The routes.
const (
	RouteModule = "term.module"
	RouteNew    = "term.new"
)

// Prefix starts a terminal tab's address: "term:<id>".
const Prefix = "term:"

//go:embed term.js
var source []byte

// module is term.js with its imports pointed at the vendored xterm files, so
// its hash covers the library versions it loads.
var module = strings.NewReplacer(
	"__XTERM__", vendor.URL("xterm/xterm.mjs"),
	"__FIT__", vendor.URL("xterm/addon-fit/addon-fit.mjs"),
).Replace(string(source))

// Module is the island's module as served.
func Module() []byte { return []byte(module) }

// ModulePath is where term.module serves the module, named by its hash.
var ModulePath = func() string {
	sum := sha256.Sum256([]byte(module))
	return "/ui/term/" + hex.EncodeToString(sum[:8]) + "-term.js"
}()

func serveModule(*web.Request) web.Response {
	return web.Bytes("text/javascript; charset=utf-8", strings.NewReader(module), web.CacheControl("public, max-age=31536000, immutable"))
}

// Island is <dsh-terminal>: framed, since xterm sets inline styles, which only
// the frame's policy admits.
func Island() shell.Island {
	return shell.Island{
		Tag:        Tag,
		Module:     shell.Module{URL: ModulePath, Integrity: ui.Integrity([]byte(module))},
		Stylesheet: vendor.URL("xterm/xterm.css"),
		Policy:     web.FramePolicy{"style-src 'unsafe-inline'"},
		Fallback: func(_ context.Context, rq ui.Req, _ shell.Scope) (ui.SafeHTML, error) {
			return fallbackView.HTML(rq, struct{}{})
		},
	}
}

// Init is the island's scope data: the socket of terminal.attach and the
// status labels.
type Init struct {
	Socket string            `json:"socket"`
	Labels map[string]string `json:"labels"`
}

// Socket is the attach socket of terminal id of sid.
func Socket(sid, id string) string {
	return "/api/terminals/" + url.PathEscape(sid) + "/" + url.PathEscape(id) + "/socket"
}

// NewPath is where term.new posts for sid.
func NewPath(sid string) string { return "/sessions/" + url.PathEscape(sid) + "/terminals/new" }

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func claim(addr string) bool {
	id, ok := strings.CutPrefix(addr, Prefix)
	if !ok {
		id, ok = strings.CutPrefix(addr, AgentPrefix)
	}
	return ok && idPattern.MatchString(id)
}

// AgentPrefix starts the address of an agent's terminal tab: the roster lists
// the session's agent terminals after the user's, marked. A shell tool's body
// is the screen, read-only (DH-ADR-UISIDE-7); one the agent shares draws the
// island, and a person who types into it owns it from then on
// (DH-ADR-XHOOKS-8): the tab keeps its address, loses the mark and closes as
// the user's own.
const AgentPrefix = "aterm:"

type agentData struct{ Label, Screen string }

type goneData struct{ New, Token string }

var (
	set = template.Must(kit.Template("term").Parse(
		`{{define "term/fallback"}}<p class="term-fallback">{{t "term.noscript"}}</p>{{end}}` +
			`{{define "term/gone"}}<div class="term-gone"><p>{{t "term.gone"}}</p>` +
			`<form method="post" action="{{.New}}"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit">{{t "term.new"}}</button></form></div>{{end}}` +
			`{{define "term/agent"}}<figure class="term-agent"><figcaption>{{.Label}}</figcaption><pre class="term-agent-screen" tabindex="0">{{.Screen}}</pre></figure>{{end}}`))
	fallbackView = ui.Register[struct{}]("term/fallback", set)
	goneView     = ui.Register[goneData]("term/gone", set)
	agentView    = ui.Register[agentData]("term/agent", set)
)

// Terms looks up the terminal registry; false while it is not running.
type Terms func() (*userterm.Service, bool)

// Deps is what the kind and its routes use.
type Deps struct {
	Shell shell.Shell
	Side  *side.Surface
	Terms Terms
	Log   func(format string, args ...any)
}

func isOwner(p ui.Principal) bool { return p.Kind == access.KindOwner }

// Kind is the terminal side kind: a tab of a running terminal of the
// session draws the island; a tab of one that ended, or for a caller who is
// not the owner, draws "ended" with a button that opens a new one. The tabs
// are not stored: they are the roster's terminals, the owner's only. Closing
// a tab closes the terminal, after a question when it is not idle.
func Kind(d Deps) side.Kind {
	return side.Kind{Name: "term", Title: msg.TermTitle, Claim: claim, New: NewPath, NewLabel: msg.TermNew,
		Body: func(ctx context.Context, rq ui.Req, sid session.ID, addr string) (ui.SafeHTML, error) {
			if id, ok := strings.CutPrefix(addr, AgentPrefix); ok {
				svc, up := d.terms()
				if up && isOwner(rq.Principal) {
					if a, ok := agentTerm(svc, string(sid), id); ok && a.Control != "" && !a.Exited {
						return d.island(ctx, rq, sid, userterm.AgentID(id)), nil
					}
					if screen, ok := svc.AgentScreen(string(sid), id); ok {
						return agentView.HTML(rq, agentData{Label: rq.T(msg.TermAgent), Screen: screen})
					}
				}
				return goneView.HTML(rq, goneData{New: NewPath(string(sid)), Token: rq.FormToken})
			}
			id := strings.TrimPrefix(addr, Prefix)
			if !isOwner(rq.Principal) || !d.running(string(sid), id) {
				return goneView.HTML(rq, goneData{New: NewPath(string(sid)), Token: rq.FormToken})
			}
			return d.island(ctx, rq, sid, id), nil
		},
		Tabs: func(_ context.Context, who access.Principal, sid session.ID) []side.Tab {
			svc, ok := d.terms()
			if !ok || !who.IsOwner() {
				return nil
			}
			var out []side.Tab
			for _, i := range svc.List(string(sid)) {
				if i.Control == "" { // else it is among Agents
					out = append(out, side.Tab{ID: Prefix + i.ID, Addr: Prefix + i.ID})
				}
			}
			for _, a := range svc.Agents(string(sid)) {
				if a.Exited {
					continue
				}
				t := side.Tab{ID: AgentPrefix + a.ID, Addr: AgentPrefix + a.ID, Mark: a.Control != userterm.ControlPerson}
				if a.Control == "" { // the island draws its own output
					t.Rev = strconv.FormatUint(a.Seq, 10)
				}
				out = append(out, t)
			}
			return out
		},
		Busy: func(_ context.Context, who access.Principal, sid session.ID, addr string) bool {
			svc, ok := d.terms()
			if !ok || !who.IsOwner() {
				return false
			}
			id := userID(addr)
			return slices.ContainsFunc(svc.List(string(sid)), func(i userterm.Info) bool {
				return i.ID == id && !i.Exited && i.Activity != string(terminal.Idle)
			})
		},
		Close: func(ctx context.Context, who access.Principal, sid session.ID, addr string) error {
			if !who.IsOwner() {
				return nil
			}
			svc, ok := d.terms()
			if !ok {
				return errors.New("term: terminals are not running")
			}
			id := userID(addr)
			// The agent owns its terminal until a person takes it over; refuse
			// rather than let the tab reappear.
			if term, ok := strings.CutPrefix(addr, AgentPrefix); ok {
				if a, ok := agentTerm(svc, string(sid), term); ok && a.Control != userterm.ControlPerson {
					return errors.New("term: an agent terminal closes only when its agent exits")
				}
			}
			if !slices.ContainsFunc(svc.List(string(sid)), func(i userterm.Info) bool { return i.ID == id }) {
				return nil
			}
			return svc.Close(ctx, string(sid), id)
		}}
}

// userID is the user terminal id of a tab's address.
func userID(addr string) string {
	if term, ok := strings.CutPrefix(addr, AgentPrefix); ok {
		return userterm.AgentID(term)
	}
	return strings.TrimPrefix(addr, Prefix)
}

func agentTerm(svc *userterm.Service, sid, id string) (userterm.AgentTerm, bool) {
	all := svc.Agents(sid)
	i := slices.IndexFunc(all, func(a userterm.AgentTerm) bool { return a.ID == id })
	if i < 0 {
		return userterm.AgentTerm{}, false
	}
	return all[i], true
}

// island is <dsh-terminal> attached to user terminal id of sid.
func (d Deps) island(ctx context.Context, rq ui.Req, sid session.ID, id string) ui.SafeHTML {
	return d.Shell.RenderIsland(ctx, rq, Tag, shell.Scope{Session: string(sid), Key: id, Data: Init{
		Socket: Socket(string(sid), id),
		Labels: map[string]string{
			"disconnected": rq.T(msg.TermDisconnected),
			"ended":        rq.T(msg.TermEnded),
			"control":      rq.T(msg.TermControl),
			"viewer":       rq.T(msg.TermViewer),
			"agent":        rq.T(msg.TermByAgent),
			"person":       rq.T(msg.TermByPerson),
		},
	}})
}

func (d Deps) terms() (*userterm.Service, bool) {
	if d.Terms == nil {
		return nil, false
	}
	svc, ok := d.Terms()
	return svc, ok && svc != nil
}

func (d Deps) running(sid, id string) bool {
	svc, ok := d.terms()
	if !ok {
		return false
	}
	return slices.ContainsFunc(svc.List(sid), func(i userterm.Info) bool { return i.ID == id && !i.Exited })
}

type newForm struct{}

// Routes are term.module and term.new: a post that opens a terminal with a
// fresh id and selects its tab in the side panel.
func Routes(d Deps) []web.Route {
	return []web.Route{
		{Name: RouteModule, Method: http.MethodGet, Pattern: ModulePath, Kind: web.Download, Access: access.On(), Handle: serveModule},
		{Name: RouteNew, Method: http.MethodPost, Pattern: "/sessions/{sid}/terminals/new", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &newForm{}, Handle: d.open},
	}
}

func (d Deps) open(rq *web.Request) web.Response {
	if !rq.Principal().IsOwner() {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "terminals are the owner's"}
	}
	svc, ok := d.terms()
	if !ok {
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "terminals are not running", RetryAfter: 1}
	}
	sid := rq.Session("sid")
	var b [8]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	if _, err := svc.Create(rq.Context(), sid, id, proc.Size{Cols: 80, Rows: 24}); err != nil {
		return d.fail(rq, err)
	}
	return web.Go(side.Href(sid, Prefix+id))
}

func (d Deps) fail(rq *web.Request, err error) web.Response {
	if d.Log != nil {
		d.Log("ui/term: %s %s: %v", rq.URL().Path, rq.Session("sid"), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError}
}
