// Package inspect is the owner's view inside a running host (area X3, DH-D-XINSPECT-1,
// C221; x-inspector-timeline.md §6): the live component tree, and a bounded ring of
// the outbound HTTP exchanges of egress's clients, both on owner-only pages under
// /debug. It is read-only: it changes no component, holds no sharing permit and no
// client, and sends nothing. Every credential is masked before an exchange is
// stored. The traffic of child processes and WebSocket frames are not seen. All of
// it is off until a layer turns the bundle x.inspect on.
package inspect

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
)

// Node is one fiber of the component tree.
type Node struct {
	FiberID int    `json:"fiberId"`
	Name    string `json:"name"`
	// Entry is the id of the composed entry that loaded the fiber or encloses it.
	Entry string `json:"entry,omitempty"`
	// Layer is the layer that supplied Entry, and Plugin the process of the installed
	// plugin Entry is; Snapshot leaves both, and Href, to the page.
	Layer    string   `json:"layer,omitempty"`
	Plugin   *Process `json:"plugin,omitempty"`
	Href     string   `json:"-"`
	State    string   `json:"state"`
	Err      string   `json:"err,omitempty"`
	Injects  []string `json:"injects,omitempty"`
	Provides []string `json:"provides,omitempty"`
	Effects  []string `json:"effects,omitempty"`
	Children []Node   `json:"children,omitempty"`
}

// Snapshot is the tree from root's fiber down, at most maxNodes nodes (below 1,
// DefaultMaxTreeNodes) in depth-first order; truncated says that it holds fewer than
// the tree. It reads the fibers' own state and runs no component code.
func Snapshot(root *cordis.Context, maxNodes int) (tree Node, truncated bool) {
	if maxNodes < 1 {
		maxNodes = DefaultMaxTreeNodes
	}
	ld, _ := loader.Key.Lookup(root)
	left := maxNodes
	var walk func(*cordis.Fiber) Node
	walk = func(f *cordis.Fiber) Node {
		left--
		n := Node{FiberID: f.ID(), Name: f.Name(), State: f.State().String(), Provides: f.Provides()}
		if ld != nil {
			if e := ld.EntryOf(f); e != nil {
				n.Entry = e.ID()
			}
		}
		if err := f.Err(); err != nil {
			n.Err = err.Error()
		}
		for _, d := range f.Inject() {
			n.Injects = append(n.Injects, d.Name)
		}
		for _, e := range f.Effects() {
			n.Effects = append(n.Effects, e.Label())
		}
		for _, c := range f.Children() {
			if left == 0 {
				truncated = true
				break
			}
			n.Children = append(n.Children, walk(c))
		}
		return n
	}
	return walk(root.Fiber()), truncated
}
