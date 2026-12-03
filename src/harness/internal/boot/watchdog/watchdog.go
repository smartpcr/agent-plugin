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
	"fmt"
	"slices"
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

// Event is one start (Done false) or end (Done true) of an effect cleanup. Its
// fields are those of cordis.CleanupEvent, in the same order, so the tree's
// observer converts one with Event(e).
type Event struct {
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

// Options configure a watchdog. Every callback is called outside the watchdog's lock
// and must return quickly.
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

	wake chan struct{}
	stop chan struct{}
	done chan struct{}
}

// cleanup is one in-flight cleanup: an effect of a fiber whose start was observed
// and whose end was not yet.
type cleanup struct {
	fiber    *cordis.Fiber
	label    string
	started  time.Time
	due      time.Time // next report
	reported bool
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
	if !e.Done {
		now := w.o.Clock.Now()
		c := &cleanup{fiber: e.Fiber, label: e.Label, started: now, due: now.Add(w.o.Limit)}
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
	i := slices.IndexFunc(w.inflight, func(c *cleanup) bool { return c.fiber == e.Fiber && c.label == e.Label })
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
		w.o.Returned(r)
	}
}

// Stuck lists every cleanup still running, whatever its running time, oldest
// first. A cleanup that is only waiting for one of a descendant fiber's cleanups
// (the anchor of a child being disposed) is left out: the descendant's is named.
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

// Close stops the timer and waits for it. Observe still records after Close, and
// Stuck still lists, but nothing is reported any more.
func (w *Watchdog) Close() {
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
// ones and sleeps again. A new cleanup wakes it only when it is due before the
// armed time, so with one limit a single clock timer is armed at a time.
func (w *Watchdog) run() {
	defer close(w.done)
	for {
		w.mu.Lock()
		next, ok := w.nextDueLocked()
		w.armed = next
		w.mu.Unlock()

		var fire <-chan time.Time
		if ok {
			fire = w.o.Clock.After(max(next.Sub(w.o.Clock.Now()), 0))
		}
		select {
		case <-w.stop:
			return
		case <-w.wake:
		case <-fire:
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
// the time its running time has doubled.
func (w *Watchdog) fire() {
	now := w.o.Clock.Now()
	w.mu.Lock()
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
		w.o.Stuck(w.report(c, now))
	}
}

// leavesLocked is the in-flight cleanups, oldest first, without those whose fiber
// is a strict ancestor of the fiber of a later in-flight cleanup.
func (w *Watchdog) leavesLocked() []*cleanup {
	var leaves []*cleanup
	for i, c := range w.inflight {
		enclosing := slices.ContainsFunc(w.inflight[i+1:], func(later *cleanup) bool {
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
