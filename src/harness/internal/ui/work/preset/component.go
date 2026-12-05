// Package preset is the agent-preset section of a session (DH-D-UIWORK-10,
// ui-work.md): while the session is blank, a picker over the declared presets
// that rebinds it through agentpreset.Registry.Select; once a turn has opened,
// a chip naming the preset it is fixed to.
package preset

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// Name is the component's catalogue name.
const Name = "ui.preset"

// SectionOrder places the preset first among the session panel's work sections.
const SectionOrder = 5

// PollEvery is how often a blank session's picker asks whether it started; a
// started session's chip no longer polls.
const PollEvery = "5s"

// Deps are the services the section reads, each looked up when used.
type Deps struct {
	Presets func() (*agentpreset.Registry, bool)
	// Sessions opens a session with no live agent read-only.
	Sessions func() (session.Service, bool)
	// Target is sid's live agent as a preset target; false when none is live.
	Target func(sid session.ID) (agentpreset.Target, bool)
}

// Option is one declared preset.
type Option struct {
	ID, Label, Description string
	Current, Broken        bool
}

// Section is what the section draws for one session.
type Section struct {
	Session session.ID
	Token   string
	// Locked is set once the session has opened a turn: its preset is fixed.
	Locked  bool
	Current Option
	Options []Option
	// OOB draws the section for an out-of-band swap (a refusal's redraw).
	OOB bool
}

// DOMID is the section's element id.
func (s Section) DOMID() string { return "preset-" + string(s.Session) }

// Path is preset.read and preset.select.
func (s Section) Path() string { return "/sessions/" + url.PathEscape(string(s.Session)) + "/preset" }

// Version is the state drawn: whether it is locked, and the bound preset.
func (s Section) Version() string { return strconv.FormatBool(s.Locked) + "." + s.Current.ID }

// errNone is a build with no preset registry: no section, not an error.
var errNone = errors.New("no agent preset registry")

// Load is sid's binding and whether it can still change.
func (d Deps) Load(ctx context.Context, sid session.ID, token string) (Section, error) {
	reg, ok := lookup(d.Presets)
	if !ok {
		return Section{}, errNone
	}
	var rs session.ReadSession
	if t, live := d.target(sid); live {
		rs = t.Session
	} else {
		ss, ok := lookup(d.Sessions)
		if !ok {
			return Section{}, errNone
		}
		r, done, err := ss.OpenRead(ctx, sid)
		if err != nil {
			return Section{}, err
		}
		defer done()
		rs = r
	}
	b, err := agentpreset.BindingOf(ctx, rs)
	if err != nil {
		return Section{}, err
	}
	cur := b.Preset
	if cur == "" {
		cur = rs.Header().Preset
	}
	if cur == "" {
		cur = reg.Default()
	}
	br := rs.Open()
	s := Section{Session: sid, Token: token, Locked: br.TurnOpen || br.LastTurn > 0, Current: Option{ID: cur, Label: cur, Current: true}}
	for _, in := range reg.List() {
		o := Option{ID: in.ID, Label: in.Name, Description: in.Description, Current: in.ID == cur, Broken: in.Broken != ""}
		if o.Label == "" {
			o.Label = in.ID
		}
		if o.Current {
			s.Current = o
		}
		s.Options = append(s.Options, o)
	}
	return s, nil
}

func (d Deps) target(sid session.ID) (agentpreset.Target, bool) {
	if d.Target == nil {
		return agentpreset.Target{}, false
	}
	return d.Target(sid)
}

func lookup[T comparable](get func() (T, bool)) (T, bool) {
	var zero T
	if get == nil {
		return zero, false
	}
	v, ok := get()
	return v, ok && v != zero
}

const section = `{{define "work/preset/section"}}<section class="sp-section work-preset" id="{{.DOMID}}" aria-label="{{t "work.preset.title"}}"` +
	` data-locked="{{.Locked}}" data-preset="{{.Current.ID}}"{{if .OOB}} hx-swap-oob="true"{{end}}` +
	`{{if not .Locked}} hx-get="{{.Path}}?since={{.Version}}" hx-trigger="every ` + PollEvery + `" hx-target="this" hx-swap="outerHTML" data-route="preset.read"{{end}}>` +
	`<h3 class="sp-section-title">{{t "work.preset.title"}}</h3>` +
	`{{if .Locked}}<p class="wp-locked"><span class="k-chip wp-chip" id="{{.DOMID}}-chip">{{.Current.Label}}</span> <span class="wp-note">{{t "work.preset.locked"}}</span></p>` +
	`{{else}}<form class="wp-pick" hx-put="{{.Path}}" hx-target="#{{.DOMID}}" hx-swap="outerHTML" data-route="preset.select">` +
	`<input type="hidden" name="_token" value="{{.Token}}">` +
	`<select class="k-input" name="preset" id="{{.DOMID}}-choice" aria-label="{{t "work.preset.title"}}">` +
	`{{range .Options}}<option value="{{.ID}}"{{if .Current}} selected{{end}}{{if .Broken}} disabled{{end}}{{with .Description}} title="{{.}}"{{end}}>` +
	`{{if .Broken}}{{t "work.preset.broken" .Label}}{{else}}{{.Label}}{{end}}</option>{{end}}</select>` +
	`<button type="submit" class="k-button" data-size="sm" id="{{.DOMID}}-use"><span class="k-button-label">{{t "work.preset.use"}}</span></button></form>{{end}}` +
	`</section>{{end}}`

