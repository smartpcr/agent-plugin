package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// New is the delegation manager over agents.
func New(agents agent.Registry, opts ...Option) Runtime {
	m := &manager{agents: agents, acts: map[session.ID]*activation{}, trees: map[treeKey]*tree{},
		owed: map[session.ID]int{}, owing: make(chan struct{}), retry: 100 * time.Millisecond,
		refusing: make(chan struct{}), cfg: Config{}.withDefaults()}
	for _, o := range opts {
		o(m)
	}
	return m
}

type manager struct {
	agents   agent.Registry
	sessions session.Service // nil keeps no ledger
	humans   human.Registry  // nil binds no child Via its creator
	sandbox  sandbox.Resolver
	// worktrees looks up the worktree seam of isolated children (WithWorktrees).
	worktrees func() Worktrees
	cfg       Config

	mu    sync.Mutex
	acts  map[session.ID]*activation // unsettled runs by child
	trees map[treeKey]*tree
	// index is the place of every external child admitted or looked up
	// (P-19), kept after its run settles; runners resolves a provider's
	// Runner for a follow-up (WithRunners), nil for none.
	index   map[session.ID]place
	runners func(provider string) Runner
	// sending holds the external follow-up of each child and message id being
	// decided and started: one per pair at a time (sendExternal).
	sending map[sendKey]chan struct{}
	closing bool // the manager is unloading: no new runs
	// life is the component's lifetime, nil for a manager built by New alone:
	// once it ends the manager is unloading too (isClosing).
	life context.Context
	// owed counts, per creator, its unsettled runs with parent delivery whose
	// notice is not yet sent; owing is closed and replaced at every decrement.
	owed  map[session.ID]int
	owing chan struct{}
	// refusing is closed when closing is set: the tests' signal that every
	// later Start is refused (export_test.go). Nothing else reads it.
	refusing chan struct{}

	// trace is a test seam, nil in production: it records each settle point
	// a run passes, S1 to S7, with the child and a detail (export_test.go).
	// It is set before the first Start and never changed.
	trace func(child session.ID, point, detail string)
	// fault is a test seam, nil in production: a non-nil error it returns for
	// a ledger event type fails that append (export_test.go).
	fault func(typ string) error
	// retry is the first wait before S5 retries a failed record.
	retry time.Duration
}

// mark records point at the trace seam, if one is set.
func (a *activation) mark(point, detail string) {
	if t := a.m.trace; t != nil {
		t(a.child, point, detail)
	}
}

// activation is one run. Its fiber is a child of the owner's and holds, as
// effects in this order: settle (S6, S7), the registry's handle effect, and
// release (S2 stop, S4 release). A fiber unloads its effects last first, so
// whichever trigger unloads it (the owner, Dispose, the run closing by
// itself) stops, releases and settles in that order.
type activation struct {
	m       *manager
	owner   *cordis.Context
	name    string
	child   session.ID
	creator agent.Ref

	// The run's lineage, set at A1 and A2: its ledger id, its tree root
	// ("" for none), its depth and its tree's counters.
	run   string
	root  session.ID
	depth int
	tree  *tree
	// notify is parent delivery (Spec.Notify); seed is how the child begins.
	notify bool
	seed   Seed
	// fresh is a start whose child session did not exist before A4: a start
	// that fails deletes what it created.
	fresh bool
	// continues is the child's previous run, for a resume (subagent/started).
	continues string
	// message is the id of the message an external follow-up takes.
	message string
	// cwd is the creator's working directory captured at A2, where the child
	// starts; unavailable for a child of no agent.
	cwd workdir.WorkingDirectory
	// isolated is a run in a worktree of its own, decided at A1; iso is that
	// worktree, set at A4. A follow-up has both from its child's last run, at A2.
	isolated bool
	iso      *isolation
	// schema is Spec.OutputSchema compiled at A1, nil for none; repaired is
	// set once the one repair message was sent (under mu).
	schema   *schema.Type
	repaired bool

	fiber *cordis.Fiber
	ctx   *cordis.Context
	h     agent.Handle
	// ext is the run of a Runner (startExternal), nil for an in-process
	// child; provider is the ledger's provider name.
	ext      Running
	provider string
	// runner is Spec.Runner, nil for an in-process child.
	runner Runner
	watch  sync.WaitGroup

	mu      sync.Mutex
	from    session.Offset // the child's log length before it went live
	stopped bool           // S2 cancelled a still-working run; named in the Diagnostic when no turn end records it
	// cause is S2's cancel cause: parent, or budget once the time limit
	// passed (expired is then that limit); limit is its timer.
	cause   agent.Cause
	expired time.Duration
	limit   *time.Timer
	// releasing is set by the first trigger that releases the run (S1's close,
	// Dispose, or the release effect of an owner's teardown): a Start for the
	// same child or name then waits for this run to settle instead of being
	// refused (A2).
	releasing bool
	// stop ends an external run's context (its start, then its run), set at
	// A4; interrupted is an Interrupt that came before it was set.
	stop        context.CancelCauseFunc
	interrupted bool
	// restarting is closed once a repair run's start ends (nil for none).
	restarting chan struct{}
	// quiet is closed once an external run's watcher has seen its last run
	// end, repair included; nil until it is started.
	quiet    chan struct{}
	captured *Result
	startErr error
	cleanErr error
	recorded bool  // A3 wrote subagent/started, so S5 owes subagent/settled
	lost     error // S5 gave up: the settlement was released though not durable

	once    sync.Once
	settled chan struct{}
	result  Result
	// ready is closed when Start has returned; h is set by then, nil for a
	// start that failed before the agent was created.
	ready chan struct{}
}

