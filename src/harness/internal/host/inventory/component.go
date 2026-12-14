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
// Active. The inventory's own rows are never reported as added: the first swap
// whose listing holds its own entry's row takes its rows into the baseline, so the
// next swap reports only what it changed. That first swap is its own Active, or one
// that runs before that status notification is delivered: cordis delivers status
// notifications asynchronously, after the fiber is already Active, and a loader's
// Reloaded notice is emitted as soon as the fibers have settled (DH-D-CORDIS-1).
// Once its rows are in, its own Active is not a swap: delivered late, it would
// re-list in the middle of another swap (an unload whose routes are still leaving).
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	inv := New(ctx)
	self := func() string {
		ld, _ := loader.Key.Lookup(ctx)
		id, _ := Owner(ld, ctx.Fiber())
		return id
	}
	w := &watcher{inv: inv, self: self, last: inv.List()}
	publish := func(own bool) {
		w.swap(own, func(c Change) { Changed.Notify(ctx, c) })
	}
	if _, err := ctx.Effect("inventory swaps", func() (cordis.Disposer, error) {
		remove := ctx.Internal().OnStatus(func(f *cordis.Fiber, _, next cordis.FiberState) {
			switch {
			case f == ctx.Fiber() && next == cordis.Active:
				publish(true)
			case f == ctx.Fiber():
			case next == cordis.Active || next == cordis.Failed || next == cordis.Disposed:
				publish(false)
			}
		})
		return func() error { remove(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := loader.Reloaded.On(ctx, func(*cordis.Context, loader.ReloadNotice) error {
		publish(false)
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
//
// self is the tree id of the inventory's own entry; settled says that a listing
// has held that entry's row, so the inventory's rows are in the baseline.
type watcher struct {
	inv        Inventory
	self       func() string
	mu         sync.Mutex
	last       []Entry
	settled    bool
	pending    []Change
	delivering bool
}

// swap re-lists, queues what changed since the last listing, and delivers queued
// Changes in order unless another caller is already delivering them. own marks the
// inventory's own Active, which re-lists only while its rows are not yet in.
func (w *watcher) swap(own bool, deliver func(Change)) {
	w.mu.Lock()
	if !own || !w.settled {
		if c, ok := w.diffLocked(); ok {
			w.pending = append(w.pending, c)
		}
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

// diffLocked is what changed since the last listing. While the inventory's rows
// are not yet in, the first listing that holds its entry's row leaves its rows out
// of the added ones.
func (w *watcher) diffLocked() (Change, bool) {
	next := w.inv.List()
	skip := ""
	if !w.settled {
		id := w.self()
		if slices.ContainsFunc(next, func(e Entry) bool { return e.Component == id && e.Kind == KindComponent }) {
			w.settled, skip = true, id
		}
	}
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
