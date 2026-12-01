// Package local is the one provider of jobs.Registry (DH-D-JOBS-1): jobs live
// in the host process, each with one bounded ring, a two-phase model cursor,
// an optional deadline and a stop grace (DH-ADR-JOBS-2, DH-ADR-JOBS-4). Jobs
// end with the host (owner answer M4-C-10).
package local

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Config is local.Config with the defaults of jobs-schedule-goal-plan.md sec. 6.2.
type Config struct {
	MaxConcurrentJobsPerOwner int           `json:"maxConcurrentJobsPerOwner,omitempty"`
	RetainBytes               int           `json:"retainBytes,omitempty"`
	SettledRetainBytes        int           `json:"settledRetainBytes,omitempty"`
	MaxSettledPerOwner        int           `json:"maxSettledPerOwner,omitempty"`
	StopGrace                 time.Duration `json:"stopGrace,omitempty"`
	// InlineOutputBytes is the most output a job-finished notice carries.
	InlineOutputBytes int `json:"inlineOutputBytes,omitempty"`
	// CompletionDelivery is DeliveryWakeup ("", the default) or DeliveryQuiet.
	CompletionDelivery string `json:"completionDelivery,omitempty"`
	// MaxConsecutiveWakes is an owner's wake budget; nil is the default and 0,
	// which must be written, is unlimited.
	MaxConsecutiveWakes *int `json:"maxConsecutiveWakes,omitempty"`
	// WakeRefillInterval restores one wake.
	WakeRefillInterval time.Duration `json:"wakeRefillInterval,omitempty"`
}

// The defaults; recommended, not confirmed by the owner (sec. 10).
const (
	DefaultMaxConcurrentJobsPerOwner = 10
	DefaultRetainBytes               = 256 << 10
	DefaultSettledRetainBytes        = 16 << 10
	DefaultMaxSettledPerOwner        = 50
	DefaultStopGrace                 = 10 * time.Second
)

func (c Config) withDefaults() Config {
	or := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	or(&c.MaxConcurrentJobsPerOwner, DefaultMaxConcurrentJobsPerOwner)
	or(&c.RetainBytes, DefaultRetainBytes)
	or(&c.SettledRetainBytes, DefaultSettledRetainBytes)
	or(&c.InlineOutputBytes, DefaultInlineOutputBytes)
	or(&c.MaxSettledPerOwner, DefaultMaxSettledPerOwner)
	if c.StopGrace <= 0 {
		c.StopGrace = DefaultStopGrace
	}
	if c.WakeRefillInterval <= 0 {
		c.WakeRefillInterval = DefaultWakeRefillInterval
	}
	if c.CompletionDelivery == "" {
		c.CompletionDelivery = DeliveryWakeup
	}
	if c.MaxConsecutiveWakes == nil || *c.MaxConsecutiveWakes < 0 {
		c.MaxConsecutiveWakes = new(int)
		*c.MaxConsecutiveWakes = DefaultMaxConsecutiveWakes
	}
	c.SettledRetainBytes = min(c.SettledRetainBytes, c.RetainBytes)
	return c
}

// Clock is the registry's time: its now and its timers.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// Agents resolves an owner; agent.Registry is one.
type Agents interface {
	Resolve(r agent.Ref) (agent.Agent, error)
}

// Option configures New.
type Option func(*Registry)

// WithConfig sets the caps.
func WithConfig(c Config) Option { return func(r *Registry) { r.cfg = c.withDefaults() } }

// WithClock replaces the wall clock, for tests in virtual time.
func WithClock(c Clock) Option { return func(r *Registry) { r.clock = c } }

// Registry is the in-process jobs.Registry.
type Registry struct {
	cfg      Config
	clock    Clock
	agents   Agents
	sessions Sessions

	mu          sync.Mutex
	closed      bool
	kinds       map[string]bool
	controllers map[*cordis.Context]int
	subs        map[*sub]struct{}
	jobs        map[jobs.ID]*job
	seq         uint64
	endSeq      uint64
	nt          noticeState

	// acquireHook, when set by a test, runs inside a job's effect acquisition.
	acquireHook func(*job)
	// publishHook, when set by a test, runs as a settled job starts publishing
	// its settlement and notice, outside the lock.
	publishHook func(*job)
}