func (m *manager) Start(owner *cordis.Context, s Spec) (Activation, error) {
	return m.start(owner, s, nil)
}

// start is Start; first, when set, is the run's first input in place of the
// prompt: a message that resumes a cold child (Send), whose resend after a
// crash is a duplicate the child's inbox already holds, roused instead.
func (m *manager) start(owner *cordis.Context, s Spec, first *agent.InboxMessage) (Activation, error) {
	// A1 admit.
	switch {
	case owner == nil:
		return nil, errorf(CodeInvalid, nil, "Start needs an owner context")
	case strings.TrimSpace(s.Prompt) == "":
		return nil, errorf(CodeInvalid, nil, "a delegation needs a prompt")
	case s.Resume && s.Session == "":
		return nil, errorf(CodeInvalid, nil, "a resume needs the stored child session")
	case s.Runner != nil && s.Provider != nil:
		return nil, errorf(CodeInvalid, nil, "a delegation has a Preparer or a Runner, not both")
	}
	if s.Session == "" {
		s.Session = mint()
	}
	a := &activation{m: m, owner: owner, name: s.Name, child: s.Session, creator: s.Creator,
		run: "run_" + hex8(), settled: make(chan struct{}), ready: make(chan struct{}),
		notify: s.Notify && !s.Creator.IsZero(), seed: Seed{Kind: KindSpawn}, provider: ProviderLocal}
	if a.name == "" {
		a.name = string(s.Session)
	}
	if s.Runner != nil {
		if lack := s.Runner.Capabilities().lacks(s); lack != "" {
			return nil, errorf(CodeUnsupported, nil, "the provider of child %q has no %s capability", a.name, lack)
		}
	}
	var err error
	resumed := s.Resume && s.Runner != nil
	if resumed {
		// An external child is placed by its recorded start, never by the
		// header walk (P-19).
		p, err := m.resumeExternal(owner.Lifetime(), &s)
		if err != nil {
			return nil, err
		}
		a.creator, a.root, a.depth, a.continues, a.message = s.Creator, p.root, p.depth, p.run, s.message
		a.notify = s.Notify && !s.Creator.IsZero()
	} else {
		a.continues = s.continues
	}
	if err := m.boundaryReady(s.Creator); err != nil {
		return nil, err
	}
	if !resumed {
		if a.root, a.depth, err = m.lineage(owner.Lifetime(), s.Creator); err != nil {
			return nil, err
		}
	}
	if m.cfg.MaxDepth >= 0 && a.depth > m.cfg.MaxDepth {
		return nil, errorf(CodeLimitDepth, nil, "a child at depth %d is past the depth limit %d", a.depth, m.cfg.MaxDepth)
	}
	if err := m.isolate(owner.Lifetime(), a, s); err != nil {
		return nil, err
	}
	if len(s.OutputSchema) > 0 {
		if a.schema, err = schema.FromJSON(s.OutputSchema); err != nil {
			return nil, errorf(CodeInvalid, err, "the output schema")
		}
	}
	if c, ok := s.Provider.(Capable); ok && !s.Resume {
		if lack := c.Capabilities().lacks(s); lack != "" {
			return nil, errorf(CodeUnsupported, nil, "the provider of child %q has no %s capability", a.name, lack)
		}
	}
	if s.Runner != nil {
		a.provider, a.runner = s.Runner.Provider(), s.Runner
	}
	if s.Resume {
		a.seed.Kind = KindResume
	} else if s.Provider != nil {
		seed, err := s.Provider.Prepare(owner.Lifetime(), PrepareRequest{Creator: s.Creator, Child: s.Session})
		if err != nil {
			return nil, errorf(CodePrepare, err, "preparing child %q", s.Session)
		}
		if seed.ForkOf != "" && m.sessions == nil {
			return nil, errorf(CodePrepare, nil, "a fork needs the session service")
		}
		a.seed = seed
	}
	key := treeKey{root: a.root}
	if a.root == "" {
		key.owner = owner
	}
	m.mu.Lock()
	t := m.treeLocked(key)
	m.mu.Unlock()
	if err := m.seed(owner.Lifetime(), a.root, t); err != nil {
		return nil, err
	}
	a.tree = t

	// A2 reserve: one run per child, one name per owner, none once the
	// manager unloads (closeAll then sees every run admitted before), and
	// none past the tree's slots or start budget. The operations on one child
	// are serialised: a start that meets a run of the same child or name
	// which is already releasing waits for that run to settle and is then
	// admitted, never refused for a state about to pass (DH-T-SUBAGENT-9). A
	// run still working holds its child and name.
	if err := m.reserve(owner, a); err != nil {
		return nil, err
	}
	defer close(a.ready)
	// What the child's last run left and what the child inherits are read once
	// it is admitted, so a start that waited in preparation or for a releasing
	// run sees that run settled and where its creator is now.
	err = m.rejoin(owner.Lifetime(), a, s)
	if err == nil {
		err = m.inherit(owner.Lifetime(), a, &s)
	}
	if err != nil {
		m.mu.Lock()
		a.tree.starts--
		m.mu.Unlock()
		a.withdraw(err)
		return nil, err
	}

	// A3 record: subagent/started in the root's log, flushed before any
	// session of the run exists. A failure starts nothing.
	if err := a.recordStart(s); err != nil {
		a.withdraw(err)
		return nil, err
	}

	// A4 materialise: the activation fiber under the owner, then the agent,
	// owned by that fiber alone.
	fiber, err := owner.Apply("subagent:"+a.name, func(c *cordis.Context) error {
		a.ctx = c
		return nil
	})
	if err == nil {
		err = fiber.Wait()
	}
	if err != nil {
		if fiber != nil {
			fiber.Dispose()
		}
		return nil, a.failEarly(err)
	}
	if _, err := a.ctx.Effect("subagent.settle", func() (cordis.Disposer, error) {
		return func() error { a.settle(); return nil }, nil
	}); err != nil {
		fiber.Dispose()
		return nil, a.failEarly(err)
	}
	if _, err := a.ctx.Effect("subagent.discard", func() (cordis.Disposer, error) {
		return func() error { a.discard(); return nil }, nil
	}); err != nil {
		a.fiber = fiber
		return nil, a.abort(err)
	}
	a.fiber = fiber
	// Before the child exists, and released after it is gone: the fiber's later
	// effects are the child's.
	if err := a.enter(); err != nil {
		return nil, a.abort(err)
	}
	if s.Runner != nil {
		return m.startExternal(a, s)
	}
	var model agent.ModelSelection
	if s.Model != nil {
		model = *s.Model
	}
	create := m.agents.Create
	if s.Resume {
		create = m.agents.Resume
	} else if m.sessions != nil {
		// Only a child found absent is this start's to delete on failure; a
		// session that cannot be read is never taken for absent.
		_, exists, err := m.header(owner.Lifetime(), s.Session)
		if err != nil {
			return nil, a.abort(errorf(CodeLedger, err, "reading child %q", s.Session))
		}
		a.fresh = !exists
	}
	if a.seed.ForkOf != "" {
		if err := a.fork(s, model); err != nil {
			a.disown(err)
			return nil, a.abort(err)
		}
		create = m.agents.Resume
	}
	h, err := create(a.ctx, agent.CreateOptions{
		Session: s.Session, Preset: s.Preset, Cwd: a.cwdPath(), Parent: s.Creator, Depth: a.depth, Model: model, Setup: a.setup(s),
	})
	if err != nil {
		a.disown(err)
		return nil, a.abort(err)
	}
	a.h = h
	if _, err := a.ctx.Effect("subagent.release", func() (cordis.Disposer, error) {
		return func() error { return a.release() }, nil
	}); err != nil {
		return nil, a.abort(err)
	}

	// A5 accept: the task, as next-turn input from the creator.
	by := string(s.Creator.Session)
	in := agent.InboxMessage{Source: SourceSubagent, By: by, Text: a.answerAs(s.Prompt)}
	if first != nil {
		in = *first
	}
	if _, err := agent.Send(context.Background(), h.Agent(), agent.ListNextTurn, in); err != nil {
		if first == nil || !errors.Is(err, agent.ErrDuplicateMessage) {
			return nil, a.abort(err)
		}
		if err := rouse(h.Agent()); err != nil {
			return nil, a.abort(err)
		}
	}

	// A6 publish.
	if s.TimeLimit > 0 {
		a.mu.Lock()
		a.limit = time.AfterFunc(s.TimeLimit, func() { a.expire(s.TimeLimit) })
		a.mu.Unlock()
	}
	a.watch.Add(1)
	go a.closeWhenIdle()
	return a, nil
}

