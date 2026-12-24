package worktree

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Namespace holds the operation journal, which is also the record of what each
// session owns: it outlives the session, so a deleted session's worktree is
// still known.
const Namespace = "worktree.ops"

// Kind is what an operation does.
type Kind string

// The operation kinds. An enter and a move row are no operations: they say their
// session is in the worktree, or that its directory is moving there.
const (
	KindCreate  Kind = "create"
	KindEnter   Kind = "enter"
	KindMove    Kind = "move"
	KindRestore Kind = "restore"
	KindCleanup Kind = "cleanup"
)

// visit reports whether a row of kind k names a visitor, not an operation.
func (k Kind) visit() bool { return k == KindEnter || k == KindMove }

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
	ReasonReplaced     = "replaced"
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
	// Network is whether the creator's Git could reach the network; the cleanup's
	// gets the same.
	Network  bool      `json:"network,omitempty"`
	Instance string    `json:"instance"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
	// Made is when the create began: no session was in the checkout before.
	Made time.Time `json:"made,omitzero"`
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

// each calls fn with every row of tx.
func each(tx *kv.Txn[Op], fn func(Op) error) error {
	for _, k := range tx.Keys() {
		o, ok, err := tx.Get(k)
		if err == nil && ok {
			err = fn(o)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// begin claims o.Path for a create: nothing may be there and no operation may be
// unfinished on it. A settled row of an absent checkout owns nothing any more
// and goes, so one path has one owner.
func (j *journal) begin(ctx context.Context, o Op) error {
	o.Instance, o.At = j.home.Instance(), j.now().UTC()
	return j.ns.Update(ctx, func(tx *kv.Txn[Op]) error {
		if _, err := os.Lstat(o.Path); err == nil {
			return herr.Newf(CodeAlreadyExists, "%s exists", o.Path)
		}
		if err := each(tx, func(x Op) error {
			switch {
			case x.Kind.visit() || !same(x.Path, o.Path):
				return nil
			case x.State == Running || x.State == Uncertain:
				return herr.Newf(CodeAlreadyExists, "worktree %s has an unfinished %s (%s)", o.Path, x.Kind, x.ID)
			}
			return tx.Delete(x.ID)
		}); err != nil {
			return err
		}
		return tx.Put(o.ID, o)
	})
}

// hold writes the enter row o, unless an operation other than own runs on the
// path. claim makes the opposite check, so of an entry and a cleanup on any two
// hosts of the home the later one gives way.
func (j *journal) hold(ctx context.Context, o Op, own string) error {
	o.Instance, o.At = j.home.Instance(), j.now().UTC()
	return j.ns.Update(ctx, func(tx *kv.Txn[Op]) error {
		if err := each(tx, func(x Op) error {
			if x.Kind != KindEnter && x.State == Running && x.ID != own && same(x.Path, o.Path) {
				return herr.Newf(CodeUncertain, "worktree %s has an unfinished %s (%s)", o.Path, x.Kind, x.ID)
			}
			return nil
		}); err != nil {
			return err
		}
		return tx.Put(o.ID, o)
	})
}

// claim turns o from the state it was read in into running kind; false when
// another operation changed it first. used is true when a cleanup finds another
// session in the worktree: next is then retained, and nothing is left to write,
// since from here on that session may leave and another host clean up.
func (j *journal) claim(ctx context.Context, o Op, kind Kind) (next Op, ok, used bool, err error) {
	err = j.ns.Update(ctx, func(tx *kv.Txn[Op]) error {
		next, ok, used = o, false, false
		next.Kind, next.State, next.Reason, next.Error = kind, Running, "", ""
		next.Instance, next.At = j.home.Instance(), j.now().UTC()
		cur, found, err := tx.Get(o.ID)
		if err != nil || !found || cur != o {
			return err
		}
		if kind == KindCleanup {
			if err := each(tx, func(x Op) error {
				used = used || x.Kind == KindEnter && x.Session != o.Session && same(x.Path, o.Path)
				return nil
			}); err != nil {
				return err
			}
		}
		if ok = !used; used {
			next.State, next.Reason = Retained, ReasonReferenced
		}
		return tx.Put(o.ID, next)
	})
	return next, ok && err == nil, used && err == nil, err
}

// moving writes the move row o of a session whose directory moves into owned, the
// operation rows of the checkouts around it; it refuses while a cleanup of one
// runs. A cleanup claims its row first and looks for move rows after, so of the
// two, on any hosts of the home, the later one gives way.
func (j *journal) moving(ctx context.Context, o Op, owned []Op) error {
	o.Instance, o.At = j.home.Instance(), j.now().UTC()
	return j.ns.Update(ctx, func(tx *kv.Txn[Op]) error {
		for _, x := range owned {
			cur, ok, err := tx.Get(x.ID)
			if err != nil {
				return err
			}
			if ok && cur.Kind == KindCleanup && cur.State == Running {
				return herr.Newf(CodeUncertain, "worktree %s is being removed", x.Path)
			}
		}
		return tx.Put(o.ID, o)
	})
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

func (j *journal) alive(ctx context.Context, instance string) (live bool, err error) {
	if instance == j.home.Instance() {
		return true, nil
	}
	err = j.home.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		live, err = j.home.Alive(ctx, tx, instance)
		return err
	})
	return live, err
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
		live, err := j.alive(ctx, o.Instance)
		if err != nil {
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
