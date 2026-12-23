package cordis_test

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	. "github.com/smartpcr/agent-plugin/src/go/internal/testkit"
)

func noBody(*cordis.Context) error { return nil }

// Scenario: Subscription ends with its fiber (Stage 2.1, DH-S-49).
//
//dsh:test DH-T-CORDIS-10
func TestOwnedSubscriptionsEndWithTheirFiber(t *testing.T) {
	root, _ := Quiet()
	before := len(root.Fiber().Effects())

	var statuses, fibers atomic.Int32
	a := MustWait(t, Must(root.Apply("a", func(ctx *cordis.Context) error {
		if _, err := ctx.OnStatus(func(*cordis.Fiber, cordis.FiberState, cordis.FiberState) { statuses.Add(1) }); err != nil {
			return err
		}
		_, err := ctx.OnFiber(func(*cordis.Fiber) { fibers.Add(1) })
		return err
	})))
	sibling := MustWait(t, Must(root.Apply("sibling", noBody)))
	Eventually(t, func() bool { return statuses.Load() > 0 && fibers.Load() > 0 }, "a's subscriptions saw the sibling start")

	Within(t, "dispose a", a.Dispose)
	seenStatuses, seenFibers := statuses.Load(), fibers.Load()

	Within(t, "restart sibling", func() {
		NoError(t, sibling.Restart())
		MustWait(t, sibling)
	})
	other := MustWait(t, Must(root.Apply("other", noBody)))
	Within(t, "dispose sibling", sibling.Dispose)
	Within(t, "dispose other", other.Dispose)

	Equal(t, seenStatuses, statuses.Load(), "status changes after a was disposed reached its callback")
	Equal(t, seenFibers, fibers.Load(), "fibers created after a was disposed reached its callback")
	Equal(t, before, len(root.Fiber().Effects()), "root effect count after its children were disposed")
	Within(t, "root dispose", root.Dispose)
}

func TestOwnedSubscriptionEndsWithItsHandle(t *testing.T) {
	root, _ := Quiet()
	var created atomic.Int32
	handle := Must(root.OnFiber(func(*cordis.Fiber) { created.Add(1) }))
	first := MustWait(t, Must(root.Apply("first", noBody)))
	Eventually(t, func() bool { return created.Load() == 1 }, "creation seen")

	Within(t, "dispose handle", handle.Dispose)
	second := MustWait(t, Must(root.Apply("second", noBody)))
	Within(t, "dispose second", second.Dispose)
	Within(t, "dispose first", first.Dispose)
	Equal(t, int32(1), created.Load(), "notifications after the handle was disposed")
	Within(t, "root dispose", root.Dispose)
}

func TestPanickingSubscriberIsIsolatedAndLogged(t *testing.T) {
	root, logs := Quiet()
	var calm atomic.Int32
	Must(root.OnStatus(func(fiber *cordis.Fiber, _, next cordis.FiberState) {
		if fiber.Name() == "watched" && next == cordis.Active {
			panic("subscriber boom")
		}
	}))
	Must(root.OnStatus(func(fiber *cordis.Fiber, _, next cordis.FiberState) {
		if fiber.Name() == "watched" && next == cordis.Active {
			calm.Add(1)
		}
	}))

	watched := MustWait(t, Must(root.Apply("watched", noBody)))
	Eventually(t, func() bool { return calm.Load() == 1 }, "the second subscriber still ran")
	Equal(t, cordis.Active, watched.State(), "the lifecycle was not affected")
	Eventually(t, func() bool {
		return slices.ContainsFunc(Texts(logs, cordis.LevelError), func(text string) bool {
			return strings.Contains(text, "subscriber boom")
		})
	}, "the panic was logged")
	Equal(t, 1, Count(logs, cordis.LevelError), "the panic is logged once")
	Within(t, "root dispose", root.Dispose)
}

// Scenario: Accessors return isolated copies (Stage 2.1, DH-S-49).
//
//dsh:test DH-T-CORDIS-16
func TestChildrenAndProvidesReturnIsolatedCopies(t *testing.T) {
	root, _ := Quiet()
	var notified atomic.Int32
	Must(root.OnFiber(func(*cordis.Fiber) { notified.Add(1) }))

	children := make(chan *cordis.Fiber, 2)
	parent := MustWait(t, Must(root.Apply("parent", func(ctx *cordis.Context) error {
		if _, err := ctx.Provide("svc", 1); err != nil {
			return err
		}
		for _, name := range []string{"x", "y"} {
			child, err := ctx.Apply(name, noBody)
			if err != nil {
				return err
			}
			children <- child
		}
		return nil
	})))
	x, y := MustWait(t, <-children), MustWait(t, <-children)
	Eventually(t, func() bool { return notified.Load() == 3 }, "creation of parent, x and y seen")

	kids := parent.Children()
	True(t, slices.Equal(kids, []*cordis.Fiber{x, y}), "Children lists x and y in creation order")
	kids[0], kids[1] = nil, nil
	kids = append(kids, nil)
	Equal(t, 3, len(kids), "appending to the returned slice")
	True(t, slices.Equal(parent.Children(), []*cordis.Fiber{x, y}), "mutating the returned slice changed the tree")

	names := parent.Provides()
	Equal(t, "svc", strings.Join(names, ","), "Provides")
	names[0] = "changed"
	Equal(t, "svc", strings.Join(parent.Provides(), ","), "Provides after mutating the copy")
	Equal(t, 0, len(x.Provides()), "a fiber that provides nothing")
	Equal(t, int32(3), notified.Load(), "reading the accessors notified a subscriber")

	Within(t, "dispose x", x.Dispose)
	True(t, slices.Equal(parent.Children(), []*cordis.Fiber{y}), "a disposed child is dropped")
	Within(t, "dispose parent", parent.Dispose)
	Equal(t, 0, len(parent.Children()), "children after the parent unloaded")
	Equal(t, 0, len(parent.Provides()), "services after the provider unloaded")
	True(t, slices.Contains(root.Fiber().Provides(), cordis.LoggerServiceName), "the root provides the logger")
	Within(t, "root dispose", root.Dispose)
}

func TestAccessorsAreSafeWhileTheTreeChanges(t *testing.T) {
	root, _ := Quiet()
	parent := MustWait(t, Must(root.Apply("parent", noBody)))
	stop := make(chan struct{})
	var readers sync.WaitGroup
	halt := sync.OnceFunc(func() { close(stop); readers.Wait() })
	t.Cleanup(halt)
	for range 2 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = parent.Children()
					_ = parent.Provides()
					_ = root.Fiber().Children()
				}
			}
		})
	}
	for i := range 20 {
		child := MustWait(t, Must(parent.Ctx().Apply("child", func(ctx *cordis.Context) error {
			_, err := ctx.Provide("svc"+string(rune('a'+i%26)), i)
			return err
		})))
		Within(t, "dispose child", child.Dispose)
	}
	halt()
	Equal(t, 0, len(parent.Children()), "children left after every child was disposed")
	Within(t, "root dispose", root.Dispose)
}
