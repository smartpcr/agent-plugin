package browsermcp

import (
	"context"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "x.browser.mcp"

// Component is x.browser.mcp (C205): the provider of the configured recipe in
// browser.service's one slot while mounted, so the browser_* tools drive a
// Node browser server. Its guard proxy sends through egress under the sharing
// gate's per-origin web-fetch permits, and refuses private addresses at
// connect time unless allowPrivateAddresses is set. Each session's server
// starts in that session's working directory (session.workdir), with the
// secret store's (human.secrets) named secrets dropped from its environment.
// Unmounting releases the slot, which closes every open browser, then stops
// what the provider still owns and withdraws its permits.
// bundles/x.browser-mcp.yml inserts it, disabled.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := browser.Key.Get(ctx)
	if err != nil {
		return err
	}
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	gate, err := sharing.ConfiguredKey.Get(ctx)
	if err != nil {
		return err
	}
	dirs, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	// Each server's environment drops the store's named secrets, besides the
	// generic credential patterns and the recipe's own prefix.
	secrets, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	var guard egress.Guard
	if !cfg.AllowPrivateAddresses {
		guard = egress.DenyPrivate(egress.PrivatePolicy{})
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		owner, withdraw := context.WithCancel(context.Background())
		p, err := New(Options{Config: cfg, Egress: eg, Permits: GatePermits(gate, owner), DialGuard: guard, WorkDir: SessionDirs(dirs), Secrets: secrets})
		if err != nil {
			withdraw()
			return nil, err
		}
		release, err := svc.Register(p)
		if err != nil {
			withdraw()
			return nil, err
		}
		return func() error {
			release()
			err := p.Close(context.Background())
			withdraw()
			return err
		}, nil
	})
	return err
}, cordis.WithInject(browser.Key.Name(), egress.Key.Name(), sharing.ConfiguredKey.Name(), workdir.Key.Name(), secret.Key.Name()))

// SessionDirs resolves a session's working directory from the
// working-directory component, as it is when the session's server starts.
func SessionDirs(dirs workdir.Lookup) func(agent.Ref) (string, error) {
	return func(r agent.Ref) (string, error) {
		a, err := dirs.Access(r.Session)
		if err != nil {
			return "", err
		}
		return a.Path()
	}
}

// Item is the x.browser.mcp catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
