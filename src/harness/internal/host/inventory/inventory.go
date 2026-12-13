// Package inventory is host.inventory (C69, DH-D-HOST-10; docs/harness/areas/
// host-telemetry.md §6.1, DH-ADR-HOST-11): a read-only projection of what is
// composed in this host. List reads, on each call, the loader's entries, the
// route table, the page shell's regions and contributions and the stream hub's
// sources, and names
// for every row the entry that owns it and the layer (bundle) that supplied that
// entry. The component keeps no copy but the last listing it published, so that
// on every swap of the composition (a fiber settling after a load or an unload)
// it notifies Changed with exactly what came and went.
//
// Plugin processes (H-9, DH-D-HOST-10) are read from plugin.host's
// plugin.Service when the tree provides one: the installed plugins, then every
// session's attachments, each row naming its session; without it Plugins reports
// Available false and no row, and the fragment says so in every language.
package inventory

import (
	"cmp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Name is the component's catalogue name.
const Name = "host.inventory"

// Key is the inventory.
var Key = cordis.NewServiceKey[Inventory]("host.inventory")

// Kind is what an Entry lists.
type Kind string

// The kinds, in the order a component's rows are listed.
const (
	KindComponent    Kind = "component"
	KindRoute        Kind = "route"
	KindRegion       Kind = "region"
	KindContribution Kind = "contribution"
	KindSource       Kind = "source"
	KindIsland       Kind = "island"
)

var kinds = []Kind{KindComponent, KindRoute, KindRegion, KindContribution, KindSource, KindIsland}

// Entry is one row of the listing. Component is the tree id of the composed
// entry that owns the row (the owning fiber's name when no loader knows it).
// Name is the component's catalogue name on a KindComponent row, else the route
// name, region name, "region/id" of a shell contribution, stream topic or
// island tag. Bundle is the label of the
// layer that supplied the entry ("bundle:web"), "" when none is known.
type Entry struct {
	Component string
	Kind      Kind
	Name      string
	Bundle    string
}

// Plugin is one plugin process row: its source directory, name, version and
// supervision state. Session is "" for an installed plugin (host scope) and
// names the session a plugin is attached to (DH-D-EXT-7, session scope), so an
// attachment never passes for an installed plugin of the same name.
type Plugin struct {
	Directory string
	Name      string
	Version   string
	State     string
	Session   string
}

// Plugins is the plugin part of the inventory: Available is false, with no row,
// in a tree without plugin.host.
type Plugins struct {
	Available bool
	Rows      []Plugin
}

// Change is the payload of Changed: the rows one swap added and removed, each in
// listing order.
type Change struct {
	Added, Removed []Entry
}

// Changed is notified once for every swap that changes the listing.
var Changed = cordis.NewEvent[Change]("inventory.changed")

// Layers names the layer that supplied the composed entry of tree id id.
type Layers func(id string) (label string, ok bool)

// LayersKey is the launch's layer attribution, which boot provides on the root
// from the composition's index. It is optional: without it every Bundle is "".
var LayersKey = cordis.NewServiceKey[Layers]("host.inventory.layers")

// Inventory is the read-only view of what is composed; it has no method that
// changes anything.
type Inventory interface {
	// List is every row, sorted by Component, then kind, then Name.
	List() []Entry
	// Plugins is the plugin part: the processes plugin.host supervises
	// (DH-D-HOST-10), installed then attached, or none available in a tree
	// without it.
	Plugins() Plugins
}

// New is the inventory over the services ctx's tree provides, each looked up
// optionally on every call: a tree without a loader, route table, shell or hub
// lists what the others hold.
func New(ctx *cordis.Context) Inventory { return projection{ctx: ctx} }

type projection struct{ ctx *cordis.Context }

func (p projection) Plugins() Plugins {
	svc, ok := plugin.Key.Lookup(p.ctx)
	if !ok || svc == nil {
		return Plugins{}
	}
	ds := svc.Plugins()
	var as []plugin.Attachment
	if l, ok := svc.(plugin.AttachmentInspector); ok {
		as = l.EveryAttachment()
	}
	rows := make([]Plugin, 0, len(ds)+len(as))
	for _, d := range ds {
		rows = append(rows, Plugin{Directory: d.Dir, Name: string(d.ID), Version: d.Version, State: string(d.Status.State)})
	}
	for _, a := range as {
		rows = append(rows, Plugin{Directory: a.Dir, Name: string(a.ID), Version: a.Version, State: string(a.Status.State), Session: string(a.Agent.Session)})
	}
	return Plugins{Available: true, Rows: rows}
}

func (p projection) List() []Entry {
	ld, _ := loader.Key.Lookup(p.ctx)
	layers, _ := LayersKey.Lookup(p.ctx)
	bundle := func(id string) string {
		if layers == nil {
			return ""
		}
		label, _ := layers(id)
		return label
	}
	seen := map[Entry]bool{}
	var out []Entry
	add := func(e Entry) {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	// row lists name under the composed entry enclosing f, with that entry's own
	// component row.
	row := func(f *cordis.Fiber, kind Kind, name string) {
		if f == nil {
			return
		}
		id, component := owner(ld, f)
		b := bundle(id)
		add(Entry{Component: id, Kind: KindComponent, Name: component, Bundle: b})
		add(Entry{Component: id, Kind: kind, Name: name, Bundle: b})
	}
	if ld != nil {
		for _, e := range ld.Entries() {
			if opts := ld.Options(e); !opts.Group && ld.Active(e) {
				add(Entry{Component: e.ID(), Kind: KindComponent, Name: opts.Name, Bundle: bundle(e.ID())})
			}
		}
	}
	if routes, ok := web.Key.Lookup(p.ctx); ok && routes != nil {
		for _, in := range routes.List() {
			row(in.Owner, KindRoute, in.Name)
		}
	}
	if s, ok := shell.Key.Lookup(p.ctx); ok && s != nil {
		for _, r := range s.Regions() {
			row(r.Owner, KindRegion, r.Name)
		}
		for _, c := range s.Contributions() {
			row(c.Owner, KindContribution, c.Region+"/"+c.ID)
		}
		for _, is := range s.Islands() {
			row(is.Owner, KindIsland, is.Tag)
		}
	}
	if h, ok := stream.Key.Lookup(p.ctx); ok && h != nil {
		for _, src := range h.Sources() {
			row(src.Owner, KindSource, src.Topic)
		}
	}
	slices.SortFunc(out, compare)
	return out
}

// owner is the tree id and component name of the composed entry enclosing f: the
// loader's entry, else f itself.
func owner(ld *loader.Service, f *cordis.Fiber) (id, name string) {
	if ld != nil {
		if e := ld.EntryOf(f); e != nil {
			return e.ID(), ld.Options(e).Name
		}
	}
	return f.Name(), f.Name()
}

func compare(a, b Entry) int {
	return cmp.Or(strings.Compare(a.Component, b.Component),
		cmp.Compare(slices.Index(kinds, a.Kind), slices.Index(kinds, b.Kind)),
		strings.Compare(a.Name, b.Name), strings.Compare(a.Bundle, b.Bundle))
}

// diff is what next adds to and removes from prev, in listing order.
func diff(prev, next []Entry) Change {
	set := func(list []Entry) map[Entry]bool {
		m := make(map[Entry]bool, len(list))
		for _, e := range list {
			m[e] = true
		}
		return m
	}
	was, is := set(prev), set(next)
	var c Change
	for _, e := range next {
		if !was[e] {
			c.Added = append(c.Added, e)
		}
	}
	for _, e := range prev {
		if !is[e] {
			c.Removed = append(c.Removed, e)
		}
	}
	return c
}