// inherit is what a child of an agent takes from its creator at A2: the
// creator's working directory now, and, unless s names an authorised one, the
// model route the creator's next step would use. A creator that cannot be
// read fails the start; one with no route leaves the child to its defaults.
func (m *manager) inherit(ctx context.Context, a *activation, s *Spec) error {
	if s.Creator.IsZero() {
		return nil
	}
	wd, err := m.workdirOf(ctx, s.Creator.Session)
	if err != nil {
		return errorf(CodeLedger, err, "reading the working directory of creator %q", s.Creator.Session)
	}
	a.cwd = wd
	if s.Model != nil {
		return nil
	}
	ca, ok := m.agents.Get(s.Creator.Session)
	if !ok {
		return nil
	}
	sel, _, err := agent.CurrentModel(ctx, ca)
	switch {
	case err == nil:
		s.Model = &sel
	case !errors.Is(err, &agent.Error{Code: agent.CodeNoModel}):
		return errorf(CodePrepare, err, "reading the model route of creator %q", s.Creator.Session)
	}
	return nil
}

// cwdPath is the directory a created child starts in, "" for none.
func (a *activation) cwdPath() string {
	if a.cwd.State != workdir.Available {
		return ""
	}
	return a.cwd.Path
}

// expire is the time limit passing (S2): a run no other trigger is releasing
// is stopped with cause budget, then released and settled as by Dispose.
func (a *activation) expire(d time.Duration) {
	a.mu.Lock()
	first := !a.releasing
	if first {
		a.releasing, a.cause, a.expired = true, agent.CauseBudget, d
	}
	a.mu.Unlock()
	if first {
		a.fiber.Dispose()
	}
}

