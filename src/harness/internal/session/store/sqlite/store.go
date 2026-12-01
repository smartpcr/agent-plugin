package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Create implements store.Store: the session row and, for a fork, the copy of
// the parent's prefix are written in one transaction, and the writer holds the
// lease at epoch 1.
func (s *Store) Create(ctx context.Context, h store.Header, o store.CreateOptions) (store.Writer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.ID == "" {
		return nil, store.Errorf(store.CodeInvalidBatch, "a session needs an id")
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = s.now()
	}
	since := s.now().UnixNano()
	var uid int64
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.admit(); err != nil {
		return nil, err
	}
	err := s.writeLocked(ctx, func(tx *sql.Tx) error {
		if err := absent(ctx, tx, h.ID); err != nil {
			return err
		}
		var (
			parent     row
			through    store.Seq
			next, last int64
			prompt     int64
			size       int64
			inherited  []store.Record
			fork       = o.ForkOf
		)
		if fork != nil {
			var err error
			if parent, err = liveByID(ctx, tx, fork.ID); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return store.Errorf(store.CodeNotFound, "fork parent %q", fork.ID)
				}
				return err
			}
			if fork.Through >= parent.sum.NextSeq {
				return store.Errorf(store.CodeInvalidBoundary, "fork of %q through seq %d, which has %d records",
					fork.ID, fork.Through, parent.sum.NextSeq)
			}
			through = fork.Through
			inherited, err = selectRecords(ctx, tx, parent.uid, 0, int64(through)+1, true)
			if err != nil {
				return err
			}
			if len(inherited) != int(through)+1 || inherited[len(inherited)-1].Seq != through {
				return store.Errorf(CodeCorrupt, "fork parent %q: %d records through seq %d, want %d below next seq %d",
					fork.ID, len(inherited), through, int64(through)+1, parent.sum.NextSeq)
			}
			if err := store.CheckOpen(s.reg, inherited); err != nil {
				return err
			}
			next = int64(len(inherited))
			if ms := inherited[len(inherited)-1].Time; ms > 0 {
				last = s.eventNanos(ms)
			} else {
				last = parent.last
			}
			for _, r := range inherited {
				size += int64(len(r.Payload) + len(r.Cold))
			}
			prompt = promptNanos(0, inherited)
			h.ForkSource, h.ForkThrough, h.InheritedCount = fork.ID, through, len(inherited)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO sessions (id, created_at, cwd, origin, creator, fork_source,
			fork_through, inherited_count, delegation_depth, preset, next_seq, lease_epoch, lease_holder, lease_pid,
			lease_kind, lease_since, last_event_at, last_prompt_at, bytes) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?)`,
			h.ID, h.CreatedAt.UnixNano(), h.Cwd, h.Origin, h.Creator, h.ForkSource, int64(h.ForkThrough),
			h.InheritedCount, h.DelegationDepth, h.Preset, next, s.instance, s.pid, s.kind, since, last, prompt, size)
		if err != nil {
			return err
		}
		if uid, err = res.LastInsertId(); err != nil {
			return err
		}
		if fork != nil {
			if _, err = tx.ExecContext(ctx, `INSERT INTO events (session, seq, time, type, pv, ignorable, surface, env, data, cold)
				SELECT ?, seq, time, type, pv, ignorable, surface, env, data, cold FROM events
				WHERE session = ? AND seq <= ?`, uid, parent.uid, int64(through)); err != nil {
				return err
			}
			// The inherited prefix cites what the parent's did: its rows are the
			// fork's own, so the fork keeps its objects after the parent goes.
			if _, err = tx.ExecContext(ctx, `INSERT INTO blob_refs (session, seq, ref)
				SELECT ?, seq, ref FROM blob_refs WHERE session = ? AND seq <= ?`, uid, parent.uid, int64(through)); err != nil {
				return err
			}
			if err = s.indexRecords(ctx, tx, uid, inherited); err != nil {
				return err
			}
			err = recordLineage(ctx, tx, uid, fork.ID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	// Registered before wmu is released: a Close that began meanwhile waits
	// for wmu and then releases this lease.
	// Every record a new session holds was judged: a fork's inherited prefix
	// above, an append's records by store.Admit.
	w := &writer{reader: reader{s: s, id: h.ID, uid: uid, header: h, hi: store.Seq(h.InheritedCount)}, epoch: 1, holder: s.instance}
	s.register(w)
	return w, nil
}

// recordLineage writes the ancestry of the session row uid whose fork source is
// source: source itself, then source's own recorded ancestry when this home
// holds source. Every path that inserts a session row with a fork source (a
// fork, an import, a seed) calls it, so the ancestry is kept for the session
// alone and survives the deletion of any ancestor (the spill store authorizes
// a fork's reads by it). No source, no rows.
func recordLineage(ctx context.Context, tx *sql.Tx, uid int64, source string) error {
	if source == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO lineage (session, depth, ancestor) VALUES (?, 1, ?)`, uid, source); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO lineage (session, depth, ancestor)
		SELECT ?, l.depth + 1, l.ancestor FROM lineage l JOIN sessions s ON s.uid = l.session
		WHERE s.id = ? AND s.uid <> ? AND l.depth < 256`, uid, source, uid)
	return err
}

// absent refuses an id an active session holds.
func absent(ctx context.Context, tx *sql.Tx, id string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return store.Errorf(store.CodeExists, "session %q exists", id)
	}
	return nil
}

// OpenWrite implements store.Store (session-store.md, the lease, rules 2 to 4):
// in one write transaction, a recorded holder is probed; a live one refuses the
// lease with session/owned unless o forces the takeover, and a dead one's lease
// is taken. Taking a lease raises the epoch, so the displaced writer's next
// append or flush is session/lease-lost.
func (s *Store) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	since := s.now().UnixNano()
	var (
		r       row
		epoch   uint64
		checked store.Seq
	)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := s.admit(); err != nil {
		return nil, err
	}
	err := s.writeLocked(ctx, func(tx *sql.Tx) error {
		var err error
		if r, err = liveByID(ctx, tx, id); err != nil {
			return err
		}
		if err := s.claimable(ctx, tx, id, r, o); err != nil {
			return err
		}
		if checked, err = s.checkOpen(ctx, tx, r.uid, r.sum.NextSeq); err != nil {
			return err
		}
		epoch = r.sum.LeaseEpoch + 1
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET lease_epoch = ?, lease_holder = ?, lease_pid = ?,
			lease_kind = ?, lease_since = ? WHERE uid = ?`, int64(epoch), s.instance, s.pid, s.kind, since, r.uid)
		return err
	})
	if err != nil {
		return nil, err
	}
	w := &writer{reader: reader{s: s, id: id, uid: r.uid, header: r.sum.Header, lo: checked, hi: r.sum.NextSeq},
		epoch: epoch, holder: s.instance}
	s.register(w)
	return w, nil
}

