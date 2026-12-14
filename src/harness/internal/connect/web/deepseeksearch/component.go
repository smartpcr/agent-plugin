package deepseeksearch

import (
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "web.vendor.search"

// Component is web.vendor.search: the deepseek-official provider registered in
// web.service while mounted. Its requests go to the vendor's origin through
// egress under the model-request permit; the API key is read by reference and
// released only to that origin. It is off by default and unusable until the key
// is stored (D-M5-3).
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	store, err := secret.Key.Get(ctx)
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
	origin := cfg.InferenceOrigin
	if origin == "" {
		origin = deepseekapi.DefaultInferenceOrigin
	}
	ref := deepseekapi.DefaultCredential
	if cfg.Credential != "" {
		if ref, err = secret.Parse(cfg.Credential); err != nil {
			return fmt.Errorf("%s: credential: %w", Name, err)
		}
	}
	log := ctx.Logger()
	s, err := New(cfg, Options{
		Auth:            account.NewAuthorizer(account.Config{APIKey: ref, InferenceOrigin: origin}, store, nil),
		Clients:         deepseekapi.EgressClients(eg, gate),
		InferenceOrigin: origin,
		Status:          func(w string) { log.Warnf("%s: %s", ID, w) },
		Mask:            store.MaskString,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		un, err := svc.RegisterSearch(s)
		if err != nil {
			return nil, err
		}
		return func() error { un(); return nil }, nil
	})
	return err
}, cordis.WithInject(web.Key.Name(), secret.Key.Name(), egress.Key.Name(), sharing.Key.Name()))

// Item is the web.vendor.search catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
