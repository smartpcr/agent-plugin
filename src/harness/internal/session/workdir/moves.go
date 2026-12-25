package workdir

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// CodeRemoving: the directory is being removed, so no session may move, start or
// be opened there.
const CodeRemoving herr.Reason = "workdir/removing"

// MovesNamespace holds the moves under way and the directories being removed.
const MovesNamespace = "workdir.moves"

// Home is the home database: kv's, with the liveness probe of its hosts.
type Home interface {
	kv.DB
	Instance() string
	Alive(ctx context.Context, tx *sql.Tx, instance string) (bool, error)
}

// intent is one row: session Session is moving to Path, or Path is being removed.
type intent struct {
	Session  session.ID `json:"session,omitempty"`
	Path     string     `json:"path"`
	Removing bool       `json:"removing,omitempty"`
	Instance string     `json:"instance"`
}

// Moves is where the hosts of one home agree on who moves into a directory and
// who removes it. The component guards every host's moves with it, whatever else
// the host mounts; whoever removes a directory a session may be in calls Remove.
type Moves struct {
	ns   *kv.Namespace[intent]
	home Home
}

// OpenMoves opens the home's record of moves.
func OpenMoves(ctx context.Context, h Home) (*Moves, error) {
	ns, err := kv.Open(ctx, h, kv.Spec[intent]{Namespace: MovesNamespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &Moves{ns: ns, home: h}, nil
}

// dead are the instances of rows whose host has stopped: their rows say nothing.
func (m *Moves) dead(ctx context.Context) (map[string]bool, error) {
	if err := m.ns.Fresh(ctx); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, k := range m.ns.Keys() {
		if x, ok, err := m.ns.Get(k); err != nil {
			return nil, err
		} else if ok && x.Instance != m.home.Instance() {
			seen[x.Instance] = false
		}
	}
	if len(seen) == 0 {
		return seen, nil
	}
	return seen, m.home.WriteTx(ctx, func(tx *sql.Tx) error {
		for i := range seen {
			live, err := m.home.Alive(ctx, tx, i)
			if err != nil {
				return err
			}
			seen[i] = !live
		}
		return nil
	})
}

// update runs fn in one transaction with the rows of running hosts, after it
// deleted the others.
func (m *Moves) update(ctx context.Context, fn func(tx *kv.Txn[intent], live []intent) error) error {
	dead, err := m.dead(ctx)
	if err != nil {
		return err
	}
	return m.ns.Update(ctx, func(tx *kv.Txn[intent]) error {
		var live []intent
		for _, k := range tx.Keys() {
			x, ok, err := tx.Get(k)
			switch {
			case err != nil:
				return err
			case ok && dead[x.Instance]:
				if err := tx.Delete(k); err != nil {
					return err
				}
			case ok:
				live = append(live, x)
			}
		}
		return fn(tx, live)
	})
}

// dropped deletes row key, also when ctx has ended. A row that stays counts
// until this host stops, which only keeps a directory longer.
func (m *Moves) dropped(ctx context.Context, key string) func() {
	return func() {
		_ = m.ns.Update(context.WithoutCancel(ctx), func(tx *kv.Txn[intent]) error { return tx.Delete(key) })
	}
}

func refuse(live []intent, dir string) error {
	for _, x := range live {
		if x.Removing && Inside(x.Path, dir) {
			return herr.Newf(CodeRemoving, "%s is being removed", x.Path)
		}
	}
	return nil
}

func moveKey(id session.ID) string { return "move-" + string(id) }

// Guard is the Guard of every host: a move into a directory being removed is
// refused, and one under way is on record until its log has it on disk.
func (m *Moves) Guard(ctx context.Context, id session.ID, dir string) (settled func(), err error) {
	dir = Resolved(dir)
	err = m.update(ctx, func(tx *kv.Txn[intent], live []intent) error {
		if err := refuse(live, dir); err != nil {
			return err
		}
		return tx.Put(moveKey(id), intent{Session: id, Path: dir, Instance: m.home.Instance()})
	})
	if err != nil {
		return nil, err
	}
	return m.dropped(ctx, moveKey(id)), nil
}

// Admit refuses a session that becomes live, new or reopened, in a directory
// being removed; at gives the session's directory, and is asked only while
// something is being removed. The store has the session and this host's lease on
// it already, so either this sees the removal or the remover, which reads the
// store after Remove, sees the session held.
func (m *Moves) Admit(ctx context.Context, at func() (string, error)) error {
	dead, err := m.dead(ctx)
	if err != nil {
		return err
	}
	var live []intent
	for _, k := range m.ns.Keys() {
		if x, ok, err := m.ns.Get(k); err != nil {
			return err
		} else if ok && x.Removing && !dead[x.Instance] {
			live = append(live, x)
		}
	}
	if len(live) == 0 {
		return nil
	}
	dir, err := at()
	if err != nil || dir == "" {
		return err
	}
	return refuse(live, Resolved(dir))
}

// Remove says that dir is about to be removed for session owner: until done is
// called, or this host stops, no session of the home moves, starts or is opened
// there. busy is true, and nothing is said, when another session is moving there
// already. Every move that was finished before, and the lease of every session
// that is open, is in the store by the time this returns.
func (m *Moves) Remove(ctx context.Context, dir string, owner session.ID) (done func(), busy bool, err error) {
	dir = Resolved(dir)
	key := "remove-" + dir
	err = m.update(ctx, func(tx *kv.Txn[intent], live []intent) error {
		busy = false
		for _, x := range live {
			busy = busy || !x.Removing && x.Session != owner && Inside(dir, x.Path)
		}
		if busy {
			return nil
		}
		return tx.Put(key, intent{Session: owner, Path: dir, Removing: true, Instance: m.home.Instance()})
	})
	if err != nil || busy {
		return nil, busy && err == nil, err
	}
	return m.dropped(ctx, key), false, nil
}

// Inside reports whether path is root or below it.
func Inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// Resolved is path with the links and short names of its longest existing part
// resolved, so paths a program printed compare with paths a user typed.
func Resolved(path string) string {
	rest := ""
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		if p == filepath.Dir(p) {
			return filepath.Clean(path)
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// liveMoves is the Moves of whichever store is mounted when a call is made; a
// store that is not a home database has one host, and needs none.
type liveMoves struct {
	ctx *cordis.Context
	mu  sync.Mutex
	m   *Moves
}

func (l *liveMoves) get(ctx context.Context) (*Moves, error) {
	st, _ := session.StoreKey.Lookup(l.ctx)
	h, ok := st.(Home)
	if !ok {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m != nil && l.m.home == h {
		return l.m, nil
	}
	m, err := OpenMoves(ctx, h)
	if err == nil {
		l.m = m
	}
	return m, err
}

func (l *liveMoves) guard(ctx context.Context, id session.ID, dir string) (func(), error) {
	m, err := l.get(ctx)
	if m == nil || err != nil {
		return nil, err
	}
	return m.Guard(ctx, id, dir)
}

func (l *liveMoves) admit(ctx context.Context, at func() (string, error)) error {
	m, err := l.get(ctx)
	if m == nil || err != nil {
		return err
	}
	return m.Admit(ctx, at)
}
