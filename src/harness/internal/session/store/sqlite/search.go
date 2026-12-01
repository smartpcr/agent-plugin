package sqlite

import (
	"context"
	"database/sql"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// The full-text index of DH-D-VIEW-6 (C92), layout 11: search_docs rows and
// their event_fts rows are written in the transaction that writes their events
// (append, import, seed, fork), rebuilt by Rebuild and removed with their
// session. internal/session/search decides what an event contributes and how
// its text is prepared; this file only stores and queries it.

// snippetWidth is how many runes a hit's snippet shows on each side of the
// match.
const snippetWidth = 40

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

// Search runs q over the committed events of active sessions in one read
// transaction (DH-D-VIEW-6): ranked mode matches every word of the query as a
// phrase of tokens, ordered by bm25 then document; literal mode matches the
// case-folded query as a substring, in commit order. Each page is a keyset
// page after q.Cursor. A query with no word to match returns an empty page.
func (s *Store) Search(ctx context.Context, q search.Query) (search.Page, error) {
	if err := ctx.Err(); err != nil {
		return search.Page{}, err
	}
	if s.layout < layoutSearch {
		return search.Page{}, store.Errorf(CodeIO, "%s: layout %d has no search index", s.path, s.layout)
	}
	cur, after, err := search.ParseCursor(q.Cursor, q.Mode)
	if err != nil {
		return search.Page{}, err
	}
	limit := q.PageLimit()
	var (
		where []string
		args  []any
		from  string
		order string
		rank  = "0"
	)
	switch q.Mode {
	case search.Ranked:
		expr, ok := search.Match(q.Text)
		if !ok {
			return search.Page{}, nil
		}
		from = `(SELECT rowid AS doc, bm25(event_fts) AS r FROM event_fts WHERE event_fts MATCH ?) f
			JOIN search_docs d ON d.doc_id = f.doc`
		args = append(args, expr)
		rank, order = "f.r", "f.r, d.doc_id"
		if after {
			where = append(where, `(f.r > ? OR (f.r = ? AND d.doc_id > ?))`)
			args = append(args, cur.Rank, cur.Rank, cur.DocID)
		}
	case search.Literal:
		needle := search.Fold(strings.TrimSpace(q.Text))
		if needle == "" {
			return search.Page{}, nil
		}
		from = `search_docs d`
		where = append(where, `instr(d.folded, ?) > 0`)
		args = append(args, needle)
		order = "d.doc_id"
		if after {
			where = append(where, `d.doc_id > ?`)
			args = append(args, cur.DocID)
		}
	default:
		return search.Page{}, store.Errorf(search.CodeBadCursor, "search mode %s is unknown", q.Mode)
	}
	where = append(where, `s.state = 'active'`)
	if len(q.Sessions) > 0 {
		where = append(where, `s.id IN (?`+strings.Repeat(`, ?`, len(q.Sessions)-1)+`)`)
		for _, id := range q.Sessions {
			args = append(args, id)
		}
	}
	args = append(args, limit+1)
	sqlText := `SELECT s.id, d.seq, d.role, d.text, d.doc_id, ` + rank + ` FROM ` + from + `
		JOIN sessions s ON s.uid = d.session WHERE ` + strings.Join(where, ` AND `) + `
		ORDER BY ` + order + ` LIMIT ?`
	var page search.Page
	err = s.read(ctx, func(tx *sql.Tx) error {
		rs, err := tx.QueryContext(ctx, sqlText, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var (
				h    search.Hit
				seq  int64
				text string
			)
			if err := rs.Scan(&h.Session, &seq, &h.Role, &text, &h.DocID, &h.Rank); err != nil {
				return err
			}
			h.Seq, h.Snippet = store.Seq(seq), search.Snippet(text, q.Text, snippetWidth)
			page.Hits = append(page.Hits, h)
		}
		return rs.Err()
	})
	if err != nil {
		return search.Page{}, translate(ctx, err)
	}
	if len(page.Hits) > limit {
		page.Hits = page.Hits[:limit]
		last := page.Hits[limit-1]
		page.Next = search.Cursor{Mode: q.Mode, Rank: last.Rank, DocID: last.DocID}.Encode()
	}
	return page, nil
}
