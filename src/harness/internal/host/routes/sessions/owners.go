package sessions

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// OwnersNamespace is the kv namespace recording which session uploaded which
// attachment ref.
const OwnersNamespace = "routes.sessions.uploads"

// Owners records the sessions each stored attachment was uploaded through.
// Stored objects are content addressed and shared by every session, so the
// record, not the object, is what lets session.attachment serve a ref only to
// a session that uploaded it (operator answer attachment-ref-scoping).
type Owners struct{ ns *kv.Namespace[struct{}] }

// OpenOwners opens the record in db.
func OpenOwners(ctx context.Context, db kv.DB) (*Owners, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[struct{}]{Namespace: OwnersNamespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &Owners{ns: ns}, nil
}

func ownerKey(id session.ID, ref string) string { return string(id) + " " + ref }

// add records that session id uploaded ref.
func (o *Owners) add(ctx context.Context, id session.ID, ref string) error {
	if _, ok, err := o.ns.Get(ownerKey(id, ref)); err == nil && ok {
		return nil
	}
	return o.ns.Update(ctx, func(tx *kv.Txn[struct{}]) error { return tx.Put(ownerKey(id, ref), struct{}{}) })
}

// has reports whether session id uploaded ref, after reading writes another
// instance made.
func (o *Owners) has(ctx context.Context, id session.ID, ref string) (bool, error) {
	if err := o.ns.Fresh(ctx); err != nil {
		return false, err
	}
	_, ok, err := o.ns.Get(ownerKey(id, ref))
	return ok, err
}
