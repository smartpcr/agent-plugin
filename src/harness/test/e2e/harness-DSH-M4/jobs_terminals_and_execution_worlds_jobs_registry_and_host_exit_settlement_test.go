//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	// The event types dsh declares, so the reader of its session log knows them.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// jrhOuterT is the suite's *testing.T: temp homes and the dsh build live in it.
var jrhOuterT *testing.T

// jrhBin is ./cmd/dsh of this checkout built with the testhook tag, which adds
// the tools testkit_job and testkit_sleep (boot/builtin/testhook.go).
var jrhBin string

const (
	jrhJobStarted   = "testkit_job: started"
	jrhSleepRunning = "testkit_sleep: running"
)

var jrhRunLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

// jrhClock is virtual time: timers fire only on Advance.
type jrhClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*jrhTimer
}

type jrhTimer struct {
	at   time.Time
	f    func()
	dead bool
}

func (c *jrhClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *jrhClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &jrhTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.dead
		t.dead = true
		return was
	}
}

// jrhAgent is an agent over a real session and a real inbox; in the notice
// scenario the real driver runs its turns on that inbox.
type jrhAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
	in  *agent.Inbox
	drv *driver.Driver
}

func (a *jrhAgent) Inbox() *agent.Inbox          { return a.in }
func (a *jrhAgent) Ref() agent.Ref               { return a.ref }
func (a *jrhAgent) Session() session.ReadSession { return a.h }
func (a *jrhAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *jrhAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *jrhAgent) Status() agent.Status {
	if a.drv != nil {
		return a.drv.Status()
	}
	return agent.StatusIdle
}
func (a *jrhAgent) State() agent.State { return agent.StateLive }
func (a *jrhAgent) Close(ctx context.Context) error {
	if a.drv != nil {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = a.drv.Close(c)
		cancel()
	}
	_ = a.sc.Close()
	return a.h.Close(ctx)
}

// jrhTB is a testing.TB for one scenario: the model kit's cleanups run when the
// scenario ends and its errors (an unscripted request: a second turn) fail it.
type jrhTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *jrhTB) Helper() {}
func (t *jrhTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}
func (t *jrhTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}
func (t *jrhTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }
func (t *jrhTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(fmt.Sprintf(format, args...))
}
func (t *jrhTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }
func (t *jrhTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// dispose runs the cleanups last first and reports the errors recorded.
func (t *jrhTB) dispose() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		cs[i]()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) > 0 {
		return errors.New(strings.Join(t.errs, "; "))
	}
	return nil
}

// jrhRoute is the scripted model route the notice scenario's driver calls.
const jrhRoute vocab.RouteID = "r/jrh"

// jrhRetainSlack is what the live heap may grow beyond the ring's bound while a
// job writes: one 4 KiB chunk in flight past the 64 KiB window, ~16 chunk
// headers, allocator size-class rounding and runtime noise, not output.
// Measured growth beyond 64 KiB was 5.5-22.6 KiB; a leak of even half a ring
// (32 KiB) more output than the window fails.
const jrhRetainSlack = 32 << 10

// jrhProc is a started dsh process.
type jrhProc struct {
	cmd    *exec.Cmd
	stderr *testkit.Buffer
	done   chan struct{}
}

// jrhState is one scenario's state.
type jrhState struct {
	ctx     context.Context
	cancel  context.CancelFunc
	cleanup []func()

	// In-process registry.
	root     *cordis.Context
	reg      *local.Registry
	clock    *jrhClock
	sessions session.Service
	agents   agent.Registry
	budget   int
	owner    agent.Ref
	handle   jobs.Handle
	jobID    jobs.ID
	agentH   agent.Handle

	// Ring scenario.
	maxHeld, total, seen, gaps int64
	gapped, repeat, stale      bool
	ringErr                    error
	heapBase, heapGrowth       uint64
	heapSamples                int

	// Notice scenario: a real driver per agent on a scripted model.
	drive    bool
	tb       *jrhTB
	droot    *cordis.Context
	svc      tools.Service
	prompter *prompt.Service
	tr       *fakemodel.Scripted
	drv      *driver.Driver
	claimMu  sync.Mutex
	claimed  []agent.InboxMessage

	// Host-exit scenario.
	home    string
	model   string
	proc    *jrhProc
	session string
}

