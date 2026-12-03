package tools

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// Name is the component's catalogue name.
const Name = "office.tools"

// Config is office.tools' configuration (UP-CFG-dsh-tool-office).
type Config struct {
	// ActivationSkills are the skills whose load declares the tools; empty is
	// DefaultActivationSkills.
	ActivationSkills []string `json:"activationSkills,omitempty"`
	// The image limits of office_render; zero is the default (20 images,
	// 8,388,608 pixels and 8,192 pixels a side per image, 32 MiB together).
	// The model's image budget lowers them further per call.
	MaxImages         int   `json:"maxImages,omitempty"`
	MaxImagePixels    int64 `json:"maxImagePixels,omitempty"`
	MaxImageDimension int   `json:"maxImageDimension,omitempty"`
	MaxImageBytes     int64 `json:"maxImageBytes,omitempty"`
}

// Component is office.tools: the fold office.active, the three tools
// registered in the tool registry over the filesystem operation service, and
// the Office prompt section while the fold is on. The office service, the
// attachment store, the model catalogue and the session service are looked up
// at each call, so an office.service mounted later, replaced or gone is
// followed: with none the tools answer office/unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	fsops, err := ops.Key.Get(ctx)
	if err != nil {
		return err
	}
	vr, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	act, err := NewActivation(vr, func() (session.Service, bool) { return session.Key.Lookup(ctx) })
	if err != nil {
		return err
	}
	set := New(Options{
		Ops:              fsops,
		ActivationSkills: cfg.ActivationSkills,
		Limits: office.ImageLimits{MaxImages: cfg.MaxImages, MaxImagePixels: cfg.MaxImagePixels,
			MaxImageDimension: cfg.MaxImageDimension, MaxImageBytes: cfg.MaxImageBytes},
		Service: func() (office.Service, bool) { return office.Key.Lookup(ctx) },
		Store:   func() (*attachments.Store, bool) { return attachments.Key.Lookup(ctx) },
		Catalogue: func() *llm.Catalogue {
			c, _ := llm.CatalogueKey.Lookup(ctx)
			return c
		},
		Loaded: act.Loaded,
	})
	for _, d := range set.Declarations() {
		if _, err := reg.Register(ctx, d); err != nil {
			return err
		}
	}
	_, err = ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderTools, Literal: true,
		Func: func(in prompt.Input) (string, error) { return set.Section(in.Target()) }})
	return err
}, cordis.WithInject(htools.Key.Name(), ops.Key.Name(), views.Key.Name(), prompt.Key.Name()))

// Item is the office.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
