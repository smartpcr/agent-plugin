package update

import (
	"context"
	"math/rand/v2"
	"runtime"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
)

// Dial opens the feed for one check. manual is true for "check now", which
// runs whatever the off-switch says (DH-ADR-27); an automatic check dials only
// under the sharing gate's update-check permit. release ends the client.
type Dial func(ctx context.Context, manual bool) (src Source, release func(), err error)

// Clock is the time source of the schedule; boot.Clock and testkit/clock's
// Manual satisfy it.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// The automatic schedule (DH-LIB-ELECTRONUPDATER-R2): once shortly after
// start, then at most daily with jitter; a failure is retried after a delay
// that doubles from FirstRetry up to Interval.
const (
	StartDelay = time.Minute
	Interval   = 24 * time.Hour
	Jitter     = 2 * time.Hour
	FirstRetry = 15 * time.Minute
)

// Checker runs checks and holds the latest Status. Its zero value is not
// usable; fill the fields before the first Check.
type Checker struct {
	Dial     Dial
	Verifier Verifier
	// Running is the version of this process; Image its program file.
	Running string
	Image   *Image
	// Draw is this installation's stable rollout number, 0 to 99: an automatic
	// check notifies only when Draw is below the manifest's rollout.
	Draw int
	// GOOS and GOARCH default to the running platform.
	GOOS, GOARCH string
	Now          func() time.Time
	// Automatic reports whether the automatic schedule may send now; nil is off.
	Automatic func() bool
	// Baseline is why Image could not be recorded at start; while set,
	// RestartPending cannot be known and Status says so.
	Baseline error

	mu       sync.Mutex
	status   Status
	inflight *flight
	changed  chan struct{}
	// gen counts the checks that wrote status; a manual caller that joined an
	// automatic check rewrites status only while gen is still that check's.
	gen uint64
	// joined runs in a manual joiner after its check ended (tests only).
	joined func()
}

// flight is one check that every caller arriving while it runs joins. It owns
// its context: bounded by CheckTimeout, and cancelled when every waiter has
// left, so a stalled feed never outlives the callers that asked for it.
type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	// manual is the starter's: it chose the permit the fetch ran under.
	manual bool
	// status is the fetched result before rollout eligibility; outside says
	// the release is outside this installation's staged rollout, which only an
	// automatic caller is held to.
	status  Status
	outside bool
	err     error
	// gen is the Checker's generation this check wrote; 0 when it wrote none.
	gen uint64
}

// CheckTimeout bounds one check: a feed that stalls longer is a failed check.
const CheckTimeout = 2 * time.Minute

// Status is the latest result with RestartPending read now.
func (c *Checker) Status() Status {
	c.mu.Lock()
	s := c.status
	c.mu.Unlock()
	if s.Result == "" {
		s.Result = ResultNone
	}
	return c.live(s)
}

// live adds what is read now rather than at the check: the running version,
// restart pending, whether the schedule is on and the baseline's state.
func (c *Checker) live(s Status) Status {
	s.Running = c.Running
	s.RestartPending = c.Image.Changed()
	s.Automatic = c.Automatic != nil && c.Automatic()
	if c.Baseline != nil {
		s.Baseline = c.Baseline.Error()
	}
	return s
}

// eligible is s as a caller sees it: an automatic caller is held to the staged
// rollout, a manual one ("check now") is not (DH-ADR-ELECTRONUPDATER-4).
func eligible(s Status, outside, manual bool) Status {
	if outside && !manual {
		s.Result, s.Available, s.Detail = ResultCurrent, "", "outside the staged rollout"
	}
	return s
}

// Notify closes and replaces Changed: what a status reader shows changed
// without a check, such as the program file being replaced.
func (c *Checker) Notify() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed != nil {
		close(c.changed)
	}
	c.changed = make(chan struct{})
}

// Changed is closed and replaced each time a check ends or Notify is called.
func (c *Checker) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}

// Check runs a manual check now ("check now"), or joins the check in flight.
func (c *Checker) Check(ctx context.Context) (Status, error) { return c.run(ctx, true) }