type sub struct {
	f  jobs.Filter
	fn func(jobs.Event)
}

type job struct {
	r        *Registry
	spec     jobs.Spec
	id       jobs.ID
	seq      uint64
	endSeq   uint64 // settlement order, for pruning
	started  time.Time
	status   jobs.Status
	progress string
	ring     *ring
	cursor   int64
	spills   []string
	cause    jobs.Cause
	reason   string
	settled  *jobs.Settlement
	detached bool
	cancel   context.CancelCauseFunc
	done     chan struct{}
	// announced is closed once job/registered and the started event are out.
	announced chan struct{}
	timers    []func() bool
	effect    *cordis.EffectHandle
	// launched is set once the owner effect is acquired; disposedEarly when
	// its cleanup ran before that.
	launched      bool
	disposedEarly bool
	// waiters counts live Waits; ownerKilled: the owner's agent killed it.
	waiters     int
	ownerKilled bool
	// noticeOwed: the log refused job/settled with its notice (endJournal).
	noticeOwed bool
	// published: endJournal has returned, so the notice no longer reads the
	// record. told: the settled event's subscribers have returned too, so
	// nothing of the settlement reads the record and retention may forget it.
	// forget: Remove ran before told; the record goes once told.
	published bool
	told      bool
	forget    bool
}

var _ jobs.Registry = (*Registry)(nil)

// New is a registry whose owners are resolved through agents.
func New(agents Agents, opts ...Option) *Registry {
	r := &Registry{cfg: Config{}.withDefaults(), clock: realClock{}, agents: agents,
		kinds: map[string]bool{}, controllers: map[*cordis.Context]int{}, subs: map[*sub]struct{}{}, jobs: map[jobs.ID]*job{},
		nt: noticeState{tokens: map[string]jobs.Token{}, hooked: map[*agent.Inbox]func(){}, wakes: map[*agent.Inbox]*bucket{}}}
	for _, o := range opts {
		o(r)
	}
	return r
}

// RegisterKind registers a producer kind as an effect of owner.
func (r *Registry) RegisterKind(owner *cordis.Context, kind string) (*cordis.EffectHandle, error) {
	if kind == "" || strings.ContainsAny(kind, " \t\n") {
		return nil, jobs.Errorf(jobs.CodeInvalid, "kind %q", kind)
	}
	return owner.Effect("jobs.kind "+kind, func() (cordis.Disposer, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.kinds[kind] {
			return nil, jobs.Errorf(jobs.CodeKindTaken, "kind %q is registered", kind)
		}
		r.kinds[kind] = true
		return func() error { r.mu.Lock(); delete(r.kinds, kind); r.mu.Unlock(); return nil }, nil
	})
}

// AttachController attaches a controller at owner: it serves every agent whose
// scope is within owner's fiber or encloses owner's scope (admission.go).
func (r *Registry) AttachController(owner *cordis.Context, name string) (*cordis.EffectHandle, error) {
	return owner.Effect("jobs.controller "+name, func() (cordis.Disposer, error) {
		r.mu.Lock()
		r.controllers[owner]++
		r.mu.Unlock()
		return func() error {
			r.mu.Lock()
			if r.controllers[owner]--; r.controllers[owner] <= 0 {
				delete(r.controllers, owner)
			}
			r.mu.Unlock()
			return nil
		}, nil
	})
}

// Subscribe calls fn for every event f admits until the effect is disposed.
func (r *Registry) Subscribe(owner *cordis.Context, f jobs.Filter, fn func(jobs.Event)) (*cordis.EffectHandle, error) {
	s := &sub{f: f, fn: fn}
	return owner.Effect("jobs.subscribe", func() (cordis.Disposer, error) {
		r.mu.Lock()
		r.subs[s] = struct{}{}
		r.mu.Unlock()
		return func() error { r.mu.Lock(); delete(r.subs, s); r.mu.Unlock(); return nil }, nil
	})
}

