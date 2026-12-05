package tree

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// Name is the component's catalogue name.
const Name = "ui.subagents"

// SectionOrder places the tree above the board (30) in the session panel.
const SectionOrder = 25

// PollEvery is how often an open section asks whether the ledger moved; the
// poll answers 204 while it did not, so an idle tree costs one ledger read.
const PollEvery = "5s"

// Deps are the services the section reads, each looked up when used.
type Deps struct {
	Sessions func() (session.Service, bool)
	Tree     func() (subagent.Runtime, bool)
}

// Section is the Subagents section of the page's session: the tree of its
// root, and the peer's form token for each running member's Stop.
type Section struct {
	Tree
	Session session.ID
	Token   string
}

// DOMID is the section's element id (ui-work.md: state region #tree-{root}).
func (s Section) DOMID() string { return "tree-" + string(s.Root) }

// Read is the section's own path, tree.read.
func (s Section) Read() string { return "/sessions/" + url.PathEscape(string(s.Session)) + "/tree" }

// Version fingerprints the tree as drawn, without the form token.
func (s Section) Version() string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%+v", s.Tree)
	return strconv.FormatUint(h.Sum64(), 36)
}

// Poll is tree.read with the version the section was drawn at.
func (s Section) Poll() string { return s.Read() + "?since=" + s.Version() }

// errNone is a build with no subagent runtime: no section, not an error.
var errNone = errors.New("no subagent runtime")

// Load is the tree of sid's root, read from the root's delegation ledger.
func (d Deps) Load(ctx context.Context, sid session.ID, token string) (Section, error) {
	rt, ok := d.Tree()
	if !ok || rt == nil {
		return Section{}, errNone
	}
	ss, ok := d.Sessions()
	if !ok || ss == nil {
		return Section{}, errNone
	}
	ms, err := rt.Tree(ctx, sid)
	if err != nil {
		return Section{}, fmt.Errorf("reading the tree of %q: %w", sid, err)
	}
	if len(ms) == 0 {
		return Section{}, fmt.Errorf("the tree of %q is empty", sid)
	}
	root := ms[0].Session
	var l subagent.Ledger
	read := func(r session.ReadSession) (err error) { l, err = subagent.ReadLedger(ctx, r); return }
	if h, ok := ss.Get(root); ok {
		err = read(h)
	} else {
		r, done, oerr := ss.OpenRead(ctx, root)
		if oerr != nil {
			return Section{}, oerr
		}
		err = read(r)
		done()
	}
	if err != nil {
		return Section{}, err
	}
	return Section{Tree: Build(root, l), Session: sid, Token: token}, nil
}

type level struct {
	Nodes []Node
	Token string
}

const section = `{{define "work/tree/section"}}<section class="sp-section work-tree" id="{{.DOMID}}" aria-label="{{t "work.tree.title"}}" data-running="{{.Running}}"` +
	` hx-get="{{.Poll}}" hx-trigger="every ` + PollEvery + `" hx-target="this" hx-swap="outerHTML" data-route="tree.read"{{if not .Members}} hidden{{end}}>` +
	`<h3 class="sp-section-title">{{t "work.tree.title"}}{{if .Running}} <span class="wt-running">{{t "work.tree.running-count" .Running}}</span>{{end}}</h3>` +
	`{{template "work/tree/level" (level .Members .Token)}}</section>{{end}}` +
	`{{define "work/tree/level"}}{{if .Nodes}}<ul class="wt-level">{{range .Nodes}}` +
	`<li class="wt-node" id="tree-node-{{.Session}}" data-session="{{.Session}}" data-state="{{.State}}" data-depth="{{.Depth}}">` +
	`<a class="wt-name" href="{{.Link}}">{{if .Name}}{{.Name}}{{else}}{{.Session}}{{end}}</a>` +
	`{{if .Provider}} <span class="wt-provider">{{.Provider}}</span>{{end}}` +
	` <span class="wt-state">{{t (state .State)}}</span>` +
	`{{if gt .Runs 1}} <span class="wt-runs">{{t "work.tree.runs" .Runs}}</span>{{end}}` +
	`{{with .Diagnostic}} <span class="wt-diag">{{.}}</span>{{end}}` +
	`{{if .CleanupFailed}} <span class="wt-cleanup" role="alert">{{t "work.tree.cleanup-failed"}}</span>{{end}}` +
	`{{if eq (print .State) "running"}}<form class="wt-stop" method="post" action="{{stop .Session}}" data-route="session.cancel" hx-post="{{stop .Session}}" hx-swap="none">` +
	`<input type="hidden" name="_token" value="{{$.Token}}"><button type="submit" id="tree-{{.Session}}-stop" class="k-button" data-variant="danger" data-size="sm">{{t "work.tree.stop"}}</button></form>{{end}}` +
	`{{template "work/tree/level" (level .Children $.Token)}}</li>{{end}}</ul>{{end}}{{end}}`

var (
	set = template.Must(kit.Template("work/tree").Funcs(template.FuncMap{
		"level": func(ns []Node, tok string) level { return level{ns, tok} },
		"state": func(s State) msg.Key { return msg.Key("work.tree.state." + string(s)) },
		// Stop is session.cancel on the member, which the host routes to
		// Runtime.Interrupt for a child session (DH-D-API-5).
		"stop": func(id session.ID) string { return "/sessions/" + url.PathEscape(string(id)) + "/cancel" },
	}).Parse(section))
	sectionView = ui.Register[Section]("work/tree/section", set)
)

func owner(p ui.Principal) bool { return access.Principal{Kind: p.Kind, ID: p.ID}.IsOwner() }

// Contributions is the section, drawn for the owner on a session page. A tree
// with no member is a hidden placeholder that still polls, so the first child,
// like a child started after every member settled, appears without a reload.
func Contributions(d Deps) []shell.Contribution {
	return []shell.Contribution{{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" || !owner(rq.Principal) {
				return ui.SafeHTML{}, nil
			}
			s, err := d.Load(ctx, session.ID(sc.Session), rq.FormToken)
			if errors.Is(err, errNone) {
				return ui.SafeHTML{}, nil
			}
			if err != nil {
				return ui.SafeHTML{}, err
			}
			return sectionView.HTML(rq, s)
		}}}
}

// Routes is tree.read, the section redrawn, the owner's only.
func Routes(d Deps, log func(string, ...any)) []web.Route {
	return []web.Route{{Name: "tree.read", Method: http.MethodGet, Pattern: "/sessions/{sid}/tree", Kind: web.Fragment,
		Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			if !rq.Principal().IsOwner() {
				return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "the tree is the owner's"}
			}
			s, err := d.Load(rq.Context(), session.ID(rq.Session("sid")), rq.Env().FormToken)
			if errors.Is(err, errNone) {
				return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the subagent runtime is not running", RetryAfter: 1}
			}
			if err != nil {
				var se *subagent.Error
				if errors.As(err, &se) && (se.Code == subagent.CodeLedger || se.Code == subagent.CodeBoundary) {
					return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(se.Code), Detail: "the session's tree cannot be read", RetryAfter: 1}
				}
				if log != nil {
					log("ui/work/tree: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
				}
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			if u := rq.URL(); u.Query().Get("since") == s.Version() {
				return web.NoContent()
			}
			return web.View(sectionView, s)
		}}}
}

// Component is ui.subagents: the Subagents section in the session panel and
// its read route.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	d := Deps{
		Sessions: func() (session.Service, bool) { return session.Key.Lookup(ctx) },
		Tree:     func() (subagent.Runtime, bool) { return subagent.Key.Lookup(ctx) },
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := work.Contribute(ctx, sh, Contributions(d)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(d, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
