package watchdog

import (
	"errors"
	"slices"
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

// observedRoot is a tree whose cleanup observer is w (DH-D-CORDIS-10).
func observedRoot(w *Watchdog) *cordis.Context {
	return cordis.New(cordis.WithExporters(), cordis.WithCleanupObserver(w.ObserveCleanup))
}

func effect(t *testing.T, ctx *cordis.Context, label string, cleanup func() error) {
	t.Helper()
	if _, err := ctx.Effect(label, func() (cordis.Disposer, error) { return cleanup, nil }); err != nil {
		t.Fatal(err)
	}
}

// awaitInFlight waits until w lists a cleanup labelled label.
func awaitInFlight(t *testing.T, w *Watchdog, label string) {
	t.Helper()
	deadline := time.Now().Add(wallBound)
	for !slices.ContainsFunc(w.Stuck(), func(r Report) bool { return r.Label == label }) {
		if time.Now().After(deadline) {
			t.Fatalf("cleanup %q never started", label)
		}
		time.Sleep(time.Millisecond)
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

	root := observedRoot(w)
	release := make(chan struct{})
	var released []string
	var mu sync.Mutex
	nodes := map[string]*cordis.Fiber{}
	for _, name := range []string{"a", "b", "c"} {
		nodes[name] = apply(t, root, name, func(ctx *cordis.Context) error {
			effect(t, ctx, name+" listener", func() error {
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
	awaitInFlight(t, w, "b listener")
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

	root := observedRoot(w)
	release := make(chan struct{})
	laterRan := make(chan struct{})
	node := apply(t, root, "slow", func(ctx *cordis.Context) error {
		effect(t, ctx, "later", func() error { close(laterRan); return nil })
		effect(t, ctx, "blocks", func() error { <-release; return nil })
		return nil
	})
	disposed := make(chan struct{})
	go func() {
		defer close(disposed)
		node.Dispose()
	}()
	awaitInFlight(t, w, "blocks")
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

// An ancestor fiber's own cleanup, released while a descendant's cleanup also blocks,
// is not an enclosing wait: through the real observer both stay named, and only the
// child anchor that waits for the descendant is left out.
//
//dsh:test DH-T-BOOT-19
func TestWatchdogKeepsAnIndependentAncestorCleanup(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Limit: time.Second, Stuck: s.onStuck})
	defer w.Close()

	release := make(chan struct{})
	block := func() error { <-release; return nil }
	root := observedRoot(w)
	var listener *cordis.EffectHandle
	var child *cordis.Fiber
	apply(t, root, "group", func(ctx *cordis.Context) error {
		h, err := ctx.Effect("listener", func() (cordis.Disposer, error) { return block, nil })
		if err != nil {
			return err
		}
		listener = h
		child, err = ctx.Apply("leaf", func(ctx *cordis.Context) error {
			_, err := ctx.Effect("socket", func() (cordis.Disposer, error) { return block, nil })
			return err
		})
		return err
	})
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}

	// The parent's cleanup starts first, so it is the earlier of the two in-flight
	// cleanups of an ancestor/descendant pair.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); listener.Dispose() }()
	awaitInFlight(t, w, "listener")
	go func() { defer wg.Done(); child.Dispose() }()
	awaitInFlight(t, w, "socket")

	var names []string
	for _, r := range w.Stuck() {
		names = append(names, r.Name())
	}
	want := `cleanup "listener" of group|cleanup "socket" of leaf`
	if got := strings.Join(names, "|"); got != want {
		t.Fatalf("Stuck() = %s, want %s", got, want)
	}

	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("no timer armed")
	}
	clk.Advance(time.Second)
	s.await(t, "first")
	s.await(t, "second")
	s.none(t, "for the enclosing anchor")
	got := s.stuckLines()
	slices.Sort(got)
	if want := []string{
		`cleanup "listener" of group has not returned for 1s`,
		`cleanup "socket" of leaf has not returned for 1s`,
	}; !slices.Equal(got, want) {
		t.Fatalf("reports = %q, want %q", got, want)
	}

	close(release)
	within(t, "cleanups", wg.Wait)
	within(t, "root dispose", root.Dispose)
}

// A wake with no cleanup due before the armed timer keeps that timer (one timer,
// DH-D-BOOT-8). Several starts observed before the watchdog handles the first
// nudge leave a second nudge pending; when it re-armed, the new timer was set from
// a time read before the test advanced the clock, so it fell due a limit late and
// the report never came.
//
//dsh:test DH-T-BOOT-19
func TestWatchdogKeepsTheArmedTimerOnAStaleWake(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Limit: time.Second, Stuck: s.onStuck})
	defer w.Close()
	root := quietRoot()

	w.Observe(Event{ID: 1, Fiber: root.Fiber(), Label: "socket"})
	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("no timer armed")
	}
	// The third send returns only once the watchdog has handled the first two.
	within(t, "stale wakes", func() {
		for range 3 {
			w.wake <- struct{}{}
		}
	})
	if n := clk.Waiters(); n != 1 {
		t.Fatalf("%d clock timers pending after stale wakes, want 1", n)
	}
	clk.Advance(time.Second)
	s.await(t, "at the limit")
	if got, want := s.stuckLines(), []string{`cleanup "socket" of root has not returned for 1s`}; !slices.Equal(got, want) {
		t.Fatalf("reports = %q, want %q", got, want)
	}
	within(t, "root dispose", root.Dispose)
}

// Overdue lists only the cleanups running for the limit or longer.
//
//dsh:test DH-T-BOOT-19
func TestWatchdogOverdueListsCleanupsPastTheLimit(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	w := New(Options{Clock: clk, Limit: time.Second})
	defer w.Close()
	f := apply(t, quietRoot(), "node", func(*cordis.Context) error { return nil })
	w.Observe(Event{ID: 1, Fiber: f, Label: "old"})
	clk.Advance(time.Second)
	w.Observe(Event{ID: 2, Fiber: f, Label: "new"})
	got := w.Overdue()
	if len(got) != 1 || got[0].Label != "old" || got[0].Running != time.Second {
		t.Fatalf("Overdue() = %+v, want only old at 1s", got)
	}
	if n := len(w.Stuck()); n != 2 {
		t.Fatalf("Stuck() has %d entries, want 2", n)
	}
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

// Two cleanups of one fiber with one label run at once: the end of the later one,
// returning first, leaves the earlier one in the table with its own start.
func TestWatchdogPairsAnEndWithItsStartByID(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	w := New(Options{Clock: clk, Limit: 5 * time.Second, Stuck: s.onStuck, Returned: s.onReturned})
	defer w.Close()
	root := quietRoot()

	w.Observe(Event{ID: 1, Fiber: root.Fiber(), Label: "conn"})
	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("no timer armed")
	}
	clk.Advance(5 * time.Second)
	s.await(t, "the first cleanup at the limit")
	w.Observe(Event{ID: 2, Fiber: root.Fiber(), Label: "conn"})
	clk.Advance(time.Second)
	w.Observe(Event{ID: 2, Fiber: root.Fiber(), Label: "conn", Done: true})
	s.none(t, "for the unreported second cleanup's return")

	stuck := w.Stuck()
	if len(stuck) != 1 || stuck[0].Running != 6*time.Second {
		t.Fatalf("Stuck() = %+v, want the first cleanup, running 6s", stuck)
	}
	w.Observe(Event{ID: 1, Fiber: root.Fiber(), Label: "conn", Done: true, Err: errors.New("reset")})
	s.await(t, "the first cleanup's return")
	s.mu.Lock()
	returned := s.returned
	s.mu.Unlock()
	if len(returned) != 1 || returned[0].String() != `cleanup "conn" of root returned after 6s: reset` {
		t.Fatalf("returned reports %v", returned)
	}
	within(t, "root dispose", root.Dispose)
}

// A cleanup reported stuck that returns after Close is not reported again, and
// Close waits for a callback already running.
func TestWatchdogReportsNothingOnceClosed(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	s := newSink()
	entered, unblock := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w := New(Options{Clock: clk, Limit: time.Second, Returned: s.onReturned, Stuck: func(r Report) {
		once.Do(func() { close(entered); <-unblock })
		s.onStuck(r)
	}})
	root := quietRoot()
	w.Observe(Event{ID: 7, Fiber: root.Fiber(), Label: "late"})
	if !clk.BlockUntil(1, wallBound) {
		t.Fatal("no timer armed")
	}
	clk.Advance(time.Second)
	<-entered
	closed := make(chan struct{})
	go func() { defer close(closed); w.Close() }()
	select {
	case <-closed:
		t.Fatal("Close returned while a callback was running")
	case <-time.After(20 * time.Millisecond):
	}
	close(unblock)
	s.await(t, "the running stuck report")
	within(t, "close", func() { <-closed })

	w.Observe(Event{ID: 7, Fiber: root.Fiber(), Label: "late", Done: true})
	s.none(t, "after Close")
	if stuck := w.Stuck(); len(stuck) != 0 {
		t.Fatalf("Stuck() after the end = %+v", stuck)
	}
	within(t, "root dispose", root.Dispose)
}

// Without an ID, two cleanups of one fiber with one label running at once on two
// goroutines stay apart: each end is paired with the start of its own goroutine.
func TestWatchdogPairsAnEndWithoutIDOnItsGoroutine(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	w := New(Options{Clock: clk, Limit: time.Hour})
	defer w.Close()
	root := quietRoot()

	w.Observe(Event{Fiber: root.Fiber(), Label: "ctx.Use()"})
	clk.Advance(time.Second)
	within(t, "a start and end on another goroutine", func() {
		w.Observe(Event{Fiber: root.Fiber(), Label: "ctx.Use()"})
		w.Observe(Event{Fiber: root.Fiber(), Label: "ctx.Use()", Done: true})
	})
	clk.Advance(time.Second)
	if stuck := w.Stuck(); len(stuck) != 1 || stuck[0].Running != 2*time.Second {
		t.Fatalf("Stuck() = %+v, want the first cleanup, running 2s", stuck)
	}
	w.Observe(Event{Fiber: root.Fiber(), Label: "ctx.Use()", Done: true})
	if stuck := w.Stuck(); len(stuck) != 0 {
		t.Fatalf("Stuck() after both ends = %+v", stuck)
	}
	within(t, "root dispose", root.Dispose)
}