func (c *Checker) run(ctx context.Context, manual bool) (Status, error) {
	c.mu.Lock()
	f := c.inflight
	if f == nil {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CheckTimeout)
		f = &flight{done: make(chan struct{}), cancel: cancel, manual: manual}
		c.inflight = f
		go c.fly(fctx, f, manual)
	}
	f.waiters++
	c.mu.Unlock()
	select {
	case <-f.done:
		s := eligible(f.status, f.outside, manual)
		if manual && f.outside && !f.manual && f.err == nil {
			// A manual caller that joined an automatic check sees the release
			// the rollout held back; the page shows what it was told, unless a
			// later check has written since.
			if c.joined != nil {
				c.joined()
			}
			c.mu.Lock()
			if f.gen != 0 && c.gen == f.gen {
				c.status = s
			}
			c.mu.Unlock()
			c.Notify()
		}
		return c.live(s), f.err
	case <-ctx.Done():
		c.mu.Lock()
		if f.waiters--; f.waiters == 0 {
			// Nobody waits for this check any more: end it, and let the next
			// caller start a fresh one rather than join a stalled one.
			f.cancel()
			if c.inflight == f {
				c.inflight = nil
			}
		}
		c.mu.Unlock()
		return c.Status(), ctx.Err()
	}
}

// fly runs f and settles it with its own result: the status and error its
// callers receive are always from the same check.
func (c *Checker) fly(ctx context.Context, f *flight, manual bool) {
	defer f.cancel()
	s, outside, err := c.once(ctx, manual)
	s.Running = c.Running
	s.RestartPending = c.Image.Changed()
	c.mu.Lock()
	f.status, f.outside, f.err = s, outside, err
	if c.inflight == f {
		c.status = eligible(s, outside, manual)
		c.gen++
		f.gen = c.gen
		c.inflight = nil
		if c.changed != nil {
			close(c.changed)
		}
		c.changed = make(chan struct{})
	}
	c.mu.Unlock()
	close(f.done)
}

// once fetches and verifies the manifest; outside reports a release this
// installation's rollout draw does not reach, for each caller to judge.
func (c *Checker) once(ctx context.Context, manual bool) (_ Status, outside bool, _ error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	s := Status{Result: ResultFailed, CheckedAt: now()}
	src, release, err := c.Dial(ctx, manual)
	if err != nil {
		s, err = refuse(s, err)
		return s, false, err
	}
	defer release()
	m, err := src.Manifest(ctx, c.Verifier)
	if err != nil {
		s, err = refuse(s, err)
		return s, false, err
	}
	s.Channel = m.Channel
	if m.MinimumVersion != "" {
		cur, _ := version.Parse(c.Running)
		if min, err := version.Parse(m.MinimumVersion); err == nil && cur.Compare(min) < 0 {
			s.Required = true
		}
	}
	goos, goarch := c.GOOS, c.GOARCH
	if goos == "" {
		goos, goarch = runtime.GOOS, runtime.GOARCH
	}
	s.Result = ResultCurrent
	if err := m.Newer(c.Running); err != nil {
		return note(s, err), false, nil
	}
	if _, err := m.For(goos, goarch); err != nil {
		return note(s, err), false, nil
	}
	s.Result, s.Available = ResultAvailable, m.Version
	return s, m.Rollout != nil && c.Draw >= *m.Rollout, nil
}

func note(s Status, err error) Status {
	s.Reason, s.Detail = string(herr.Kind(err)), err.Error()
	return s
}

// refuse records a failed check; a manifest that fails verification is
// "refused" and never notifies.
func refuse(s Status, err error) (Status, error) {
	s = note(s, err)
	switch herr.Kind(err) {
	case ReasonSignature, ReasonManifest:
		s.Result = ResultRefused
	case ReasonNoSource:
		s.Result = ResultNone
	}
	return s, err
}

// Run is the automatic schedule: a check StartDelay after it starts, then one
// per Interval plus up to Jitter; a failed check is retried after a delay that
// doubles from FirstRetry, capped at Interval. Every check is automatic, so a
// Dial that refuses (the gate closed) is a failure like any other. Run returns
// when ctx ends.
func (c *Checker) Run(ctx context.Context, clk Clock) {
	wait, retry := StartDelay, FirstRetry
	for {
		select {
		case <-ctx.Done():
			return
		case <-clk.After(wait):
		}
		s, _ := c.run(ctx, false)
		if ctx.Err() != nil {
			return
		}
		if s.Result != ResultFailed {
			wait, retry = Interval+jitter(), FirstRetry
			continue
		}
		wait = retry
		retry = min(retry*2, Interval)
	}
}

var jitter = func() time.Duration { return time.Duration(rand.Int64N(int64(Jitter))) }
