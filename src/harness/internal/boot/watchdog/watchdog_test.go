package watchdog

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
)

const wallBound = 5 * time.Second

// sink collects the watchdog's reports.
type sink struct {
	mu       sync.Mutex
	stuck    []Report
	returned []Report
	got      chan struct{}
}

func newSink() *sink { return &sink{got: make(chan struct{}, 64)} }

func (s *sink) onStuck(r Report) {
	s.mu.Lock()
	s.stuck = append(s.stuck, r)
	s.mu.Unlock()
	s.got <- struct{}{}
}

func (s *sink) onReturned(r Report) {
	s.mu.Lock()
	s.returned = append(s.returned, r)
	s.mu.Unlock()
	s.got <- struct{}{}
}

func (s *sink) stuckLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines []string
	for _, r := range s.stuck {
		lines = append(lines, r.String())
	}
	return lines
}

func (s *sink) await(t *testing.T, what string) {
	t.Helper()
	select {
	case <-s.got:
	case <-time.After(wallBound):
		t.Fatalf("no report: %s", what)
	}
}

func (s *sink) none(t *testing.T, what string) {
	t.Helper()
	select {
	case <-s.got:
		t.Fatalf("unexpected report %s: %v", what, s.stuckLines())
	case <-time.After(20 * time.Millisecond):
	}
}

// observedEffect adds an effect whose cleanup reports its start and end to w the way
// the tree's cleanup observer does (cordis.WithCleanupObserver): immediately before
// and after the cleanup, on the goroutine that runs it.
func observedEffect(t *testing.T, ctx *cordis.Context, w *Watchdog, label string, cleanup func() error) {
	t.Helper()
	_, err := ctx.Effect(label, func() (cordis.Disposer, error) {
		return func() error {
			w.Observe(Event{Fiber: ctx.Fiber(), Label: label})
			err := cleanup()
			w.Observe(Event{Fiber: ctx.Fiber(), Label: label, Done: true, Err: err})
			return err
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func quietRoot() *cordis.Context { return cordis.New(cordis.WithExporters()) }

func apply(t *testing.T, root *cordis.Context, name string, body func(ctx *cordis.Context) error) *cordis.Fiber {
	t.Helper()
	f, err := root.Apply(name, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	return f
}

func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(wallBound):
		t.Fatalf("%s did not finish", what)
	}
}

// Scenario: Watchdog names a stuck cleanup (Stage 6.10, TC-26). A node whose cleanup
// blocks is named after the 5 s limit on a fake clock, and the other nodes dispose.
//
//dsh:test DH-T-BOOT-19
func TestWatchdogNamesAStuckCleanupWhileOtherNodesDispose(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Limit: 5 * time.Second, Stuck: s.onStuck, Returned: s.onReturned,
		EntryOf: func(f *cordis.Fiber) string {
			if f.Name() == "b" {
				return "http"
			}
			return ""
		}})
	defer w.Close()

	root := quietRoot()
	release := make(chan struct{})
	var released []string
	var mu sync.Mutex
	nodes := map[string]*cordis.Fiber{}
	for _, name := range []string{"a", "b", "c"} {
		nodes[name] = apply(t, root, name, func(ctx *cordis.Context) error {
			observedEffect(t, ctx, w, name+" listener", func() error {
				if name == "b" {
					<-release
				}
				mu.Lock()
				released = append(released, name)
				mu.Unlock()
				return nil
			})
			return nil
		})
	}

	stuckDone := make(chan struct{})
	go func() {
		defer close(stuckDone)
		nodes["b"].Dispose()
	}()
	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("the watchdog armed no timer for the blocked cleanup")
	}
	within(t, "dispose a", nodes["a"].Dispose)
	within(t, "dispose c", nodes["c"].Dispose)
	mu.Lock()
	if got := strings.Join(released, ","); got != "a,c" {
		t.Fatalf("cleanups returned while b blocks: %q, want a,c", got)
	}
	mu.Unlock()

	clk.Advance(4999 * time.Millisecond)
	s.none(t, "before the limit")
	clk.Advance(time.Millisecond)
	s.await(t, "at the limit")
	want := `cleanup "b listener" of entry http (b) has not returned for 5s`
	if got := s.stuckLines(); len(got) != 1 || got[0] != want {
		t.Fatalf("reports %q, want [%q]", got, want)
	}
	if stuck := w.Stuck(); len(stuck) != 1 || stuck[0].Component != "b" || stuck[0].Entry != "http" {
		t.Fatalf("Stuck() = %+v, want only b", stuck)
	}

	close(release)
	s.await(t, "the stuck cleanup's return")
	within(t, "dispose b after release", func() { <-stuckDone })
	s.mu.Lock()
	returned := s.returned
	s.mu.Unlock()
	if got := returned; len(got) != 1 || got[0].String() != `cleanup "b listener" of entry http (b) returned after 5s` {
		t.Fatalf("returned reports %v", got)
	}
	if stuck := w.Stuck(); len(stuck) != 0 {
		t.Fatalf("Stuck() after release = %+v", stuck)
	}
	within(t, "root dispose", root.Dispose)
}

