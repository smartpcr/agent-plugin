package inspect

import (
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

const (
	// TreeTopic is the tree page's stream topic, and TreeKey its one key.
	TreeTopic = "debug.tree"
	TreeKey   = "tree"

	// The settings page's plugins section has a card for each installed plugin and
	// one list of the optional features (ui/settings).
	settingsPath = "/settings"
	pluginsPage  = settingsPath + "?section=plugins"
	pluginGroup  = "plugins:"
	featureGroup = "x."
)

// Process is what the inventory says of a plugin's process. Session names the
// session it is attached to; it is empty for an installed plugin.
type Process struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	State   string `json:"state"`
	Session string `json:"session,omitempty"`
}

// join adds to the page what the host's inventory knows: each entry's layer and
// each plugin's process. Without an inventory the page is the tree alone.
func (p *treePage) join(ctx *cordis.Context) {
	inv, ok := inventory.Key.Lookup(ctx)
	if !ok || inv == nil {
		return
	}
	facts := inventory.Snapshot(inv)
	layers := map[string]string{}
	for _, e := range facts.Entries {
		if e.Kind == inventory.KindComponent {
			layers[e.Component] = e.Bundle
		}
	}
	// The inventory lists running entries; the layer of a group, and of one that
	// waits or failed, is asked for by its id.
	of, _ := inventory.LayersKey.Lookup(ctx)
	installed := map[string]*Process{}
	for _, r := range facts.Plugins.Rows {
		row := Process{Name: r.Name, Version: r.Version, State: r.State, Session: r.Session}
		p.Plugins = append(p.Plugins, row)
		if r.Session == "" {
			installed[r.Name] = &row
		}
	}
	var visit func(*Node)
	visit = func(n *Node) {
		n.Layer = layers[n.Entry]
		if n.Layer == "" && n.Entry != "" && of != nil {
			n.Layer, _ = of(n.Entry)
		}
		n.Plugin = installed[pluginOf(n.Entry)]
		for i := range n.Children {
			visit(&n.Children[i])
		}
	}
	visit(&p.Tree)
}

// pluginOf is the installed plugin that the entry is or belongs to. A dot marks
// the group's own host entry (boot/plugins).
func pluginOf(entry string) string {
	rest, ok := strings.CutPrefix(entry, pluginGroup)
	name, _, _ := strings.Cut(rest, ":")
	if !ok || strings.Contains(name, ".") {
		return ""
	}
	return name
}

// link gives each entry that the plugins page shows its address there.
func link(n *Node) {
	if name := pluginOf(n.Entry); name != "" {
		n.Href = pluginsPage + "#plugin-" + name
	} else if strings.HasPrefix(n.Entry, featureGroup) {
		n.Href = pluginsPage + "#optional-features"
	}
	for i := range n.Children {
		link(&n.Children[i])
	}
}

func hasRoute(routes *web.Routes, pattern string) bool {
	for _, r := range routes.List() {
		if r.Pattern == pattern {
			return true
		}
	}
	return false
}

// waker wakes everyone who waits for the next change.
type waker struct {
	mu sync.Mutex
	ch chan struct{}
}

func newWaker() *waker { return &waker{ch: make(chan struct{})} }

func (w *waker) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.ch)
	w.ch = make(chan struct{})
}

func (w *waker) next() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ch
}

// live registers the tree page's topic: a tab that watches it is sent the tree at
// once, for what changed since its page was drawn, and again on each
// inventory.Changed. The event comes from within a status change, so its listener
// only wakes the followers, and the tree is read as it is written.
func live(ctx *cordis.Context, snapshot func() treePage) error {
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	changed := newWaker()
	if _, err := inventory.Changed.On(ctx, func(*cordis.Context, inventory.Change) error {
		changed.wake()
		return nil
	}); err != nil {
		return err
	}
	return hub.Register(ctx, stream.Source{Topic: TreeTopic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() != TreeKey {
				return nil
			}
			go func() {
				for {
					next := changed.next()
					sub.Replace("#debug-tree", func() (ui.SafeHTML, error) {
						p := snapshot()
						p.OOB = true
						return treeView.HTML(sub.Env(), p)
					})
					select {
					case <-sub.Context().Done():
						return
					case <-next:
					}
				}
			}()
			return nil
		}})
}
