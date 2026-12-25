package webhook

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Namespace is where the records of deliveries are kept, one per delivery id.
const Namespace = "webhook.deliveries"

// Delivery is one verified delivery. ID is the sender's id, the same for every
// attempt at it.
type Delivery struct {
	Kind       string          `json:"kind"`
	Source     string          `json:"source"`
	ID         string          `json:"id"`
	Event      string          `json:"event"`
	Payload    json.RawMessage `json:"payload"`
	ReceivedAt time.Time       `json:"receivedAt"`
}

// State is what became of a delivery.
type State string

// The states.
const (
	// Received deliveries matched a rule that has not ended yet.
	Received State = "received"
	NoMatch  State = "no-match"
	// Admitted deliveries started their one session.
	Admitted State = "admitted"
	// Failed deliveries started nothing; a redelivery runs their rules again.
	Failed State = "failed"
)

// Category is why a rule started no session.
type Category string

// The categories.
const (
	Interrupted        Category = "interrupted"
	Capacity           Category = "capacity"
	TimedOut           Category = "timeout"
	WorkspaceUnknown   Category = "workspace-unknown"
	PresetUnavailable  Category = "preset-unavailable"
	PermissionRefused  Category = "permission-refused"
	IncludeRefused     Category = "include-refused"
	RunnerUnavailable  Category = "runner-unavailable"
	CommandFailed      Category = "command-failed"
	CommandOutput      Category = "command-output"
	SessionUnavailable Category = "session-failed"
)

// Outcome is what one matched rule did: a session, a category, or neither for a
// command that asked for nothing.
type Outcome struct {
	Rule     string     `json:"rule"`
	Session  session.ID `json:"session,omitempty"`
	Category Category   `json:"category,omitempty"`
}

// Record is what is kept of a delivery. The payload is not.
type Record struct {
	Kind       string    `json:"kind"`
	Source     string    `json:"source"`
	ID         string    `json:"id"`
	Event      string    `json:"event"`
	ReceivedAt time.Time `json:"receivedAt"`
	State      State     `json:"state"`
	// Category is the failed rule's.
	Category Category `json:"category,omitempty"`
	// Rules are the rules that ran, in configuration order. Only the last one can
	// have a session or a category.
	Rules []Outcome `json:"rules,omitempty"`
	// Reserved is the session a rule is about to create, kept before it exists. It
	// stays until it is known whether that session got its prompt, so that no other
	// session is started for the delivery meanwhile.
	Reserved *Outcome `json:"reserved,omitempty"`
	// Duplicates counts the later deliveries of the same id that started nothing.
	Duplicates int `json:"duplicates,omitempty"`
	// Matched deliveries count toward maxPerHour.
	Matched bool `json:"matched,omitempty"`
}

// Session is the session the delivery started, "" for none.
func (r Record) Session() session.ID {
	if n := len(r.Rules); n > 0 {
		return r.Rules[n-1].Session
	}
	return ""
}

// settle sets the state the outcomes add up to.
func (r *Record) settle() {
	r.State, r.Category = NoMatch, ""
	if n := len(r.Rules); n > 0 {
		switch last := r.Rules[n-1]; {
		case last.Category != "":
			r.State, r.Category = Failed, last.Category
		case last.Session != "":
			r.State = Admitted
		}
	}
}

// Page selects records, newest first. Limit is 100 when it is not in 1 to 100.
type Page struct{ Offset, Limit int }

const maxPage = 100

var (
	// ErrDelivery refuses a delivery whose names or payload cannot be used.
	ErrDelivery = errors.New("webhook: the delivery is not valid")
	// ErrRate refuses a delivery above maxPerHour; nothing is recorded.
	ErrRate = errors.New("webhook: more deliveries than maxPerHour")
	// ErrClosed refuses a delivery while the component stops.
	ErrClosed = errors.New("webhook: the runtime is stopping")
)

var (
	idRule    = regexp.MustCompile(`^[!-~]{1,200}$`)
	eventRule = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
)

func key(source, id string) string { return source + "/" + id }

// records is the namespace with the rules of admission.
type records struct {
	ns     *kv.Namespace[Record]
	window time.Duration
	hourly int
	now    func() time.Time
}

