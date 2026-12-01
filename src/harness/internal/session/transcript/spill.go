package transcript

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// Scratch is a private database the surface scope projects a session's
// history into (sqlite.Scratch is one); the export closes it.
type Scratch interface {
	DB() *sql.DB
	Close() error
}

// spill is a surface.Table in a scratch database, two tables per session: the
// rows, and the stage of a typed rewrite's outputs, keyed by seq so that the
// database, not memory, finds a node named twice.
type spill struct {
	db          *sql.DB
	name, stage string
}

func newSpill(ctx context.Context, db *sql.DB, n int) (*spill, error) {
	s := &spill{db: db, name: fmt.Sprintf("nodes_%d", n), stage: fmt.Sprintf("staged_%d", n)}
	_, err := db.ExecContext(ctx, `CREATE TABLE `+s.name+` (ord INTEGER PRIMARY KEY, seq INTEGER NOT NULL UNIQUE,
		rev INTEGER NOT NULL, type TEXT NOT NULL, role TEXT NOT NULL, call TEXT NOT NULL, msg TEXT NOT NULL);
		CREATE TABLE `+s.stage+` (seq INTEGER PRIMARY KEY, msg TEXT NOT NULL)`)
	return s, err
}

func (s *spill) drop(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DROP TABLE `+s.name+`; DROP TABLE `+s.stage)
	return err
}

const columns = `ord, seq, rev, type, role, call, msg`

func scanRow(sc interface{ Scan(...any) error }) (surface.Row, error) {
	var (
		r        surface.Row
		ord, seq int64
		role     string
	)
	err := sc.Scan(&ord, &seq, &r.Rev, &r.Type, &role, &r.Call, &r.Msg)
	r.Ord, r.Seq, r.Role = event.Seq(ord), event.Seq(seq), vocab.Role(role)
	return r, err
}

func (s *spill) Get(ctx context.Context, seq event.Seq) (surface.Row, bool, error) {
	r, err := scanRow(s.db.QueryRowContext(ctx, `SELECT `+columns+` FROM `+s.name+` WHERE seq = ?`, int64(seq)))
	if err == sql.ErrNoRows {
		return surface.Row{}, false, nil
	}
	return r, err == nil, err
}

func (s *spill) Rows(ctx context.Context, from event.Seq, limit int) ([]surface.Row, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM `+s.name+` WHERE ord >= ? ORDER BY ord LIMIT ?`, int64(from), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []surface.Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *spill) Put(ctx context.Context, r surface.Row) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO `+s.name+` (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(r.Ord), int64(r.Seq), r.Rev, r.Type, string(r.Role), r.Call, r.Msg)
	return err
}

func (s *spill) Delete(ctx context.Context, from, to event.Seq) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM `+s.name+` WHERE ord BETWEEN ? AND ?`, int64(from), int64(to))
	return err
}

func (s *spill) Stage(ctx context.Context, seq event.Seq, msg string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO `+s.stage+` (seq, msg) VALUES (?, ?)`, int64(seq), msg)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *spill) Commit(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE `+s.name+` SET rev = rev + 1,
		msg = (SELECT msg FROM `+s.stage+` st WHERE st.seq = `+s.name+`.seq)
		WHERE seq IN (SELECT seq FROM `+s.stage+`)`)
	if err != nil {
		return err
	}
	return s.Discard(ctx)
}

func (s *spill) Discard(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM `+s.stage)
	return err
}
