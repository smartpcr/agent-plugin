package inventory

import (
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Component is host.inventory: it provides the inventory under Key and, on every
// swap of the composition, notifies Changed with what the swap added and removed.
// A swap is a fiber settling: Active or Failed after a load, Disposed after an
// unload (raised once the fiber's effects are gone, so its routes, regions and
// sources have left). A settle that leaves the listing as it was notifies
// nothing, so one unload of a leaf component is one Changed.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	inv := New(ctx)
	w := &watcher{inv: inv, last: inv.List()}
	if _, err := ctx.Effect("inventory swaps", func() (cordis.Disposer, error) {
		remove := ctx.Internal().OnStatus(func(f *cordis.Fiber, _, next cordis.FiberState) {
			if f == ctx.Fiber() {
				return
			}
			switch next {
			case cordis.Active, cordis.Failed, cordis.Disposed:
				if c, ok := w.swap(); ok {
					Changed.Notify(ctx, c)
				}
			}
		})
		return func() error { remove(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err := Key.Provide(ctx, inv)
	return err
})

// watcher holds the listing last published. Status handlers may run on several
// goroutines, so swap diffs under mu; Changed is notified outside it, so a
// listener may load or unload without waiting on the next handler.
type watcher struct {
	inv  Inventory
	mu   sync.Mutex
	last []Entry
}

func (w *watcher) swap() (Change, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	next := w.inv.List()
	if slices.Equal(next, w.last) {
		return Change{}, false
	}
	c := diff(w.last, next)
	w.last = next
	return c, true
}