func (s *jrhState) close() {
	for i := len(s.cleanup) - 1; i >= 0; i-- {
		s.cleanup[i]()
	}
	if s.cancel != nil {
		s.cancel()
	}
}

// --- shared in-process registry ------------------------------------------------

func (s *jrhState) newRegistry(opts ...local.Option) error {
	s.root = cordis.New()
	s.cleanup = append(s.cleanup, s.root.Dispose)
	s.clock = &jrhClock{now: time.Unix(1_700_000_000, 0)}
	s.sessions = session.NewService(s.root, memstore.New(), session.Config{})
	s.agents = agent.NewRegistry(s.root)
	tab := scope.NewTable(s.root)
	if _, err := s.agents.SetFactory(s.root, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		h, err := s.sessions.Create(s.ctx, owner, session.CreateOptions{Header: session.Header{ID: string(o.Session)}})
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, ref.String())
		if err != nil {
			return nil, err
		}
		in, err := agent.OpenInbox(s.ctx, h)
		if err != nil {
			return nil, err
		}
		a := &jrhAgent{ref: ref, h: h, sc: sc, in: in}
		if s.drive {
			if err := s.startDriver(a); err != nil {
				_ = sc.Close()
				_ = h.Close(s.ctx)
				return nil, err
			}
		}
		return a, nil
	})); err != nil {
		return err
	}
	s.reg = local.New(s.agents, append([]local.Option{local.WithClock(s.clock), local.WithSessions(s.sessions)}, opts...)...)
	s.cleanup = append(s.cleanup, s.reg.Close)
	if _, err := s.reg.RegisterKind(s.root, "shell"); err != nil {
		return err
	}
	if _, err := s.reg.AttachController(s.root, "e2e"); err != nil {
		return err
	}
	return nil
}

func (s *jrhState) newAgent(id string) error {
	h, err := s.agents.Create(s.root, agent.CreateOptions{Session: session.ID(id)})
	if err != nil {
		return err
	}
	s.agentH = h
	s.cleanup = append(s.cleanup, func() { _ = h.Dispose(context.Background()) })
	s.owner = h.Agent().Ref()
	return nil
}

// --- Scenario: Chunk ring stays bounded ----------------------------------------

func (s *jrhState) ringRegistry(kib int) error {
	s.budget = kib << 10
	return s.newRegistry(local.WithConfig(local.Config{RetainBytes: s.budget}))
}

func (s *jrhState) runningJob(id string) error {
	if err := s.newAgent(id); err != nil {
		return err
	}
	hc := make(chan jobs.Handle, 1)
	jid, err := s.reg.Start(s.ctx, jobs.Spec{Kind: "shell", Owner: s.owner,
		Run: func(ctx context.Context, h jobs.Handle) jobs.Outcome {
			hc <- h
			<-ctx.Done()
			return jobs.Outcome{Status: jobs.StatusFailed}
		}})
	if err != nil {
		return err
	}
	s.jobID = jid
	select {
	case s.handle = <-hc:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("the job never ran")
	}
}

