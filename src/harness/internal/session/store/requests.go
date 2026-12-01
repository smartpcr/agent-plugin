package store

import (
	"context"
	"time"
)

// The log-only request table (DH-D-STORE-11, DH-ADR-STORE-12): a process that
// does not hold a session files a log-only change as one row; the holder applies
// it as its own group append and marks the row applied in the batch's
// transaction (Batch.Applies), so a request is applied at most once, also when
// the holder is killed between reading the row and appending it.

// RequestState is a request row's state.
type RequestState string

// The request states.
const (
	RequestPending RequestState = "pending"
	RequestApplied RequestState = "applied"
	RequestRefused RequestState = "refused"
	RequestExpired RequestState = "expired"
)

// Request is one row of the request table.
type Request struct {
	// ID is the caller's unique id; a second filing of the same id is refused
	// with session/exists, so a retried filing never queues a change twice.
	ID      string
	Session string
	// Kind names the change for display, e.g. its first draft's type.
	Kind string
	// Requester is the filing process's instance or pid, for display.
	Requester string
	CreatedAt time.Time
	// Records are the change's drafts as event.Draft.Queued gives them,
	// unpositioned with absolute sources: the holder gives them their own
	// positions and time, and checks the sources there.
	Records []Record
	// IfHeld is a filing condition, not stored: the row is filed only while a
	// live instance holds the session, checked in the filing transaction, and
	// refused with session/not-held otherwise (DH-ADR-STORE-12).
	IfHeld bool
	State  RequestState
	// Seq is the seq of the first record the request was applied as; set only
	// when State is applied.
	Seq Seq
	// Error says why a request was refused or expired.
	Error     string
	SettledAt time.Time
}

// Apply marks one pending request applied by the batch carrying it: Seq is the
// position of the request's first record in that batch.
type Apply struct {
	Request string
	Seq     Seq
}

// Requests is the optional interface of a store with a request table. A
// Writer's Append marks each Batch.Applies row applied in the batch's own
// transaction and refuses the whole batch with session/request-settled when a
// row is missing, of another session, or no longer pending.
type Requests interface {
	// FileRequest inserts r as pending; the session must exist and, with
	// r.IfHeld, be held by a live instance.
	FileRequest(ctx context.Context, r Request) error
	// Requests is session's rows in state (every state when empty), in filing
	// order.
	Requests(ctx context.Context, session string, state RequestState) ([]Request, error)
	// Request is the row filed under id, of any session; session/not-found
	// when there is none or its session was deleted. A retried filing reads
	// its first outcome here.
	Request(ctx context.Context, id string) (Request, error)
	// SettleRequest moves a pending row to refused or expired with a reason.
	SettleRequest(ctx context.Context, id string, state RequestState, reason string) error
}

// CheckApplies is the provider-independent check of a batch's applied marks:
// each names a distinct request at a seq inside the batch.
func CheckApplies(id string, b Batch) error {
	seen := map[string]bool{}
	for _, a := range b.Applies {
		if a.Request == "" || seen[a.Request] {
			return Errorf(CodeInvalidBatch, "session %q: an applied request is unnamed or named twice", id)
		}
		seen[a.Request] = true
		if a.Seq < b.First || a.Seq >= b.First+Seq(len(b.Records)) {
			return Errorf(CodeInvalidBatch, "session %q: request %q is applied at seq %d, outside the batch", id, a.Request, a.Seq)
		}
	}
	return nil
}