// OpenRead implements store.Store. It is bounded as OpenWrite is (checkOpen):
// it judges the records from the newest checkpoint to the head, and the
// reader judges every other record it returns.
func (s *Store) OpenRead(ctx context.Context, id string) (store.Reader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var (
		r       row
		checked store.Seq
	)
	err := s.read(ctx, func(tx *sql.Tx) error {
		var err error
		if r, err = liveByID(ctx, tx, id); err != nil {
			return err
		}
		checked, err = s.checkOpen(ctx, tx, r.uid, r.sum.NextSeq)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &reader{s: s, id: id, uid: r.uid, header: r.sum.Header, lo: checked, hi: r.sum.NextSeq}, nil
}

// openPage is how many records checkOpen reads at a time.
const openPage = 1024

// onOpenCheck, when set, is told how many records each checkOpen read and
// judged. It is nil in production; a test sets it to prove the open bounded.
var onOpenCheck func(n int)

// checkOpen is the read rule of an open (session-store.md §6.2, "Schema
// evolution per event type"; store.CheckOpen), bounded by what restoring
// reads: it judges the records from the newest checkpoint's seq (0 when the
// session has none) to next, a page at a time, and returns that first seq. A
// session with no checkpoint is judged whole, as before. The records below the
// returned seq are judged when a handle reads them (reader.judge), so no
// record the rule refuses is ever returned, and a refused record in that
// suffix refuses the open itself, by its first position.
func (s *Store) checkOpen(ctx context.Context, tx *sql.Tx, uid int64, next store.Seq) (store.Seq, error) {
	var cut sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(seq) FROM checkpoints WHERE session = ?`, uid).Scan(&cut); err != nil {
		return 0, err
	}
	from := store.Seq(0)
	if cut.Valid && store.Seq(cut.Int64) < next {
		from = store.Seq(cut.Int64)
	}
	n := 0
	defer func() {
		if onOpenCheck != nil {
			onOpenCheck(n)
		}
	}()
	for at := from; at < next; {
		recs, err := selectRecords(ctx, tx, uid, at, openPage, true)
		if err != nil {
			return 0, err
		}
		n += len(recs)
		if err := store.CheckOpen(s.reg, recs); err != nil {
			return 0, err
		}
		if len(recs) < openPage {
			break
		}
		at = recs[len(recs)-1].Seq + 1
	}
	return from, nil
}

// Stat implements store.Store.
func (s *Store) Stat(ctx context.Context, id string) (store.Summary, error) {
	if err := ctx.Err(); err != nil {
		return store.Summary{}, err
	}
	var r row
	err := s.read(ctx, func(tx *sql.Tx) error {
		var err error
		r, err = liveByID(ctx, tx, id)
		return err
	})
	if err != nil {
		return store.Summary{}, err
	}
	return r.sum, nil
}

// Cites reports whether active session id logs an event citing ref, a blob_refs
// reference "<kind>:<id>" (storage.md §6.2). A fork's inherited prefix counts:
// its rows were copied with it. It implements storage's blob.Index, behind
// blob.Store.ReferencedBy.
func (s *Store) Cites(ctx context.Context, id, ref string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var n int
	err := s.read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM blob_refs b JOIN sessions s ON s.uid = b.session
			WHERE s.id = ? AND s.state = 'active' AND b.ref = ?)`, id, ref).Scan(&n)
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// Referenced reports whether any session the store still holds, active or being
// deleted, cites ref ("<kind>:<id>"): a blob_refs row names it, which covers a
// fork's copied rows after its parent goes, or, for a stored object, an event's
// payload names its digest, as an attachment in a message does without writing a
// row. It is the retention collector's reference source (storage/retention) and
// errs on the side of keeping: any mention of the digest keeps the object.
func (s *Store) Referenced(ctx context.Context, ref string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	kind, id, ok := strings.Cut(ref, ":")
	if !ok || kind == "" || id == "" {
		return false, store.Errorf(store.CodeInvalidBatch, "reference %q is not <kind>:<id>", ref)
	}
	var n int
	err := s.read(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM blob_refs WHERE ref = ?)`, ref).Scan(&n); err != nil || n == 1 || kind == "spill" {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events
			WHERE instr(data, ?) > 0 OR instr(coalesce(cold, ''), ?) > 0)`, id, id).Scan(&n)
	})
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// List implements store.Store: most recent first (LastEventAt, then CreatedAt,
// then id), paged by a keyset cursor.
func (s *Store) List(ctx context.Context, q store.Query) (store.Page, error) {
	if err := ctx.Err(); err != nil {
		return store.Page{}, err
	}
	limit := q.PageLimit(defaultLimit)
	where := []string{"state = 'active'"}
	var args []any
	if q.Cwd != "" {
		where, args = append(where, "cwd = ?"), append(args, q.Cwd)
	}
	if q.Creator != "" {
		where, args = append(where, "creator = ?"), append(args, q.Creator)
	}
	if q.Order == store.OrderPrompt {
		return s.listByPrompt(ctx, q, limit, where, args)
	}
	if q.Cursor != "" {
		c, err := parseCursor(q.Cursor)
		if err != nil {
			return store.Page{}, err
		}
		args = append(args, c.last, c.last, c.created, c.created, c.id)
	}
	args = append(args, int64(limit)+1)
	query := recentQuery(where, q.Cursor != "")
	var rows []row
	err := s.read(ctx, func(tx *sql.Tx) error {
		rs, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			r, err := scanRow(rs)
			if err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	if err != nil {
		return store.Page{}, err
	}
	var page store.Page
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.Next = cursor{last: last.last, created: last.created, id: last.sum.Header.ID}.String()
			break
		}
		page.Summaries = append(page.Summaries, r.sum)
	}
	return page, nil
}