func (s *jrhState) writeAndRead(mib, chunkKiB, everyKiB int) error {
	total, step := mib<<20, chunkKiB<<10
	every := (everyKiB << 10) / step
	c := jobs.AgentCaller(s.owner)
	chunk := []byte(strings.Repeat("x", step))
	var next int64
	read := func() error {
		rd, tok, err := s.reg.Peek(s.jobID, c)
		if err != nil {
			return err
		}
		if again, _, _ := s.reg.Peek(s.jobID, c); again.From != rd.From || again.To != rd.To {
			return fmt.Errorf("peek moved the cursor: %d-%d then %d-%d", rd.From, rd.To, again.From, again.To)
		}
		if rd.From < next {
			s.repeat = true
		}
		if rd.Gap != rd.From-next {
			return fmt.Errorf("gap marker %d, want %d (read from %d, last commit %d)", rd.Gap, rd.From-next, rd.From, next)
		}
		s.gapped = s.gapped || rd.Gap > 0
		if err := s.reg.Commit(s.jobID, tok); err != nil {
			return err
		}
		// A non-empty commit moved the cursor past the token's start; an empty
		// read's token stays valid by design.
		if rd.To > rd.From {
			if err := s.reg.Commit(s.jobID, tok); !errors.Is(err, jobs.ErrStaleToken) {
				return fmt.Errorf("second commit of one token: %v, want %s", err, jobs.CodeStaleToken)
			}
			s.stale = true
		}
		s.seen += int64(len(rd.Text))
		s.gaps += rd.Gap
		next = rd.To
		return nil
	}
	s.heapBase = jrhLiveHeap()
	sample := func() {
		s.heapSamples++
		if h := jrhLiveHeap(); h > s.heapBase {
			s.heapGrowth = max(s.heapGrowth, h-s.heapBase)
		}
	}
	for i := 0; i < total/step; i++ {
		s.handle.Append(jobs.Stdout, chunk)
		// The retained window, read by an observer, is everything the ring holds.
		held, err := func() (int, error) {
			or, err := s.reg.ReadAt(s.jobID, 0, c)
			return len(or.Text), err
		}()
		if err != nil {
			return err
		}
		s.maxHeld = max(s.maxHeld, int64(held))
		if i%every == every-1 {
			if err := read(); err != nil {
				return err
			}
			sample()
		}
	}
	s.total = int64(total)
	if err := read(); err != nil {
		return err
	}
	sample()
	return nil
}

// jrhLiveHeap is the live heap after a full collection: what everything
// reachable, the ring's chunks included, holds.
func jrhLiveHeap() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func (s *jrhState) heapBounded(kib int) error {
	bound := uint64(kib<<10) + jrhRetainSlack
	if s.heapSamples == 0 {
		return errors.New("the heap was never sampled")
	}
	if s.heapGrowth > bound {
		return fmt.Errorf("the live heap grew %d bytes while %d were written, bound %d (%d KiB ring + %d bookkeeping slack)", s.heapGrowth, s.total, bound, kib, jrhRetainSlack)
	}
	// The probe itself must see a retention of what was written, or a ring that
	// kept everything would pass it.
	base := jrhLiveHeap()
	kept := make([]byte, s.total)
	for i := range kept {
		kept[i] = 'x'
	}
	grew := int64(jrhLiveHeap()) - int64(base)
	runtime.KeepAlive(kept)
	if grew < s.total {
		return fmt.Errorf("the heap probe saw %d bytes for a %d-byte retention", grew, s.total)
	}
	return nil
}

func (s *jrhState) ringNeverAbove(kib int) error {
	if s.maxHeld > int64(kib<<10) {
		return fmt.Errorf("the ring retained %d bytes, bound %d", s.maxHeld, kib<<10)
	}
	if s.maxHeld == 0 {
		return errors.New("the ring never retained anything")
	}
	return nil
}

func (s *jrhState) gapReported() error {
	if !s.gapped || s.gaps == 0 {
		return errors.New("a lagging reader saw no gap marker")
	}
	return nil
}

func (s *jrhState) noRepeat() error {
	if s.repeat {
		return errors.New("a read returned bytes before the last commit again")
	}
	return nil
}

func (s *jrhState) staleRefused() error {
	if !s.stale {
		return errors.New("a second commit of one token was accepted")
	}
	return nil
}

func (s *jrhState) everyByteAccounted() error {
	if s.seen+s.gaps != s.total {
		return fmt.Errorf("read %d + gaps %d != written %d", s.seen, s.gaps, s.total)
	}
	v, err := s.reg.Get(s.jobID, jobs.AgentCaller(s.owner))
	if err != nil {
		return err
	}
	if v.Written != s.total || v.Unread != 0 {
		return fmt.Errorf("job view written %d unread %d, want %d and 0", v.Written, v.Unread, s.total)
	}
	return nil
}

// --- Scenario: Model notified on job finish ------------------------------------

func (s *jrhState) noticeRegistry() error {
	s.drive = true
	s.tb = &jrhTB{TB: jrhOuterT}
	if err := s.bootDriverRoot(); err != nil {
		return err
	}
	if err := s.newRegistry(); err != nil {
		return err
	}
	_, err := s.reg.Notify(s.root)
	return err
}

