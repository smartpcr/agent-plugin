// Package reading keeps how far each principal has read each session (C82,
// architecture.md §4.6 reading.Record): one Record per principal and session,
// persisted in storage.db's kv table under the "ui.reading" namespace. A session
// whose log holds a record past the one its reader last opened reads Unread in
// the session list.
package reading

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Namespace is the kv namespace the records live in.
const Namespace = "ui.reading"

// Record is how far Principal has read Session: Seq is the last record it was
// shown. A session with no Record has been read by nobody.
type Record struct {
	Principal string     `json:"principal"`
	Session   session.ID `json:"session"`
	Seq       event.Seq  `json:"seq"`
}

// Principal is the key a principal's records are kept under: its kind and id.
func Principal(kind, id string) string { return kind + ":" + id }

// Store is the reading records over one database. It is safe for concurrent use.
type Store struct{ ns *kv.Namespace[Record] }

// Open registers the namespace in db and loads its records. The records are
// derived (a lost one only shows a session unread again), so an undecodable
// record is dropped rather than failing the open.
func Open(ctx context.Context, db kv.DB) (*Store, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Record]{Namespace: Namespace, Version: 1, Authority: kv.Derived})
	if err != nil {
		return nil, err
	}
	return &Store{ns: ns}, nil
}

func key(principal string, sid session.ID) string { return principal + "\n" + string(sid) }

// Get is principal's record of sid; ok is false when it has none.
func (s *Store) Get(principal string, sid session.ID) (Record, bool) {
	r, ok, err := s.ns.Get(key(principal, sid))
	return r, ok && err == nil
}

// Opened records that principal was shown sid's log through seq. A record only
// moves forward: an older page reporting a lower seq keeps the later one.
func (s *Store) Opened(ctx context.Context, principal string, sid session.ID, seq event.Seq) error {
	if r, ok := s.Get(principal, sid); ok && r.Seq >= seq {
		return nil
	}
	return s.ns.Update(ctx, func(tx *kv.Txn[Record]) error {
		k := key(principal, sid)
		if r, ok, err := tx.Get(k); err == nil && ok && r.Seq >= seq {
			return nil
		}
		return tx.Put(k, Record{Principal: principal, Session: sid, Seq: seq})
	})
}

// Unread reports whether sid, whose log holds head records (its next seq),
// holds one past principal's record: a session with records that principal has
// never opened is unread, an empty one never is.
func (s *Store) Unread(principal string, sid session.ID, head event.Seq) bool {
	if head == 0 {
		return false
	}
	r, ok := s.Get(principal, sid)
	return !ok || head-1 > r.Seq
}

// Fresh reloads records another process wrote.
func (s *Store) Fresh(ctx context.Context) error { return s.ns.Fresh(ctx) }

// Subscribe calls fn after each committed change; the returned func removes it.
func (s *Store) Subscribe(fn func()) (cancel func()) {
	return s.ns.Subscribe(func(kv.Change) { fn() })
}
