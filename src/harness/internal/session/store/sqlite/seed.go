package sqlite

import (
	"context"
	"database/sql"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Seeded is one session SeedAll stores: its header, its log as it is, and the
// derived rows the session service would have left beside it.
type Seeded struct {
	Header  store.Header
	Records []store.Record
	Rows    []store.Checkpoint
}

// SeedAll stores each of seeds as Seed does and then its rows as UpsertDerived
// does, all in one write transaction, so nothing is stored when one session or
// row is refused. It is for fixtures: a home of thousands of sessions costs one
// synced commit instead of two per session, and a synced commit is slow on a
// slow disk (a FlushFileBuffers each on a Windows CI runner).
func (s *Store) SeedAll(ctx context.Context, seeds []Seeded) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rows := false
	for i := range seeds {
		sd := &seeds[i]
		if sd.Header.ID == "" {
			return store.Errorf(store.CodeInvalidBatch, "a session needs an id")
		}
		for _, c := range sd.Rows {
			if c.Key == "" {
				return store.Errorf(store.CodeInvalidBatch, "session %q: a derived row has no key", sd.Header.ID)
			}
		}
		rows = rows || len(sd.Rows) > 0
	}
	if rows {
		if err := s.admit(); err != nil {
			return err
		}
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var upsert *sql.Stmt
		if rows {
			// One prepared row statement: parsing it again for every row was
			// most of UpsertDerived's cost.
			st, err := tx.PrepareContext(ctx, upsertForward)
			if err != nil {
				return err
			}
			defer st.Close()
			upsert = st
		}
		for _, sd := range seeds {
			uid, err := s.seedTx(ctx, tx, sd.Header, sd.Records)
			if err != nil {
				return err
			}
			for _, c := range sd.Rows {
				if c.Seq > maxSeq {
					continue // past any next seq the store can hold
				}
				if _, err := upsert.ExecContext(ctx, c.Key, c.StateVersion, int64(c.Seq), c.State, uid, int64(c.Seq)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// seedTx writes one seeded session in tx and returns its uid.
func (s *Store) seedTx(ctx context.Context, tx *sql.Tx, h store.Header, recs []store.Record) (int64, error) {
	if h.CreatedAt.IsZero() {
		h.CreatedAt = s.now()
	}
	var last int64
	if n := len(recs); n > 0 && recs[n-1].Time > 0 {
		last = s.eventNanos(recs[n-1].Time)
	}
	if err := absent(ctx, tx, h.ID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO sessions (id, created_at, cwd, origin, creator, fork_source,
		fork_through, inherited_count, delegation_depth, preset, next_seq, last_event_at, last_prompt_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.ID, h.CreatedAt.UnixNano(), h.Cwd, h.Origin, h.Creator, h.ForkSource, int64(h.ForkThrough),
		h.InheritedCount, h.DelegationDepth, h.Preset, len(recs), last, promptNanos(0, recs))
	if err != nil {
		return 0, err
	}
	uid, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := recordLineage(ctx, tx, uid, h.ForkSource); err != nil {
		return 0, err
	}
	size, err := insertRecords(ctx, tx, s.reg, uid, recs)
	if err != nil {
		return 0, err
	}
	if err := s.indexRecords(ctx, tx, uid, recs); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET bytes = ? WHERE uid = ?`, size, uid); err != nil {
		return 0, err
	}
	return uid, nil
}
