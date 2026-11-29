package transcript

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Row is one projection row: a node of a session as folded through Last.
type Row struct {
	Session string
	NodeKey NodeKey
	Kind    string
	// Seq is the node's start; Last its newest evidence.
	Seq, Last event.Seq
	Turn      int
	Body      State
}

// mark is a session's fold position: the seq the projection has folded up to
// (exclusive), the turn open there and the registry signature folded with.
type mark struct {
	Next event.Seq
	Turn int
	Defs string
}

// cut is one consistent read of a session's projection. Rows come in
// (seq, node key) order: nodes sharing a start seq in node key order.
type cut interface {
	mark() (mark, error)
	get(key NodeKey) (Row, bool, error)
	// desc calls each with rows starting before before, newest first, until
	// each returns false.
	desc(before event.Seq, each func(Row) bool) error
	// asc calls each with rows starting at from or later, oldest first.
	asc(from event.Seq, each func(Row) bool) error
}

// backend keeps the projection rows.
type backend interface {
	view(ctx context.Context, sid string, fn func(cut) error) error
	// commit writes rows and moves the mark from `from` to `to`; errMoved when
	// the stored mark is no longer from (another writer folded first).
	commit(ctx context.Context, sid string, from, to mark, rows []Row) error
	// reset drops sid's rows and moves the mark from `from` to the start,
	// folded with defs; errMoved as commit.
	reset(ctx context.Context, sid string, from mark, defs string) error
}

var errMoved = errors.New("transcript: the projection moved")

// dbBackend is the projection on storage.db: tables transcript_node and
// transcript_fold (session store layout 9).
type dbBackend struct{ db kv.DB }

type txCut struct {
	ctx context.Context
	tx  *sql.Tx
	sid string
}

func (b dbBackend) view(ctx context.Context, sid string, fn func(cut) error) error {
	return b.db.ReadTx(ctx, func(tx *sql.Tx) error { return fn(txCut{ctx, tx, sid}) })
}

func (c txCut) mark() (mark, error) {
	var m mark
	err := c.tx.QueryRowContext(c.ctx, `SELECT next_seq, turn, defs FROM transcript_fold WHERE session = ?`, c.sid).Scan(&m.Next, &m.Turn, &m.Defs)
	if errors.Is(err, sql.ErrNoRows) {
		return mark{}, nil
	}
	return m, err
}

const rowColumns = `node_key, kind, seq, last, turn, body`

func (c txCut) scan(rows *sql.Rows, each func(Row) bool) error {
	defer rows.Close()
	for rows.Next() {
		r := Row{Session: c.sid}
		var body string
		if err := rows.Scan(&r.NodeKey, &r.Kind, &r.Seq, &r.Last, &r.Turn, &body); err != nil {
			return err
		}
		r.Body = State(body)
		if !each(r) {
			break
		}
	}
	return rows.Err()
}

func (c txCut) get(key NodeKey) (Row, bool, error) {
	rows, err := c.tx.QueryContext(c.ctx, `SELECT `+rowColumns+` FROM transcript_node WHERE session = ? AND node_key = ?`, c.sid, string(key))
	if err != nil {
		return Row{}, false, err
	}
	var out Row
	var found bool
	err = c.scan(rows, func(r Row) bool { out, found = r, true; return false })
	return out, found, err
}

func (c txCut) desc(before event.Seq, each func(Row) bool) error {
	rows, err := c.tx.QueryContext(c.ctx, `SELECT `+rowColumns+` FROM transcript_node WHERE session = ? AND seq < ? ORDER BY seq DESC, node_key DESC`, c.sid, int64(before))
	if err != nil {
		return err
	}
	return c.scan(rows, each)
}

func (c txCut) asc(from event.Seq, each func(Row) bool) error {
	rows, err := c.tx.QueryContext(c.ctx, `SELECT `+rowColumns+` FROM transcript_node WHERE session = ? AND seq >= ? ORDER BY seq, node_key`, c.sid, int64(from))
	if err != nil {
		return err
	}
	return c.scan(rows, each)
}

func (b dbBackend) commit(ctx context.Context, sid string, from, to mark, rows []Row) error {
	return b.db.WriteTx(ctx, func(tx *sql.Tx) error {
		now, err := txCut{ctx, tx, sid}.mark()
		if err != nil {
			return err
		}
		if now != from {
			return errMoved
		}
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO transcript_node (session, `+rowColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (session, node_key) DO UPDATE SET kind = excluded.kind, seq = excluded.seq, last = excluded.last, turn = excluded.turn, body = excluded.body`,
				sid, string(r.NodeKey), r.Kind, int64(r.Seq), int64(r.Last), r.Turn, string(r.Body)); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO transcript_fold (session, next_seq, turn, defs) VALUES (?, ?, ?, ?)
ON CONFLICT (session) DO UPDATE SET next_seq = excluded.next_seq, turn = excluded.turn, defs = excluded.defs`, sid, int64(to.Next), to.Turn, to.Defs)
		return err
	})
}

func (b dbBackend) reset(ctx context.Context, sid string, from mark, defs string) error {
	return b.db.WriteTx(ctx, func(tx *sql.Tx) error {
		now, err := txCut{ctx, tx, sid}.mark()
		if err != nil {
			return err
		}
		if now != from {
			return errMoved
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM transcript_node WHERE session = ?`, sid); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO transcript_fold (session, next_seq, turn, defs) VALUES (?, 0, 0, ?)
ON CONFLICT (session) DO UPDATE SET next_seq = 0, turn = 0, defs = excluded.defs`, sid, defs)
		return err
	})
}

// memBackend is the projection in memory, for a tree without storage.db.
type memBackend struct {
	mu       sync.RWMutex
	sessions map[string]*memSession
}

type memSession struct {
	at   mark
	rows map[NodeKey]Row
}

type memCut struct{ s *memSession }

func newMemBackend() *memBackend { return &memBackend{sessions: map[string]*memSession{}} }

func (b *memBackend) view(_ context.Context, sid string, fn func(cut) error) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	s := b.sessions[sid]
	if s == nil {
		s = &memSession{}
	}
	return fn(memCut{s})
}

func (c memCut) mark() (mark, error) { return c.s.at, nil }

func (c memCut) get(key NodeKey) (Row, bool, error) {
	r, ok := c.s.rows[key]
	return r, ok, nil
}

func (c memCut) sorted() []Row {
	out := make([]Row, 0, len(c.s.rows))
	for _, r := range c.s.rows {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Row) int { return cmp.Or(cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.NodeKey, b.NodeKey)) })
	return out
}

func (c memCut) desc(before event.Seq, each func(Row) bool) error {
	rows := c.sorted()
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Seq < before && !each(rows[i]) {
			break
		}
	}
	return nil
}

func (c memCut) asc(from event.Seq, each func(Row) bool) error {
	for _, r := range c.sorted() {
		if r.Seq >= from && !each(r) {
			break
		}
	}
	return nil
}

func (b *memBackend) commit(_ context.Context, sid string, from, to mark, rows []Row) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[sid]
	if s == nil {
		s = &memSession{rows: map[NodeKey]Row{}}
		b.sessions[sid] = s
	}
	if s.at != from {
		return errMoved
	}
	for _, r := range rows {
		s.rows[r.NodeKey] = r
	}
	s.at = to
	return nil
}

func (b *memBackend) reset(_ context.Context, sid string, from mark, defs string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[sid]
	if s == nil {
		s = &memSession{}
	}
	if s.at != from {
		return errMoved
	}
	b.sessions[sid] = &memSession{at: mark{Defs: defs}, rows: map[NodeKey]Row{}}
	return nil
}
