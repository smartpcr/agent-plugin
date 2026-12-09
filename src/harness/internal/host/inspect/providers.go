package inspect

import (
	"encoding/json"
	"reflect"
	"runtime"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// Pages of Entries: PageSize rows unless the input asks for up to MaxPage.
const (
	PageSize = 25
	MaxPage  = 100
)

// Host is what the launch tells host.inspect: its version and the config type of
// a catalogue component (nil for one that takes no config).
type Host struct {
	Version string
	Config  func(component string) (reflect.Type, bool)
}

// HostKey is the launch's Host, which boot provides on the root. It is optional:
// without it Runtime has no version and Config is unavailable.
var HostKey = cordis.NewServiceKey[Host]("host.inspect.host")

// Sources are what the first-party providers read, each on every query; a source
// that answers false (or is nil) is not composed.
type Sources struct {
	Inventory func() (inventory.Inventory, bool)
	Presets   func() []agentpreset.MountedChild
	Tools     func() (tools.Service, bool)
	Plugins   func() (plugin.Service, bool)
	Events    func() []event.Info
	Host      func() (Host, bool)
	Platform  string
}

// FromTree are the sources of ctx's tree: the inventory, the children agent.presets
// mounted, the tool registry and plugin.Service looked up optionally on each query,
// the default event registry, the launch's Host and this build's platform.
func FromTree(ctx *cordis.Context) Sources {
	return Sources{
		Inventory: func() (inventory.Inventory, bool) { return inventory.Key.Lookup(ctx) },
		Presets: func() []agentpreset.MountedChild {
			if r, ok := agentpreset.Key.Lookup(ctx); ok && r != nil {
				return r.Mounted()
			}
			return nil
		},
		Tools:    func() (tools.Service, bool) { return tools.Key.Lookup(ctx) },
		Plugins:  func() (plugin.Service, bool) { return plugin.Key.Lookup(ctx) },
		Events:   func() []event.Info { return event.Default().Types() },
		Host:     func() (Host, bool) { return HostKey.Lookup(ctx) },
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
	}
}

func lookup[T any](f func() (T, bool), what string) (T, error) {
	var zero T
	if f == nil {
		return zero, herr.Newf(ReasonUnavailable, "%s is not composed in this harness", what)
	}
	v, ok := f()
	if !ok || reflect.ValueOf(&v).Elem().IsZero() {
		return zero, herr.Newf(ReasonUnavailable, "%s is not composed in this harness", what)
	}
	return v, nil
}

// Builtin are the first-party providers over src: Entries, Config, Tools, Events,
// Plugins, PluginProtocol and Runtime.
func Builtin(src Sources) []Provider {
	return []Provider{entries(src), configs(src), toolsProvider(src), events(src), plugins(src), protocol(), runtimeProvider(src)}
}

// EntryRow is one row of the composed tree. Phase is PhaseActive for every row of
// the host inventory, which lists active entries only, and the lower-case fiber
// state of a preset child: "pending" while it waits for a service, "loading",
// "active", "failed" or "unloading". A child an agent preset mounted on its own
// nested loader has the id "preset:<preset>#<revision>/<key>", that layer, Preset
// and Revision set, and Retired while an edit or removal has replaced its revision
// but a session still holds it.
type EntryRow struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Phase    string `json:"phase"`
	Layer    string `json:"layer,omitempty"`
	Preset   string `json:"preset,omitempty"`
	Revision int    `json:"revision,omitempty"`
	Retired  bool   `json:"retired,omitempty"`
}

// PhaseActive is the phase of an entry whose fiber is active.
const PhaseActive = "active"

func phase(s cordis.FiberState) string { return strings.ToLower(s.String()) }

// entryRows are the host inventory's rows and then every child a live preset
// revision mounted, current or retired, in whatever phase its fiber is.
func entryRows(src Sources) ([]EntryRow, error) {
	inv, err := lookup(src.Inventory, "host.inventory")
	if err != nil {
		return nil, err
	}
	var rows []EntryRow
	for _, e := range inv.List() {
		rows = append(rows, EntryRow{ID: e.Component, Kind: string(e.Kind), Name: e.Name, Phase: PhaseActive, Layer: e.Bundle})
	}
	if src.Presets != nil {
		for _, c := range src.Presets() {
			rows = append(rows, EntryRow{ID: c.ID(), Kind: string(inventory.KindComponent), Name: c.Component, Phase: phase(c.State),
				Layer: c.Layer(), Preset: c.Preset, Revision: c.Revision, Retired: c.Retired})
		}
	}
	return rows, nil
}