func (r *Registry) emit(k jobs.EventKind, v jobs.View) { r.emitEvent(jobs.Event{Kind: k, View: v}) }

func (r *Registry) emitEvent(ev jobs.Event) {
	v := ev.View
	r.mu.Lock()
	var fns []func(jobs.Event)
	for s := range r.subs {
		if (s.f.Owner == "" || s.f.Owner == v.Owner.Session) && (s.f.Kind == "" || s.f.Kind == v.Kind) {
			fns = append(fns, s.fn)
		}
	}
	r.mu.Unlock()
	for _, fn := range fns {
		fn(ev)
	}
}

func mintID(kind string) jobs.ID {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return jobs.ID(kind + "-" + hex.EncodeToString(b[:]))
}

// Start admits s (admission.go), registers it as an effect of its owner's
// scope, appends job/registered, tells subscribers it started, and only then
// runs it on a goroutine the registry owns.
func (r *Registry) Start(_ context.Context, s jobs.Spec) (jobs.ID, error) {
	a, err := r.admit(s)
	if err != nil {
		return "", err
	}
	j, ctx := r.reserve(s)
	if j == nil {
		if err := r.refusal(s); err != nil {
			return "", err
		}
		return "", jobs.Errorf(jobs.CodeCapacity, "%s is at the cap", s.Owner.Session)
	}
	if err := r.launch(ctx, a, j); err != nil {
		return "", err
	}
	return j.id, nil
}

// launch ties a reserved job to its owner's scope, announces it, and runs it.
// A stop that reached the job after reserve already cancelled ctx, so Run
// returns at once and the job settles with that stop's cause.
func (r *Registry) launch(ctx context.Context, a agent.Agent, j *job) error {
	s := j.spec
	h, err := a.Scope().Effect("job "+string(j.id), func() (cordis.Disposer, error) {
		if r.acquireHook != nil {
			r.acquireHook(j)
		}
		return func() error {
			r.stop(j, jobs.CauseTeardown, "")
			// A scope disposed during the acquisition runs this cleanup on
			// the acquisition's own stack, before launch can run the job:
			// waiting there would never return, so leave it to launch.
			r.mu.Lock()
			if !j.launched {
				j.disposedEarly = true
				r.mu.Unlock()
				return nil
			}
			r.mu.Unlock()
			<-j.done
			return nil
		}, nil
	})
	if err != nil {
		r.discard(j)
		return jobs.Errorf(jobs.CodeOwnerInactive, "owner %s: %v", s.Owner, err)
	}
	r.mu.Lock()
	j.launched = true
	early := j.disposedEarly
	j.effect = h
	v := j.viewLocked()
	r.mu.Unlock()
	if early {
		r.discard(j)
		return jobs.Errorf(jobs.CodeOwnerInactive, "owner %s: scope closed while the job was starting", s.Owner)
	}
	r.journalRegistered(j)
	r.emit(jobs.EventStarted, v)
	close(j.announced)
	go r.run(ctx, j)
	return nil
}

// reserve inserts the record when the owner has a free slot; nil when not.
// The record is stoppable from the moment it is visible: its context, cancel
// and deadline exist before anyone can reach it.
func (r *Registry) reserve(s jobs.Spec) (*job, context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.liveLocked(s) >= r.cfg.MaxConcurrentJobsPerOwner {
		return nil, nil
	}
	r.seq++
	ctx, cancel := context.WithCancelCause(context.Background())
	j := &job{r: r, spec: s, id: mintID(s.Kind), seq: r.seq, started: r.clock.Now(), status: jobs.StatusRunning,
		ring: newRing(r.cfg.RetainBytes), cancel: cancel, done: make(chan struct{}), announced: make(chan struct{})}
	if s.Deadline > 0 {
		j.timers = append(j.timers, r.clock.AfterFunc(s.Deadline, func() { r.stop(j, jobs.CauseDeadline, "deadline") }))
	}
	r.jobs[j.id] = j
	return j, ctx
}

