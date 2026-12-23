package tools

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// Name is the component's catalogue name.
const Name = "computer.tools"

// Component is computer.tools: the eight tools registered in the tool registry
// and the computer-use prompt section. It is off by default. The computer
// service and the attachment store are looked up at each call, so with none
// mounted, or no provider in the slot, every tool answers computer/unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ struct{}) error {
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	set := New(Options{
		Service: func() (computer.Service, bool) { return computer.Key.Lookup(ctx) },
		Store:   func() (*attachments.Store, bool) { return attachments.Key.Lookup(ctx) },
		Catalogue: func() *llm.Catalogue {
			c, _ := llm.CatalogueKey.Lookup(ctx)
			return c
		},
	})
	for _, d := range set.Declarations() {
		if _, err := reg.Register(ctx, d); err != nil {
			return err
		}
	}
	_, err = ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderTools, Literal: true, Text: SectionText})
	return err
}, cordis.WithInject(htools.Key.Name(), prompt.Key.Name()))

// Item is the computer.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component}
}
