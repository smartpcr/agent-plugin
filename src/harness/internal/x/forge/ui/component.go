package forgeui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

const (
	// Name is the component's catalogue name.
	Name = "x.forge.ui"
	// SectionOrder places the section after the session panel's work sections.
	SectionOrder = 60
	// ChangesOrder places the local-changes row in the Environment section.
	ChangesOrder = 60
	// OperationOrder places the worktree card beside the docks (order 5), above the
	// interactions.
	OperationOrder = 6
	// Topic is the section's stream topic.
	Topic = "forge.panel"
	// controlTimeout bounds a worktree control: Git may check out a large tree,
	// for as long as x.worktree.service's own default allows one run.
	controlTimeout = 5 * time.Minute
	// ReasonBusy refuses leaving a worktree under a running turn.
	ReasonBusy = "worktree/busy"
)

// Config is x.forge.ui's configuration.
type Config struct {
	// RefreshThrottle (10s) is the least time between two reads the refresh
	// control starts for one session; a press inside it starts none.
	RefreshThrottle time.Duration `json:"refreshThrottle,omitempty"`
	// GitTimeout (10s), Grace (1s) and MaxOutputBytes (1 MiB) bound one Git run of
	// a checkout inspection or a base search.
	GitTimeout     time.Duration `json:"gitTimeout,omitempty"`
	Grace          time.Duration `json:"grace,omitempty"`
	MaxOutputBytes int           `json:"maxOutputBytes,omitempty"`
	// ReadinessTimeout (15s) bounds asking a code host's program whether the user
	// is signed in.
	ReadinessTimeout time.Duration `json:"readinessTimeout,omitempty"`
	// MaxBranches (50) is the most branches a base search answers, and
	// MaxUntrackedFiles (100) the most untracked files an inspection counts.
	MaxBranches       int `json:"maxBranches,omitempty"`
	MaxUntrackedFiles int `json:"maxUntrackedFiles,omitempty"`
}

func (c Config) withDefaults() (Config, error) {
	if min(c.RefreshThrottle, c.GitTimeout, c.Grace, c.ReadinessTimeout) < 0 || min(c.MaxOutputBytes, c.MaxBranches, c.MaxUntrackedFiles) < 0 {
		return c, fmt.Errorf("%s: refreshThrottle, gitTimeout, grace, readinessTimeout, maxOutputBytes, maxBranches and maxUntrackedFiles must be positive", Name)
	}
	c.RefreshThrottle = cmp.Or(c.RefreshThrottle, 10*time.Second)
	c.GitTimeout, c.Grace = cmp.Or(c.GitTimeout, 10*time.Second), cmp.Or(c.Grace, time.Second)
	c.MaxOutputBytes, c.ReadinessTimeout = cmp.Or(c.MaxOutputBytes, 1<<20), cmp.Or(c.ReadinessTimeout, 15*time.Second)
	c.MaxBranches, c.MaxUntrackedFiles = cmp.Or(c.MaxBranches, 50), cmp.Or(c.MaxUntrackedFiles, 100)
	return c, nil
}

func (c Config) reads() worktree.ReadLimits {
	return worktree.ReadLimits{Timeout: c.GitTimeout, Grace: c.Grace, MaxOutputBytes: c.MaxOutputBytes, MaxUntracked: c.MaxUntrackedFiles}
}

// Item is the x.forge.ui catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}