// discard undoes a reservation whose owner scope refused the job: no record,
// no event, no goroutine; anyone already waiting on it is released.
func (r *Registry) discard(j *job) {
	r.mu.Lock()
	j.settled = &jobs.Settlement{Status: jobs.StatusFailed, Detail: "owner inactive", At: r.clock.Now()}
	j.status = jobs.StatusFailed
	for _, stop := range j.timers {
		stop()
	}
	j.timers = nil
	delete(r.jobs, j.id)
	r.mu.Unlock()
	j.cancel(errors.New("discarded"))
	close(j.announced)
	close(j.done)
}

// liveLocked counts the owner's jobs that hold an admission slot: the running
// ones, the settled ones still publishing or telling subscribers, and the
// settled ones whose settlement and notice the log refused. A record leaves
// admission only as it becomes a retention candidate, so an owner holds at
// most MaxConcurrentJobsPerOwner + MaxSettledPerOwner records.
func (r *Registry) liveLocked(s jobs.Spec) int {
	n := 0
	for _, j := range r.jobs {
		if j.spec.Owner.Session == s.Owner.Session && (!j.told || j.noticeOwed) {
			n++
		}
	}
	return n
}

func (r *Registry) run(ctx context.Context, j *job) {
	out := func() (out jobs.Outcome) {
		defer func() {
			if p := recover(); p != nil {
				out = jobs.Outcome{Status: jobs.StatusFailed, Detail: fmt.Sprintf("panic: %v", p)}
			}
		}()
		return j.spec.Run(ctx, handle{j})
	}()
	r.settle(j, out, true)
}

// stop cancels j with cause and marks it stopping; it settles when Run
// returns or, failing that, after StopGrace.
func (r *Registry) stop(j *job, cause jobs.Cause, reason string) {
	r.mu.Lock()
	if j.status != jobs.StatusRunning {
		r.mu.Unlock()
		return
	}
	j.status, j.cause, j.reason = jobs.StatusStopping, cause, reason
	j.timers = append(j.timers, r.clock.AfterFunc(r.cfg.StopGrace, func() {
		r.settle(j, jobs.Outcome{Status: jobs.StatusFailed, Detail: "did not stop"}, false)
	}))
	cancel := j.cancel
	r.mu.Unlock()
	cancel(errors.New(string(cause)))
}

// settle records the first terminal outcome; a later one only clears the
// detached flag of a forced settlement. The order is the spec's: record, trim
// the ring, append job/settled, release waiters, notify subscribers. It waits
// for Start to have announced the job, so job/registered and the started
// event always precede the settlement.
func (r *Registry) settle(j *job, out jobs.Outcome, reported bool) {
	<-j.announced
	r.mu.Lock()
	if j.settled != nil {
		if reported {
			j.detached = false
		}
		r.mu.Unlock()
		return
	}
	st := jobs.StatusFailed
	switch {
	case j.cause != "" && reported:
		st = jobs.StatusKilled
	case out.Status == jobs.StatusCompleted:
		st = jobs.StatusCompleted
	}
	j.settled = &jobs.Settlement{Status: st, Cause: j.cause, Reason: j.reason, Detail: out.Detail,
		ExitCode: out.ExitCode, ProducerReported: reported, At: r.clock.Now()}
	j.status, j.detached = st, !reported
	j.ring.trim(r.cfg.SettledRetainBytes, j.cursor)
	for _, stop := range j.timers {
		stop()
	}
	j.timers = nil
	v := j.viewLocked()
	h := j.effect
	awaited, ownerKilled := j.waiters > 0, j.ownerKilled
	r.endSeq++
	j.endSeq = r.endSeq
	r.mu.Unlock()
	if r.publishHook != nil {
		r.publishHook(j)
	}
	// Retention forgets only told records: a notice cut from a record pruned
	// while it was being written (by this or another settlement) would be
	// lost, and a subscriber told of the settlement reads its output (ReadAt).
	r.endJournal(j, v, awaited, ownerKilled)
	r.mu.Lock()
	j.published = true
	r.mu.Unlock()
	close(j.done)
	if h != nil {
		go h.Dispose()
	}
	r.emitEvent(jobs.Event{Kind: jobs.EventSettled, View: v, Awaited: awaited, OwnerKilled: ownerKilled})
	r.mu.Lock()
	j.told = true
	if j.forget && r.jobs[j.id] == j {
		delete(r.jobs, j.id)
	}
	r.pruneLocked(j.spec.Owner.Session)
	r.mu.Unlock()
}