// bootDriverRoot composes the tools and prompt services the driver steps with,
// as the M1 driver e2e does, on a root of their own.
func (s *jrhState) bootDriverRoot() error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.tb.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		f, err := root.Use(c, cordis.None{})
		if err != nil {
			return err
		}
		if err := f.Wait(); err != nil {
			return err
		}
	}
	f, err := root.Use(prompt.Component, prompt.Defaults())
	if err != nil {
		return err
	}
	if err := f.Wait(); err != nil {
		return err
	}
	g, err := root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if s.svc, err = tools.Key.Get(c); err != nil {
			return err
		}
		s.prompter, err = prompt.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return err
	}
	s.droot = root
	return nil
}

// jrhDriverAgent is the agent the driver runs for: the registry's agent, seen
// without its scope so tools resolve on the driver root's defaults.
type jrhDriverAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a jrhDriverAgent) Ref() agent.Ref               { return a.ref }
func (a jrhDriverAgent) ScopeKey() scope.Key          { return scope.Key{} }
func (a jrhDriverAgent) Scope() *cordis.Context       { return nil }
func (a jrhDriverAgent) Session() session.ReadSession { return nil }

// startDriver runs the real agent driver on a's session and inbox, against a
// model scripted for exactly one turn: a second request fails the scenario.
func (s *jrhState) startDriver(a *jrhAgent) error {
	s.tr = fakemodel.NewScripted(s.tb, fakemodel.Answer("noted"))
	rt := llm.New()
	fakemodel.RegisterScripted(s.tb, rt, jrhRoute, s.tr)
	mod, err := agent.OpenModel(s.ctx, a.h, agent.ModelOptions{Initial: agent.ModelSelection{Route: jrhRoute}})
	if err != nil {
		return err
	}
	// What the driver claims at the start of its turns.
	a.in.OnClaim(func(ms []agent.InboxMessage) {
		s.claimMu.Lock()
		defer s.claimMu.Unlock()
		s.claimed = append(s.claimed, ms...)
	})
	drv, err := driver.Start(driver.Options{
		Context: s.droot, Agent: jrhDriverAgent{ref: a.ref},
		Session: a.h, Inbox: a.in, Model: mod, Models: rt, Tools: s.svc, Prompt: s.prompter,
	})
	if err != nil {
		return fmt.Errorf("start the driver: %w", err)
	}
	a.drv, s.drv = drv, drv
	return nil
}

func (s *jrhState) finishingJob(out string) error {
	id, err := s.reg.Start(s.ctx, jobs.Spec{Kind: "shell", Label: "make", Owner: s.owner,
		Run: func(_ context.Context, h jobs.Handle) jobs.Outcome {
			h.Append(jobs.Stdout, []byte(out+"\n"))
			return jobs.Outcome{Status: jobs.StatusCompleted}
		}})
	if err != nil {
		return err
	}
	s.jobID = id
	// Poll, not Wait: a settlement that releases a live Wait is not notified.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(10 * time.Second); ; <-tick.C {
		v, err := s.reg.Get(id, jobs.AgentCaller(s.owner))
		if err != nil {
			return err
		}
		if v.Settled != nil {
			if v.Status != jobs.StatusCompleted {
				return fmt.Errorf("job settled %s, want completed", v.Status)
			}
			return nil
		}
		if time.Now().After(end) {
			return errors.New("the job never settled")
		}
	}
}

func (s *jrhState) inbox() (*agent.Inbox, error) {
	in, ok := agent.InboxOf(s.agentH.Agent())
	if !ok {
		return nil, errors.New("the agent keeps no inbox")
	}
	return in, nil
}

// nextTurnStarts waits for the real driver to open the turn the notice wakes:
// its model request, then the driver idle again. exactlyOneNotice proves no
// second delivery can follow.
func (s *jrhState) nextTurnStarts() error {
	if s.drv == nil || s.tr == nil {
		return errors.New("no driver runs for the agent")
	}
	c, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	defer cancel()
	if err := s.tr.WaitAttempts(c, 1); err != nil {
		return fmt.Errorf("the driver never called the model: %w", err)
	}
	if err := s.drv.WaitIdle(c); err != nil {
		return fmt.Errorf("the driver never went idle: %w", err)
	}
	return s.drv.Err()
}