// EntryPage is one page of Entries.list; Next is the offset of the next page, 0
// on the last.
type EntryPage struct {
	Entries []EntryRow `json:"entries"`
	Total   int        `json:"total"`
	Next    int        `json:"next,omitempty"`
}

func entries(src Sources) Provider {
	return Provider{Name: "Entries", Description: "The composed tree: every entry, its routes, regions and sources, and the layer that supplied it.",
		Methods: []Method{{Name: "list", Description: "One page of rows, 25 unless limit asks for up to 100.", Input: `{"offset"?: int, "limit"?: int}`,
			Read: func(r Request) (any, error) {
				var in struct{ Offset, Limit int }
				if err := decode(r.Input, &in); err != nil {
					return nil, err
				}
				if in.Offset < 0 || in.Limit < 0 {
					return nil, herr.New(ReasonInvalidInput, "offset and limit are not negative")
				}
				all, err := entryRows(src)
				if err != nil {
					return nil, err
				}
				limit := min(cmpOr(in.Limit, PageSize), MaxPage)
				// start is clamped first, so no offset (even the largest int) overflows end.
				start := min(in.Offset, len(all))
				end := start + min(limit, len(all)-start)
				page := EntryPage{Entries: append([]EntryRow{}, all[start:end]...), Total: len(all)}
				if end < len(all) {
					page.Next = end
				}
				return page, nil
			}}}}
}

func cmpOr(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// ConfigShape is one entry's config JSON Schema: its shape, never its values.
type ConfigShape struct {
	Entry     string          `json:"entry"`
	Component string          `json:"component"`
	Schema    json.RawMessage `json:"schema"`
}

func configs(src Sources) Provider {
	return Provider{Name: "Config", Description: "The JSON Schema of one entry's config: its shape, never its values.",
		Methods: []Method{{Name: "schema", Description: "The config schema of the entry of that tree id (see Entries).", Input: `{"entry": string}`,
			Read: func(r Request) (any, error) {
				var in struct{ Entry string }
				if err := decode(r.Input, &in); err != nil {
					return nil, err
				}
				rows, err := entryRows(src)
				if err != nil {
					return nil, err
				}
				host, err := lookup(src.Host, "the launch's catalogue")
				if err != nil || host.Config == nil {
					return nil, herr.New(ReasonUnavailable, "the launch's catalogue is not available")
				}
				for _, e := range rows {
					if e.Kind != string(inventory.KindComponent) || e.ID != in.Entry {
						continue
					}
					out := ConfigShape{Entry: e.ID, Component: e.Name, Schema: json.RawMessage("null")}
					t, ok := host.Config(e.Name)
					if ok && t != nil {
						s, err := schema.ForType(t)
						if err != nil {
							return nil, err
						}
						out.Schema = s.JSONSchema()
					}
					return out, nil
				}
				return nil, herr.Newf(ReasonUnknownTarget, "no composed entry %q", in.Entry)
			}}}}
}

// ToolRow is one tool the asking agent sees.
type ToolRow struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Origin      string         `json:"origin,omitempty"`
	Effects     []tools.Effect `json:"effects,omitempty"`
}

// ToolShape is one tool's parameters.
type ToolShape struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
}

func toolsProvider(src Sources) Provider {
	type tool struct {
		row    ToolRow
		params json.RawMessage
	}
	visible := func(r Request) ([]tool, error) {
		var out []tool
		if r.Visible != nil {
			for _, d := range r.Visible {
				out = append(out, tool{ToolRow{d.Name(), d.Description(), d.Origin(), d.Effects()}, d.Schema().Parameters})
			}
			return out, nil
		}
		svc, err := lookup(src.Tools, "the tool registry")
		if err != nil {
			return nil, err
		}
		for _, e := range svc.Catalogue() {
			out = append(out, tool{ToolRow{e.Name, e.Description, e.Origin, e.Effects}, e.Parameters})
		}
		return out, nil
	}
	return Provider{Name: "Tools", Description: "The tools the asking agent sees; a plugin's own tools appear under its prefix.",
		Methods: []Method{
			{Name: "list", Description: "Every visible tool, sorted by name.", Read: func(r Request) (any, error) {
				ts, err := visible(r)
				rows := make([]ToolRow, 0, len(ts))
				for _, t := range ts {
					rows = append(rows, t.row)
				}
				return rows, err
			}},
			{Name: "schema", Description: "The parameters of one visible tool.", Input: `{"name": string}`, Read: func(r Request) (any, error) {
				var in struct{ Name string }
				if err := decode(r.Input, &in); err != nil {
					return nil, err
				}
				ts, err := visible(r)
				if err != nil {
					return nil, err
				}
				for _, t := range ts {
					if t.row.Name == in.Name {
						return ToolShape{Name: t.row.Name, Parameters: t.params}, nil
					}
				}
				return nil, herr.Newf(ReasonUnknownTarget, "no visible tool %q", in.Name)
			}},
		}}
}

