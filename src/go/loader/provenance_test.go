package loader_test

import (
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	. "github.com/smartpcr/agent-plugin/src/go/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/go/loader"
)

// Provenance names the composition the loader was handed, not the one asked for
// last: while application A holds the loader (its removal of hold is stuck), a
// queued application B composing the same tree from another layer does not move
// other's owner; once B reaches the loader it does. Both orders are run, so the
// owner follows whichever application holds the loader, whatever its label.
func TestProvenanceFollowsTheApplicationHoldingTheLoader(t *testing.T) {
	for name, labels := range map[string][2]string{
		"queued move":  {"base", "user"},
		"holding move": {"user", "base"},
	} {
		t.Run(name, func(t *testing.T) {
			stuck, queued := labels[0], labels[1]
			gate := make(chan struct{})
			released := false
			release := func() {
				if !released {
					released = true
					close(gate)
				}
			}
			t.Cleanup(release)
			hold := cordis.Define("Hold", func(ctx *cordis.Context, _ cordis.None) error {
				_, err := ctx.Effect("hold", func() (cordis.Disposer, error) {
					return func() error { <-gate; return nil }, nil
				})
				return err
			})
			plain := cordis.Define("Plain", func(*cordis.Context, cordis.None) error { return nil })
			root, _ := Quiet()
			MustWait(t, Must(root.Use(loader.Component, loader.Options{Resolver: loader.Components{"Hold": hold, "Plain": plain}})))
			ldr := Must(loader.Key.Get(root))
			t.Cleanup(func() { release(); Within(t, "root dispose", root.Dispose) })
			insert := func(label string, entries ...loader.EntryOptions) loader.Layer {
				return loader.Layer{Label: label, Ops: []loader.Op{{Kind: loader.OpInsert, Entries: entries}}}
			}
			other := loader.EntryOptions{ID: "other", Name: "Plain"}
			owner := func() string {
				label, _ := ldr.Provenance().Owner("other", "")
				return label
			}

			True(t, ldr.Provenance() == nil, "provenance before any ApplyLayers")
			Within(t, "first apply", func() {
				NoError(t, ldr.ApplyLayers([]loader.Layer{insert("start", loader.EntryOptions{ID: "hold", Name: "Hold"}, other)}))
			})
			Equal(t, "start", owner(), "owner after the first apply")

			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- ldr.ApplyLayers([]loader.Layer{insert(stuck, other)}) }()
			deadline := time.After(10*time.Second + 5*time.Millisecond) // the old deadline plus its poll sleep
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for len(ldr.Snapshot()) != 1 {
				select {
				case <-deadline:
					t.Fatal("application A never reached the loader")
				case <-tick.C:
				}
			}
			go func() { second <- ldr.ApplyLayers([]loader.Layer{insert(queued, other)}) }()
			select {
			case err := <-first:
				t.Fatalf("application A returned %v while its cleanup was stuck", err)
			case err := <-second:
				t.Fatalf("application B returned %v while A held the loader", err)
			case <-time.After(200 * time.Millisecond):
			}
			Equal(t, stuck, owner(), "owner while A holds the loader and B is queued")

			release()
			for what, done := range map[string]chan error{"A": first, "B": second} {
				select {
				case err := <-done:
					NoError(t, err)
				case <-time.After(10 * time.Second):
					t.Fatalf("application %s never returned", what)
				}
			}
			Equal(t, queued, owner(), "owner once B was applied")
		})
	}
}