// jrhQuietWindow is how long exactlyOneNotice watches for a late second
// delivery after the deterministic dedupe checks pass.
const jrhQuietWindow = 2 * time.Second

func (s *jrhState) claims() []agent.InboxMessage {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	return append([]agent.InboxMessage(nil), s.claimed...)
}

func (s *jrhState) exactlyOneNotice(kind string) error {
	want := local.NoticeID(s.jobID)
	if !strings.HasPrefix(want, kind+":") {
		return fmt.Errorf("notice id %q is not a %s message", want, kind)
	}
	if err := s.oneDelivery(want); err != nil {
		return err
	}
	at := s.tr.Attempts()
	msgs, err := at[0].Request.Messages()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(msgs)
	if err != nil {
		return err
	}
	if b := string(raw); strings.Count(b, string(s.jobID)) == 0 || strings.Count(b, "built ok") != 1 {
		return fmt.Errorf("the model request does not carry the notice once for %s: %s", s.jobID, b)
	}
	in, err := s.inbox()
	if err != nil {
		return err
	}
	// Deterministic: the inbox recorded the notice id as admitted and refuses
	// any further send of it, so no settle/notify path can redeliver it.
	if _, ok := in.Seen(want); !ok {
		return fmt.Errorf("the inbox never recorded %s as admitted", want)
	}
	dup := agent.InboxMessage{ID: want, Source: local.NoticeSource, Text: "duplicate"}
	if _, err := in.Send(s.ctx, agent.ListNextTurn, dup); !errors.Is(err, agent.ErrDuplicateMessage) {
		return fmt.Errorf("a re-send of %s was not refused as a duplicate: %v", want, err)
	}
	// Bounded watch for any late second delivery (e.g. a racing notice with
	// another id): claims, model requests and pending lists must stay at one.
	quiet := time.NewTicker(10 * time.Millisecond)
	defer quiet.Stop()
	for end := time.Now().Add(jrhQuietWindow); time.Now().Before(end); <-quiet.C {
		if err := s.oneDelivery(want); err != nil {
			return err
		}
		if p := in.Pending(agent.ListNextTurn); len(p) != 0 {
			return fmt.Errorf("still pending after the turn: %+v", p)
		}
		if p := in.Pending(agent.ListNextStep); len(p) != 0 {
			return fmt.Errorf("pending as an injection: %+v", p)
		}
		if err := s.drv.Err(); err != nil {
			return err
		}
	}
	return nil
}

// oneDelivery checks the driver claimed only notice want and called the model
// for exactly the one turn it woke.
func (s *jrhState) oneDelivery(want string) error {
	claimed := s.claims()
	n := 0
	for _, m := range claimed {
		if m.ID == want && m.Source == local.NoticeSource {
			n++
		}
	}
	if n != 1 || len(claimed) != 1 {
		return fmt.Errorf("the driver claimed %+v, want exactly one %s", claimed, want)
	}
	if at := s.tr.Attempts(); len(at) != 1 {
		return fmt.Errorf("the model got %d requests, want the one turn the notice woke", len(at))
	}
	return nil
}

func (s *jrhState) noticeInline() error {
	t := s.claims()[0].Text
	if !strings.Contains(t, "finished: completed") || !strings.Contains(t, "built ok") || !strings.Contains(t, string(s.jobID)) {
		return fmt.Errorf("notice text %q", t)
	}
	return nil
}

func (s *jrhState) outputCommitted() error {
	v, err := s.reg.Get(s.jobID, jobs.AgentCaller(s.owner))
	if err != nil {
		return err
	}
	if v.Unread != 0 {
		return fmt.Errorf("unread %d after the claim, want 0", v.Unread)
	}
	return nil
}

// --- Scenario: Host kill settles the job end -----------------------------------

// jrhJobModel serves the kit's SSE dialect: its first reply calls testkit_job and
// then testkit_sleep, so the host holds a running job while the turn waits;
// every later reply answers text.
func jrhJobModel() (string, func()) {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			fmt.Fprint(w, "event: tool\ndata: {\"id\":\"c1\",\"name\":\"testkit_job\",\"args\":{}}\n\n")
			fmt.Fprint(w, "event: tool\ndata: {\"id\":\"c2\",\"name\":\"testkit_sleep\",\"args\":{}}\n\n")
			fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n")
			return
		}
		data, _ := json.Marshal(map[string]string{"text": "ok"})
		fmt.Fprintf(w, "event: text\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n", data)
	}))
	return srv.URL, srv.Close
}

