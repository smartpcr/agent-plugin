package webhook

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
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
	// Owner is the runtime a received delivery's rules run in. Processes can share a
	// home, so only the record of a runtime that is gone is settled by another.
	Owner *Owner `json:"owner,omitempty"`
	// Duplicates counts the later deliveries of the same id that started nothing.
	Duplicates int `json:"duplicates,omitempty"`
	// Matched deliveries count toward maxPerHour.
	Matched bool `json:"matched,omitempty"`
}

// Owner names one runtime: the store instance of its process, and the runtime
// itself, since a process can stop one and start another.
type Owner struct {
	Instance string `json:"instance"`
	Runtime  string `json:"runtime"`
}

// running are the Owners of this process that have not stopped.
var running sync.Map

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

// home is the home database with the liveness of the processes that share it
// (*sqlite.Store has all of it).
type home interface {
	kv.DB
	Alive(ctx context.Context, tx *sql.Tx, instance string) (bool, error)
	Instance() string
}

// resolver reports whether a reserved session got its prompt, and removes one that
// did not; an error means that it may still exist.
type resolver = func(session.ID) (started bool, err error)

// records is the namespace with the rules of admission.
type records struct {
	ns     *kv.Namespace[Record]
	home   home
	me     Owner
	window time.Duration
	hourly int
	now    func() time.Time
}

func openRecords(ctx context.Context, db kv.DB, cfg Config, now func() time.Time) (*records, error) {
	h, ok := db.(home)
	if !ok {
		return nil, fmt.Errorf("webhook: %T cannot tell which processes sharing the home run", db)
	}
	ns, err := kv.Open(ctx, db, kv.Spec[Record]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative, Now: now})
	if err != nil {
		return nil, err
	}
	return &records{ns: ns, home: h, me: Owner{Instance: h.Instance(), Runtime: string(newID())}, window: cfg.DedupWindow, hourly: cfg.MaxPerHour, now: now}, nil
}

// alive reports whether the runtime o names still runs: one of this process by the
// running set, another's by the store's liveness probe, which rests on an
// operating-system lock and not on time. A runtime found dead stays dead.
func (r *records) alive(ctx context.Context, o Owner) (live bool, err error) {
	if o.Instance == r.home.Instance() {
		_, live = running.Load(o)
		return live, nil
	}
	err = r.home.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		live, err = r.home.Alive(ctx, tx, o.Instance)
		return err
	})
	return live, err
}

// recover settles every delivery whose runtime died with it unfinished.
func (r *records) recover(ctx context.Context, resolve resolver) error {
	if err := r.ns.Fresh(ctx); err != nil {
		return err
	}
	for _, k := range r.ns.Keys() {
		if err := r.recoverOne(ctx, k, resolve); err != nil {
			return err
		}
	}
	return nil
}

// recoverKey is recover for the record of d alone.
func (r *records) recoverKey(ctx context.Context, d Delivery, resolve resolver) error {
	if err := r.ns.Fresh(ctx); err != nil {
		return err
	}
	return r.recoverOne(ctx, key(d.Source, d.ID), resolve)
}

// recoverOne settles the record of k when its runtime died with it unfinished:
// admitted when resolve finds that the reserved session got its prompt, else
// failed, so that a redelivery runs it again. A record another live runtime holds
// is left alone, and so is one that another runtime settled or took meanwhile.
//
// Until it died the owner could still reserve a session and start it, so what was
// read before the probe says only whom to probe. The record is read again once the
// owner is known to be dead, and settled only if it still has the owner and the
// reservation that were looked up; otherwise the lookup starts over.
func (r *records) recoverOne(ctx context.Context, k string, resolve resolver) error {
	for {
		seen, ok, err := r.ns.Get(k)
		if err != nil || !ok || seen.State != Received {
			return err
		}
		if seen.Owner != nil {
			if live, err := r.alive(ctx, *seen.Owner); err != nil || live {
				return err
			}
			if err := r.ns.Fresh(ctx); err != nil {
				return err
			}
		}
		dead, ok, err := r.ns.Get(k)
		if err != nil || !ok || dead.State != Received {
			return err
		}
		if !same(dead.Owner, seen.Owner) {
			continue // another runtime took it: probe that one
		}
		if changed, err := r.settleDead(ctx, k, dead, resolve); err != nil || !changed {
			return err
		}
	}
}

// settleDead settles the record of k as dead, a read of it made after its owner
// died, says. changed reports that the record is still received but no longer has
// that owner and reservation; then nothing is written.
func (r *records) settleDead(ctx context.Context, k string, dead Record, resolve resolver) (changed bool, err error) {
	started, unresolved := false, false
	if dead.Reserved != nil {
		var err error
		started, err = resolve(dead.Reserved.Session)
		unresolved = err != nil
	}
	err = r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		changed = false
		rec, ok, err := tx.Get(k)
		if err != nil || !ok || rec.State != Received {
			return err
		}
		if !same(rec.Owner, dead.Owner) || !same(rec.Reserved, dead.Reserved) {
			changed = true
			return nil
		}
		rec.State, rec.Category, rec.Owner = Failed, Interrupted, nil
		if started {
			rec.Rules = append(rec.Rules, *dead.Reserved)
			rec.settle()
		}
		if !unresolved {
			rec.Reserved = nil
		}
		return tx.Put(k, rec)
	})
	return changed, err
}

func same[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// held is the record of d while this runtime runs its rules.
func (r *records) held(tx *kv.Txn[Record], d Delivery) (Record, error) {
	rec, ok, err := tx.Get(key(d.Source, d.ID))
	if err == nil && (!ok || rec.State != Received || !same(rec.Owner, &r.me)) {
		err = errors.New("webhook: this runtime no longer holds the delivery's record")
	}
	return rec, err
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
			rec.State, rec.Owner = Received, &r.me
		}
		accepted, reserved = true, rec.Reserved
		return tx.Put(own, rec)
	})
	return accepted && err == nil, reserved, err
}

// reserve keeps o as the session d is about to start.
func (r *records) reserve(ctx context.Context, d Delivery, o Outcome) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		rec, err := r.held(tx, d)
		if err != nil {
			return err
		}
		rec.Reserved = &o
		return tx.Put(key(d.Source, d.ID), rec)
	})
}

// note settles the record of d with what its rules did; reserved is the session
// that is still unresolved.
func (r *records) note(ctx context.Context, d Delivery, outcomes []Outcome, reserved *Outcome) error {
	return r.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		rec, err := r.held(tx, d)
		if err != nil {
			return err
		}
		rec.Rules, rec.Reserved, rec.Owner = outcomes, reserved, nil
		rec.settle()
		return tx.Put(key(d.Source, d.ID), rec)
	})
}

func (r *records) page(ctx context.Context, p Page) ([]Record, error) {
	if err := r.ns.Fresh(ctx); err != nil { // another runtime may have written
		return nil, err
	}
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
