// Package watchdog names an effect cleanup that does not return (DH-D-BOOT-8, C148):
// "the harness hangs on exit" becomes "the cleanup `http listener` of entry `http`
// has not returned for 30 s". It keeps a table of in-flight cleanups, fed by the
// tree's cleanup observer (cordis.WithCleanupObserver, DH-D-CORDIS-10), and one
// timer. A cleanup still running after the limit is reported, and again each time
// its running time doubles; a reported cleanup that returns is reported once more.
// The watchdog only reads: it never cancels, skips or force-releases a cleanup, so
// the fiber stays unloading until the cleanup returns or the process ends.
package watchdog

import (
	"bytes"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// DefaultLimit is the running time after which a cleanup is first reported.
const DefaultLimit = 30 * time.Second

// Clock is the time the watchdog measures with; boot.Clock satisfies it, and the
// test kit's manual clock moves it without wall time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Event is one start (Done false) or end (Done true) of an effect cleanup, as the
// tree's cleanup observer (cordis.CleanupEvent) reports it. ID pairs an end with its
// start. With ID zero an end is paired with the latest start of the same fiber and
// label observed on the same goroutine: the tree reports both on the goroutine that
// runs the cleanup, and the cleanups of one goroutine nest.
type Event struct {
	ID    uint64
	Fiber *cordis.Fiber
	Label string
	Done  bool
	Err   error
}

// Report names one cleanup: its effect label, the fiber's component and, when the
// loader knows it, the entry id.
type Report struct {
	Entry     string
	Component string
	Label     string
	Started   time.Time
	// Running is how long the cleanup had been running when reported.
	Running time.Duration
	// Returned is set on the report of a reported cleanup that has returned, with
	// the cleanup's error in Err.
	Returned bool
	Err      error
}

// Name is `cleanup "<label>" of entry <id> (<component>)`, or without an entry
// `cleanup "<label>" of <component>`.
func (r Report) Name() string {
	if r.Entry != "" {
		return fmt.Sprintf("cleanup %q of entry %s (%s)", r.Label, r.Entry, r.Component)
	}
	return fmt.Sprintf("cleanup %q of %s", r.Label, r.Component)
}

func (r Report) String() string {
	running := r.Running.Round(time.Millisecond)
	switch {
	case !r.Returned:
		return fmt.Sprintf("%s has not returned for %s", r.Name(), running)
	case r.Err != nil:
		return fmt.Sprintf("%s returned after %s: %v", r.Name(), running, r.Err)
	}
	return fmt.Sprintf("%s returned after %s", r.Name(), running)
}

// Options configure a watchdog. Every callback is called outside the watchdog's lock,
// must return quickly and must not call Close.
type Options struct {
	// Clock measures running time; nil is wall time.
	Clock Clock
	// Limit is the running time of the first report; zero or less is DefaultLimit.
	Limit time.Duration
	// EntryOf returns the loader entry id of a fiber, "" for none (the loader's
	// fiber-to-entry lookup); nil names components only.
	EntryOf func(*cordis.Fiber) string
	// Stuck receives each report of a cleanup still running; nil drops them.
	Stuck func(Report)
	// Returned receives the report of a reported cleanup that has returned; nil
	// drops it.
	Returned func(Report)
}

// Watchdog is the table of in-flight cleanups and its timer. Observe is its only
// input; Close stops the timer.
type Watchdog struct {
	o Options

	mu       sync.Mutex
	inflight []*cleanup
	armed    time.Time // due time of the armed timer; zero when none is armed
	closed   bool

	// deliver is held for reading while a callback runs and for writing by Close, so
	// no callback runs once Close has returned; silenced is set under it by Close.
	deliver  sync.RWMutex
	silenced bool

	wake chan struct{}
	stop chan struct{}
	done chan struct{}
}

// cleanup is one in-flight cleanup: an effect of a fiber whose start was observed
// and whose end was not yet.
type cleanup struct {
	id        uint64
	goroutine uint64 // observing goroutine, for an event without ID
	fiber     *cordis.Fiber
	label     string
	started   time.Time
	due       time.Time // next report
	reported  bool
}

// New returns a running watchdog.
func New(o Options) *Watchdog {
	if o.Clock == nil {
		o.Clock = wallClock{}
	}
	if o.Limit <= 0 {
		o.Limit = DefaultLimit
	}
	w := &Watchdog{o: o, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go w.run()
	return w
}

// Observe records one cleanup event: a start enters the table, an end leaves it.
// It only records a time, so it never holds back the cleanup it is told about.
func (w *Watchdog) Observe(e Event) {
	if e.Fiber == nil {
		return
	}
	var g uint64
	if e.ID == 0 {
		g = goroutineID()
	}
	if !e.Done {
		now := w.o.Clock.Now()
		c := &cleanup{id: e.ID, goroutine: g, fiber: e.Fiber, label: e.Label, started: now, due: now.Add(w.o.Limit)}
		w.mu.Lock()
		w.inflight = append(w.inflight, c)
		nudge := !w.closed && (w.armed.IsZero() || c.due.Before(w.armed))
		w.mu.Unlock()
		if nudge {
			select {
			case w.wake <- struct{}{}:
			default:
			}
		}
		return
	}
	w.mu.Lock()
	var i int
	if e.ID != 0 {
		i = slices.IndexFunc(w.inflight, func(c *cleanup) bool { return c.id == e.ID })
	} else {
		i = lastIndex(w.inflight, func(c *cleanup) bool {
			return c.id == 0 && c.goroutine == g && c.fiber == e.Fiber && c.label == e.Label
		})
	}
	if i < 0 {
		w.mu.Unlock()
		return
	}
	c := w.inflight[i]
	w.inflight = slices.Delete(w.inflight, i, i+1)
	w.mu.Unlock()
	if c.reported && w.o.Returned != nil {
		r := w.report(c, w.o.Clock.Now())
		r.Returned, r.Err = true, e.Err
		w.call(func() { w.o.Returned(r) })
	}
}

// ObserveCleanup is Observe for the tree's cleanup observer:
// cordis.WithCleanupObserver(w.ObserveCleanup).
func (w *Watchdog) ObserveCleanup(e cordis.CleanupEvent) {
	w.Observe(Event{ID: e.ID, Fiber: e.Fiber, Label: e.Label, Done: e.Done, Err: e.Err})
}

// call runs a callback unless Close has begun; Close waits for one running.
func (w *Watchdog) call(callback func()) {
	w.deliver.RLock()
	defer w.deliver.RUnlock()
	if !w.silenced {
		callback()
	}
}

// Stuck lists every cleanup still running, whatever its running time, oldest
// first. The anchor of a child being disposed, only waiting for a cleanup of a
// descendant fiber, is left out: the descendant's is named.
func (w *Watchdog) Stuck() []Report {
	now := w.o.Clock.Now()
	w.mu.Lock()
	leaves := w.leavesLocked()
	w.mu.Unlock()
	reports := make([]Report, 0, len(leaves))
	for _, c := range leaves {
		reports = append(reports, w.report(c, now))
	}
	return reports
}

// Overdue is Stuck without the cleanups running for less than the limit: what the
// configuration status lists while the harness runs.
func (w *Watchdog) Overdue() []Report {
	var overdue []Report
	for _, r := range w.Stuck() {
		if r.Running >= w.o.Limit {
			overdue = append(overdue, r)
		}
	}
	return overdue
}

// Close stops the timer and waits for it and for any callback running. Observe
// still records after Close, and Stuck still lists, but once Close has returned no
// callback is called any more.
func (w *Watchdog) Close() {
	w.deliver.Lock()
	w.silenced = true
	w.deliver.Unlock()
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		<-w.done
		return
	}
	w.closed = true
	w.mu.Unlock()
	close(w.stop)
	<-w.done
}

// run is the one timer: it sleeps until the earliest due report, fires the due
// ones and sleeps again. A wake arms a new timer only when a cleanup is due before
// the armed one, so a single clock timer is armed at a time: a wake with nothing
// earlier, such as a second nudge sent before the first was handled, keeps the
// armed timer. A timer kept after its cleanup ended fires with nothing due, and
// the next one is armed then.
func (w *Watchdog) run() {
	defer close(w.done)
	var fire <-chan time.Time // the armed timer, due at w.armed; nil when none is armed
	for {
		w.mu.Lock()
		next, ok := w.nextDueLocked()
		arm := ok && (fire == nil || next.Before(w.armed))
		if arm {
			w.armed = next
		}
		w.mu.Unlock()

		if arm {
			fire = w.o.Clock.After(max(next.Sub(w.o.Clock.Now()), 0))
		}
		select {
		case <-w.stop:
			return
		case <-w.wake:
		case <-fire:
			fire = nil
			w.fire()
		}
	}
}

func (w *Watchdog) nextDueLocked() (time.Time, bool) {
	var next time.Time
	for _, c := range w.inflight {
		if next.IsZero() || c.due.Before(next) {
			next = c.due
		}
	}
	return next, !next.IsZero()
}

// fire reports every due leaf cleanup and moves each due cleanup's next report to
// the time its running time has doubled. The timer that called it has fired, so
// none is armed until run arms the next.
func (w *Watchdog) fire() {
	now := w.o.Clock.Now()
	w.mu.Lock()
	w.armed = time.Time{}
	leaves := w.leavesLocked()
	var due []*cleanup
	for _, c := range w.inflight {
		if c.due.After(now) {
			continue
		}
		if slices.Contains(leaves, c) {
			c.reported = true
			due = append(due, c)
		}
		for !c.due.After(now) {
			c.due = c.started.Add(2 * c.due.Sub(c.started))
		}
	}
	w.mu.Unlock()
	if w.o.Stuck == nil {
		return
	}
	for _, c := range due {
		r := w.report(c, now)
		w.call(func() { w.o.Stuck(r) })
	}
}

// AnchorLabel is the label of the effect a parent fiber holds for each child
// (cordis's ctx.Use anchor); its cleanup disposes the child and waits for the
// child's own cleanups.
const AnchorLabel = "ctx.Use()"

// leavesLocked is the in-flight cleanups, oldest first, without the child anchors
// that enclose a later in-flight cleanup of a descendant fiber. Any other cleanup
// of an ancestor fiber runs independently and stays listed.
func (w *Watchdog) leavesLocked() []*cleanup {
	var leaves []*cleanup
	for i, c := range w.inflight {
		enclosing := c.label == AnchorLabel && slices.ContainsFunc(w.inflight[i+1:], func(later *cleanup) bool {
			return strictAncestor(c.fiber, later.fiber)
		})
		if !enclosing {
			leaves = append(leaves, c)
		}
	}
	return leaves
}

// strictAncestor reports whether a is an ancestor of f other than f itself.
func strictAncestor(a, f *cordis.Fiber) bool {
	for {
		parent := f.Parent()
		if parent == nil || parent.Fiber() == f {
			return false
		}
		f = parent.Fiber()
		if f == a {
			return true
		}
	}
}

func (w *Watchdog) report(c *cleanup, now time.Time) Report {
	r := Report{Component: c.fiber.Name(), Label: c.label, Started: c.started, Running: now.Sub(c.started)}
	if w.o.EntryOf != nil {
		r.Entry = w.o.EntryOf(c.fiber)
	}
	return r
}

func lastIndex(cs []*cleanup, match func(*cleanup) bool) int {
	for i := len(cs) - 1; i >= 0; i-- {
		if match(cs[i]) {
			return i
		}
	}
	return -1
}

// goroutineID is the id of the calling goroutine, from the first line of its stack
// ("goroutine 42 [running]:").
func goroutineID() uint64 {
	var buf [64]byte
	b := bytes.TrimPrefix(buf[:runtime.Stack(buf[:], false)], []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i >= 0 {
		b = b[:i]
	}
	id, _ := strconv.ParseUint(string(b), 10, 64)
	return id
}
