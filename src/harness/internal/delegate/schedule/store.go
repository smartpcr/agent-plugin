package schedule

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/authority"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// Home is the home database as the store needs it: the write and read
// transactions of internal/session/store/sqlite, this process's instance id,
// and the liveness probe a claim takeover rests on (*sqlite.Store has all of
// them).
type Home interface {
	WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error
	ReadTx(ctx context.Context, fn func(tx *sql.Tx) error) error
	Alive(ctx context.Context, tx *sql.Tx, instance string) (bool, error)
	Instance() string
}

// Store is the two schedule tables of one home.
type Store struct {
	home Home
	cfg  Config
	// Now is the store's clock for acceptance and edits; claims and receipts
	// take now as an argument.
	Now func() time.Time

	// receiptFault, when set, fails Record's transaction before it writes (tests).
	receiptFault func() error
}

// Open checks cfg, each zero field taking its default, and that the tables
// can be read: an unreadable table fails the component with
// schedule/unavailable, never reads as "no schedules".
func Open(ctx context.Context, h Home, cfg Config) (*Store, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	err := h.ReadTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schedules`).Scan(&n); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schedule_sessions`).Scan(&n); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM schedule_deliveries`).Scan(&n)
	})
	if err != nil {
		return nil, &Error{Code: CodeUnavailable, Msg: err.Error(), Err: err}
	}
	return &Store{home: h, cfg: cfg, Now: time.Now}, nil
}

// Config is the store's configuration.
func (s *Store) Config() Config { return s.cfg }

const columns = `id, version, title, prompt, timing, next_at, status, status_reason, target, pending_session,
	creator, author, source, expire_after, revision, created_at, updated_at, claim_instance, claim_epoch,
	claim_occurrence, attempts, generation, retry_at`

type scanner interface{ Scan(...any) error }

// scanSchedule reads one row. A row that does not decode is returned with
// StatusInvalid and Err set, never as an error: one bad row stops nothing.
func scanSchedule(sc scanner) (Schedule, error) {
	var (
		sch                                     Schedule
		timing, target, status, author, created string
		updated, claimOcc                       string
		next, retry                             sql.NullString
		expire                                  int64
	)
	err := sc.Scan(&sch.ID, &sch.Version, &sch.Title, &sch.Prompt, &timing, &next, &status, &sch.StatusReason,
		&target, &sch.PendingSession, &sch.Creator, &author, &sch.Source, &expire, &sch.Revision, &created,
		&updated, &sch.Claim.Instance, &sch.Claim.Epoch, &claimOcc, &sch.Attempts, &sch.Generation, &retry)
	if err != nil {
		return sch, err
	}
	sch.Status, sch.Author, sch.ExpireAfter = Status(status), Author(author), time.Duration(expire)*time.Millisecond
	var bad []string
	note := func(format string, ok bool) {
		if !ok {
			bad = append(bad, format)
		}
	}
	at := func(name, v string) time.Time {
		if v == "" {
			return time.Time{}
		}
		t, why := caltime.ParseStored(v)
		note(name+": "+string(why), why == caltime.OK)
		return t
	}
	sch.CreatedAt, sch.UpdatedAt = at("created_at", created), at("updated_at", updated)
	sch.NextAt, sch.RetryAt = at("next_at", next.String), at("retry_at", retry.String)
	sch.Claim.Occurrence = at("claim_occurrence", claimOcc)
	note("version is newer than this build reads", sch.Version >= 1 && sch.Version <= RowVersion)
	note("source "+sch.Source+" is not time", sch.Source == SourceTime)
	note("author "+author, sch.Author == AuthorHuman || sch.Author == AuthorModel)
	if t, err := decodeTiming(timing); err != nil {
		bad = append(bad, err.Error())
	} else if _, err := t.Rule(); err != nil {
		bad = append(bad, err.Error())
	} else {
		sch.Timing = t
	}
	if t, err := decodeTarget(target); err != nil {
		bad = append(bad, err.Error())
	} else {
		sch.Target = t
	}
	if len(bad) > 0 {
		sch.Status, sch.Err = StatusInvalid, strings.Join(bad, "; ")
	}
	return sch, nil
}

func decodeTarget(raw string) (Target, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var t Target
	if err := dec.Decode(&t); err != nil {
		return t, Errorf(CodeInvalid, "target: %v", err)
	}
	return t, t.check()
}

func (t Target) check() error {
	switch t.Kind {
	case TargetSession:
		if strings.TrimSpace(t.Session) == "" {
			return Errorf(CodeInvalid, "a session target names its session")
		}
	case TargetNewOnce, TargetNew:
		if t.Session != "" {
			return Errorf(CodeInvalid, "a %s target names no session", t.Kind)
		}
	default:
		return Errorf(CodeInvalid, "unknown target kind %q", t.Kind)
	}
	return nil
}

func stored(t time.Time) string {
	s, _ := caltime.FormatStored(t)
	return s
}

// nullable is t's stored form, or NULL when zero.
func nullable(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return stored(t)
}

// bump raises the revision counter of the pair, in every write transaction,
// and returns the new value.
func bump(ctx context.Context, tx *sql.Tx) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `INSERT INTO schedule_rev (id, revision) VALUES (1, 1)
		ON CONFLICT (id) DO UPDATE SET revision = revision + 1 RETURNING revision`).Scan(&rev)
	return rev, err
}

// Revision is the counter every write raises: a change by another process
// shows as a new value.
func (s *Store) Revision(ctx context.Context) (int64, error) {
	var rev int64
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT coalesce(max(revision), 0) FROM schedule_rev`).Scan(&rev)
	})
	return rev, err
}

