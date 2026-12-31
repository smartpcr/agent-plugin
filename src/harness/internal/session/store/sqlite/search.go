package sqlite

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// The full-text index of DH-D-VIEW-6 (C92), layout 11: search_docs rows and
// their event_fts rows are written in the transaction that writes their events
// (append, import, seed, fork), rebuilt by Rebuild and removed with their
// session. internal/session/search decides what an event contributes and how
// its text is prepared; this file only stores and queries it.

// indexRecords writes the search documents of recs to session uid. A home
// whose layout predates the index (a test's capped layout) writes none.
func (s *Store) indexRecords(ctx context.Context, tx *sql.Tx, uid int64, recs []store.Record) error {
	if s.layout < layoutSearch {
		return nil
	}
	return insertDocs(ctx, tx, uid, search.Documents(recs))
}

func insertDocs(ctx context.Context, tx *sql.Tx, uid int64, docs []search.Doc) error {
	if len(docs) == 0 {
		return nil
	}
	doc, err := tx.PrepareContext(ctx, `INSERT INTO search_docs (session, seq, role, text, folded) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer doc.Close()
	fts, err := tx.PrepareContext(ctx, `INSERT INTO event_fts (rowid, text_prepared) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer fts.Close()
	for _, d := range docs {
		res, err := doc.ExecContext(ctx, uid, int64(d.Seq), d.Role, d.Text, search.Fold(d.Text))
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := fts.ExecContext(ctx, id, search.Prepare(d.Text)); err != nil {
			return err
		}
	}
	return nil
}

// deleteDocs removes the search documents of session uid.
func deleteDocs(ctx context.Context, tx *sql.Tx, uid int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_fts WHERE rowid IN (SELECT doc_id FROM search_docs WHERE session = ?)`, uid); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM search_docs WHERE session = ?`, uid)
	return err
}

// reindexSession replaces the search documents of session uid with those of
// its whole log.
func reindexSession(ctx context.Context, tx *sql.Tx, uid int64) error {
	if err := deleteDocs(ctx, tx, uid); err != nil {
		return err
	}
	recs, err := selectRecords(ctx, tx, uid, 0, -1, false)
	if err != nil {
		return err
	}
	return insertDocs(ctx, tx, uid, search.Documents(recs))
}

// reindexAll indexes every session's log, in the upgrade transaction to layout
// 11; it starts from an empty index, so running it again is harmless.
func reindexAll(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_fts`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_docs`); err != nil {
		return err
	}
	var uids []int64
	if err := func() error {
		rs, err := tx.QueryContext(ctx, `SELECT uid FROM sessions ORDER BY uid`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var uid int64
			if err := rs.Scan(&uid); err != nil {
				return err
			}
			uids = append(uids, uid)
		}
		return rs.Err()
	}(); err != nil {
		return err
	}
	for _, uid := range uids {
		if err := reindexSession(ctx, tx, uid); err != nil {
			return err
		}
	}
	return nil
}

// Search runs q over the committed events of active sessions (DH-D-VIEW-6):
// it reads the documents that match (ranked mode: the prepared query as one
// FTS5 phrase; literal mode: the case-folded query as a substring of the text)
// newest first by event time, then doc_id (doc_id alone is insertion order into
// the index, which a fork, Rebuild or the layout-11 upgrade resets for old
// events), in batches each in its own read transaction, drops those of
// sessions q.Visible refuses between batches (never inside a transaction),
// and stops at search.MaxCandidates permitted documents, so the cut and
// Page.Truncated depend only on what the reader may see. search.Rank then
// orders, groups and pages them on keys of each document. A query with no
// word to match returns an empty page.
func (s *Store) Search(ctx context.Context, q search.Query) (search.Page, error) {
	if err := ctx.Err(); err != nil {
		return search.Page{}, err
	}
	if s.layout < layoutSearch {
		return search.Page{}, store.Errorf(search.CodeUnsupported, "%s: layout %d has no search index", s.path, s.layout)
	}
	if _, _, err := search.ParseCursor(q.Cursor, q.Mode); err != nil {
		return search.Page{}, err
	}
	var where []string
	var args []any
	switch q.Mode {
	case search.Ranked:
		expr, ok := search.Match(q.Text)
		if !ok {
			return search.Page{}, nil
		}
		where = append(where, `d.doc_id IN (SELECT rowid FROM event_fts WHERE event_fts MATCH ?)`)
		args = append(args, expr)
	case search.Literal:
		needle := search.Fold(strings.TrimSpace(q.Text))
		if needle == "" {
			return search.Page{}, nil
		}
		where = append(where, `instr(d.folded, ?) > 0`)
		args = append(args, needle)
	default:
		return search.Page{}, store.Errorf(search.CodeUnsupported, "search mode %s is unknown", q.Mode)
	}
	where = append(where, `s.state = 'active'`)
	if len(q.Sessions) > 0 {
		where = append(where, `s.id IN (?`+strings.Repeat(`, ?`, len(q.Sessions)-1)+`)`)
		for _, id := range q.Sessions {
			args = append(args, id)
		}
	}
	fw, fa := filterSQL(q.Filter)
	where, args = append(where, fw...), append(args, fa...)
	sqlText := `SELECT d.doc_id, s.id, d.seq, d.role, d.text, e.time FROM search_docs d
		JOIN sessions s ON s.uid = d.session
		JOIN events e ON e.session = d.session AND e.seq = d.seq
		WHERE ` + strings.Join(where, ` AND `) + ` AND (e.time < ? OR (e.time = ? AND d.doc_id < ?))
		ORDER BY e.time DESC, d.doc_id DESC LIMIT ?`
	visible := map[string]bool{}
	var cands []search.Candidate
	beforeTime, beforeDoc := int64(math.MaxInt64), int64(math.MaxInt64)
	for full := true; full && len(cands) <= search.MaxCandidates; {
		batch, err := s.searchBatch(ctx, sqlText, append(slices.Clip(args), beforeTime, beforeTime, beforeDoc, batchSize))
		if err != nil {
			return search.Page{}, err
		}
		full = len(batch) == batchSize
		for _, c := range batch {
			beforeTime, beforeDoc = c.Time, c.doc
			if q.Visible != nil {
				ok, known := visible[c.Session]
				if !known {
					if ok, err = q.Visible(c.Session); err != nil {
						return search.Page{}, err
					}
					visible[c.Session] = ok
				}
				if !ok {
					continue
				}
			}
			if q.Admit != nil {
				ok, err := q.Admit(c.Session, c.Seq)
				if err != nil {
					return search.Page{}, err
				}
				if !ok {
					continue
				}
			}
			cands = append(cands, c.Candidate)
		}
	}
	truncated := len(cands) > search.MaxCandidates
	if truncated {
		cands = cands[:search.MaxCandidates]
	}
	q.Visible = nil
	return search.Rank(q, cands, truncated)
}

