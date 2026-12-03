package tools

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// Name is the component's catalogue name.
const Name = "office.tools"

// Config is office.tools' configuration (UP-CFG-dsh-tool-office).
type Config struct {
	// ActivationSkills are the skills whose load declares the tools; empty is
	// DefaultActivationSkills.
	ActivationSkills []string `json:"activationSkills,omitempty"`
}

// Component is office.tools: the three tools registered in the tool registry
// over the filesystem operation service. The office service, the attachment
// store, the model catalogue and the session service are looked up at each
// call, so an office.service mounted later, replaced or gone is followed: with
// none the tools answer office/unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	fsops, err := ops.Key.Get(ctx)
	if err != nil {
		return err
	}
	set := New(Options{
		Ops:              fsops,
		ActivationSkills: cfg.ActivationSkills,
		Service:          func() (office.Service, bool) { return office.Key.Lookup(ctx) },
		Store:            func() (*attachments.Store, bool) { return attachments.Key.Lookup(ctx) },
		Catalogue: func() *llm.Catalogue {
			c, _ := llm.CatalogueKey.Lookup(ctx)
			return c
		},
		History: func(id session.ID) ([]vocab.Message, bool) {
			svc, ok := session.Key.Lookup(ctx)
			if !ok || svc == nil {
				return nil, false
			}
			s, ok := svc.Get(id)
			if !ok {
				return nil, false
			}
			ms, err := s.History().Messages()
			return ms, err == nil
		},
	})
	for _, d := range set.Declarations() {
		if _, err := reg.Register(ctx, d); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(htools.Key.Name(), ops.Key.Name()))

// Item is the office.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