// A cleanup still running is reported again each time its running time doubles, and
// a later cleanup of the same fiber does not run meanwhile.
//
//dsh:test DH-T-BOOT-19
func TestWatchdogRepeatsAtDoublingIntervals(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Limit: 5 * time.Second, Stuck: s.onStuck})
	defer w.Close()

	root := quietRoot()
	release := make(chan struct{})
	laterRan := make(chan struct{})
	node := apply(t, root, "slow", func(ctx *cordis.Context) error {
		observedEffect(t, ctx, w, "later", func() error { close(laterRan); return nil })
		observedEffect(t, ctx, w, "blocks", func() error { <-release; return nil })
		return nil
	})
	disposed := make(chan struct{})
	go func() {
		defer close(disposed)
		node.Dispose()
	}()
	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("no timer armed")
	}
	for _, step := range []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second} {
		if !clk.BlockUntil(1, wallBound) {
			t.Fatal("no timer armed")
		}
		clk.Advance(step)
		s.await(t, "after "+step.String())
	}
	clk.Advance(19 * time.Second)
	s.none(t, "before 40s")
	want := []string{
		`cleanup "blocks" of slow has not returned for 5s`,
		`cleanup "blocks" of slow has not returned for 10s`,
		`cleanup "blocks" of slow has not returned for 20s`,
	}
	if got := s.stuckLines(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("reports:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	select {
	case <-laterRan:
		t.Fatal("a later cleanup of the same fiber ran while one blocked")
	default:
	}
	close(release)
	within(t, "dispose after release", func() { <-disposed })
	within(t, "root dispose", root.Dispose)
}

// The anchor cleanup of a parent waiting for its child's cleanup is not named; the
// child's is. At shutdown every stuck cleanup is listed, of any running time.
//
//dsh:test DH-T-BOOT-19
func TestWatchdogNamesTheInnermostCleanup(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Limit: time.Second, Stuck: s.onStuck})
	defer w.Close()

	root := quietRoot()
	var child *cordis.Fiber
	parent := apply(t, root, "group", func(ctx *cordis.Context) error {
		f, err := ctx.Apply("leaf", func(*cordis.Context) error { return nil })
		child = f
		return err
	})
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	w.Observe(Event{Fiber: root.Fiber(), Label: "ctx.Use()"})
	w.Observe(Event{Fiber: parent, Label: "ctx.Use()"})
	w.Observe(Event{Fiber: child, Label: "socket"})
	w.Observe(Event{Fiber: parent, Label: "sibling"}) // not enclosing: same fiber as an anchor

	var names []string
	for _, r := range w.Stuck() {
		names = append(names, r.Name())
	}
	want := `cleanup "socket" of leaf|cleanup "sibling" of group`
	if got := strings.Join(names, "|"); got != want {
		t.Fatalf("Stuck() = %s, want %s", got, want)
	}

	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("no timer armed")
	}
	clk.Advance(time.Second)
	s.await(t, "first")
	s.await(t, "second")
	s.none(t, "for an enclosing anchor")

	// An end for a cleanup never started, or without a fiber, changes nothing.
	w.Observe(Event{Fiber: child, Label: "unknown", Done: true})
	w.Observe(Event{Label: "socket", Done: true})
	if got := len(w.Stuck()); got != 2 {
		t.Fatalf("Stuck() has %d entries, want 2", got)
	}
	within(t, "root dispose", root.Dispose)
}

func TestWatchdogAfterCloseOnlyRecords(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Stuck: s.onStuck, Returned: s.onReturned})
	w.Close()
	w.Close()

	root := quietRoot()
	w.Observe(Event{Fiber: root.Fiber(), Label: "late"})
	clk.Advance(2 * DefaultLimit)
	s.none(t, "after Close")
	if stuck := w.Stuck(); len(stuck) != 1 || stuck[0].Running != 2*DefaultLimit {
		t.Fatalf("Stuck() = %+v", stuck)
	}
	w.Observe(Event{Fiber: root.Fiber(), Label: "late", Done: true})
	s.none(t, "for an unreported return")
	within(t, "root dispose", root.Dispose)
}

func TestReportString(t *testing.T) {
	r := Report{Entry: "http", Component: "host.listen", Label: "http listener", Running: 30 * time.Second}
	if got, want := r.String(), `cleanup "http listener" of entry http (host.listen) has not returned for 30s`; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	r.Returned, r.Err = true, errors.New("close tcp: use of closed connection")
	if got, want := r.String(), `cleanup "http listener" of entry http (host.listen) returned after 30s: close tcp: use of closed connection`; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestWallClockDefault(t *testing.T) {
	w := New(Options{Limit: time.Millisecond})
	defer w.Close()
	if w.o.Clock.Now().IsZero() {
		t.Fatal("the default clock reads zero")
	}
	select {
	case <-w.o.Clock.After(0):
	case <-time.After(wallBound):
		t.Fatal("the wall clock's After(0) did not fire")
	}
}