// Component is x.forge.ui (C212), off by default: only x.forge.yml, turned on,
// mounts it. The worktree service and the conversation commands are optional:
// without one its controls are not drawn.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return err
	}
	p := &panel{cfg: cfg, presses: throttle{every: cfg.RefreshThrottle}, log: ctx.Logger().Errorf, life: ctx.Lifetime(),
		agents:    func() (agent.Registry, bool) { return agent.Agents.Lookup(ctx) },
		commands:  func() (conversation.Commands, bool) { return conversation.Key.Lookup(ctx) },
		worktrees: func() (worktree.Service, bool) { return worktree.Key.Lookup(ctx) }}
	if p.bind, err = bind.Key.Get(ctx); err != nil {
		return err
	}
	if p.forge, err = forge.Key.Get(ctx); err != nil {
		return err
	}
	if p.sessions, err = session.Key.Get(ctx); err != nil {
		return err
	}
	if p.folds, err = views.Key.Get(ctx); err != nil {
		return err
	}
	if p.bound, err = views.Ensure(p.folds, bind.Fold()); err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		switch a.Event.Type() {
		case worktree.CreatedType.Name(), worktree.EnteredType.Name(), worktree.LeftType.Name(),
			event.TurnStartType.Name(), event.TurnEndType.Name():
			p.wake.wake(a.Session.ID())
			if a.Event.Type() != event.TurnStartType.Name() && p.wake.open(a.Session.ID()) {
				p.inspect(a.Session.ID())
			}
		case workdir.ChangeType.Name(), sandbox.ModeEventType:
			// What is known is of the old directory, or was read under the old policy.
			sid := a.Session.ID()
			p.checkouts.invalidate(sid)
			p.wake.wake(sid)
			if p.wake.open(sid) {
				p.inspect(sid)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := tools.Settled.On(ctx, func(_ *cordis.Context, t tools.Settlement) error {
		if sid := t.Call().Agent().Session; p.wake.open(sid) {
			p.inspect(sid)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.PreStep.On(ctx, p.preStep); err != nil {
		return err
	}
	if _, err := worktree.CleanupChanged.On(ctx, func(_ *cordis.Context, a worktree.CleanupArgs) error {
		p.wake.wake(a.Session)
		return nil
	}); err != nil {
		return err
	}
	if err := hub.Register(ctx, p.source(ctx)); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, p.routes()...); err != nil {
		return err
	}
	// The session list is optional: its rows are marked while ui.nav is loaded.
	if _, err := ctx.Inject([]string{shell.Key.Name(), nav.Key.Name()}, func(ctx *cordis.Context) error {
		return sh.Contribute(ctx, p.mark())
	}); err != nil {
		return err
	}
	return work.Contribute(ctx, sh, []shell.Contribution{
		{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder, Render: p.render},
		{Region: sessionpanel.RegionEnvironment, ID: Name + ".changes", Order: ChangesOrder, Render: p.renderChanges},
		{Region: shell.RegionMain, ID: Name + ".operation", Order: OperationOrder, Render: p.renderOperation},
	})
}, cordis.WithInject(bind.Key.Name(), forge.Key.Name(), session.Key.Name(), views.Key.Name(), shell.Key.Name(), web.Key.Name(), stream.Key.Name()))

// render draws the section for the owner on a session page.
func (p *panel) render(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
	if !ownPage(rq, sc) {
		return ui.SafeHTML{}, nil
	}
	s, err := p.section(ctx, session.ID(sc.Session), rq.FormToken)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return sectionView.HTML(rq, s)
}

// renderChanges draws the checkout and the local-changes row. The agent can be
// asked for a change request on the page of a root session, with a conversation
// to ask in; what an inspection found is drawn wherever worktrees are on.
func (p *panel) renderChanges(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
	_, ask := p.commands()
	_, inspects := p.worktrees()
	if !ask && !inspects || !ownPage(rq, sc) {
		return ui.SafeHTML{}, nil
	}
	sid, subagent := session.ID(sc.Session), false
	if err := p.read(ctx, sid, func(s session.ReadSession) error {
		subagent = s.Header().Origin == "subagent"
		return nil
	}); err != nil || subagent && !inspects {
		return ui.SafeHTML{}, err
	}
	return localView.HTML(rq, p.changesRow(sid, rq.FormToken, ask && !subagent))
}

func ownPage(rq ui.Req, sc shell.Scope) bool {
	return sc.Session != "" && (access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).IsOwner()
}

type createForm struct {
	Name string `json:"name,omitempty" dsh:"max=64"`
	From string `json:"from,omitempty" dsh:"max=255"`
}

// emptyForm refuses any field but the form token.
type emptyForm struct{}

// bindingForm is the address as it came; bind judges it. A DELETE of htmx has it
// in the URL's query instead of the body.
type bindingForm struct {
	URL string `json:"url,omitempty"`
}
type askForm struct {
	RequestID string `json:"requestId" dsh:"min=1,max=128"`
}
type restoreForm struct {
	Op string `json:"op" dsh:"required,max=128"`
}

// routes are the panel and its controls, all the owner's only; archtest's rule 5
// lists each that is no GET. A read of a code host runs on life, not on the
// request, so a slow CLI holds no request open; the stream draws what it finds.
// A worktree control needs the live agent: the seam works on a live session, and
// a move must not run beside a turn.
func (p *panel) routes() []web.Route {
	sid := access.On(access.Session("sid"))
	control := func(name, path string, form any, h func(*web.Request, worktree.Service, agent.Agent, session.ID) error) web.Route {
		return web.Route{Name: name, Method: http.MethodPost, Pattern: "/sessions/{sid}/worktree" + path, Kind: web.Action,
			Access: sid, Form: form, Activation: web.MayResume, Limits: web.Limits{HandlerTimeout: controlTimeout},
			Handle: ownersOnly(func(rq *web.Request, sid session.ID) web.Response {
				ws, ok := p.worktrees()
				if !ok {
					return &web.Problem{Status: http.StatusNotFound, Key: msg.ForgeWorktreeOff}
				}
				var a agent.Agent
				if agents, on := p.agents(); on {
					a, ok = agents.Get(sid)
				}
				if a == nil || !ok {
					return &web.Problem{Status: http.StatusConflict, Key: msg.WebSessionNotLive}
				}
				if err := h(rq, ws, a, sid); err != nil {
					return p.refuse(rq, err)
				}
				return done(rq)
			})}
	}
	return []web.Route{
		{Name: "forge.panel", Method: http.MethodGet, Pattern: "/sessions/{sid}/forge", Kind: web.Fragment, Access: sid,
			Handle: ownersOnly(func(rq *web.Request, sid session.ID) web.Response {
				s, err := p.section(rq.Context(), sid, rq.Env().FormToken)
				if err != nil {
					return p.refuse(rq, err)
				}
				p.inspect(sid)
				return web.View(sectionView, s)
			})},
		{Name: "forge.refresh", Method: http.MethodPost, Pattern: "/sessions/{sid}/forge/refresh", Kind: web.Action, Access: sid, Form: &emptyForm{},
			Handle: ownersOnly(func(rq *web.Request, sid session.ID) web.Response {
				l, err := p.bind.ChangeRequests(rq.Context(), sid)
				if err != nil {
					return p.refuse(rq, err)
				}
				if p.presses.allow(sid, time.Now()) {
					p.probe(sid, true)
					for _, it := range l.Items {
						if it.Known {
							// A read that fails is the card's own Failure.
							go func() { _ = p.forge.Refresh(p.life, it.Ref) }()
						}
					}
				}
				return done(rq)
			})},
		{Name: "forge.bindings.add", Method: http.MethodPost, Pattern: "/sessions/{sid}/forge/bindings", Kind: web.Action, Access: sid, Form: &bindingForm{},
			Handle: ownersOnly(p.binding(false))},
		{Name: "forge.bindings.remove", Method: http.MethodDelete, Pattern: "/sessions/{sid}/forge/bindings", Kind: web.Action, Access: sid, Form: &bindingForm{},
			Handle: ownersOnly(p.binding(true))},
		// The rule and the activation are session.prompt's: whoever may resume the agent
		// there may here, and the message is still the owner's only.
		{Name: "forge.ask-create", Method: http.MethodPost, Pattern: "/sessions/{sid}/forge/ask-create", Kind: web.Action,
			Access: sid, Form: &askForm{}, Activation: web.MayResume, Handle: ownersOnly(p.ask)},
		control("forge.worktree.create", "", &createForm{}, func(rq *web.Request, ws worktree.Service, a agent.Agent, sid session.ID) error {
			f, bad := web.FormAs[*createForm](rq)
			if bad != nil {
				return refusal{bad}
			}
			return p.create(rq, ws, a, sid, &worktree.CreateRequest{Name: f.Name, From: f.From})
		}),
		control("forge.worktree.retry", "/retry", &emptyForm{}, func(rq *web.Request, ws worktree.Service, a agent.Agent, sid session.ID) error {
			return p.create(rq, ws, a, sid, nil)
		}),
		control("forge.worktree.dismiss", "/dismiss", &emptyForm{}, func(_ *web.Request, _ worktree.Service, _ agent.Agent, sid session.ID) error {
			if !p.makings.dismiss(sid) {
				return conflict(msg.ForgeWorktreeNone)
			}
			p.wake.wake(sid)
			return nil
		}),
		{Name: "forge.worktree.bases", Method: http.MethodGet, Pattern: "/sessions/{sid}/worktree/bases", Kind: web.Fragment, Access: sid,
			Handle: ownersOnly(p.bases)},
		control("forge.worktree.leave", "/leave", &emptyForm{}, func(rq *web.Request, ws worktree.Service, a agent.Agent, sid session.ID) error {
			idle := func(ctx context.Context) error {
				_, busy, err := p.turns(ctx, sid)
				if err == nil && busy {
					err = refusal{&web.Problem{Status: http.StatusConflict, Reason: ReasonBusy, Key: msg.ForgeWorktreeBusy}}
				}
				return err
			}
			if err := idle(rq.Context()); err != nil {
				return err
			}
			return agent.Maintain(rq.Context(), a, func(ctx context.Context) error {
				if err := idle(ctx); err != nil {
					return err
				}
				_, err := ws.Exit(ctx, sid)
				return err
			})
		}),
		control("forge.worktree.restore", "/restore", &restoreForm{}, func(rq *web.Request, ws worktree.Service, _ agent.Agent, sid session.ID) error {
			f, bad := web.FormAs[*restoreForm](rq)
			if bad != nil {
				return refusal{bad}
			}
			_, err := ws.Restore(rq.Context(), sid, f.Op)
			p.wake.wake(sid)
			return err
		}),
	}
}

// binding hands the address as it came to bind, to track it or to dismiss it.
func (p *panel) binding(remove bool) func(*web.Request, session.ID) web.Response {
	return func(rq *web.Request, sid session.ID) web.Response {
		f, bad := web.FormAs[*bindingForm](rq)
		if bad != nil {
			return bad
		}
		act, address := p.bind.Track, f.URL
		if remove {
			act = p.bind.Dismiss
			if u := rq.URL(); address == "" {
				address = u.Query().Get("url")
			}
		}
		if err := act(rq.Context(), sid, address); err != nil {
			return p.refuse(rq, err)
		}
		if !remove && rq.Header("HX-Request") == "true" {
			// The add form comes back empty; an undo swaps nothing in.
			return web.View(addView, Add{Session: sid, Token: rq.Env().FormToken})
		}
		return done(rq)
	}
}

// ask queues the catalogue's one request to the agent. The answer is a row with a
// new request id, so a later press asks again.
func (p *panel) ask(rq *web.Request, sid session.ID) web.Response {
	f, bad := web.FormAs[*askForm](rq)
	if bad != nil {
		return bad
	}
	cmds, ok := p.commands()
	if !ok {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5, Key: msg.ForgeAskOff}
	}
	if _, err := cmds.Prompt(rq.Context(), conversation.PromptRequest{Session: sid, RequestID: f.RequestID,
		Text: msg.T(rq.Env(), msg.ForgeAskText), By: rq.Principal().ID}); err != nil {
		if conversation.Map(err).Status == http.StatusInternalServerError {
			return p.refuse(rq, err)
		}
		return conversation.ProblemOf(err, rq.Env().Lang)
	}
	if rq.Header("HX-Request") == "true" {
		return web.View(changesView, p.changesRow(sid, rq.Env().FormToken, true))
	}
	return done(rq)
}

// ownersOnly refuses anyone but the owner before h.
func ownersOnly(h func(*web.Request, session.ID) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "the forge panel is the owner's"}
		}
		return h(rq, session.ID(rq.Session("sid")))
	}
}