func (s *jrhState) start(args ...string) *jrhProc {
	cmd := exec.CommandContext(s.ctx, jrhBin, append([]string{"--home", s.home, "headless"}, args...)...)
	cmd.Env, cmd.Dir = os.Environ(), jrhOuterT.TempDir()
	p := &jrhProc{cmd: cmd, stderr: &testkit.Buffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &testkit.Buffer{}, p.stderr
	return p
}

func (p *jrhProc) run() error {
	if err := p.cmd.Start(); err != nil {
		return err
	}
	go func() { defer close(p.done); _ = p.cmd.Wait() }()
	return nil
}

func (s *jrhState) dshRunningJob() error {
	url, stop := jrhJobModel()
	s.cleanup = append(s.cleanup, stop)
	s.model = url
	s.home = temphome.New(jrhOuterT).Root()
	temphome.Layer(jrhOuterT, s.home, profile.Headless,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+fmt.Sprintf("%q", url)+
			"\n    - id: job\n      name: tools.testkit-job\n    - id: sleep\n      name: tools.testkit-sleep\n"+
			"- id: preset.standard\n  name: agent.preset\n  merge:\n    children:\n      tool.jobs: {}\n")
	s.proc = s.start("start a job")
	if err := s.proc.run(); err != nil {
		return err
	}
	p := s.proc
	s.cleanup = append(s.cleanup, func() { _ = p.cmd.Process.Kill(); <-p.done })
	// testkit_job runs before testkit_sleep: the batch keeps the model's order.
	for !strings.Contains(p.stderr.String(), jrhSleepRunning) {
		select {
		case <-p.done:
			return fmt.Errorf("dsh headless exited %d before the job ran:\n%s", p.cmd.ProcessState.ExitCode(), p.stderr)
		case <-s.ctx.Done():
			return fmt.Errorf("the job never started:\n%s", p.stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	for _, line := range strings.Split(p.stderr.String(), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), jrhJobStarted+" "); ok {
			s.jobID = jobs.ID(rest)
		}
	}
	if s.jobID == "" {
		return fmt.Errorf("no job started:\n%s", p.stderr)
	}
	m := jrhRunLine.FindStringSubmatch(p.stderr.String())
	if m == nil {
		return fmt.Errorf("no run line on stderr:\n%s", p.stderr)
	}
	s.session = m[1]
	return nil
}

func (s *jrhState) killProcess() error {
	if err := s.proc.cmd.Process.Kill(); err != nil {
		return err
	}
	select {
	case <-s.proc.done:
		return nil
	case <-time.After(30 * time.Second):
		return errors.New("the killed process did not exit")
	}
}

// jobRecords is the session's job/* events read from the home's database, as
// "registered:<job>" and "settled:<job>:<cause>".
func (s *jrhState) jobRecords() ([]string, error) {
	st, err := sqlite.Open(s.ctx, home.New(s.home).DB())
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close(s.ctx) }()
	rd, err := st.OpenRead(s.ctx, s.session)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rd.Close(s.ctx) }()
	recs, err := rd.Read(s.ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rec := range recs {
		var p jobs.Settled
		switch rec.Type {
		case jobs.RegisteredType.Name():
			if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
				return nil, err
			}
			out = append(out, "registered:"+string(p.JobID))
		case jobs.SettledType.Name():
			if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
				return nil, err
			}
			out = append(out, "settled:"+string(p.JobID)+":"+string(p.Cause))
		}
	}
	return out, nil
}

func (s *jrhState) startOnly() error {
	got, err := s.jobRecords()
	if err != nil {
		return err
	}
	if strings.Join(got, ",") != "registered:"+string(s.jobID) {
		return fmt.Errorf("the killed host left %v, want only the job's registration", got)
	}
	return nil
}