func openRecords(ctx context.Context, db kv.DB, cfg Config, now func() time.Time) (*records, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Record]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative, Now: now})
	if err != nil {
		return nil, err
	}
	return &records{ns: ns, window: cfg.DedupWindow, hourly: cfg.MaxPerHour, now: now}, nil
}

// interrupt settles what an earlier process left unfinished: admitted when
// resolve finds that the reserved session got its prompt, else failed, so that a
// redelivery runs it again.
func (r *records) interrupt(ctx context.Context, resolve func(session.ID) (started bool, err error)) error {
	for _, k := range r.ns.Keys() {
		rec, ok, err := r.ns.Get(k)
		if err != nil {
			return err
		}
		if !ok || rec.State != Received {
			continue
		}
		rec.State, rec.Category = Failed, Interrupted
		if o := rec.Reserved; o != nil {
			if started, err := resolve(o.Session); started {
				rec.Rules, rec.Reserved = append(rec.Rules, *o), nil
				rec.settle()
			} else if err == nil {
				rec.Reserved = nil
			}
		}
		if err := r.ns.Update(ctx, func(tx *kv.Txn[Record]) error { return tx.Put(k, rec) }); err != nil {
			return err
		}
	}
	return nil
}

// admit records d, in one transaction with the duplicate and rate checks. accepted
// is false for a duplicate; reserved is the session an earlier failed attempt left
// unresolved.
func (r *records) admit(ctx context.Context, d Delivery, matched bool) (accepted bool, reserved *Outcome, err error) {
	err = r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		accepted, reserved = false, nil
		now, own, hour := r.now(), key(d.Source, d.ID), 0
		for _, k := range tx.Keys() {
			rec, ok, err := tx.Get(k)
			if err != nil {
				return err
			}
			switch age := now.Sub(rec.ReceivedAt); {
			case !ok:
			case age >= r.window && rec.State != Received:
				if err := tx.Delete(k); err != nil {
					return err
				}
			case k != own && rec.Matched && age < time.Hour:
				hour++
			}
		}
		prev, seen, err := tx.Get(own)
		if err != nil {
			return err
		}
		if seen && prev.State != Failed {
			prev.Duplicates++
			return tx.Put(own, prev)
		}
		if matched && hour >= r.hourly {
			return ErrRate
		}
		rec := Record{Kind: d.Kind, Source: d.Source, ID: d.ID, Event: d.Event, ReceivedAt: now, State: NoMatch, Matched: matched, Duplicates: prev.Duplicates, Reserved: prev.Reserved}
		if matched {
			rec.State = Received
		}
		accepted, reserved = true, rec.Reserved
		return tx.Put(own, rec)
	})
	return accepted && err == nil, reserved, err
}

// reserve keeps o as the session d is about to start.
func (r *records) reserve(ctx context.Context, d Delivery, o Outcome) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		rec, ok, err := tx.Get(key(d.Source, d.ID))
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("webhook: the delivery has no record")
		}
		rec.Reserved = &o
		return tx.Put(key(d.Source, d.ID), rec)
	})
}

// note settles the record of d with what its rules did; reserved is the session
// that is still unresolved.
func (r *records) note(ctx context.Context, d Delivery, outcomes []Outcome, reserved *Outcome) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		rec, ok, err := tx.Get(key(d.Source, d.ID))
		if err != nil || !ok {
			return err
		}
		rec.Rules, rec.Reserved = outcomes, reserved
		rec.settle()
		return tx.Put(key(d.Source, d.ID), rec)
	})
}

func (r *records) page(p Page) ([]Record, error) {
	if p.Limit < 1 || p.Limit > maxPage {
		p.Limit = maxPage
	}
	var all []Record
	for _, k := range r.ns.Keys() {
		rec, ok, err := r.ns.Get(k)
		if err != nil {
			return nil, err
		}
		if ok {
			all = append(all, rec)
		}
	}
	slices.SortStableFunc(all, func(a, b Record) int {
		return cmp.Or(b.ReceivedAt.Compare(a.ReceivedAt), cmp.Compare(a.ID, b.ID))
	})
	all = all[min(max(p.Offset, 0), len(all)):]
	return all[:min(p.Limit, len(all))], nil
}