// pruneLocked keeps at most MaxSettledPerOwner told records of an owner,
// forgetting the earliest settled. A record still publishing or telling
// subscribers is not yet a candidate; one whose notice is owed is kept for
// the resume that writes it. Both count against admission instead
// (liveLocked), so they are bounded by MaxConcurrentJobsPerOwner.
func (r *Registry) pruneLocked(owner session.ID) {
	var settled []*job
	for _, j := range r.jobs {
		if j.told && !j.noticeOwed && j.spec.Owner.Session == owner {
			settled = append(settled, j)
		}
	}
	slices.SortFunc(settled, func(a, b *job) int { return cmp.Compare(a.endSeq, b.endSeq) })
	for len(settled) > r.cfg.MaxSettledPerOwner {
		delete(r.jobs, settled[0].id)
		settled = settled[1:]
	}
}

func (j *job) viewLocked() jobs.View {
	v := jobs.View{ID: j.id, Kind: j.spec.Kind, Label: j.spec.Label, Owner: j.spec.Owner, ToolCall: j.spec.ToolCall,
		Status: j.status, Started: j.started, Progress: j.progress, Written: j.ring.end,
		Unread: j.ring.end - j.cursor, Detached: j.detached}
	if j.settled != nil {
		s := *j.settled
		v.Settled = &s
	}
	return v
}

// lookup is the job id names when c may reach it.
func (r *Registry) lookupLocked(id jobs.ID, c jobs.Caller) (*job, error) {
	j, ok := r.jobs[id]
	if !ok {
		return nil, jobs.Errorf(jobs.CodeNotFound, "job %s", id)
	}
	if !c.Principal && c.Session != j.spec.Owner.Session {
		return nil, jobs.Errorf(jobs.CodeForeign, "job %s belongs to another session", id)
	}
	return j, nil
}

// List is c's jobs in start order.
func (r *Registry) List(c jobs.Caller) []jobs.View {
	r.mu.Lock()
	defer r.mu.Unlock()
	var js []*job
	for _, j := range r.jobs {
		if c.Principal || c.Session == j.spec.Owner.Session {
			js = append(js, j)
		}
	}
	slices.SortFunc(js, func(a, b *job) int { return int(a.seq - b.seq) })
	out := make([]jobs.View, len(js))
	for i, j := range js {
		out[i] = j.viewLocked()
	}
	return out
}

// Get is one job's view.
func (r *Registry) Get(id jobs.ID, c jobs.Caller) (jobs.View, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, err := r.lookupLocked(id, c)
	if err != nil {
		return jobs.View{}, err
	}
	return j.viewLocked(), nil
}

// Peek is the model's unread output from its cursor, at most the job's
// OutputLimit; it moves nothing. A range the ring dropped is reported as Gap.
func (r *Registry) Peek(id jobs.ID, c jobs.Caller) (jobs.Read, jobs.Token, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, err := r.lookupLocked(id, c)
	if err != nil {
		return jobs.Read{}, jobs.Token{}, err
	}
	limit := j.spec.OutputLimit
	if limit <= 0 || limit > r.cfg.RetainBytes {
		limit = r.cfg.RetainBytes
	}
	text, at, _ := j.ring.read(j.cursor, limit)
	to := at + int64(len(text))
	return jobs.Read{From: at, To: to, Text: text, Gap: at - j.cursor, Status: j.status},
		jobs.Token{ID: id, From: j.cursor, To: to}, nil
}

