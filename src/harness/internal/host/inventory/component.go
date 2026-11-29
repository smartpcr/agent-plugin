package inventory

import (
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
)

// Component is host.inventory: it provides the inventory under Key and, on every
// swap of the composition, notifies Changed with what the swap added and removed.
// A swap is a fiber settling: Active or Failed after a load, Disposed after an
// unload (raised once the fiber's effects are gone, so its routes, regions and
// sources have left), and a loader reload, which may move an entry to another
// layer without touching its fiber. A swap that leaves the listing as it was
// notifies nothing, so one unload of a leaf component is one Changed.
//
// The baseline is the listing as the component starts, before its own entry is
// Active. Its own Active is a swap like any other, except that the inventory's own
// rows are not reported as added: the next swap then reports only what it changed.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	inv := New(ctx)
	w := &watcher{inv: inv, last: inv.List()}
	publish := func(skip string) {
		w.swap(skip, func(c Change) { Changed.Notify(ctx, c) })
	}
	if _, err := ctx.Effect("inventory swaps", func() (cordis.Disposer, error) {
		remove := ctx.Internal().OnStatus(func(f *cordis.Fiber, _, next cordis.FiberState) {
			switch {
			case f == ctx.Fiber() && next == cordis.Active:
				ld, _ := loader.Key.Lookup(ctx)
				self, _ := owner(ld, f)
				publish(self)
			case f == ctx.Fiber():
			case next == cordis.Active || next == cordis.Failed || next == cordis.Disposed:
				publish("")
			}
		})
		return func() error { remove(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := loader.Reloaded.On(ctx, func(*cordis.Context, loader.ReloadNotice) error {
		publish("")
		return nil
	}); err != nil {
		return err
	}
	_, err := Key.Provide(ctx, inv)
	return err
})

// watcher holds the listing last published. Status handlers may run on several
// goroutines, so swap diffs under mu and queues each Change in diff order. One
// caller at a time drains the queue, notifying Changed outside mu, so listeners
// see Changes in the order the diffs were taken and may still load or unload: a
// swap raised from inside a listener only queues its Change, and the draining
// caller delivers it after the current one returns.
type watcher struct {
	inv        Inventory
	mu         sync.Mutex
	last       []Entry
	pending    []Change
	delivering bool
}

// swap re-lists, queues what changed since the last listing, leaving out the
// added rows of component skip (when not ""), and delivers queued Changes in
// order unless another caller is already delivering them.
func (w *watcher) swap(skip string, deliver func(Change)) {
	w.mu.Lock()
	if c, ok := w.diffLocked(skip); ok {
		w.pending = append(w.pending, c)
	}
	if w.delivering {
		w.mu.Unlock()
		return
	}
	w.delivering = true
	for len(w.pending) > 0 {
		c := w.pending[0]
		w.pending = w.pending[1:]
		w.mu.Unlock()
		func() {
			defer func() {
				if r := recover(); r != nil {
					w.mu.Lock()
					w.delivering = false
					w.mu.Unlock()
					panic(r)
				}
			}()
			deliver(c)
		}()
		w.mu.Lock()
	}
	w.delivering = false
	w.mu.Unlock()
}

func (w *watcher) diffLocked(skip string) (Change, bool) {
	next := w.inv.List()
	if slices.Equal(next, w.last) {
		return Change{}, false
	}
	c := diff(w.last, next)
	w.last = next
	if skip != "" {
		c.Added = slices.DeleteFunc(c.Added, func(e Entry) bool { return e.Component == skip })
	}
	return c, len(c.Added)+len(c.Removed) > 0
}