// reserve is A2: it registers a under owner, or refuses it. A run of the same
// child, or of the same name under owner, that is already releasing is waited
// for, and the admission is then retried.
func (m *manager) reserve(owner *cordis.Context, a *activation) error {
	for {
		if err := owner.Lifetime().Err(); err != nil {
			return errorf(CodeInactive, err, "the owner is not active")
		}
		m.mu.Lock()
		if m.closingLocked() {
			m.mu.Unlock()
			return errorf(CodeInactive, nil, "the subagent manager is unloading")
		}
		busy, err := m.conflict(owner, a)
		if busy == nil {
			if err := m.admitLocked(a.tree); err != nil {
				m.mu.Unlock()
				return err
			}
			m.acts[a.child] = a
			if a.notify {
				m.owed[a.creator.Session]++
			}
			m.mu.Unlock()
			return nil
		}
		releasing := busy.isReleasing()
		m.mu.Unlock()
		if !releasing {
			return err
		}
		select {
		case <-busy.settled:
		case <-owner.Lifetime().Done():
		}
	}
}

// withdraw ends an admitted run that is refused before it is recorded. A Send
// that found it reserved waits for it to settle (sendLive), so that ends too.
func (a *activation) withdraw(err error) {
	a.mu.Lock()
	a.startErr = err
	a.mu.Unlock()
	a.m.forget(a)
	a.m.paid(a)
	close(a.settled)
}

// conflict is the run that holds a's child or a's name under owner, with the
// refusal it means; the caller holds m.mu.
func (m *manager) conflict(owner *cordis.Context, a *activation) (*activation, error) {
	if o, ok := m.acts[a.child]; ok {
		return o, errorf(CodeNameTaken, nil, "session %q already has an owner", a.child)
	}
	for _, o := range m.acts {
		if o.owner == owner && o.name == a.name {
			return o, errorf(CodeNameTaken, nil, "the owner already has a child named %q", a.name)
		}
	}
	return nil, nil
}

// begin marks the run as releasing; it is true for the first trigger only.
func (a *activation) begin() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	first := !a.releasing
	a.releasing = true
	return first
}

func (a *activation) isReleasing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.releasing
}

// abort is a failed start: the run settles start-failed once its fiber, and
// with it anything created, is gone; the discard effect deletes a child
// session this start created first (discard).
func (a *activation) abort(err error) error {
	a.mu.Lock()
	a.startErr = err
	a.mu.Unlock()
	a.fiber.Dispose()
	return err
}

// discard deletes the child session of a failed fresh start, after the agent
// is gone and before the run settles: no unpublished child outlives its start
// and its id can be used again. A resumed child's session is kept.
func (a *activation) discard() {
	a.mu.Lock()
	failed := a.startErr != nil
	a.mu.Unlock()
	if !failed || !a.fresh {
		return
	}
	ctx := context.Background()
	if _, exists, err := a.m.header(ctx, a.child); err != nil || !exists {
		if err != nil {
			slog.Error("subagent: reading the child of a failed start; it is kept", "child", a.child, "err", err)
			a.mark("A4", "discard failed")
		}
		return
	}
	if err := a.m.sessions.Delete(ctx, a.child); err != nil {
		slog.Error("subagent: deleting the child of a failed start", "child", a.child, "err", err)
		a.mark("A4", "discard failed")
		return
	}
	a.mark("A4", "discard")
}

// disown is a creation that failed because the child session already exists:
// another start made it, so this one does not delete it.
func (a *activation) disown(err error) {
	if errors.Is(err, store.ErrExists) {
		a.fresh = false
	}
}

// fork is A4 for a forked child: its session is created from the seed's
// prefix with the child's lineage header, then closed so the agent resumes it.
// The prefix is kept byte for byte; after it the fork moves to the directory
// captured at A2 and records model as its selection, which ranks above the
// copied request headers, so the child runs on the route its start chose.
func (a *activation) fork(s Spec, model agent.ModelSelection) error {
	ctx := context.Background()
	src, _, err := a.m.header(ctx, a.seed.ForkOf)
	if err != nil {
		return errorf(CodePrepare, err, "reading %q to fork it", a.seed.ForkOf)
	}
	hdr := session.Header{ID: string(a.child), Preset: s.Preset, Cwd: src.Cwd, Origin: "subagent",
		Creator: string(s.Creator.Session), DelegationDepth: a.depth}
	h, _, err := a.m.sessions.Fork(ctx, nil, session.ForkOptions{Source: a.seed.ForkOf, Through: a.seed.Through, Header: hdr})
	if err != nil {
		return errorf(CodePrepare, err, "forking %q through seq %d", a.seed.ForkOf, a.seed.Through)
	}
	err = a.moveTo(ctx, h)
	if err == nil && model.Route != "" {
		err = selectOn(ctx, h, a.child, model)
	}
	return errors.Join(err, h.Close(ctx))
}

// selectOn records sel as the next selection of fork child, as
// agent.SelectModel does for a live agent.
func selectOn(ctx context.Context, h session.Handle, child session.ID, sel agent.ModelSelection) error {
	d, err := agent.SelectionType.Draft(agent.SelectionRecord{Selection: sel, Source: agent.SourceSelect})
	if err == nil {
		_, err = h.Append(ctx, d)
	}
	if err != nil {
		return errorf(CodePrepare, err, "selecting route %s for fork %q", sel.Route, child)
	}
	return nil
}

