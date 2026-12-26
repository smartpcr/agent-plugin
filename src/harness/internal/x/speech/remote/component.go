package remote

import (
	"context"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

// Name is the component's catalogue name.
const Name = "x.speech.remote"

// Component is x.speech.remote: the remote provider over egress's client and
// the sharing gate's speech-audio permit, registered in x.speech while mounted.
// Its credential is a secret reference resolved through the secret store at
// each call; with the store not mounted a configured credential leaves the
// provider unavailable rather than sending without it. On unload the running
// calls are cancelled and drained.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := speech.Key.Get(ctx)
	if err != nil {
		return err
	}
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	gate, err := sharing.Key.Get(ctx)
	if err != nil {
		return err
	}
	o := Options{Config: cfg, Gate: gate, Egress: eg}
	if cfg.Credential != "" {
		ref, err := secret.Parse(cfg.Credential)
		if err != nil {
			return fmt.Errorf("%s: credential: %w", Name, err)
		}
		if store, ok := secret.Key.Lookup(ctx); ok && store != nil {
			store.Name(ref)
			o.Credential = func(c context.Context, _ string) (string, error) {
				v, _, err := store.Resolve(c, ref)
				if err != nil {
					return "", err
				}
				return v.Reveal(), nil
			}
		}
	}
	p, err := New(o)
	if err != nil {
		return err
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		unregister, err := reg.Register(p)
		if err != nil {
			return nil, err
		}
		// Unregistered first, so no new call reaches it.
		return func() error { unregister(); p.Close(); return nil }, nil
	})
	return err
}, cordis.WithInject(speech.Key.Name(), egress.Key.Name(), sharing.Key.Name()))

// Item is the x.speech.remote catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