// EventRow is one session event type.
type EventRow struct {
	Name        string `json:"name"`
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint"`
}

// EventShape is one event type's payload schema.
type EventShape struct {
	Name    string          `json:"name"`
	Version int             `json:"version"`
	Payload json.RawMessage `json:"payload"`
}

func events(src Sources) Provider {
	types := func() []event.Info {
		if src.Events == nil {
			return nil
		}
		return src.Events()
	}
	return Provider{Name: "Events", Description: "The session event types and their payload schemas.",
		Methods: []Method{
			{Name: "list", Description: "Every event type, sorted by name.", Read: func(Request) (any, error) {
				rows := []EventRow{}
				for _, i := range types() {
					rows = append(rows, EventRow{Name: i.Name, Version: i.Version, Fingerprint: i.Fingerprint()})
				}
				return rows, nil
			}},
			{Name: "schema", Description: "The payload schema of one event type.", Input: `{"type": string}`, Read: func(r Request) (any, error) {
				var in struct{ Type string }
				if err := decode(r.Input, &in); err != nil {
					return nil, err
				}
				for _, i := range types() {
					if i.Name == in.Type {
						return EventShape{Name: i.Name, Version: i.Version, Payload: i.Schema.JSONSchema()}, nil
					}
				}
				return nil, herr.Newf(ReasonUnknownTarget, "no event type %q", in.Type)
			}},
		}}
}

func plugins(src Sources) Provider {
	return Provider{Name: "Plugins", Description: "The descriptor of every plugin the host runs or holds.",
		Methods: []Method{
			{Name: "list", Description: "Every installed plugin's descriptor, sorted by id; attached plugins are under attachments.", Read: func(Request) (any, error) {
				svc, err := lookup(src.Plugins, "plugin.host")
				if err != nil {
					return nil, err
				}
				return append([]plugin.Descriptor{}, svc.Plugins()...), nil
			}},
			{Name: "get", Description: "One plugin's descriptor; with session, that session's attached plugin.", Input: `{"id": string, "session"?: string}`, Read: func(r Request) (any, error) {
				var in struct{ ID, Session string }
				if err := decode(r.Input, &in); err != nil {
					return nil, err
				}
				svc, err := lookup(src.Plugins, "plugin.host")
				if err != nil {
					return nil, err
				}
				if in.Session != "" {
					for _, a := range attachments(svc) {
						if string(a.Agent.Session) == in.Session && string(a.ID) == in.ID {
							return a, nil
						}
					}
					return nil, herr.Newf(ReasonUnknownTarget, "no plugin %q attached to session %q", in.ID, in.Session)
				}
				for _, d := range svc.Plugins() {
					if string(d.ID) == in.ID {
						return d, nil
					}
				}
				return nil, herr.Newf(ReasonUnknownTarget, "no plugin %q", in.ID)
			}},
			{Name: "attachments", Description: "Every plugin a model attached to a session, by session then id; none is installed.", Read: func(Request) (any, error) {
				svc, err := lookup(src.Plugins, "plugin.host")
				if err != nil {
					return nil, err
				}
				return attachments(svc), nil
			}},
		}}
}

// attachments is every session's attached plugins that svc holds.
func attachments(svc plugin.Service) []plugin.Attachment {
	out := []plugin.Attachment{}
	if l, ok := svc.(plugin.AttachmentInspector); ok {
		out = append(out, l.EveryAttachment()...)
	}
	return out
}

func protocol() Provider {
	return Provider{Name: "PluginProtocol", Description: "What a plugin author needs: the manifest schema, the method and capability tables and the error codes.",
		Methods: []Method{{Name: "describe", Description: "The protocol descriptor.", Read: func(Request) (any, error) {
			return proto.Descriptor()
		}}}}
}

// RuntimeInfo is the harness's version, platform and plugin protocol versions.
type RuntimeInfo struct {
	Version          string `json:"version,omitempty"`
	Platform         string `json:"platform"`
	ProtocolVersions []int  `json:"protocolVersions"`
}

func runtimeProvider(src Sources) Provider {
	return Provider{Name: "Runtime", Description: "The harness version, its platform and the plugin protocol versions it speaks.",
		Methods: []Method{{Name: "describe", Description: "The runtime facts.", Read: func(Request) (any, error) {
			out := RuntimeInfo{Platform: src.Platform, ProtocolVersions: append([]int{}, proto.Versions...)}
			if src.Host != nil {
				if h, ok := src.Host(); ok {
					out.Version = h.Version
				}
			}
			return out, nil
		}}}}
}