func (s *jrhState) reopen() error {
	p := s.start("--session", s.session, "again")
	if err := p.run(); err != nil {
		return err
	}
	s.cleanup = append(s.cleanup, func() { _ = p.cmd.Process.Kill(); <-p.done })
	select {
	case <-p.done:
	case <-s.ctx.Done():
		return fmt.Errorf("the reopening process did not exit:\n%s", p.stderr)
	}
	if code := p.cmd.ProcessState.ExitCode(); code != 0 {
		return fmt.Errorf("the reopening process exited %d:\n%s", code, p.stderr)
	}
	return nil
}

func (s *jrhState) startAndOneEnd(cause string) error {
	got, err := s.jobRecords()
	if err != nil {
		return err
	}
	want := "registered:" + string(s.jobID) + ",settled:" + string(s.jobID) + ":" + cause
	if strings.Join(got, ",") != want {
		return fmt.Errorf("the log holds %v, want %s", got, want)
	}
	return nil
}

func (s *jrhState) stillOneEnd() error { return s.startAndOneEnd(string(jobs.CauseHostExit)) }

// --- wiring --------------------------------------------------------------------

func InitializeScenario_jobs_terminals_and_execution_worlds_jobs_registry_and_host_exit_settlement(ctx *godog.ScenarioContext) {
	s := &jrhState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		s.ctx, s.cancel = context.WithTimeout(context.Background(), 4*time.Minute)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		if s.tb != nil {
			// The model kit's checks: no unscripted (second) request, no
			// scripted turn left unrequested.
			if derr := s.tb.dispose(); derr != nil {
				return c, derr
			}
		}
		return c, nil
	})

	ctx.Step(`^a jobs registry whose ring retains (\d+) KiB$`, s.ringRegistry)
	ctx.Step(`^a running job owned by the session "([^"]+)"$`, s.runningJob)
	ctx.Step(`^the job writes (\d+) MiB in (\d+) KiB chunks while a reader peeks and commits every (\d+) KiB$`, s.writeAndRead)
	ctx.Step(`^the ring never retained more than (\d+) KiB$`, s.ringNeverAbove)
	ctx.Step(`^the live heap never grew by more than the ring's (\d+) KiB while the job wrote$`, s.heapBounded)
	ctx.Step(`^the lagging reader was told of dropped ranges with a gap marker$`, s.gapReported)
	ctx.Step(`^no committed byte was returned twice$`, s.noRepeat)
	ctx.Step(`^a second commit of the same token is refused as stale$`, s.staleRefused)
	ctx.Step(`^every written byte was either read or reported in a gap$`, s.everyByteAccounted)

	ctx.Step(`^a dsh process on a temp home running a 60-second job$`, s.dshRunningJob)
	ctx.Step(`^the process is killed$`, s.killProcess)
	ctx.Step(`^the session log holds the job's start and no end event$`, s.startOnly)
	ctx.Step(`^a new dsh process opens the home and resumes the session$`, s.reopen)
	ctx.Step(`^another dsh process opens the home and resumes the session$`, s.reopen)
	ctx.Step(`^the session log holds the job's start and exactly one end event with reason "([^"]+)"$`, s.startAndOneEnd)
	ctx.Step(`^the session log still holds exactly one end event for the job$`, s.stillOneEnd)

	ctx.Step(`^a jobs registry with a fake clock and job-finished notices on$`, s.noticeRegistry)
	ctx.Step(`^an agent for the session "([^"]+)"$`, s.newAgent)
	ctx.Step(`^a job of that agent that writes "([^"]+)" and finishes$`, s.finishingJob)
	ctx.Step(`^the driver's next turn starts$`, s.nextTurnStarts)
	ctx.Step(`^exactly one "([^"]+)" inbox message for that job id is delivered$`, s.exactlyOneNotice)
	ctx.Step(`^the notice carries the job's output inline$`, s.noticeInline)
	ctx.Step(`^the job's output is committed once the notice is claimed$`, s.outputCommitted)
}

func TestE2E_jobs_terminals_and_execution_worlds_jobs_registry_and_host_exit_settlement(t *testing.T) {
	jrhOuterT = t
	// Build here, on t's own goroutine: launcher.Build fails t directly.
	jrhBin = launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_jobs_terminals_and_execution_worlds_jobs_registry_and_host_exit_settlement,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"jobs_terminals_and_execution_worlds_jobs_registry_and_host_exit_settlement.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("jobs registry and host exit settlement scenarios failed")
	}
}