func newID() ID {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return ID("sch_" + hex.EncodeToString(b[:]))
}

func principal(c Caller) authority.Principal {
	return authority.Principal{Session: c.Session, Depth: c.Depth}
}

// CreateRequest is one shape for a person and for the model's tool.
type CreateRequest struct {
	Title       string
	Prompt      string
	Timing      Timing
	Target      Target
	ExpireAfter time.Duration
}

// Create accepts one schedule. An agent caller may target only its own session
// (authority/other-session) or a new one, may not be delegated, and is held to
// maxPerSession; every caller to maxActive and maxPromptBytes.
func (s *Store) Create(ctx context.Context, by Caller, r CreateRequest) (Schedule, error) {
	p := principal(by)
	if err := authority.Undelegated(p); err != nil {
		return Schedule{}, err
	}
	if err := r.Target.check(); err != nil {
		return Schedule{}, err
	}
	if r.Target.Kind == TargetSession {
		if err := authority.OwnSession(p, r.Target.Session); err != nil {
			return Schedule{}, err
		}
	}
	if err := s.checkText(r.Title, r.Prompt); err != nil {
		return Schedule{}, err
	}
	if r.ExpireAfter < 0 {
		return Schedule{}, Errorf(CodeInvalid, "expire_after is negative")
	}
	now := caltime.Stored(s.Now())
	timing, _, next, err := r.Timing.accept(now)
	if err != nil {
		return Schedule{}, err
	}
	author := AuthorModel
	if by.IsOwner() {
		author = AuthorHuman
	}
	tj, _ := json.Marshal(timing)
	gj, _ := json.Marshal(r.Target)
	id := newID()
	err = s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := s.checkCaps(ctx, tx, by, r.Target); err != nil {
			return err
		}
		rev, err := bump(ctx, tx)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO schedules (id, version, title, prompt, timing, next_at, status,
			target, target_session, creator, author, source, expire_after, revision, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, RowVersion, r.Title, r.Prompt, string(tj), stored(next), string(gj), r.Target.Session,
			by.creator(), author, SourceTime, r.ExpireAfter.Milliseconds(), rev, stored(now), stored(now))
		return err
	})
	if err != nil {
		return Schedule{}, err
	}
	return s.Get(ctx, by, id)
}

func (s *Store) checkText(title, prompt string) error {
	switch {
	case strings.TrimSpace(title) == "" || utf8.RuneCountInString(title) > MaxTitle:
		return Errorf(CodeInvalid, "a title has 1 to %d characters", MaxTitle)
	case strings.TrimSpace(prompt) == "":
		return Errorf(CodeInvalid, "a schedule needs a prompt")
	case len(prompt) > s.cfg.MaxPromptBytes:
		return Errorf(CodeCap, "the prompt has %d bytes, over maxPromptBytes %d", len(prompt), s.cfg.MaxPromptBytes)
	}
	return nil
}

// checkCaps refuses a schedule over maxActive (the home) or maxPerSession (the
// session an agent caller is, or the session a target names).
func (s *Store) checkCaps(ctx context.Context, tx *sql.Tx, by Caller, t Target) error {
	if err := s.activeCap(ctx, tx); err != nil {
		return err
	}
	var n int
	key := by.Session
	if key == "" {
		key = t.Session
	}
	if key == "" {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schedules WHERE status IN ('active', 'paused')
		AND (creator = ? OR target_session = ?)`, key, key).Scan(&n); err != nil {
		return err
	}
	if n >= s.cfg.MaxPerSession {
		return Errorf(CodeCap, "session %q has %d schedules, the maxPerSession cap", key, n)
	}
	return nil
}

// activeCap refuses one more active schedule at maxActive; a create and a
// resume both pass through it in their write transaction.
func (s *Store) activeCap(ctx context.Context, tx *sql.Tx) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM schedules WHERE status = 'active'`).Scan(&n); err != nil {
		return err
	}
	if n >= s.cfg.MaxActive {
		return Errorf(CodeCap, "the home has %d active schedules, the maxActive cap", n)
	}
	return nil
}

