package subagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
)

// Option tunes New.
type Option func(*manager)

// WithSessions keeps the lineage ledger (DH-D-SUBAGENT-2) in the root's log
// through s and reads depths, roots and the creator's working directory from
// it. Without it a child of an agent is refused; a component's own child is
// recorded nowhere.
func WithSessions(s session.Service) Option { return func(m *manager) { m.sessions = s } }

// WithConfig sets the tree bounds (DH-D-SUBAGENT-3); zero fields are defaults.
func WithConfig(c Config) Option { return func(m *manager) { m.cfg = c.withDefaults() } }

// maxLineage bounds the walk from a creator up to its root.
const maxLineage = 64

// treeKey names a tree: its root session, or for a creator that is no agent
// the owner standing in for one. An owner-keyed tree lives as long as its
// owner (treeLocked).
type treeKey struct {
	root  session.ID
	owner *cordis.Context
}

// tree is one delegation tree's counters, guarded by the manager's mu. seedMu
// serialises the one read of the root's ledger that feeds them at first use.
type tree struct {
	seedMu sync.Mutex
	seeded bool
	// active are the tree's unsettled runs (its slots); starts every run it
	// ever recorded, the ledger's included.
	active, starts int
}

// header is the header of session id, live or stored; false with a nil error
// is a session that does not exist, and any other read failure is returned.
func (m *manager) header(ctx context.Context, id session.ID) (session.Header, bool, error) {
	if s, ok := m.sessions.Get(id); ok {
		return s.Header(), true, nil
	}
	r, done, err := m.sessions.OpenRead(ctx, id)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return session.Header{}, false, nil
	}
	if err != nil {
		return session.Header{}, false, err
	}
	defer done()
	return r.Header(), true, nil
}

// lineage is the tree root of a run created by creator and the child's depth,
// the creator's plus one. A creator that is no agent roots nothing. The
// creator and each ancestor must be read: a header that cannot be, or a
// session that is gone, fails the start (subagent/ledger-unavailable) rather
// than guess a depth or a root, which would bypass the depth limit or split
// the tree's budget.
func (m *manager) lineage(ctx context.Context, creator agent.Ref) (session.ID, int, error) {
	if creator.IsZero() {
		return "", 1, nil
	}
	root, depth := creator.Session, 0
	for i := range maxLineage {
		h, ok, err := m.header(ctx, root)
		if err == nil && !ok {
			err = store.ErrNotFound
		}
		if err != nil {
			return "", 0, errorf(CodeLedger, err, "reading the lineage of creator %q at %q", creator.Session, root)
		}
		if i == 0 {
			depth = h.DelegationDepth + 1
		}
		if h.Origin != "subagent" || h.Creator == "" {
			return root, depth, nil
		}
		root = session.ID(h.Creator)
	}
	return "", 0, errorf(CodeLedger, nil, "the lineage of creator %q is deeper than %d", creator.Session, maxLineage)
}

// workdirOf is the working directory of session id now (the workingDirectory
// fold of its header and its workspace-root/change events): a child starts
// where its creator is when it is admitted.
func (m *manager) workdirOf(ctx context.Context, id session.ID) (workdir.WorkingDirectory, error) {
	if s, ok := m.sessions.Get(id); ok {
		return foldWorkdir(ctx, s)
	}
	r, done, err := m.sessions.OpenRead(ctx, id)
	if err != nil {
		return workdir.WorkingDirectory{}, err
	}
	defer done()
	return foldWorkdir(ctx, r)
}

