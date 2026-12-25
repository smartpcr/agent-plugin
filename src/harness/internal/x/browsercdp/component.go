package browsercdp

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp/launch"
)

// Name is the component's catalogue name.
const Name = "x.browser.cdp"

// HelperKind is the browser's helper kind, the one kind this component's own
// resolver lets run unconfined (DH-ADR-XCUA-2).
const HelperKind = "browser-cdp"

// unconfinedHelpers is compiled in; no configuration adds to it.
var unconfinedHelpers = map[string]string{
	HelperKind: "Chrome brings its own sandbox, which does not start inside another one; the browser runs unconfined on a private profile (DH-ADR-XCUA-2)",
}

// Resolver is the component's own policy resolver: HelperKind is the one kind it
// lets run unconfined.
func Resolver(ctx *cordis.Context) (sandbox.Resolver, error) {
	return ops.HelperResolver(ctx, unconfinedHelpers)
}

// Component is x.browser.cdp (C204): the provider "cdp" in browser.service's one
// slot while mounted. Mounting it first sweeps the browsers and profiles of
// hosts that died; unmounting releases the slot, which closes every open
// browser, then stops what the provider still owns.
// bundles/x.browser-cdp.yml inserts it, disabled.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := browser.Key.Get(ctx)
	if err != nil {
		return err
	}
	layout, ok := home.Key.Lookup(ctx)
	if !ok {
		return fmt.Errorf("%s is mounted without the launch's home (%s)", Name, home.Key.Name())
	}
	secrets, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	res, err := Resolver(ctx)
	if err != nil {
		return err
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		if _, err := launch.Sweep(context.Background(), layout.Run()); err != nil {
			slog.Warn("x.browser.cdp: a browser or profile of a host that died was not cleared", "err", err)
		}
		p, err := New(Options{Config: cfg, RunDir: layout.Run(), Plan: Planner(res), Secrets: secrets})
		if err != nil {
			return nil, err
		}
		release, err := svc.Register(p)
		if err != nil {
			_ = p.Close(context.Background())
			return nil, err
		}
		return func() error {
			release()
			return p.Close(context.Background())
		}, nil
	})
	return err
}, cordis.WithInject(browser.Key.Name(), secret.Key.Name()))

// Planner plans a browser from the policy res issues for HelperKind, reported
// unconfined.
func Planner(res sandbox.Resolver) func(context.Context) (sandbox.Launch, error) {
	return func(ctx context.Context) (sandbox.Launch, error) {
		p, err := res.ForHelper(ctx, sandbox.HelperRequest{Kind: HelperKind, Unconfined: true, Network: true})
		if err != nil {
			return sandbox.Launch{}, err
		}
		return sandbox.Helper(p, HelperKind)
	}
}

// Item is the x.browser.cdp catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