// recentQuery is List's statement in store.OrderRecent over where, past a
// cursor when cursor is set (bound its last, last, created, created and id,
// then the limit). Its first cursor term bounds the sessions_recent range, so
// a later page seeks to the cursor instead of scanning from the top of the
// index (listplan_test.go).
func recentQuery(where []string, cursor bool) string {
	if cursor {
		where = append(slices.Clip(where), "last_event_at <= ?",
			"(last_event_at < ? OR (created_at < ? OR (created_at = ? AND id > ?)))")
	}
	return `SELECT ` + sessionCols + ` FROM sessions WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY last_event_at DESC, created_at DESC, id LIMIT ?`
}

// promptQueries are listByPrompt's two statements over where (conditions on
// sessions, the creation cut among them): stable, the sessions with no prompt
// after the cut, in list order from the cursor when after is set (bound
// pcut, then the cursor's key, key and id, or else the cut, then the limit);
// touched, the sessions prompted after it (bound pcut twice). Both are range
// searches of the sessions_prompt index (listplan_test.go), so a page reads
// the rows it lists and those changed since the cut, not every session:
// stable seeks to the cursor (its key bounds the range; "key < K OR (key = K
// AND id > I)" alone would make SQLite scan from the top of the index), and a
// session prompted after the cut has its key, that prompt, past pcut.
func promptQueries(where []string, after bool) (stable, touched string) {
	w := append(slices.Clip(where), "last_prompt_at <= ?")
	if after {
		w = append(w, promptKey+" <= ?", "("+promptKey+" < ? OR id > ?)")
	} else {
		w = append(w, promptKey+" <= ?")
	}
	stable = `SELECT ` + sessionCols + ` FROM sessions WHERE ` + strings.Join(w, " AND ") + `
		ORDER BY ` + promptKey + ` DESC, id LIMIT ?`
	touched = `SELECT ` + sessionCols + ` FROM sessions WHERE ` +
		strings.Join(append(slices.Clip(where), "last_prompt_at > ?", promptKey+" > ?"), " AND ")
	return stable, touched
}

