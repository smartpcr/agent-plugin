package cordis_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	. "github.com/smartpcr/agent-plugin/src/go/internal/testkit"
)

// cleanupRecorder is a cleanup observer that keeps every event it is given.
type cleanupRecorder struct {
	mu     sync.Mutex
	events []cordis.CleanupEvent
}

func (r *cleanupRecorder) observe(event cordis.CleanupEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

// lines renders the events of the fibers named in names (all fibers when none is
// given) as "start|end <fiber>/<label>".
func (r *cleanupRecorder) lines(names ...string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var lines []string
	for _, event := range r.events {
		name := event.Fiber.Name()
		if len(names) > 0 && !slices.Contains(names, name) {
			continue
		}
		kind := "start"
		if event.Done {
			kind = "end"
		}
		lines = append(lines, kind+" "+name+"/"+event.Label)
	}
	return lines
}

func (r *cleanupRecorder) find(label string, done bool) (cordis.CleanupEvent, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, event := range r.events {
		if event.Label == label && event.Done == done {
			return event, true
		}
	}
	return cordis.CleanupEvent{}, false
}

func quietObserved(observe func(cordis.CleanupEvent)) (*cordis.Context, *cordis.MemoryExporter) {
	logs := &cordis.MemoryExporter{}
	return cordis.New(cordis.WithExporters(logs), cordis.WithCleanupObserver(observe)), logs
}

func effectNamed(ctx *cordis.Context, label string, cleanup func() error) error {
	_, err := ctx.Effect(label, func() (cordis.Disposer, error) { return cleanup, nil })
	return err
}

//dsh:test DH-T-CORDIS-15
func TestCleanupObserverReportsStartAndEndPerEffectInReverseOrder(t *testing.T) {
	recorder := &cleanupRecorder{}
	root, _ := quietObserved(recorder.observe)
	fiber := MustWait(t, Must(root.Apply("three", func(ctx *cordis.Context) error {
		for _, label := range []string{"first", "second", "third"} {
			if err := effectNamed(ctx, label, func() error { return nil }); err != nil {
				return err
			}
		}
		return nil
	})))
	Within(t, "fiber dispose", fiber.Dispose)

	Equal(t, "start three/third,end three/third,start three/second,end three/second,start three/first,end three/first",
		strings.Join(recorder.lines("three"), ","), "events of the disposed fiber")
	event, ok := recorder.find("second", true)
	True(t, ok, "no end event for second")
	True(t, event.Fiber == fiber, "the event does not carry the owning fiber")
	Within(t, "root dispose", root.Dispose)
}

// Scenario: Observer reports start and end per cleanup (Stage 6.10, TC-26).
//
//dsh:test DH-T-CORDIS-15
func TestCleanupObserverSeesEveryNodeOfATreeInDisposeOrder(t *testing.T) {
	recorder := &cleanupRecorder{}
	root, _ := quietObserved(recorder.observe)
	for _, name := range []string{"a", "b", "c"} {
		MustWait(t, Must(root.Apply(name, func(ctx *cordis.Context) error {
			return effectNamed(ctx, name+"-res", func() error { return nil })
		})))
	}
	Within(t, "root dispose", root.Dispose)

	Equal(t, "start c/c-res,end c/c-res,start b/b-res,end b/b-res,start a/a-res,end a/a-res",
		strings.Join(recorder.lines("a", "b", "c"), ","), "node events")

	// The root's own teardown is observed: each child's anchor, and the logger service.
	rootLines := recorder.lines(root.Fiber().Name())
	True(t, len(rootLines) >= 8 && len(rootLines)%2 == 0, fmt.Sprintf("root events: %v", rootLines))
	Equal(t, "start "+root.Fiber().Name()+"/ctx.Use()", rootLines[0], "first root event")
}

//dsh:test DH-T-CORDIS-15
func TestCleanupObserverSeesABlockedCleanupStartWithoutEnd(t *testing.T) {
	recorder := &cleanupRecorder{}
	root, _ := quietObserved(recorder.observe)
	release := make(chan struct{})
	fiber := MustWait(t, Must(root.Apply("stuck", func(ctx *cordis.Context) error {
		if err := effectNamed(ctx, "later", func() error { return nil }); err != nil {
			return err
		}
		return effectNamed(ctx, "blocks", func() error { <-release; return nil })
	})))
	disposed := make(chan struct{})
	go func() {
		defer close(disposed)
		fiber.Dispose()
	}()
	Eventually(t, func() bool { _, ok := recorder.find("blocks", false); return ok }, "the blocked cleanup never started")
	_, ended := recorder.find("blocks", true)
	True(t, !ended, "a blocked cleanup reported its end")
	_, laterStarted := recorder.find("later", false)
	True(t, !laterStarted, "an earlier cleanup of the same fiber ran before the blocked one returned")

	close(release)
	Within(t, "dispose after release", func() { <-disposed })
	Equal(t, "start stuck/blocks,end stuck/blocks,start stuck/later,end stuck/later",
		strings.Join(recorder.lines("stuck"), ","), "events after release")
	Within(t, "root dispose", root.Dispose)
}

//dsh:test DH-T-CORDIS-15
func TestCleanupObserverCarriesTheCleanupsErrorOnItsEnd(t *testing.T) {
	recorder := &cleanupRecorder{}
	root, logs := quietObserved(recorder.observe)
	failure := errors.New("close failed")
	fiber := MustWait(t, Must(root.Apply("failing", func(ctx *cordis.Context) error {
		if err := effectNamed(ctx, "errs", func() error { return failure }); err != nil {
			return err
		}
		return effectNamed(ctx, "panics", func() error { panic("boom") })
	})))
	Within(t, "fiber dispose", fiber.Dispose)

	start, _ := recorder.find("errs", false)
	True(t, start.Err == nil, "a start event carries an error")
	end, ok := recorder.find("errs", true)
	True(t, ok && errors.Is(end.Err, failure), fmt.Sprintf("end of errs carries %v", end.Err))
	end, ok = recorder.find("panics", true)
	var panicked *cordis.PanicError
	True(t, ok && errors.As(end.Err, &panicked), fmt.Sprintf("end of panics carries %v", end.Err))
	Equal(t, 2, Count(logs, cordis.LevelError), "cleanup failures are still logged")
	Within(t, "root dispose", root.Dispose)
}

//dsh:test DH-T-CORDIS-15
func TestCleanupObserverPanicIsLoggedOnceAndTheUnloadCompletes(t *testing.T) {
	var ran []string
	var mu sync.Mutex
	root, logs := quietObserved(func(cordis.CleanupEvent) { panic("observer broke") })
	for _, name := range []string{"x", "y"} {
		MustWait(t, Must(root.Apply(name, func(ctx *cordis.Context) error {
			return effectNamed(ctx, name+"-res", func() error {
				mu.Lock()
				defer mu.Unlock()
				ran = append(ran, name)
				return nil
			})
		})))
	}
	Within(t, "root dispose", root.Dispose)

	Equal(t, cordis.Disposed, root.Fiber().State(), "root state")
	mu.Lock()
	Equal(t, "y,x", strings.Join(ran, ","), "cleanups that ran")
	mu.Unlock()
	errorsLogged := Texts(logs, cordis.LevelError)
	Equal(t, 1, len(errorsLogged), fmt.Sprintf("observer failures logged: %v", errorsLogged))
	True(t, strings.Contains(errorsLogged[0], "observer broke"), errorsLogged[0])
}