// moveTo moves a forked child, whose prefix may end before its creator's
// last move, to the directory captured at A2, as the working-directory
// service records a move: the change and its context line, in one group.
func (a *activation) moveTo(ctx context.Context, h session.Handle) error {
	if a.cwd.State != workdir.Available {
		return nil
	}
	at, err := foldWorkdir(ctx, h)
	if err != nil {
		return errorf(CodePrepare, err, "reading the working directory of fork %q", a.child)
	}
	if at.State == workdir.Available && at.Path == a.cwd.Path && at.Root == a.cwd.Root {
		return nil
	}
	change, err := workdir.ChangeType.Draft(workdir.ChangePayload{Directory: a.cwd.Path, Workspace: a.cwd.Workspace, Root: a.cwd.Root, Cause: workdir.CauseMove})
	if err != nil {
		return errorf(CodePrepare, err, "moving fork %q", a.child)
	}
	line, err := event.RequestContext.Draft(event.RequestContextPayload{Key: workdir.ContextKey, Value: workdir.ContextLine(a.cwd.Path)})
	if err != nil {
		return errorf(CodePrepare, err, "moving fork %q", a.child)
	}
	if _, err := h.AppendGroup(ctx, []event.Draft{change, line}); err != nil {
		return errorf(CodePrepare, err, "moving fork %q to %s", a.child, a.cwd.Path)
	}
	return nil
}

// failEarly is a start that failed before its fiber held the settle effect:
// it settles start-failed here.
func (a *activation) failEarly(err error) error {
	a.mu.Lock()
	a.startErr = err
	a.mu.Unlock()
	a.settle()
	return err
}

// setup puts the capture (S3) in the child's scope ahead of the caller's
// Setup: the scope closes at teardown's T5, after the driver wrote the turn's
// closers and before the session closes, whichever trigger released it.
// The run's start offset is sampled here, before the caller's Setup and
// before the agent goes live, so no turn of the run can precede it. The
// boundary (Via binding, sandbox cap) is crossed here too, before the child
// is published or given its task.
func (a *activation) setup(s Spec) agent.SetupFunc {
	user := s.Setup
	return func(sc *cordis.Context, ag agent.Agent) (func() error, error) {
		a.mu.Lock()
		a.from = ag.Session().Len()
		a.mu.Unlock()
		if _, err := sc.Effect("subagent.capture", func() (cordis.Disposer, error) {
			return func() error { a.capture(ag.Session()); return nil }, nil
		}); err != nil {
			return nil, err
		}
		if err := a.boundary(sc, ag, s.Sandbox); err != nil {
			return nil, err
		}
		if user != nil {
			return user(sc, ag)
		}
		return nil, nil
	}
}

// closeWhenIdle is S1: a run closes by itself once its child is idle with no
// waking input and is owed no notice by a run it created with parent
// delivery; such a notice wakes it, and it closes when idle again. Its
// release then unloads the activation fiber.
func (a *activation) closeWhenIdle() {
	defer a.watch.Done()
	wait := a.m.retry
	for {
		_ = agent.WaitIdle(context.Background(), a.h.Agent())
		n, owing := a.m.owedTo(a.child)
		if a.isReleasing() {
			break
		}
		if n > 0 {
			a.mark("S1", fmt.Sprintf("wait %d", n))
			select {
			case <-owing:
			case <-agent.Done(a.h.Agent()):
			case <-a.ctx.Lifetime().Done():
			}
			continue
		}
		// Another trigger that began first (Dispose, the owner's teardown) is
		// what woke the wait; only a run that went idle by itself closes
		// here. Input that reached the child after the wait keeps it open,
		// and so does an inbox that cannot be made durable: the release
		// would discard what it holds, so the close waits and tries again.
		// A rouse whose flush failed has moved the steering to next-turn
		// without waking the child: WaitIdle would block on it for ever. So
		// the inbox is made durable again (which pays the owed wake) before
		// the loop waits for idle once more.
		begun, retry, err := a.idleClose()
		if err != nil {
			a.keepOpen(&wait, err)
			continue
		}
		wait = a.m.retry
		if retry {
			continue
		}
		if begun {
			a.mark("S1", "close")
		}
		break
	}
	a.fiber.Dispose()
}

// keepOpen holds a run whose idle close failed with err: it backs off and
// retries the child's inbox sync until it succeeds, the child's loop stops or
// the manager stops. *wait is the backoff, doubled up to maxRetry.
func (a *activation) keepOpen(wait *time.Duration, err error) {
	ag := a.h.Agent()
	for err != nil {
		a.mark("S1", "keep")
		slog.Warn("subagent: the idle child's inbox is not durable; it stays open", "child", a.child, "in", *wait, "err", err)
		select {
		case <-time.After(*wait):
		case <-agent.Done(ag):
			return
		case <-a.m.stopping():
			return
		}
		*wait = min(2**wait, maxRetry)
		if box, ok := agent.InboxOf(ag); ok {
			err = box.Sync(context.Background())
		} else {
			err = nil
		}
	}
}

// idleClose begins the release of a run whose child went idle by itself. It
// runs under the lock a Send to the child holds while it delivers (sendLive),
// so a message is either in the inbox before the release begins, and keeps
// the run (retry), or refused the live path and resumed after it settles.
// Steering left parked on the idle child (a step limit, a turn that ended
// before its step boundary) is roused onto next-turn rather than discarded.
// An inbox whose flush failed is synced first; while that or the rouse fails
// the release does not begin (err), as it would discard the queued input.
func (a *activation) idleClose() (begun, retry bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.releasing {
		return false, false, nil
	}
	ag := a.h.Agent()
	select {
	case <-agent.Done(ag):
		a.releasing = true // the loop stopped: nothing will run the input
		return true, false, nil
	default:
	}
	box, ok := agent.InboxOf(ag)
	if ok {
		if err := box.Sync(context.Background()); err != nil {
			return false, false, err
		}
	}
	now, cancel := context.WithCancel(context.Background())
	cancel()
	if agent.WaitIdle(now, ag) != nil {
		return false, true, nil
	}
	if ok && len(box.Pending(agent.ListNextStep)) > 0 {
		if _, err := box.Rouse(context.Background()); err != nil {
			return false, false, err
		}
		return false, true, nil
	}
	if sent, err := a.repair(ag); err != nil || sent {
		return false, sent, err
	}
	a.releasing = true
	return true, false, nil
}