func foldWorkdir(ctx context.Context, r session.ReadSession) (workdir.WorkingDirectory, error) {
	def := workdir.FoldView()
	w := def.Init(r.Header())
	const page = 256
	for from := session.Offset(0); from < r.Len(); {
		evs, err := r.Read(ctx, from, page)
		if err != nil {
			return workdir.WorkingDirectory{}, err
		}
		if len(evs) == 0 {
			break
		}
		for _, ev := range evs {
			if ev.Type() == workdir.ChangeType.Name() {
				w, _ = def.Apply(w, ev)
			}
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	return w, nil
}

// tree is the tree of key, created on first use; the caller holds m.mu.
//
// A tree keyed by an owner (a creator that is no agent) has no ledger, so
// its counters, MaxStartsPerTree's included, last for the owner's lifetime
// only: the entry is released once that lifetime ends, and a later owner
// starts a fresh tree. Runs still active keep their own pointer to the
// released tree and settle against it. An owner already ended when its tree
// is created releases it at once; its start is refused inactive anyway.
func (m *manager) treeLocked(k treeKey) *tree {
	t, ok := m.trees[k]
	if !ok {
		t = &tree{}
		m.trees[k] = t
		if k.owner != nil {
			context.AfterFunc(k.owner.Lifetime(), func() { m.releaseTree(k, t) })
		}
	}
	return t
}

// releaseTree drops the entry of key k if it is still t.
func (m *manager) releaseTree(k treeKey, t *tree) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trees[k] == t {
		delete(m.trees, k)
	}
}

// ledger is root's delegation fold, live or stored.
func (m *manager) ledger(ctx context.Context, root session.ID) (Ledger, error) {
	if s, ok := m.sessions.Get(root); ok {
		return ReadLedger(ctx, s)
	}
	r, done, err := m.sessions.OpenRead(ctx, root)
	if err != nil {
		return Ledger{}, err
	}
	defer done()
	return ReadLedger(ctx, r)
}

// seed feeds t from root's ledger once: its start count, and an interrupted
// settlement for every run a dead host left open (DH-T-SUBAGENT-7). It runs
// before the tree's first admission in this manager, so no open run is ours.
func (m *manager) seed(ctx context.Context, root session.ID, t *tree) error {
	t.seedMu.Lock()
	defer t.seedMu.Unlock()
	if t.seeded || root == "" || m.sessions == nil {
		t.seeded = true
		return nil
	}
	l, err := m.ledger(ctx, root)
	if err != nil {
		return errorf(CodeLedger, err, "reading the ledger of root %q", root)
	}
	for _, r := range l.Running() {
		if err := m.record(ctx, root, SettledType, Interrupted(r)); err != nil {
			return errorf(CodeLedger, err, "closing run %q of root %q", r.Run, root)
		}
	}
	m.mu.Lock()
	t.starts += l.Starts()
	m.mu.Unlock()
	t.seeded = true
	return nil
}

// admitLocked is A2's bounds check: a slot and a start from t, or the
// refusal; the caller holds m.mu.
func (m *manager) admitLocked(t *tree) error {
	switch {
	case over(t.active, m.cfg.MaxActive):
		return errorf(CodeLimitFanOut, nil, "the tree already runs %d children, its limit; wait for one to finish", t.active)
	case over(t.starts, m.cfg.MaxStartsPerTree):
		return errorf(CodeLimitTotalWork, nil, "the tree already started %d runs, its limit", t.starts)
	}
	t.active++
	t.starts++
	return nil
}

// record appends one ledger event to root's log and flushes it.
func record[T any](ctx context.Context, m *manager, root session.ID, typ *event.Type[T], v T) error {
	if err := appendLedger(ctx, m, root, typ, v); err != nil {
		return err
	}
	return m.flush(ctx, root, typ.Name())
}

// appendLedger appends one ledger event to root's log.
func appendLedger[T any](ctx context.Context, m *manager, root session.ID, typ *event.Type[T], v T) error {
	if m.fault != nil {
		if err := m.fault(typ.Name()); err != nil {
			return err
		}
	}
	d, err := typ.Draft(v)
	if err != nil {
		return err
	}
	out, err := m.sessions.RecordLogOnly(ctx, root, []event.Draft{d}, session.LogOnlyOptions{})
	if err != nil {
		return err
	}
	if out.Route != session.LogOnlyApplied {
		return fmt.Errorf("the root's log took %s as %s", typ.Name(), out.Route)
	}
	return nil
}

// flush makes what was appended to a live root's log durable; the fault seam
// sees it as typ+"/flush". An unheld root's append was durable already.
func (m *manager) flush(ctx context.Context, root session.ID, typ string) error {
	if m.fault != nil {
		if err := m.fault(typ + "/flush"); err != nil {
			return err
		}
	}
	if s, ok := m.sessions.Get(root); ok {
		_, err := s.Flush(ctx)
		return err
	}
	return nil
}

func (m *manager) record(ctx context.Context, root session.ID, typ *event.Type[Settled], v Settled) error {
	return record(ctx, m, root, typ, v)
}

// recordStart is A3: subagent/started, flushed before any session of the run
// exists. A failure gives back the slot and the start; nothing starts.
func (a *activation) recordStart(s Spec) error {
	if a.root == "" || a.m.sessions == nil {
		return nil
	}
	v := Started{Run: a.run, Child: a.child, Creator: s.Creator.Session, ToolCall: s.ToolCall, Name: a.name,
		Provider: a.provider, Kind: a.seed.Kind, Depth: a.depth, Continues: a.continues, Message: a.message}
	if a.isolated {
		v.Isolation = IsolationWorktree
	}
	if s.Model != nil {
		v.Route = string(s.Model.Route)
	}
	if err := record(context.Background(), a.m, a.root, StartedType, v); err != nil {
		a.m.mu.Lock()
		a.tree.starts--
		a.m.mu.Unlock()
		return errorf(CodeLedger, err, "recording the start of %q in root %q", a.child, a.root)
	}
	a.m.mu.Lock()
	a.m.placeLocked(a)
	a.m.mu.Unlock()
	a.mu.Lock()
	a.recorded = true
	a.mu.Unlock()
	return nil
}

// recordSettled is S5: subagent/settled, flushed before S6 and S7. A failure
// is retried, with a doubling wait up to maxRetry, until the record is
// durable: the run keeps its slot and its result stays unreleased meanwhile.
// An append that succeeded is not repeated; only its flush is retried. Only
// a manager that is unloading gives up after a failure: the error is
// returned, the settlement is released as not durable (settle), and the run
// stays open in the ledger for the next seed of its tree to close as
// interrupted.
func (a *activation) recordSettled(r Result) error {
	a.mu.Lock()
	recorded := a.recorded
	a.mu.Unlock()
	if !recorded {
		a.mark("S5", "record none")
		return nil
	}
	v := Settled{Run: a.run, Child: a.child, Stop: r.Stop, Diagnostic: r.Diagnostic,
		Output: bound(r.Output, a.m.cfg.NoticeMaxBytes), Cleanup: r.Cleanup, Usage: r.Usage, Confined: r.Confined, Worktree: r.Worktree}
	ctx := context.Background()
	wait, appended := a.m.retry, false
	for {
		err := error(nil)
		if !appended {
			err = appendLedger(ctx, a.m, a.root, SettledType, v)
			appended = err == nil
		}
		if err == nil {
			err = a.m.flush(ctx, a.root, SettledType.Name())
		}
		if err == nil {
			break
		}
		a.mark("S5", "record failed")
		if a.m.isClosing() {
			slog.Error("subagent: subagent/settled is not durable; the manager is unloading", "run", a.run, "child", a.child, "err", err)
			a.mark("S5", "record abandoned")
			return err
		}
		slog.Warn("subagent: recording subagent/settled failed; retrying", "run", a.run, "child", a.child, "in", wait, "err", err)
		select {
		case <-time.After(wait):
		case <-a.m.stopping():
		}
		wait = min(2*wait, maxRetry)
	}
	a.mark("S5", "record "+string(r.Stop))
	return nil
}

// maxRetry bounds the wait between S5's attempts.
const maxRetry = 5 * time.Second

// isClosing is a manager unloading: closeAll began, or the component's
// lifetime ended. The lifetime ends when the unload begins, before the
// dependents' teardown releases their runs, so a run settled by that
// teardown does not retry S5 forever while it holds the unload back.
func (m *manager) isClosing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closingLocked()
}

