package worktree

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Namespace holds the operation journal, which is also the record of what each
// session owns: it outlives the session, so a deleted session's worktree is
// still known.
const Namespace = "worktree.ops"

// Kind is what an operation does.
type Kind string

// The operation kinds. An enter row is not an operation: it says its session
// is in the worktree.
const (
	KindCreate  Kind = "create"
	KindEnter   Kind = "enter"
	KindRestore Kind = "restore"
	KindCleanup Kind = "cleanup"
)

// OpState is how an operation stands.
type OpState string

// The operation states. Done is an owned worktree with nothing outstanding,
// Retained one cleanup left in place (Reason says why), Removed an archived
// session's worktree that Restore can bring back, and Uncertain an operation a
// crash or a failed rollback cut short: nothing removes it by itself.
const (
	Running   OpState = "running"
	Done      OpState = "done"
	Retained  OpState = "retained"
	Removed   OpState = "removed"
	Uncertain OpState = "uncertain"
)

// The reasons a worktree is retained.
const (
	ReasonDirty        = "dirty"
	ReasonLocked       = "locked"
	ReasonDetached     = "detached"
	ReasonReferenced   = "referenced"
	ReasonOtherBranch  = "other-branch"
	ReasonUnregistered = "unregistered"
	ReasonFailed       = "failed"
)

// Op is one journal row: one owned worktree and the last operation on it, or who
// is in one.
type Op struct {
	ID         string     `json:"id"`
	Session    session.ID `json:"session"`
	Kind       Kind       `json:"kind"`
	State      OpState    `json:"state"`
	Reason     string     `json:"reason,omitempty"`
	Path       string     `json:"path"`
	Branch     string     `json:"branch"`
	Base       string     `json:"base"`
	Repository string     `json:"repository"`
	CommonDir  string     `json:"commonDir"`
	Instance   string     `json:"instance"`
	Error      string     `json:"error,omitempty"`
	At         time.Time  `json:"at"`
}

// Commands are the two Git commands with which a person removes what op left.
func (o Op) Commands() []string {
	return []string{
		fmt.Sprintf("git -C %q worktree remove %q", o.Repository, o.Path),
		fmt.Sprintf("git -C %q branch -d %q", o.Repository, o.Branch),
	}
}

// Home is the home database the journal is kept in: kv's, with the liveness
// probe and the duty lease of the start-up sweep.
type Home interface {
	kv.DB
	Instance() string
	Alive(ctx context.Context, tx *sql.Tx, instance string) (bool, error)
	RunDuty(ctx context.Context, name string, every time.Duration, fn func(context.Context) error) (bool, error)
	ReleaseDuty(ctx context.Context, name string) error
}

type journal struct {
	ns   *kv.Namespace[Op]
	home Home
	now  func() time.Time
}

func openJournal(ctx context.Context, h Home) (*journal, error) {
	ns, err := kv.Open(ctx, h, kv.Spec[Op]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &journal{ns: ns, home: h, now: time.Now}, nil
}

// put writes o, stamped with this instance and the time.
func (j *journal) put(ctx context.Context, o Op) error {
	o.Instance, o.At = j.home.Instance(), j.now().UTC()
	return j.ns.Update(ctx, func(tx *kv.Txn[Op]) error { return tx.Put(o.ID, o) })
}

// claim turns row id from the state it was read in into running kind; false
// when another operation changed it first.
func (j *journal) claim(ctx context.Context, o Op, kind Kind) (Op, bool, error) {
	ok := false
	next := o
	next.Kind, next.State, next.Reason, next.Error = kind, Running, "", ""
	next.Instance, next.At = j.home.Instance(), j.now().UTC()
	err := j.ns.Update(ctx, func(tx *kv.Txn[Op]) error {
		cur, found, err := tx.Get(o.ID)
		if ok = err == nil && found && cur == o; !ok {
			return err
		}
		return tx.Put(o.ID, next)
	})
	return next, ok && err == nil, err
}

func (j *journal) drop(ctx context.Context, id string) error {
	return j.ns.Update(ctx, func(tx *kv.Txn[Op]) error { return tx.Delete(id) })
}

// rows are the journal's rows that keep says yes to, read fresh.
func (j *journal) rows(ctx context.Context, keep func(Op) bool) ([]Op, error) {
	if err := j.ns.Fresh(ctx); err != nil {
		return nil, err
	}
	var out []Op
	for _, k := range j.ns.Keys() {
		o, ok, err := j.ns.Get(k)
		if err != nil {
			return nil, err
		}
		if ok && keep(o) {
			out = append(out, o)
		}
	}
	return out, nil
}

// sweep turns the running rows of dead instances into uncertain ones, and
// returns them.
func (j *journal) sweep(ctx context.Context) ([]Op, error) {
	running, err := j.rows(ctx, func(o Op) bool { return o.State == Running && o.Instance != j.home.Instance() })
	if err != nil {
		return nil, err
	}
	var out []Op
	for _, o := range running {
		live := true
		if err := j.home.WriteTx(ctx, func(tx *sql.Tx) (err error) {
			live, err = j.home.Alive(ctx, tx, o.Instance)
			return err
		}); err != nil {
			return out, err
		}
		if live {
			continue
		}
		o.State, o.Error = Uncertain, fmt.Sprintf("the host stopped during %s", o.Kind)
		if err := j.put(ctx, o); err != nil {
			return out, err
		}
		out = append(out, o)
	}
	return out, nil
}