// rouse makes ag's inbox durable (an earlier flush may have failed) and wakes
// it with the steering it holds parked (Inbox.Rouse).
func rouse(ag agent.Agent) error {
	box, ok := agent.InboxOf(ag)
	if !ok {
		return nil
	}
	if err := box.Sync(context.Background()); err != nil {
		return err
	}
	_, err := box.Rouse(context.Background())
	return err
}

// owedTo is how many notices creator is owed, and a channel closed at the
// next one paid.
func (m *manager) owedTo(creator session.ID) (int, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.owed[creator], m.owing
}

// Unsettled implements Runtime.
func (m *manager) Unsettled(creator session.ID) (int, <-chan struct{}) { return m.owedTo(creator) }

// paid ends what a's creator is owed for a.
func (m *manager) paid(a *activation) {
	if !a.notify {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.owed[a.creator.Session]--; m.owed[a.creator.Session] <= 0 {
		delete(m.owed, a.creator.Session)
	}
	close(m.owing)
	m.owing = make(chan struct{})
}

// notice is S7's delivery to the creator: a user-role message with source
// subagent-settled, a steer for a running creator, a follow-up for an idle
// one. A creator no longer resident is not told; the ledger has the outcome.
func (a *activation) notice(r Result) {
	if !a.notify {
		return
	}
	defer a.m.paid(a)
	if r.Stop == StopStartFailed {
		return // Start returned the failure to its caller
	}
	c, ok := a.m.agents.Get(a.creator.Session)
	if !ok {
		a.mark("S7", "notice none")
		return
	}
	list := agent.ListNextTurn
	if c.Status() == agent.StatusRunning {
		list = agent.ListNextStep
	}
	text := fmt.Sprintf("Subagent %q (run %s, session %s) settled: %s.", a.name, a.run, a.child, r.Stop)
	if r.Diagnostic != "" {
		text += "\nDiagnostic: " + r.Diagnostic
	}
	if r.Confined != "" {
		text += "\nConfined: " + string(r.Confined)
		if r.Confined == ConfinedByProduct {
			text += " (it ran outside the host's sandbox)"
		}
	}
	if r.Worktree != nil {
		text += "\nWorktree: " + r.Worktree.String()
	}
	if r.Output != "" {
		text += "\nOutput:\n" + bound(r.Output, a.m.cfg.NoticeMaxBytes)
	}
	if _, err := agent.Send(context.Background(), c, list, agent.InboxMessage{Source: SourceSettled, By: string(a.child), Text: text}); err != nil {
		slog.Warn("subagent: the creator refused the notice", "run", a.run, "creator", a.creator.Session, "err", err)
		a.mark("S7", "notice refused")
		return
	}
	a.mark("S7", "notice "+string(list))
}

// release is S2 and S4: a run still working is cancelled with cause parent
// and its pending input discarded; then the handle is disposed, which waits
// for the child's driver goroutine to exit. S3 runs inside that disposal.
func (a *activation) release() error {
	a.begin()
	a.mu.Lock()
	cause := a.cause
	a.mu.Unlock()
	if cause == "" {
		cause = agent.CauseParent
	}
	ag := a.h.Agent()
	if working(ag) {
		a.mu.Lock()
		a.stopped = true
		a.mu.Unlock()
		a.mark("S2", "stop "+string(cause))
	}
	err := errors.Join(
		agent.Cancel(ag, cause, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxDiscard}),
		a.h.Dispose(context.Background()),
	)
	if err != nil {
		a.mu.Lock()
		a.cleanErr = err
		a.mu.Unlock()
		a.mark("S4", "release "+string(CleanupFailed))
		return err
	}
	a.mark("S4", "release "+string(CleanupOK))
	return nil
}

// working is whether a stop of ag cancels work (S2): a turn running, or input
// it would run, as the task A5 sent before its first turn opens. It is the
// complement of the idle S1 closes on (WaitIdle), so a stop that meets the
// task still queued is a stop, not a release of an idle child; an agent whose
// loop has stopped runs nothing.
func working(ag agent.Agent) bool {
	select {
	case <-agent.Done(ag):
		return false
	default:
	}
	now, cancel := context.WithCancel(context.Background())
	cancel()
	return agent.WaitIdle(now, ag) != nil
}