func (m *manager) closingLocked() bool {
	return m.closing || (m.life != nil && m.life.Err() != nil)
}

// stopping is closed once the component's lifetime ends; never for a manager
// built by New alone.
func (m *manager) stopping() <-chan struct{} {
	if m.life == nil {
		return nil
	}
	return m.life.Done()
}

// recover closes, when root is created or resumed, the runs its ledger left
// open (DH-T-SUBAGENT-7): it seeds root's tree before the root accepts
// input, so a restarted root that never delegates again keeps no stale run.
// A child (a session of origin subagent) roots no tree and is skipped.
func (m *manager) recover(ctx context.Context, s session.ReadSession) error {
	if m.sessions == nil {
		return nil
	}
	if h := s.Header(); h.Origin == "subagent" && h.Creator != "" {
		return nil
	}
	m.mu.Lock()
	t := m.treeLocked(treeKey{root: s.ID()})
	m.mu.Unlock()
	return m.seed(ctx, s.ID(), t)
}

// watchRoots runs recover for every agent created under ctx, before it
// accepts input; the handle unbinds.
func (m *manager) watchRoots(ctx *cordis.Context) (*cordis.EffectHandle, error) {
	return agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		return m.recover(context.Background(), n.Agent.Session())
	})
}

// bound cuts s to at most n bytes on a rune boundary; n < 0 keeps it whole.
func bound(s string, n int) string {
	if n < 0 || len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