// listByPrompt is List in store.OrderPrompt, in one read transaction: the
// sessions_prompt index searched past the cursor for the sessions with no
// prompt after the cut, merged with the few sessions prompted since the cut,
// whose key as of the cut is read from their logs. A session created after the
// first page is not listed on a later one: it is created after the cut, or,
// on a clock coarser than a nanosecond, at the cut itself, and then its key is
// the cut (it has no prompt before the cut's millisecond), above every cursor
// except one at a session created in that same tick.
func (s *Store) listByPrompt(ctx context.Context, q store.Query, limit int, where []string, args []any) (store.Page, error) {
	var after *store.PromptCursor
	cut := q.AsOf
	if q.Cursor != "" {
		c, err := store.ParsePromptCursor(q.Cursor)
		if err != nil {
			return store.Page{}, err
		}
		after, cut = &c, time.Unix(0, c.AsOf)
	}
	if cut.IsZero() {
		cut = s.now()
	}
	at := cut.UnixNano()
	pcut := store.PromptCut(at)
	where = append(slices.Clip(where), "created_at <= ?")
	args = append(slices.Clip(args), at)
	stableSQL, touchedSQL := promptQueries(where, after != nil)
	type keyed struct {
		key int64
		r   row
	}
	var all []keyed
	err := s.read(ctx, func(tx *sql.Tx) error {
		scan := func(query string, args ...any) ([]row, error) {
			rs, err := tx.QueryContext(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			defer rs.Close()
			var out []row
			for rs.Next() {
				r, err := scanRow(rs)
				if err != nil {
					return nil, err
				}
				out = append(out, r)
			}
			return out, rs.Err()
		}
		a := append(slices.Clip(args), pcut)
		if after != nil {
			a = append(a, after.Key, after.Key, after.ID)
		} else {
			a = append(a, at)
		}
		a = append(a, int64(limit)+1)
		stable, err := scan(stableSQL, a...)
		if err != nil {
			return err
		}
		for _, r := range stable {
			all = append(all, keyed{key: cmp.Or(r.prompt, r.created), r: r})
		}
		touched, err := scan(touchedSQL, append(slices.Clip(args), pcut, pcut)...)
		if err != nil {
			return err
		}
		for _, r := range touched {
			var ms sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT MAX(time) FROM events WHERE session = ? AND type = ? AND surface != ? AND time > 0 AND time <= ?`,
				r.uid, store.PromptType, replaceOp, time.Unix(0, pcut).UnixMilli()).Scan(&ms); err != nil {
				return err
			}
			key := r.created
			if ms.Valid {
				key = time.UnixMilli(ms.Int64).UnixNano()
			}
			if after == nil || after.Precedes(key, r.sum.Header.ID) {
				all = append(all, keyed{key: key, r: r})
			}
		}
		return nil
	})
	if err != nil {
		return store.Page{}, err
	}
	slices.SortFunc(all, func(a, b keyed) int {
		if c := cmp.Compare(b.key, a.key); c != 0 {
			return c
		}
		return strings.Compare(a.r.sum.Header.ID, b.r.sum.Header.ID)
	})
	var page store.Page
	for i, k := range all {
		if i == limit {
			last := all[limit-1]
			page.Next = store.PromptCursor{AsOf: at, Key: last.key, ID: last.r.sum.Header.ID}.String()
			break
		}
		page.Summaries = append(page.Summaries, k.r.sum)
	}
	return page, nil
}

// cursor is a List position: the sort key of the last summary returned.
type cursor struct {
	last, created int64
	id            string
}

func (c cursor) String() string { return fmt.Sprintf("%d.%d.%s", c.last, c.created, c.id) }

func parseCursor(v string) (cursor, error) {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) == 3 {
		last, err1 := strconv.ParseInt(parts[0], 10, 64)
		created, err2 := strconv.ParseInt(parts[1], 10, 64)
		if err1 == nil && err2 == nil {
			return cursor{last: last, created: created, id: parts[2]}, nil
		}
	}
	return cursor{}, store.Errorf(store.CodeInvalidBoundary, "list cursor %q is not one this store issued", v)
}

// Flush implements store.Store: it returns once every commit of this instance
// is durable.
func (s *Store) Flush(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.barrier(ctx)
}

// Seed stores a durable, unheld session holding recs as they are, without the
// admission rule an Append applies: it stands in for rows another build wrote
// (storetest.Seeder). It is for fixtures.
func (s *Store) Seed(ctx context.Context, h store.Header, recs []store.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.ID == "" {
		return store.Errorf(store.CodeInvalidBatch, "a session needs an id")
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = s.now()
	}
	var last int64
	if n := len(recs); n > 0 && recs[n-1].Time > 0 {
		last = s.eventNanos(recs[n-1].Time)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := absent(ctx, tx, h.ID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO sessions (id, created_at, cwd, origin, creator, fork_source,
			fork_through, inherited_count, delegation_depth, preset, next_seq, last_event_at, last_prompt_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			h.ID, h.CreatedAt.UnixNano(), h.Cwd, h.Origin, h.Creator, h.ForkSource, int64(h.ForkThrough),
			h.InheritedCount, h.DelegationDepth, h.Preset, len(recs), last, promptNanos(0, recs))
		if err != nil {
			return err
		}
		uid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := recordLineage(ctx, tx, uid, h.ForkSource); err != nil {
			return err
		}
		size, err := insertRecords(ctx, tx, s.reg, uid, recs)
		if err != nil {
			return err
		}
		if err := s.indexRecords(ctx, tx, uid, recs); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET bytes = ? WHERE uid = ?`, size, uid)
		return err
	})
}