var sectionView = ui.Register[Section]("work/preset/section", template.Must(kit.Template("work/preset").Parse(section)))

func owner(p ui.Principal) bool { return access.Principal{Kind: p.Kind, ID: p.ID}.IsOwner() }

// Contributions is the section, drawn for the owner on a session page.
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

type selectForm struct {
	Preset string `json:"preset" dsh:"min=1"`
}

// Routes are preset.read and preset.select, the owner's only. A selection
// resumes the session (MayResume) and runs as the agent's maintenance task, so
// it is refused, 409 agentpreset/locked with the locked section out of band,
// once a turn has opened; an unknown or broken preset is 422.
func Routes(d Deps, log func(string, ...any)) []web.Route {
	fail := func(rq *web.Request, err error) web.Response {
		if errors.Is(err, errNone) {
			return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the agent preset registry is not running", RetryAfter: 1}
		}
		if log != nil {
			log("ui/work/preset: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
		}
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	denied := func(rq *web.Request) web.Response {
		if rq.Principal().IsOwner() {
			return nil
		}
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "the agent preset is the owner's"}
	}
	rule := access.On(access.Session("sid"))
	return []web.Route{
		{Name: "preset.read", Method: http.MethodGet, Pattern: "/sessions/{sid}/preset", Kind: web.Fragment, Access: rule,
			Handle: func(rq *web.Request) web.Response {
				if no := denied(rq); no != nil {
					return no
				}
				s, err := d.Load(rq.Context(), session.ID(rq.Session("sid")), rq.Env().FormToken)
				if err != nil {
					return fail(rq, err)
				}
				if u := rq.URL(); u.Query().Get("since") == s.Version() {
					return web.NoContent()
				}
				return web.View(sectionView, s)
			}},
		{Name: "preset.select", Method: http.MethodPut, Pattern: "/sessions/{sid}/preset", Kind: web.Action, Access: rule,
			Activation: web.MayResume, Form: &selectForm{},
			Handle: func(rq *web.Request) web.Response {
				if no := denied(rq); no != nil {
					return no
				}
				sid := session.ID(rq.Session("sid"))
				reg, ok := lookup(d.Presets)
				if !ok {
					return fail(rq, errNone)
				}
				t, live := d.target(sid)
				if !live {
					return &web.Problem{Status: http.StatusConflict, Detail: "the session has no live agent"}
				}
				f, bad := web.FormAs[*selectForm](rq)
				if bad != nil {
					return bad
				}
				_, err := reg.Select(rq.Context(), t, f.Preset)
				var pe *agentpreset.Error
				switch {
				case errors.Is(err, agentpreset.ErrLocked):
					p := &web.Problem{Status: http.StatusConflict, Reason: string(agentpreset.CodeLocked), Detail: err.Error()}
					if s, lerr := d.Load(rq.Context(), sid, rq.Env().FormToken); lerr == nil {
						s.OOB = true
						p.OOB, _ = sectionView.HTML(rq.Env(), s)
					}
					return p
				case errors.As(err, &pe) && (pe.Code == agentpreset.CodeNotFound || pe.Code == agentpreset.CodeInvalid):
					return &web.Problem{Status: http.StatusUnprocessableEntity, Reason: string(pe.Code), Detail: pe.Error()}
				case err != nil:
					return fail(rq, err)
				}
				s, err := d.Load(rq.Context(), sid, rq.Env().FormToken)
				if err != nil {
					return fail(rq, err)
				}
				return web.View(sectionView, s)
			}},
	}
}

// TargetOf is sid's live agent in agents as a preset target: its writable
// session, its own scope, its scope context (whose unload releases the lease)
// and its maintenance gate.
func TargetOf(agents agent.Registry, sessions session.Service, sid session.ID) (agentpreset.Target, bool) {
	if agents == nil || sessions == nil {
		return agentpreset.Target{}, false
	}
	a, ok := agents.Get(sid)
	if !ok {
		return agentpreset.Target{}, false
	}
	own, ok := agent.OwnScope(a)
	s, live := sessions.Get(sid)
	if !ok || !live {
		return agentpreset.Target{}, false
	}
	return agentpreset.Target{Session: s, Scope: own, Owner: a.Scope(), Maintainer: maintainer{a}}, true
}

type maintainer struct{ a agent.Agent }

func (m maintainer) Maintain(ctx context.Context, fn func(context.Context) error) error {
	return agent.Maintain(ctx, m.a, fn)
}

// Component is ui.preset: the Agent preset section in the session panel and its
// routes.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	d := Deps{
		Presets:  func() (*agentpreset.Registry, bool) { return agentpreset.Key.Lookup(ctx) },
		Sessions: func() (session.Service, bool) { return session.Key.Lookup(ctx) },
		Target: func(sid session.ID) (agentpreset.Target, bool) {
			agents, _ := agent.Agents.Lookup(ctx)
			sessions, _ := session.Key.Lookup(ctx)
			return TargetOf(agents, sessions, sid)
		},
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