// done answers a press: the stream redraws the panel, and a page without the
// script goes back to where it was.
func done(rq *web.Request) web.Response {
	if rq.Header("HX-Request") == "true" {
		return web.NoContent()
	}
	return web.Go(theme.Back(rq.Header("Referer")))
}

// refusal is an answer a control's body gives as its error.
type refusal struct{ answer *web.Problem }

func (r refusal) Error() string { return r.answer.Detail }

// bindingWords are bind's two refusals, in the reader's language.
var bindingWords = map[herr.Reason]web.Problem{
	bind.ReasonAddress:  {Status: http.StatusUnprocessableEntity, Key: msg.ForgeAddressUnknown},
	bind.ReasonNotBound: {Status: http.StatusNotFound, Key: msg.ForgeNotBound},
}

// statuses are the answers to the worktree seam's refusals, whose text is the owner's to read.
var statuses = map[herr.Reason]int{
	worktree.CodeInvalid: http.StatusBadRequest, worktree.CodeOutsideRoots: http.StatusForbidden, worktree.CodeNotFound: http.StatusNotFound,
	worktree.CodeAlreadyExists: http.StatusConflict, worktree.CodeNotRepository: http.StatusConflict,
	worktree.CodeUncertain: http.StatusConflict, worktree.CodeGit: http.StatusConflict,
	workdir.CodeUnavailable: http.StatusConflict,
}

func (p *panel) refuse(rq *web.Request, err error) web.Response {
	if r, ok := errors.AsType[refusal](err); ok {
		return r.answer
	}
	r, ok := herr.ReasonOf(err)
	if w, known := bindingWords[r]; ok && known {
		w.Reason = string(r)
		return &w
	}
	if ok && statuses[r] != 0 {
		return &web.Problem{Status: statuses[r], Reason: string(r), Detail: err.Error()}
	}
	p.log("%s: route %q (request %s): %v", Name, rq.Route(), rq.RequestID(), err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
