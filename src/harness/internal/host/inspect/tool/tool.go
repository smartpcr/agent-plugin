// Package tool is tool.inspect (C195, DH-D-EXT-8, DH-ADR-EXT-9): the model tool
// harness_inspect over host.inspect's registry. It keeps the two-step shape of
// upstream's cordis_inspect: with no provider it lists the providers and their
// methods, with {provider, method, input} it runs one read. Its one effect is
// none and it may overlap with anything; it is separate from host.inspect so a
// preset that omits it pays no tokens.
package tool

import (
	"context"
	"encoding/json"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// ComponentName is the catalogue name of Component, ToolName the tool's.
const (
	ComponentName = "tool.inspect"
	ToolName      = "harness_inspect"
)

// In is the tool's arguments: none for the directory, else one query.
type In struct {
	Provider string         `json:"provider,omitempty"`
	Method   string         `json:"method,omitempty"`
	Input    map[string]any `json:"input,omitempty"`
}

// Out is the directory, or the answer of one query.
type Out struct {
	Providers []inspect.ProviderInfo `json:"providers,omitempty"`
	Result    json.RawMessage        `json:"result,omitempty"`
}

// Declare is harness_inspect over in. A query of Tools answers the calling step's
// visible tools.
func Declare(in inspect.Inspector) *tools.Declaration {
	return tools.Define(tools.Spec[In, Out]{
		Name: ToolName,
		Description: "Read the composed harness; changes nothing. Call with no argument for the providers and their methods, " +
			"then with {provider, method, input} to query one: Entries (the composed tree), Config (one entry's config schema), " +
			"Tools (your tools), Events (event types and payload schemas), Plugins, PluginProtocol (manifest schema, methods, " +
			"capabilities, error codes) and Runtime.",
		Effects: []tools.Effect{tools.EffectNone},
		Overlap: func(In) tools.Overlap { return tools.Free },
		Run: func(_ context.Context, a In, run tools.Run) (Out, error) {
			if a.Provider == "" {
				return Out{Providers: in.Directory()}, nil
			}
			rq := inspect.Request{Provider: a.Provider, Method: a.Method, Visible: []*tools.Declaration{}}
			if a.Input != nil {
				raw, err := json.Marshal(a.Input)
				if err != nil {
					return Out{}, err
				}
				rq.Input = raw
			}
			if v, _, ok := run.Step(); ok {
				rq.Visible = append(rq.Visible, v.Tools()...)
			}
			res, err := in.Query(rq)
			if err != nil {
				return Out{}, err
			}
			return Out{Result: res}, nil
		},
	})
}

// Component registers harness_inspect over host.inspect's registry.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := inspect.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = svc.Register(ctx, Declare(reg))
	return err
}, cordis.WithInject(inspect.Key.Name(), tools.Key.Name()))

// Item is tool.inspect's catalogue item.
func Item() catalog.Item { return catalog.Item{Name: ComponentName, Component: Component} }