// visible reports whether by may see sch: an owner sees all, an agent what it
// created or receives.
func visible(by Caller, sch Schedule) bool {
	return by.IsOwner() || sch.Creator == by.Session || sch.Target.Session == by.Session
}

func (s *Store) read(ctx context.Context, tx *sql.Tx, by Caller, id ID) (Schedule, error) {
	sch, err := scanSchedule(tx.QueryRowContext(ctx, `SELECT `+columns+` FROM schedules WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !visible(by, sch)) {
		return Schedule{}, Errorf(CodeNotFound, "no schedule %q", id)
	}
	return sch, err
}

// Get is one schedule the caller may see.
func (s *Store) Get(ctx context.Context, by Caller, id ID) (Schedule, error) {
	var sch Schedule
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) (err error) { sch, err = s.read(ctx, tx, by, id); return err })
	return sch, err
}

// Query filters List.
type Query struct {
	Session string // only schedules targeting or created by this session
	// Status matches the stored status, so rows that fail to decode are still
	// returned (as StatusInvalid with Err set); StatusInvalid selects only those.
	Status Status
	Limit  int // 20 by default, 100 at most
	Offset int
	// All lists every matching schedule, ignoring Limit and Offset: for an
	// internal reader that compares the whole set (the schedule.seen fold).
	All bool
}

// List is the schedules the caller may see, oldest first, without prompt
// bodies.
func (s *Store) List(ctx context.Context, by Caller, q Query) ([]Schedule, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	limit, offset := min(limit, 100), max(q.Offset, 0)
	if q.All {
		limit, offset = -1, 0
	}
	where, args := []string{"1 = 1"}, []any{}
	for _, sess := range []string{by.Session, q.Session} {
		if sess != "" {
			where, args = append(where, "(creator = ? OR target_session = ?)"), append(args, sess, sess)
		}
	}
	// A stored status filters in SQL, so Limit and Offset count exactly the
	// rows returned; a row that fails to decode comes back as StatusInvalid
	// with Err set rather than leaving a hole in the page. StatusInvalid is
	// only known after decoding, so that filter pages in Go over every row.
	invalidOnly := q.Status == StatusInvalid
	if q.Status != "" && !invalidOnly {
		where, args = append(where, "status = ?"), append(args, string(q.Status))
	}
	sqlLimit, sqlOffset := limit, offset
	if invalidOnly {
		sqlLimit, sqlOffset = -1, 0
	}
	var out []Schedule
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+columns+` FROM schedules WHERE `+strings.Join(where, " AND ")+
			` ORDER BY created_at, id LIMIT ? OFFSET ?`, append(args, sqlLimit, sqlOffset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		skip := offset
		for rows.Next() {
			sch, err := scanSchedule(rows)
			if err != nil {
				return err
			}
			if invalidOnly {
				if sch.Status != StatusInvalid {
					continue
				}
				if skip > 0 {
					skip--
					continue
				}
				if limit >= 0 && len(out) >= limit {
					break
				}
			}
			sch.Prompt = ""
			out = append(out, sch)
		}
		return rows.Err()
	})
	return out, err
}

// Action is what Edit does.
type Action string

// The edit actions.
const (
	ActionUpdate Action = "update"
	ActionPause  Action = "pause"
	ActionResume Action = "resume"
	ActionDelete Action = "delete"
)

// EditRequest is an update, pause, resume or delete, compare-and-set on
// ExpectedRevision when it is not 0.
type EditRequest struct {
	ID               ID
	Action           Action
	ExpectedRevision int64
	Title, Prompt    *string
	Timing           *Timing
	ExpireAfter      *time.Duration
}

// Edit changes one schedule the caller may see. A stale ExpectedRevision is
// schedule/conflict and changes nothing. Delete removes the row and its
// history and returns the row as it was.
func (s *Store) Edit(ctx context.Context, by Caller, r EditRequest) (Schedule, error) {
	if err := authority.Undelegated(principal(by)); err != nil {
		return Schedule{}, err
	}
	now := caltime.Stored(s.Now())
	var out Schedule
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		sch, err := s.read(ctx, tx, by, r.ID)
		if err != nil {
			return err
		}
		if r.ExpectedRevision != 0 && r.ExpectedRevision != sch.Revision {
			return Errorf(CodeConflict, "schedule %q is at revision %d, not %d", r.ID, sch.Revision, r.ExpectedRevision)
		}
		rev, err := bump(ctx, tx)
		if err != nil {
			return err
		}
		if r.Action == ActionDelete {
			out = sch
			if _, err := tx.ExecContext(ctx, `DELETE FROM schedule_deliveries WHERE schedule_id = ?`, r.ID); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, r.ID)
			return err
		}
		if sch.Status == StatusInvalid {
			return Errorf(CodeInvalid, "schedule %q is invalid (%s); only delete applies", r.ID, sch.Err)
		}
		timingRaw, next, status, reason := "", sch.NextAt, sch.Status, sch.StatusReason
		resetClaim := false
		switch r.Action {
		case ActionUpdate:
			title, prompt := sch.Title, sch.Prompt
			if r.Title != nil {
				title = *r.Title
			}
			if r.Prompt != nil {
				prompt = *r.Prompt
			}
			if err := s.checkText(title, prompt); err != nil {
				return err
			}
			if r.Timing != nil {
				t, _, n, err := r.Timing.accept(now)
				if err != nil {
					return err
				}
				j, _ := json.Marshal(t)
				timingRaw, resetClaim = string(j), true
				if status == StatusActive {
					next = n
				}
			}
			expire := sch.ExpireAfter
			if r.ExpireAfter != nil {
				if expire = *r.ExpireAfter; expire < 0 {
					return Errorf(CodeInvalid, "expire_after is negative")
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE schedules SET title = ?, prompt = ?, expire_after = ? WHERE id = ?`,
				title, prompt, expire.Milliseconds(), r.ID); err != nil {
				return err
			}
		case ActionPause:
			status, reason, next, resetClaim = StatusPaused, "paused", time.Time{}, true
		case ActionResume:
			if sch.Status == StatusActive {
				break
			}
			// The row is not active, so it does not count against itself.
			if err := s.activeCap(ctx, tx); err != nil {
				return err
			}
			rule, err := sch.Timing.Rule()
			if err != nil {
				return err
			}
			n, ok := rule.Next(now)
			if !ok {
				return Errorf(CodeInvalid, "schedule %q has no occurrence after now", r.ID)
			}
			status, reason, next, resetClaim = StatusActive, "", n, true
		default:
			return Errorf(CodeInvalid, "unknown action %q", r.Action)
		}
		if timingRaw != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE schedules SET timing = ? WHERE id = ?`, timingRaw, r.ID); err != nil {
				return err
			}
		}
		if resetClaim {
			// A delivery in flight keeps its claim epoch, so its receipt still
			// lands; only the occurrence a retry would reuse is dropped.
			if _, err := tx.ExecContext(ctx, `UPDATE schedules SET claim_occurrence = CASE WHEN claim_instance = ''
				THEN '' ELSE claim_occurrence END, attempts = 0, retry_at = NULL WHERE id = ?`, r.ID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schedules SET status = ?, status_reason = ?, next_at = ?, revision = ?,
			updated_at = ? WHERE id = ?`, string(status), reason, nullable(next), rev, stored(now), r.ID); err != nil {
			return err
		}
		out, err = s.read(ctx, tx, by, r.ID)
		return err
	})
	return out, err
}

// History is a schedule's delivery rows, newest first.
func (s *Store) History(ctx context.Context, by Caller, id ID, limit int) ([]Delivery, error) {
	if limit <= 0 {
		limit = s.cfg.DeliveryHistoryRecords
	}
	var out []Delivery
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		if _, err := s.read(ctx, tx, by, id); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT occurrence, message_id, target_session, state, turn, cause, missed,
			late_by, delivered_at, prompt FROM schedule_deliveries WHERE schedule_id = ?
			ORDER BY delivered_at DESC, occurrence DESC LIMIT ?`, id, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d := Delivery{Schedule: id}
			var occ, at, state string
			var late int64
			if err := rows.Scan(&occ, &d.MessageID, &d.TargetSession, &state, &d.Turn, &d.Cause, &d.Missed, &late,
				&at, &d.Prompt); err != nil {
				return err
			}
			d.Occurrence, _ = caltime.ParseStored(occ)
			d.DeliveredAt, _ = caltime.ParseStored(at)
			d.State, d.LateBy = DeliveryState(state), time.Duration(late)*time.Millisecond
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}
