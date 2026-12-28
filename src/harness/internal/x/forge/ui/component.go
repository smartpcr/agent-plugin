package forgeui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

const (
	// Name is the component's catalogue name.
	Name = "x.forge.ui"
	// SectionOrder places the section after the session panel's work sections.
	SectionOrder = 60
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
}

// Item is the x.forge.ui catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}

// Component is x.forge.ui (C212), off by default: only x.forge.yml, turned on,
// mounts it. The worktree service is optional: without it no control is drawn.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if cfg.RefreshThrottle < 0 {
		return fmt.Errorf("%s: refreshThrottle must be positive, not %s", Name, cfg.RefreshThrottle)
	}
	if cfg.RefreshThrottle == 0 {
		cfg.RefreshThrottle = 10 * time.Second
	}
	p := &panel{presses: throttle{every: cfg.RefreshThrottle}, log: ctx.Logger().Errorf,
		worktrees: func() (worktree.Service, bool) { return worktree.Key.Lookup(ctx) }}
	var err error
	if p.bind, err = bind.Key.Get(ctx); err != nil {
		return err
	}
	if p.forge, err = forge.Key.Get(ctx); err != nil {
		return err
	}
	if p.sessions, err = session.Key.Get(ctx); err != nil {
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
		}
		return nil
	}); err != nil {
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
	if _, err := routes.Handle(ctx, p.routes(ctx.Lifetime())...); err != nil {
		return err
	}
	return work.Contribute(ctx, sh, []shell.Contribution{{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder, Render: p.render}})
}, cordis.WithInject(bind.Key.Name(), forge.Key.Name(), session.Key.Name(), shell.Key.Name(), web.Key.Name(), stream.Key.Name()))

// render draws the section for the owner on a session page.
func (p *panel) render(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
	if sc.Session == "" || !(access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).IsOwner() {
		return ui.SafeHTML{}, nil
	}
	sid := session.ID(sc.Session)
	cs, err := p.cards(ctx, sid)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	ct, err := p.controls(ctx, sid, rq.FormToken)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return sectionView.HTML(rq, Panel{Cards: cs, Controls: ct})
}

type createForm struct {
	Name string `json:"name,omitempty" dsh:"max=64"`
	From string `json:"from,omitempty" dsh:"max=255"`
}
type leaveForm struct{}
type restoreForm struct {
	Op string `json:"op" dsh:"required,max=128"`
}

// routes are the panel's two reads and the three worktree controls, all the
// owner's only. A read of a code host runs on life, not on the request, so a
// slow CLI holds no request open; the stream draws what it finds.
func (p *panel) routes(life context.Context) []web.Route {
	read := func(name, path string, h func(*web.Request, Cards) web.Response) web.Route {
		return web.Route{Name: name, Method: http.MethodGet, Pattern: "/x/forge/{sid}/" + path, Kind: web.Fragment,
			Access: access.On(access.Session("sid")),
			Handle: ownersOnly(func(rq *web.Request, sid session.ID) web.Response {
				cs, err := p.cards(rq.Context(), sid)
				if err != nil {
					return p.refuse(rq, err)
				}
				return h(rq, cs)
			})}
	}
	control := func(name, path string, form any, h func(*web.Request, worktree.Service, session.ID) error) web.Route {
		return web.Route{Name: name, Method: http.MethodPost, Pattern: "/sessions/{sid}/worktree" + path, Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: form, Limits: web.Limits{HandlerTimeout: controlTimeout},
			Handle: ownersOnly(func(rq *web.Request, sid session.ID) web.Response {
				ws, ok := p.worktrees()
				if !ok {
					return &web.Problem{Status: http.StatusNotFound, Key: msg.ForgeWorktreeOff}
				}
				if err := h(rq, ws, sid); err != nil {
					return p.refuse(rq, err)
				}
				return done(rq)
			})}
	}
	return []web.Route{
		read("forge.panel", "panel", func(_ *web.Request, cs Cards) web.Response { return web.View(cardsView, cs) }),
		read("forge.refresh", "refresh", func(rq *web.Request, cs Cards) web.Response {
			if p.presses.allow(cs.Session, time.Now()) {
				for _, it := range cs.Items {
					if it.Known {
						// A read that fails is the card's own Failure.
						go func() { _ = p.forge.Refresh(life, it.Ref) }()
					}
				}
			}
			return done(rq)
		}),
		control("forge.worktree.create", "", &createForm{}, func(rq *web.Request, ws worktree.Service, sid session.ID) error {
			f, bad := web.FormAs[*createForm](rq)
			if bad != nil {
				return refusal{bad}
			}
			started, _, err := p.turns(rq.Context(), sid)
			if err != nil {
				return err
			}
			if started {
				return refusal{&web.Problem{Status: http.StatusConflict, Key: msg.ForgeWorktreeStarted}}
			}
			_, err = ws.Create(rq.Context(), sid, worktree.CreateRequest{Name: f.Name, From: f.From})
			return err
		}),
		control("forge.worktree.leave", "/leave", &leaveForm{}, func(rq *web.Request, ws worktree.Service, sid session.ID) error {
			_, busy, err := p.turns(rq.Context(), sid)
			if err != nil {
				return err
			}
			if busy {
				return refusal{&web.Problem{Status: http.StatusConflict, Reason: ReasonBusy, Key: msg.ForgeWorktreeBusy}}
			}
			_, err = ws.Exit(rq.Context(), sid)
			return err
		}),
		control("forge.worktree.restore", "/restore", &restoreForm{}, func(rq *web.Request, ws worktree.Service, sid session.ID) error {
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

// statuses are the answers to the worktree seam's refusals, whose text is the owner's to read.
var statuses = map[herr.Reason]int{
	worktree.CodeInvalid: http.StatusBadRequest, worktree.CodeOutsideRoots: http.StatusForbidden, worktree.CodeNotFound: http.StatusNotFound,
	worktree.CodeAlreadyExists: http.StatusConflict, worktree.CodeNotRepository: http.StatusConflict,
	worktree.CodeUncertain: http.StatusConflict, worktree.CodeGit: http.StatusConflict,
}

func (p *panel) refuse(rq *web.Request, err error) web.Response {
	if r, ok := errors.AsType[refusal](err); ok {
		return r.answer
	}
	if r, ok := herr.ReasonOf(err); ok && statuses[r] != 0 {
		return &web.Problem{Status: statuses[r], Reason: string(r), Detail: err.Error()}
	}
	p.log("%s: route %q (request %s): %v", Name, rq.Route(), rq.RequestID(), err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