// capture is S3: the outcome of the last turn since the run's start and the
// last non-empty assistant text.
func (a *activation) capture(s session.ReadSession) {
	a.mu.Lock()
	from := a.from
	stopped := a.stopped
	a.mu.Unlock()
	r := Result{Stop: StopAborted, Diagnostic: "released before the run ended a turn"}
	if stopped {
		r.Diagnostic = "stopped by the parent before the run ended a turn"
	}
	evs, err := s.Read(context.Background(), from, 0)
	if err != nil {
		r = Result{Stop: StopError, Diagnostic: err.Error()}
	}
	for _, e := range evs {
		switch e.Type() {
		case event.TurnEndType.Name():
			if te, err := event.TurnEndType.Decode(e.Record()); err == nil {
				r.Stop, r.Diagnostic = stopOf(te.Reason)
			}
		case event.AssistantMessage.Name():
			if p, err := event.AssistantMessage.Decode(e.Record()); err == nil {
				if t := textOf(p.Message); t != "" {
					r.Output = t
				}
			}
		}
	}
	if r.Stop == StopCompleted && a.schema != nil {
		if bad := invalid(a.schema, r.Output); bad != "" {
			r.Stop, r.Diagnostic = StopError, bound("the answer does not satisfy the output schema: "+bad, maxDiagnostic)
		}
	}
	a.mu.Lock()
	a.captured = &r
	a.mu.Unlock()
	a.mark("S3", "capture "+string(r.Stop))
}

// maxDiagnostic bounds a diagnostic (DH-ADR-SUBAGENT-9).
const maxDiagnostic = 4096

// SourceRepair is the inbox source of the one repair message a child whose
// answer does not satisfy its output schema is sent.
const SourceRepair = "subagent-repair"

// invalid is why out, the final answer, is not one JSON value t accepts; ""
// when it is.
func invalid(t *schema.Type, out string) string {
	if !json.Valid([]byte(out)) {
		return "the answer is not one JSON value"
	}
	if is := t.Validate(json.RawMessage(out)); len(is) > 0 {
		return is.Error()
	}
	return ""
}

// answerAs is the task as the child first sees it: with an output schema, it
// asks for a final answer that is one JSON value satisfying the schema, so the
// first attempt knows the shape the repair would otherwise first state.
func (a *activation) answerAs(task string) string {
	if a.schema == nil {
		return task
	}
	return fmt.Sprintf("%s\n\nYour final answer must be one JSON value that satisfies this JSON Schema, with nothing around it: %s", task, a.schema.JSONSchema())
}

// repairText is the one repair message for an answer that is not valid
// because of bad.
func (a *activation) repairText(bad string) string {
	return fmt.Sprintf("Your final answer must be one JSON value that satisfies this JSON Schema, with nothing around it: %s\nIt did not: %s\nReply with the corrected JSON value only.",
		a.schema.JSONSchema(), bound(bad, maxDiagnostic))
}

// repair runs under a.mu when the idle child would close: a run with an
// output schema whose last turn completed with an answer outside it is sent
// one repair message on next-turn and stays open (sent); every local child is
// continuable. A second invalid answer closes, and S3 settles it StopError.
func (a *activation) repair(ag agent.Agent) (sent bool, err error) {
	if a.schema == nil || a.repaired {
		return false, nil
	}
	evs, err := ag.Session().Read(context.Background(), a.from, 0)
	if err != nil {
		return false, err
	}
	out, done := "", false
	for _, e := range evs {
		switch e.Type() {
		case event.TurnEndType.Name():
			te, err := event.TurnEndType.Decode(e.Record())
			done = err == nil && te.Reason.Kind == event.ReasonCompleted
		case event.AssistantMessage.Name():
			if p, err := event.AssistantMessage.Decode(e.Record()); err == nil {
				if t := textOf(p.Message); t != "" {
					out = t
				}
			}
		}
	}
	bad := invalid(a.schema, out)
	if !done || bad == "" {
		return false, nil
	}
	text := a.repairText(bad)
	// The repair's inbox id is the run's, so the one repair is known by the
	// inbox's own state: an append whose flush failed is admitted (the inbox
	// pays its wake once it is durable), and a later send of it is a duplicate.
	id := "repair-" + a.run
	rc, err := agent.Send(context.Background(), ag, agent.ListNextTurn, agent.InboxMessage{ID: id, Source: SourceRepair, By: "subagent.manager", Text: text})
	switch {
	case errors.Is(err, agent.ErrDuplicateMessage):
		a.repaired = true
		if box, ok := agent.InboxOf(ag); ok && slices.ContainsFunc(box.Pending(agent.ListNextTurn), func(m agent.InboxMessage) bool { return m.ID == id }) {
			return true, rouse(ag)
		}
		return false, nil
	case err != nil && rc.Seq != 0:
		a.repaired = true
		a.mark("S1", "repair")
		return false, err
	case err != nil:
		return false, err
	}
	a.repaired = true
	a.mark("S1", "repair")
	return true, nil
}

func stopOf(r event.Reason) (StopReason, string) {
	switch r.Kind {
	case event.ReasonCompleted:
		return StopCompleted, ""
	case event.ReasonAborted, event.ReasonInterrupted:
		return StopAborted, strings.TrimSpace(r.Kind + " " + r.Cause)
	}
	d := r.Kind
	if r.Failure != nil {
		d += ": " + r.Failure.Message
	}
	return StopError, d
}