// Commit advances the model cursor to what one Peek returned; a token whose
// start is no longer the cursor is stale.
func (r *Registry) Commit(id jobs.ID, t jobs.Token) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	if !ok || t.ID != id {
		return jobs.Errorf(jobs.CodeNotFound, "job %s", id)
	}
	if t.From != j.cursor || t.To < t.From || t.To > j.ring.end {
		return jobs.Errorf(jobs.CodeStaleToken, "job %s: cursor is at %d, token from %d", id, j.cursor, t.From)
	}
	j.cursor = t.To
	return nil
}

// ReadAt is an observer read from offset from; it never moves the cursor.
func (r *Registry) ReadAt(id jobs.ID, from int64, c jobs.Caller) (jobs.OutputRead, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, err := r.lookupLocked(id, c)
	if err != nil {
		return jobs.OutputRead{}, err
	}
	text, at, lossy := j.ring.read(max(from, 0), 0)
	return jobs.OutputRead{From: at, To: at + int64(len(text)), Text: text, Lossy: lossy,
		Spills: slices.Clone(j.spills), Status: j.status}, nil
}

// Kill asks a job to stop; it settles when its work has stopped.
func (r *Registry) Kill(id jobs.ID, c jobs.Caller, reason string) (jobs.KillResult, error) {
	r.mu.Lock()
	j, err := r.lookupLocked(id, c)
	already := err == nil && j.settled != nil
	if err == nil && j.status == jobs.StatusRunning && !c.Principal {
		j.ownerKilled = true
	}
	r.mu.Unlock()
	if err != nil {
		return jobs.KillResult{}, err
	}
	r.stop(j, jobs.CauseKilled, reason)
	r.mu.Lock()
	defer r.mu.Unlock()
	return jobs.KillResult{View: j.viewLocked(), AlreadySettled: already}, nil
}

// Remove forgets a settled job once its settlement and notice are published;
// while the settled event's subscribers still run it is forgotten as they
// return.
func (r *Registry) Remove(id jobs.ID, c jobs.Caller) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, err := r.lookupLocked(id, c)
	if err != nil {
		return err
	}
	if j.settled == nil || !j.published {
		return jobs.Errorf(jobs.CodeNotSettled, "job %s is %s", id, j.status)
	}
	if !j.told {
		j.forget = true
		return nil
	}
	delete(r.jobs, id)
	return nil
}

// Wait returns once the job settled, or with ctx's error. Waiters are released
// before subscribers are told, and the job keeps its admission slot until they
// return (liveLocked).
func (r *Registry) Wait(ctx context.Context, id jobs.ID, c jobs.Caller) (jobs.View, error) {
	r.mu.Lock()
	j, err := r.lookupLocked(id, c)
	if err == nil {
		j.waiters++
	}
	r.mu.Unlock()
	if err != nil {
		return jobs.View{}, err
	}
	select {
	case <-j.done:
		err = nil
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	j.waiters--
	return j.viewLocked(), err
}

// Close refuses new jobs and stops every live one with cause teardown,
// returning once each has settled.
func (r *Registry) Close() {
	r.mu.Lock()
	r.closed = true
	var live []*job
	for _, j := range r.jobs {
		if j.settled == nil {
			live = append(live, j)
		}
	}
	r.mu.Unlock()
	for _, j := range live {
		r.stop(j, jobs.CauseTeardown, "")
	}
	for _, j := range live {
		<-j.done
	}
	r.unhook()
}

// handle is a producer's write side.
type handle struct{ j *job }

func (h handle) ID() jobs.ID { return h.j.id }

func (h handle) Append(_ jobs.Channel, p []byte) {
	h.j.r.mu.Lock()
	if h.j.settled == nil {
		h.j.ring.append(p)
	}
	h.j.r.mu.Unlock()
}

func (h handle) Progress(line string) {
	h.j.r.mu.Lock()
	h.j.progress = line
	h.j.r.mu.Unlock()
}

func (h handle) Spill(ref string) {
	h.j.r.mu.Lock()
	h.j.spills = append(h.j.spills, ref)
	h.j.r.mu.Unlock()
}
