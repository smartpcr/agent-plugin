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
	// Admitted deliveries started the sessions their rules asked for.
	Admitted State = "admitted"
	// Failed deliveries have a rule that started nothing; a redelivery runs it again.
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
	// Category is the first failed rule's.
	Category Category  `json:"category,omitempty"`
	Rules    []Outcome `json:"rules,omitempty"`
	// Duplicates counts the later deliveries of the same id that started nothing.
	Duplicates int `json:"duplicates,omitempty"`
	// Matched deliveries count toward maxPerHour.
	Matched bool `json:"matched,omitempty"`
}

// Sessions are the sessions the delivery started.
func (r Record) Sessions() []session.ID {
	var ids []session.ID
	for _, o := range r.Rules {
		if o.Session != "" {
			ids = append(ids, o.Session)
		}
	}
	return ids
}

// settle sets the state the outcomes add up to.
func (r *Record) settle() {
	r.State, r.Category = NoMatch, ""
	for _, o := range r.Rules {
		switch {
		case o.Category != "":
			r.State, r.Category = Failed, o.Category
			return
		case o.Session != "":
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

// interrupt marks what an earlier process left unfinished as failed, so that a
// redelivery runs it again.
func (r *records) interrupt(ctx context.Context) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		for _, k := range tx.Keys() {
			rec, ok, err := tx.Get(k)
			if err != nil {
				return err
			}
			if !ok || rec.State != Received {
				continue
			}
			rec.State, rec.Category = Failed, Interrupted
			if err := tx.Put(k, rec); err != nil {
				return err
			}
		}
		return nil
	})
}

// admit records d, in one transaction with the duplicate and rate checks. run is
// false for a duplicate and for a delivery no rule matches; done are the rules an
// earlier failed attempt already started a session for.
func (r *records) admit(ctx context.Context, d Delivery, matched bool) (accepted bool, done []Outcome, err error) {
	err = r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		accepted, done = false, nil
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
		rec := Record{Kind: d.Kind, Source: d.Source, ID: d.ID, Event: d.Event, ReceivedAt: now, State: NoMatch, Matched: matched, Duplicates: prev.Duplicates}
		if matched {
			rec.State = Received
		}
		for _, o := range prev.Rules {
			if o.Session != "" {
				rec.Rules = append(rec.Rules, o)
			}
		}
		accepted, done = true, rec.Rules
		return tx.Put(own, rec)
	})
	return accepted && err == nil, done, err
}

// note keeps the outcomes so far; last settles the record.
func (r *records) note(ctx context.Context, d Delivery, outcomes []Outcome, last bool) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		rec, ok, err := tx.Get(key(d.Source, d.ID))
		if err != nil || !ok {
			return err
		}
		rec.Rules = slices.Clone(outcomes)
		if last {
			rec.settle()
		}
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