// filterSQL is the clauses of f and their arguments, over the sessions row s
// and the events row e of Search's statement.
func filterSQL(f search.Filter) (where []string, args []any) {
	add := func(clause string, as ...any) { where, args = append(where, clause), append(args, as...) }
	in := func(vs []string) (string, []any) {
		as := make([]any, len(vs))
		for i, v := range vs {
			as[i] = v
		}
		return `(?` + strings.Repeat(`, ?`, len(vs)-1) + `)`, as
	}
	if f.Except != "" {
		add(`s.id <> ?`, f.Except)
	}
	if !f.CreatedFrom.IsZero() {
		add(`s.created_at >= ?`, nanos(f.CreatedFrom))
	}
	if !f.CreatedTo.IsZero() {
		add(`s.created_at <= ?`, nanos(f.CreatedTo))
	}
	const parent = `(CASE WHEN s.creator <> '' THEN s.creator ELSE s.fork_source END)`
	if len(f.Parents) > 0 {
		list, as := in(f.Parents)
		clause := parent + ` IN ` + list
		if f.Roots {
			clause = `(` + clause + ` OR ` + parent + ` = '')`
		}
		add(clause, as...)
	} else if f.Roots {
		add(parent + ` = ''`)
	}
	if f.SeqFrom > 0 {
		add(`e.seq >= ?`, bounded(f.SeqFrom))
	}
	if f.SeqTo != nil {
		add(`e.seq <= ?`, bounded(*f.SeqTo))
	}
	if !f.TimeFrom.IsZero() {
		add(`e.time >= ?`, ceilMilli(f.TimeFrom))
	}
	if !f.TimeTo.IsZero() {
		add(`e.time <= ?`, f.TimeTo.UnixMilli())
	}
	if len(f.Types) > 0 {
		list, as := in(f.Types)
		add(`e.type IN `+list, as...)
	}
	return where, args
}

// nanos is t as sessions.created_at holds it, clamped to what that can hold.
func nanos(t time.Time) int64 {
	switch {
	case t.Before(time.Unix(0, math.MinInt64)):
		return math.MinInt64
	case t.After(time.Unix(0, math.MaxInt64)):
		return math.MaxInt64
	}
	return t.UnixNano()
}

// ceilMilli is the first millisecond at or after t.
func ceilMilli(t time.Time) int64 { return t.Add(time.Millisecond - 1).UnixMilli() }

// bounded is seq as a column value; one past the column's range is its last.
func bounded(seq store.Seq) int64 { return int64(min(seq, math.MaxInt64)) }

// batchSize is how many matching documents one read transaction of Search
// reads.
const batchSize = 256

type searchRow struct {
	search.Candidate
	doc int64
}

// searchBatch reads one batch of Search's matches, newest event first, in its own
// read transaction.
func (s *Store) searchBatch(ctx context.Context, sqlText string, args []any) ([]searchRow, error) {
	var out []searchRow
	err := s.read(ctx, func(tx *sql.Tx) error {
		rs, err := tx.QueryContext(ctx, sqlText, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r searchRow
			var seq int64
			if err := rs.Scan(&r.doc, &r.Session, &seq, &r.Role, &r.Text, &r.Time); err != nil {
				return err
			}
			r.Seq = store.Seq(seq)
			out = append(out, r)
		}
		return rs.Err()
	})
	return out, translate(ctx, err)
}
