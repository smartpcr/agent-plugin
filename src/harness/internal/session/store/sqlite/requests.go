package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

var _ store.Requests = (*Store)(nil)

// FileRequest implements store.Requests: one INSERT, refused with
// session/exists when the id was filed before.
func (s *Store) FileRequest(ctx context.Context, r store.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.ID == "" || len(r.Records) == 0 {
		return store.Errorf(store.CodeInvalidBatch, "a request needs an id and at least one record")
	}
	drafts, err := json.Marshal(r.Records)
	if err != nil {
		return err
	}
	created := r.CreatedAt
	if created.IsZero() {
		created = s.now()
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.writeLocked(ctx, func(tx *sql.Tx) error {
		row, err := liveByID(ctx, tx, r.Session)
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM log_requests WHERE id = ?`, r.ID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return store.Errorf(store.CodeExists, "request %q was already filed", r.ID)
		}
		if r.IfHeld {
			var owned *store.OwnedError
			if err := s.claimable(ctx, tx, r.Session, row, store.OpenOptions{Takeover: store.IfFree}); err == nil {
				return store.Errorf(store.CodeNotHeld, "session %q is not held by a live instance", r.Session)
			} else if !errors.As(err, &owned) {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO log_requests (id, session, kind, drafts, state, created_at, requester)
			VALUES (?, ?, ?, ?, 'pending', ?, ?)`, r.ID, row.uid, r.Kind, string(drafts), created.UnixNano(), r.Requester)
		return err
	})
}

const requestCols = `r.id, s.id, r.kind, r.requester, r.created_at, r.drafts, r.state, r.seq, r.error, r.settled_at`

func scanRequest(sc interface{ Scan(...any) error }) (store.Request, error) {
	var r store.Request
	var created, settled int64
	var drafts, st string
	var seq sql.NullInt64
	if err := sc.Scan(&r.ID, &r.Session, &r.Kind, &r.Requester, &created, &drafts, &st, &seq, &r.Error, &settled); err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(drafts), &r.Records); err != nil {
		return r, fmt.Errorf("request %q: drafts: %w", r.ID, err)
	}
	r.State, r.Seq = store.RequestState(st), store.Seq(seq.Int64)
	if created > 0 {
		r.CreatedAt = time.Unix(0, created).UTC()
	}
	if settled > 0 {
		r.SettledAt = time.Unix(0, settled).UTC()
	}
	return r, nil
}

// Requests implements store.Requests.
func (s *Store) Requests(ctx context.Context, session string, state store.RequestState) ([]store.Request, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []store.Request
	err := s.read(ctx, func(tx *sql.Tx) error {
		out = nil
		row, err := liveByID(ctx, tx, session)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+requestCols+` FROM log_requests r JOIN sessions s ON s.uid = r.session
			WHERE r.session = ? AND (? = '' OR r.state = ?) ORDER BY r.rowid`, row.uid, string(state), string(state))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRequest(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Request implements store.Requests: a row of a deleted session is not found.
func (s *Store) Request(ctx context.Context, id string) (store.Request, error) {
	if err := ctx.Err(); err != nil {
		return store.Request{}, err
	}
	var out store.Request
	err := s.read(ctx, func(tx *sql.Tx) error {
		r, err := scanRequest(tx.QueryRowContext(ctx, `SELECT `+requestCols+` FROM log_requests r
			JOIN sessions s ON s.uid = r.session WHERE r.id = ? AND s.state = 'active'`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return store.Errorf(store.CodeNotFound, "request %q", id)
		}
		out = r
		return err
	})
	return out, err
}

// SettleRequest implements store.Requests.
func (s *Store) SettleRequest(ctx context.Context, id string, state store.RequestState, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if state != store.RequestRefused && state != store.RequestExpired {
		return store.Errorf(store.CodeInvalidBatch, "request %q can only be settled refused or expired, not %q", id, state)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.writeLocked(ctx, func(tx *sql.Tx) error {
		var cur string
		err := tx.QueryRowContext(ctx, `SELECT state FROM log_requests WHERE id = ?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return store.Errorf(store.CodeNotFound, "request %q", id)
		}
		if err != nil {
			return err
		}
		if cur != string(store.RequestPending) {
			return store.Errorf(store.CodeRequestSettled, "request %q is %s", id, cur)
		}
		_, err = tx.ExecContext(ctx, `UPDATE log_requests SET state = ?, error = ?, settled_at = ? WHERE id = ?`,
			string(state), reason, s.now().UnixNano(), id)
		return err
	})
}

// markApplied marks the batch's requests applied inside its transaction; a row
// missing, of another session or no longer pending refuses the whole batch.
func (s *Store) markApplied(ctx context.Context, tx *sql.Tx, uid int64, session string, as []store.Apply) error {
	for _, a := range as {
		res, err := tx.ExecContext(ctx, `UPDATE log_requests SET state = 'applied', seq = ?, settled_at = ?
			WHERE id = ? AND session = ? AND state = 'pending'`, int64(a.Seq), s.now().UnixNano(), a.Request, uid)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return store.Errorf(store.CodeRequestSettled, "session %q: request %q is not pending", session, a.Request)
		}
	}
	return nil
}
