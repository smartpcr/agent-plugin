package host

import (
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// owned is what one plugin holds in the host for as long as its fiber lives
// (DH-D-EXT-9, C173): its session.Committed subscription, its event feed and
// its contributions, the tool set and the skill provider registered under
// skills.provide. end releases them once. It runs from the plugin's disposer
// and, through a ctx.OnFiber watch, as soon as the fiber the plugin runs under
// is disposed, before that fiber's effects unwind, so a plugin whose fiber is
// gone keeps no subscription, receives no event and lists no skill.
type owned struct {
	b       *bridge
	once    sync.Once
	onEnded func(plugin.ID) // set only by tests: runs once the share has ended

	mu    sync.Mutex
	hs    []*cordis.EffectHandle // released by end, last first
	ended bool
}

// own ties b to ctx's fiber, the plugin's: the watch is an effect of that
// fiber, so it never outlives the plugin. It fires as the fiber leaves its
// parent, before the fiber waits for its dependents to unload and releases its
// effects; the plugin's disposer ends the rest regardless. A root fiber has no
// parent to leave, so it ends only with its plugin's disposer. onEnded, when
// not nil, runs once the share has ended.
func own(ctx *cordis.Context, b *bridge, onEnded func(plugin.ID)) (*owned, error) {
	o := &owned{b: b, onEnded: onEnded}
	fiber := ctx.Fiber()
	if fiber.Parent().Fiber() == fiber {
		return o, nil
	}
	h, err := ctx.OnFiber(func(f *cordis.Fiber) {
		if f == fiber {
			// Off the tree's notification dispatcher: ending disposes effects.
			go o.gone(f)
		}
	})
	if err != nil {
		return nil, err
	}
	o.add(h)
	return o, nil
}

// gone ends the plugin's share when f, the plugin's fiber, has left its parent:
// a notification for f while it is still a child is its creation.
func (o *owned) gone(f *cordis.Fiber) {
	if slices.Contains(f.Parent().Fiber().Children(), f) {
		return
	}
	o.end()
}

// add makes h end with the plugin, at once when it already ended.
func (o *owned) add(h *cordis.EffectHandle) {
	if h == nil {
		return
	}
	o.mu.Lock()
	if !o.ended {
		o.hs = append(o.hs, h)
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()
	h.Dispose()
}

// end releases the subscriptions, closes the feed and withdraws the tools and
// skills; later calls wait for the first.
func (o *owned) end() {
	o.once.Do(func() {
		o.mu.Lock()
		hs := o.hs
		o.hs, o.ended = nil, true
		o.mu.Unlock()
		for i := len(hs) - 1; i >= 0; i-- {
			hs[i].Dispose()
		}
		o.b.retire()
		if o.onEnded != nil {
			o.onEnded(o.b.id)
		}
	})
}
