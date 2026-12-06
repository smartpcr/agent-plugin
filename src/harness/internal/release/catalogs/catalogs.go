// Package catalogs renders the six generated reference catalogues of the
// documentation (DH-D-TOOLCHAIN-7, DH-ADR-TOOLCHAIN-10): the tools, events,
// configuration, services, commands and persisted types of the built binary.
// The files live under docs/reference/; tools/catalog writes them and its gate
// test fails when a regenerated file differs from the committed one.
//
// Rendering is pure: Render turns Sources into the files, so a test can add a
// fake row and see the catalogue change. Live gathers the Sources from the
// running registries (live.go). Every catalogue is rendered independently of the
// platform it is generated on, so the Windows and the Linux lanes agree.
package catalogs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The file names, relative to Dir.
const (
	IndexFile         = "_index.md"
	ToolsFile         = "tools.md"
	EventsFile        = "events.md"
	ConfigurationFile = "configuration.md"
	ServicesFile      = "services.md"
	CommandsFile      = "commands.md"
	PersistedFile     = "persisted-types.md"
)

// Dir is the catalogues' directory relative to the repository root.
const Dir = "docs/reference"

// Sources are what the catalogues are rendered from.
type Sources struct {
	// Tools are the tool registry's catalogue rows (tools.Service.Catalogue).
	Tools []tools.Entry
	// Events are the event registry's declared types (event.Registry.Types).
	Events []event.Info
	// Items are the build catalogue's items on every platform (builtin.Sets).
	Items []catalog.Item
	// Commands is the command reference (cli.Reference).
	Commands string
	// Persisted is the persisted-type inventory (store.RenderInventory).
	Persisted string
}

// File is one rendered catalogue.
type File struct {
	Name string
	Data []byte
}

// Render returns the catalogues of s in a fixed order, the index first.
func Render(s Sources) ([]File, error) {
	cfg, err := configuration(s.Items)
	if err != nil {
		return nil, err
	}
	return []File{
		{IndexFile, []byte(index)},
		{ToolsFile, toolsDoc(s.Tools)},
		{EventsFile, eventsDoc(s.Events)},
		{ConfigurationFile, cfg},
		{ServicesFile, servicesDoc(s.Items)},
		{CommandsFile, page("Commands", "the command tree (`dsh catalog commands`)", dropTitle(s.Commands))},
		{PersistedFile, page("Persisted types", "the persisted-type inventory of the event registry (DH-D-STORE-5)",
			"Every durable record type, the stored envelope and header, with its payload version and the fingerprint of its shape. "+
				"A changed fingerprint at an unchanged version is a migration the store refuses.\n\n```text\n"+s.Persisted+"```\n")},
	}, nil
}

const generate = "`go -C src/harness generate ./tools/catalog`"

const index = `---
title: Reference
weight: 30
---

# Reference

The catalogues below are generated from the registries of the built ` + "`dsh`" + ` binary by
` + generate + `; a gate test regenerates them and fails on any
difference, so they always describe the code they ship with.

- [Tools](tools.md): every model-facing tool the shipped presets mount.
- [Events](events.md): every durable event type and its version.
- [Configuration](configuration.md): the configuration of every component.
- [Services](services.md): the services the components provide.
- [Commands](commands.md): the command line.
- [Persisted types](persisted-types.md): the stored shapes and their fingerprints.
`

// page is a catalogue: its front matter, its title, the generated notice and body.
func page(title, from, body string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\ntitle: %s\n---\n\n# %s\n\n", title, title)
	fmt.Fprintf(&b, "Generated from %s by %s. Do not edit by hand.\n\n", from, generate)
	b.WriteString(body)
	return b.Bytes()
}

// dropTitle removes the first-level heading and the generated line of the
// command reference, which page replaces.
func dropTitle(md string) string {
	lines := strings.Split(md, "\n")
	var out []string
	for i, l := range lines {
		if i < 4 && (strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "Generated from ")) {
			continue
		}
		out = append(out, l)
	}
	return strings.TrimLeft(strings.Join(out, "\n"), "\n")
}

// shellPath is the part of a shell tool's description that names the program
// found on this machine (shellexec/tools); the catalogue keeps the rest.
var shellPath = regexp.MustCompile(` Shell: [^\n]*? \([^()]*\)\.`)

func toolsDoc(entries []tools.Entry) []byte {
	es := slices.Clone(entries)
	slices.SortStableFunc(es, func(a, b tools.Entry) int { return strings.Compare(a.Name, b.Name) })
	es = slices.CompactFunc(es, func(a, b tools.Entry) bool { return a.Name == b.Name })
	var b strings.Builder
	b.WriteString("| Tool | Origin | Reach | Disclosure | Effects |\n|---|---|---|---|---|\n")
	for _, e := range es {
		fmt.Fprintf(&b, "| [`%s`](#%s) | %s | %s | %s | %s |\n", e.Name, anchor(e.Name), cell(e.Origin), cell(fmt.Sprint(e.Reach)),
			cell(fmt.Sprint(e.Disclosure)), cell(joinEffects(e.Effects)))
	}
	for _, e := range es {
		fmt.Fprintf(&b, "\n## %s\n\n%s", e.Name, verbatim(strings.TrimSpace(shellPath.ReplaceAllString(e.Description, ""))))
		if params := indentJSON(e.Parameters); params != "" {
			fmt.Fprintf(&b, "\nParameters:\n\n```json\n%s\n```\n", params)
		}
	}
	return page("Tools", "the tool registry of a headless launch with one agent per shipped preset (the minimal preset once per shell backend, so both bash and pwsh are listed)", b.String())
}

