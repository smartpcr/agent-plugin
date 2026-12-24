package sessionshare

import (
	"context"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Key is the component's service: the live share registry.
var Key = cordis.NewServiceKey[*Registry](Name)

// Changed is raised with a share when it is created, joined or ends, so the
// owner's badge, session-list mark and panel update.
var Changed = cordis.NewEvent[Share](Name + ".changed")

// Component is x.session-share (C228), off by default: no shipped profile mounts
// it (bundles/optional.yml). Loading it first signs out every share-viewer
// browser session a previous run left (live shares are memory only, so none can
// still be valid), then opens the registry over the home database, registers it
// as the share-viewer access policy, and registers the share routes. When a share
// ends its principal is invalidated, so open streams re-check and close, and its
// browser session is deleted. Unloading it ends every share as unloaded.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	acc, err := access.Key.Get(ctx)
	if err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	signIn, err := auth.Key.Get(ctx)
	if err != nil {
		return err
	}
	log := ctx.Logger()
	var reg *Registry
	if _, err := ctx.Effect("share registry", func() (cordis.Disposer, error) {
		if _, err := signIn.SignOutPrincipals(ctx.Lifetime(), PrincipalKind, ""); err != nil {
			return nil, err
		}
		var err error
		reg, err = New(ctx.Lifetime(), db, Options{Config: cfg, Origin: l.Origin(), Transport: l,
			OnEnd: func(sh Share) {
				p := sh.Principal()
				acc.Invalidate(&p)
				if _, err := signIn.SignOutPrincipals(context.Background(), PrincipalKind, p.ID); err != nil {
					log.Errorf("%s: share %s ended, but its viewer's browser session was not deleted: %v", Name, sh.ID, err)
				}
				Changed.Notify(ctx, sh)
			},
			OnError: func(err error) { log.Errorf("%s: %v", Name, err) }})
		if err != nil {
			return nil, err
		}
		return func() error { return reg.Close(context.Background()) }, nil
	}); err != nil {
		return err
	}
	if err := acc.RegisterPolicy(ctx, PrincipalKind, reg); err != nil {
		return err
	}
	h := &handlers{reg: reg, signIn: signIn, changed: func(sh Share) { Changed.Notify(ctx, sh) }, log: log.Errorf}
	if _, err := routes.Handle(ctx, h.routes()...); err != nil {
		return err
	}
	// Once the component unloads no share can be named, and the listener's own
	// refusal stands.
	if _, err := ctx.Effect("ended share refusal", func() (cordis.Disposer, error) {
		routes.SetSignedOut(h.viewers.explain(reg))
		return func() error { routes.SetSignedOut(nil); return nil }, nil
	}); err != nil {
		return err
	}
	// On the web product the owner's badge, or the viewer's banner, is drawn in
	// every shared session page's header, and a create, a join or an end redraws
	// every open page.
	// The shell is optional and may load after this component, or reload: the
	// header wiring is a child that loads whenever ui.shell is provided and
	// unloads with it.
	if _, err := ctx.Inject([]string{shell.Key.Name()}, func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		if err := sh.Contribute(ctx, h.header()); err != nil {
			return err
		}
		_, err = Changed.On(ctx, func(*cordis.Context, Share) error { h.forget(); sh.Refresh(); return nil })
		return err
	}); err != nil {
		return err
	}
	// The session list is optional too: its rows are marked while ui.nav, which
	// declares the region, is loaded.
	if _, err := ctx.Inject([]string{shell.Key.Name(), nav.Key.Name()}, func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		return sh.Contribute(ctx, h.mark())
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, reg)
	return err
}, cordis.WithInject(listen.Key.Name(), web.Key.Name(), access.Key.Name(), kv.DBKey.Name(), auth.Key.Name()))

var _ Transport = listen.Listener(nil)

// HeaderOrder places the share badge in #header before the session panel's
// toggle (sessionpanel.HeaderOrder 80).
const HeaderOrder = 70

// header is the owner's Share action and badges, or a viewer's banner, on a session page.
func (h *handlers) header() shell.Contribution {
	return shell.Contribution{Region: shell.RegionHeader, ID: Name + "/badge", Order: HeaderOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			p := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
			st := h.statusOf(ctx, p, session.ID(sc.Session))
			// The owner always has the Share action; a viewer sees only its banner.
			if !p.IsOwner() && len(st.Shares) == 0 {
				return ui.SafeHTML{}, nil
			}
			return statusView.HTML(rq, h.badgeOf(rq, session.ID(sc.Session), st))
		}}
}

// mark is the owner's mark on the session list row of every session with a live
// share, whichever host process on this home holds it.
func (h *handlers) mark() shell.Contribution {
	return shell.Contribution{Region: nav.RegionMark, ID: Name + "/mark",
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			p := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
			if sc.Session == "" || !p.IsOwner() || !h.shared(ctx, session.ID(sc.Session)) {
				return ui.SafeHTML{}, nil
			}
			return markView.HTML(rq, sc.Session)
		}}
}

// elsewhereFor is how long one read of the other processes' shares serves the
// session list, which asks once per row.
const elsewhereFor = time.Second

// shared reports a live share of sid, held here or by another host process.
func (h *handlers) shared(ctx context.Context, sid session.ID) bool {
	if len(h.reg.List(sid)) > 0 {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.elsewhere == nil || time.Since(h.elsewhereAt) > elsewhereFor {
		rows, err := h.reg.Elsewhere(ctx, "")
		if err != nil {
			h.log("%s: reading the share audit: %v", Name, err)
			return false
		}
		h.elsewhere, h.elsewhereAt = map[session.ID]bool{}, time.Now()
		for _, a := range rows {
			h.elsewhere[a.Session] = true
		}
	}
	return h.elsewhere[sid]
}

// forget drops the last read of the other processes' shares.
func (h *handlers) forget() {
	h.mu.Lock()
	h.elsewhere = nil
	h.mu.Unlock()
}
