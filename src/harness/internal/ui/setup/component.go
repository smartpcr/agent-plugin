package setup

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Component is ui.setup: with Config.On it provides Key over the tree's model
// routes, settings and secret store, registers the setup routes on host.web and
// contributes the setup notice to shell.notices. Off, it does nothing, so the
// root route never sends a browser to setup.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if !cfg.On() {
		return nil
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	s := New(TreeDeps(ctx))
	if _, err := Key.Provide(ctx, Readiness(s)); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, s.Routes()...); err != nil {
		return err
	}
	return sh.Contribute(ctx, shell.Permitted(ctx, "setup.show", shell.Contribution{Region: shell.RegionNotices, ID: "setup.notice", Order: NoticeOrder,
		Render: func(c context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return s.Notice(c, rq)
		}}))
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))

// TreeDeps are Deps over ctx's tree, looked up on each call: the llm runtime's
// routes, the settings' providers, the secret store and the sharing gate.
func TreeDeps(ctx *cordis.Context) Deps {
	return Deps{
		Routes: func(c context.Context) ([]Route, error) {
			rt, ok := llm.RuntimeKey.Lookup(ctx)
			if !ok || rt == nil {
				return nil, nil
			}
			var providers []form.Provider
			if svc, ok := form.Key.Lookup(ctx); ok && svc != nil {
				providers = svc.Providers()
			}
			return RuntimeRoutes(c, rt, providers), nil
		},
		Configured: func(c context.Context, ref string) bool {
			store, ok := secret.Key.Lookup(ctx)
			if !ok || store == nil {
				return false
			}
			r, err := secret.Parse(ref)
			if err != nil {
				return false
			}
			info, err := store.Describe(c, r)
			return err == nil && info.Configured
		},
		Consent: func() bool {
			g, ok := sharing.Key.Lookup(ctx)
			if !ok || g == nil {
				return false
			}
			for _, st := range g.Senders() {
				if st.Kind == sharing.ModelRequest {
					return st.State == sharing.StateOn
				}
			}
			return false
		},
		Protocols: form.ProviderNames,
		Save: func(c context.Context, cr Credential) error {
			svc, ok := form.Key.Lookup(ctx)
			store, ok2 := secret.Key.Lookup(ctx)
			if !ok || !ok2 || svc == nil || store == nil {
				return &Refusal{Why: "the settings or the secret store is not running"}
			}
			return SaveProvider(c, svc, store, cr)
		},
		Log: ctx.Logger().Warnf,
	}
}

// RuntimeRoutes are rt's served routes as readiness reads them: each route's
// available models and the key reference its credential resolves from — a
// keyed provider's (the settings' entry serving it), else the one the route
// reports.
func RuntimeRoutes(ctx context.Context, rt *llm.Runtime, providers []form.Provider) []Route {
	keys := map[string]string{}
	for _, p := range providers {
		keys[p.Route] = p.KeyUsed()
	}
	var out []Route
	for _, id := range rt.Routes() {
		r := Route{ID: string(id)}
		for _, m := range rt.Models(id) {
			if m.Unavailable == "" {
				r.Models = append(r.Models, m.Name)
			}
		}
		if k, ok := keys[string(id)]; ok {
			r.Key = k
		} else if cred, ok := rt.Credential(ctx, id); ok && cred.Ref != "" {
			r.Key = cred.Ref
		}
		out = append(out, r)
	}
	return out
}

// rollbackWithin bounds the removal of a refused save's key. The removal runs
// on its own deadline, not the request's: a request cancelled after the key was
// stored must still take it out again.
const rollbackWithin = 10 * time.Second

// KeyStore is the secret store SaveProvider writes the key to.
type KeyStore interface {
	Describe(ctx context.Context, r secret.Ref) (secret.Info, error)
	Set(ctx context.Context, r secret.Ref, v secret.Value, ifRevision string) (string, error)
	UnsetIf(ctx context.Context, r secret.Ref, ifRevision string) error
}

// SaveProvider stores cr's key under a fresh provider's reference, then adds
// the provider to the writable settings layer, made the conversation's route
// when it has none (form.Service.AddFirstProvider). When the add is refused the
// key is removed again, only at the revision this save wrote, so a refused save
// stores nothing; a removal that fails names the key still stored (Refusal.Left).
func SaveProvider(ctx context.Context, svc *form.Service, store KeyStore, cr Credential) error {
	id, err := freeID(ctx, svc, store, cr.Provider)
	if err != nil {
		return err
	}
	ref, err := secret.Parse(form.KeyRef(id))
	if err != nil {
		return &Refusal{Why: "the provider's key reference is invalid"}
	}
	rev, err := store.Set(ctx, ref, secret.NewValue(cr.Key), secret.RevisionAbsent)
	if err != nil {
		return &Refusal{Why: secretProblem(err)}
	}
	refuse := func(why string) error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackWithin)
		defer cancel()
		if err := store.UnsetIf(c, ref, rev); err != nil {
			return &Refusal{Why: why + "; its key could not be removed again: " + secretProblem(err), Left: ref.String()}
		}
		return &Refusal{Why: why}
	}
	f, err := svc.Describe()
	if err != nil {
		return refuse("the settings cannot be read")
	}
	res := svc.AddFirstProvider(ctx, f.Revision, cr.Provider, id, cr.BaseURL, []string{cr.Model})
	if res.Status == form.Applied {
		return nil
	}
	why := make([]string, 0, len(res.Issues))
	for _, i := range res.Issues {
		why = append(why, i.Message)
	}
	if len(why) == 0 {
		why = append(why, "the settings refused the provider")
	}
	return refuse(strings.Join(why, "; "))
}

// freeID is the first id of the form <protocol>-<n> no entry, route or stored
// key holds.
func freeID(ctx context.Context, svc *form.Service, store KeyStore, provider string) (string, error) {
	base := strings.TrimPrefix(provider, "llm.")
	taken := map[string]bool{}
	for _, p := range svc.Providers() {
		taken[p.ID], taken[p.Route] = true, true
	}
	for n := 1; n <= 99; n++ {
		id := fmt.Sprintf("%s-%d", base, n)
		if taken[id] {
			continue
		}
		ref, err := secret.Parse(form.KeyRef(id))
		if err != nil {
			return "", &Refusal{Why: "the provider's key reference is invalid"}
		}
		info, err := store.Describe(ctx, ref)
		if err != nil {
			return "", &Refusal{Why: secretProblem(err)}
		}
		if !info.Configured && (info.Revision == "" || info.Revision == secret.RevisionAbsent) {
			return id, nil
		}
	}
	return "", &Refusal{Why: "no free provider id is left"}
}

func secretProblem(err error) string {
	switch {
	case herr.Has(err, secret.ReasonReadOnly):
		return "no writable secret store is configured"
	case herr.Has(err, secret.ReasonBusy):
		return "the secret store is busy"
	case herr.Has(err, secret.ReasonStale):
		return "the key changed meanwhile"
	}
	return "the secret store refused the key"
}