func textOf(m vocab.Message) string {
	var b strings.Builder
	for _, bl := range m.Blocks() {
		if bl.Text != nil {
			b.WriteString(bl.Text.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// settle is S6 and S7, once: the run leaves its owner and Result unblocks.
func (a *activation) settle() {
	a.once.Do(func() {
		a.mu.Lock()
		var r Result
		switch {
		case a.startErr != nil:
			r = Result{Stop: StopStartFailed, Diagnostic: a.startErr.Error()}
		case a.captured != nil:
			r = *a.captured
		case a.stopped:
			r = Result{Stop: StopAborted, Diagnostic: "stopped by the parent before the run was captured"}
		default:
			r = Result{Stop: StopAborted, Diagnostic: "released before the run was captured"}
		}
		r.Cleanup = CleanupOK
		if a.iso != nil {
			r.Worktree = a.iso.left()
			a.cleanErr = errors.Join(a.cleanErr, a.iso.failed())
		}
		var prefix, suffix string
		if a.expired > 0 {
			prefix = fmt.Sprintf("time limit %s reached; ", a.expired)
		}
		if a.limit != nil {
			a.limit.Stop()
		}
		if a.cleanErr != nil {
			r.Cleanup = CleanupFailed
			suffix = "; cleanup: " + bound(a.cleanErr.Error(), maxDiagnostic/4)
		}
		// The whole diagnostic is bounded (DH-ADR-SUBAGENT-9): the run's own
		// part gives way to the time limit and the cleanup.
		r.Diagnostic = strings.TrimSpace(prefix + bound(r.Diagnostic, max(0, maxDiagnostic-len(prefix)-len(suffix))) + suffix)
		a.result = r
		a.mu.Unlock()
		// S5 record: the settlement is durable in the root's log before the
		// run frees its slot and anyone sees its result. One a manager
		// unloading gave up on is released marked not durable: Result returns
		// it with a subagent/ledger-unavailable error, and no notice tells the
		// creator it completed.
		if err := a.recordSettled(r); err != nil {
			a.mu.Lock()
			a.lost = errorf(CodeLedger, err, "the settlement of %q is not durable", a.child)
			a.result.Diagnostic = bound(strings.TrimSpace(a.result.Diagnostic+"; not recorded: "+err.Error()), maxDiagnostic)
			r = a.result
			a.mu.Unlock()
		}
		a.m.forget(a)
		a.mark("S6", "free")
		if a.lost != nil {
			a.m.paid(a)
			a.mark("S7", "notice withheld")
		} else {
			a.notice(r)
		}
		a.mark("S7", "deliver "+string(r.Stop)+" cleanup "+string(r.Cleanup))
		close(a.settled)
	})
}

func (a *activation) Child() session.ID { return a.child }
func (a *activation) Name() string      { return a.name }
func (a *activation) Agent() agent.Agent {
	if a.h == nil {
		return nil
	}
	return a.h.Agent()
}

// Result is the settlement, and with it a subagent/ledger-unavailable error
// when it was released though not durable (the manager unloading).
func (a *activation) Result(ctx context.Context) (Result, error) {
	select {
	case <-a.settled:
		return a.result, a.lost
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

func (a *activation) Dispose(ctx context.Context) error {
	a.begin()
	a.fiber.Dispose()
	select {
	case <-a.settled:
	case <-ctx.Done():
		return ctx.Err()
	}
	a.watch.Wait()
	return nil
}

func (m *manager) forget(a *activation) {
	m.mu.Lock()
	if m.acts[a.child] == a {
		delete(m.acts, a.child)
		a.tree.active--
	}
	m.mu.Unlock()
}

func (m *manager) OwnerOf(child session.ID) (*cordis.Context, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.acts[child]
	if !ok {
		return nil, false
	}
	return a.owner, true
}

func (m *manager) of(owner *cordis.Context) []*activation {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*activation
	for _, a := range m.acts {
		if a.owner == owner {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(x, y *activation) int { return strings.Compare(string(x.child), string(y.child)) })
	return out
}

func (m *manager) Children(owner *cordis.Context) []session.ID {
	var out []session.ID
	for _, a := range m.of(owner) {
		out = append(out, a.child)
	}
	return out
}

// WaitQuiet returns once every child of owner is idle with no waking input.
// A start still in progress is waited for, and children reserved meanwhile
// are waited for in turn: it returns on a snapshot that brought nothing new.
func (m *manager) WaitQuiet(ctx context.Context, owner *cordis.Context) error {
	seen := map[*activation]bool{}
	for {
		fresh := false
		for _, a := range m.of(owner) {
			if seen[a] {
				continue
			}
			fresh = true
			select {
			case <-a.ready:
			case <-ctx.Done():
				return ctx.Err()
			}
			if a.runner != nil {
				// An external child is quiet once its watcher has seen its
				// last run end: a repair run started after the first ended
				// is waited for too. A start that failed has no watcher.
				a.mu.Lock()
				quiet := a.quiet
				a.mu.Unlock()
				if quiet != nil {
					select {
					case <-quiet:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			} else if a.h != nil {
				if err := agent.WaitIdle(ctx, a.h.Agent()); err != nil && ctx.Err() != nil {
					return err
				}
			}
			seen[a] = true
		}
		if !fresh {
			return nil
		}
	}
}

// closeAll is the manager unloading: it refuses new runs and, under the same
// lock, takes every run admitted so far, starts still in progress included;
// each is waited for, released and settled before closeAll returns.
func (m *manager) closeAll() {
	m.mu.Lock()
	if !m.closing {
		close(m.refusing)
	}
	m.closing = true
	acts := make([]*activation, 0, len(m.acts))
	for _, a := range m.acts {
		acts = append(acts, a)
	}
	m.mu.Unlock()
	for _, a := range acts {
		<-a.ready
		if a.fiber == nil {
			continue
		}
		a.fiber.Dispose()
		<-a.settled
		a.watch.Wait()
	}
}

func mint() session.ID { return session.ID("sub_" + hex8()) }

func hex8() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