// verbatim is a fenced text block of s: a tool description is plain text written
// for the model, such as apply_patch's patch grammar, not Markdown. The fence is
// longer than any backtick run in s.
func verbatim(s string) string {
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	return fmt.Sprintf("%stext\n%s\n%s\n", fence, s, fence)
}

func eventsDoc(infos []event.Info) []byte {
	is := slices.Clone(infos)
	slices.SortStableFunc(is, func(a, b event.Info) int { return strings.Compare(a.Name, b.Name) })
	var b strings.Builder
	b.WriteString("| Type | Version | Traits | Cold | Fingerprint |\n|---|---|---|---|---|\n")
	for _, i := range is {
		var traits []string
		for _, t := range []struct {
			on   bool
			name string
		}{{i.Surface, "surface"}, {i.Ignorable, "ignorable"}, {i.Reserved, "reserved"}, {i.NoSources, "no-sources"},
			{i.Detached, "detached"}, {i.Queueable, "queueable"}, {i.Rewrites, "rewrites"}} {
			if t.on {
				traits = append(traits, t.name)
			}
		}
		fp := ""
		if i.Schema != nil {
			fp = "`" + i.Fingerprint() + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %d | %s | %s | %s |\n", i.Name, i.Version, cell(strings.Join(traits, ", ")), cell(i.Cold), fp)
	}
	return page("Events", "the event registry (event.Default)", b.String())
}

func configuration(items []catalog.Item) ([]byte, error) {
	var b strings.Builder
	b.WriteString("Each component's `config` in a layer. Kind is the JSON type; a live field applies on reload without a restart; a secret field is masked in every output.\n")
	for _, it := range sortedItems(items) {
		if it.Config == nil {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n", it.Name)
		t, err := schema.ForType(it.Config)
		if err != nil {
			// A config holding Go values (a function, a channel) is set by
			// code, as the settings service also treats it.
			fmt.Fprintf(&b, "Type %s is set by code, not in a layer.\n", typeName(it.Config))
			continue
		}
		var rows []schema.Field
		for f := range t.Fields() {
			rows = append(rows, f)
		}
		if len(rows) == 0 {
			b.WriteString("No fields.\n")
			continue
		}
		b.WriteString("| Field | Kind | Required | Live | Secret |\n|---|---|---|---|---|\n")
		for _, f := range rows {
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", strings.TrimPrefix(f.Path, "/"), cell(kind(f)), yes(f.Required), yes(f.Live), yes(f.Secret))
		}
	}
	return []byte(page("Configuration", "the build catalogue's config types (builtin.Sets)", b.String())), nil
}

func servicesDoc(items []catalog.Item) []byte {
	is := sortedItems(items)
	providers := map[string][]string{}
	for _, it := range is {
		for _, p := range it.Provides {
			providers[p] = append(providers[p], it.Name)
		}
	}
	keys := make([]string, 0, len(providers))
	for k := range providers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString("## Services\n\nA service is a key a component provides to the tree; another component injects it by name.\n\n| Service | Provided by |\n|---|---|\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "| `%s` | %s |\n", k, codeList(providers[k]))
	}
	b.WriteString("\n## Components\n\nEvery component a layer may name, the config type it takes, the services it provides and the platforms it is built for.\n\n")
	b.WriteString("| Component | Config | Provides | View | Platforms |\n|---|---|---|---|---|\n")
	for _, it := range is {
		plat := "all"
		if len(it.Platforms) > 0 {
			plat = strings.Join(it.Platforms, ", ")
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", it.Name, typeName(it.Config), codeList(it.Provides), typeName(it.View), plat)
	}
	return page("Services", "the build catalogue (builtin.Sets)", b.String())
}

// sortedItems are items by name, the first of a repeated name kept.
func sortedItems(items []catalog.Item) []catalog.Item {
	is := slices.Clone(items)
	slices.SortStableFunc(is, func(a, b catalog.Item) int { return strings.Compare(a.Name, b.Name) })
	return slices.CompactFunc(is, func(a, b catalog.Item) bool { return a.Name == b.Name })
}

func typeName(t reflect.Type) string {
	if t == nil {
		return ""
	}
	return "`" + t.String() + "`"
}

func kind(f schema.Field) string {
	if f.Nullable {
		return f.Kind + " or null"
	}
	return f.Kind
}

func yes(b bool) string {
	if b {
		return "yes"
	}
	return ""
}

func codeList(ss []string) string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = "`" + s + "`"
	}
	return strings.Join(out, ", ")
}

func joinEffects(es []tools.Effect) string {
	ss := make([]string, len(es))
	for i, e := range es {
		ss[i] = fmt.Sprint(e)
	}
	return strings.Join(ss, ", ")
}

// cell escapes a table cell.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s)
}

// anchor is the heading anchor Goldmark gives a tool name's heading.
func anchor(name string) string {
	return strings.ToLower(name)
}

func indentJSON(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return string(raw)
	}
	return out.String()
}
