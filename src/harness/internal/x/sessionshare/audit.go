package sessionshare

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// AuditRow is one share's audit row, keyed by the share's ID. It holds neither the
// invitation nor a cookie.
type AuditRow struct {
	Share   ID         `json:"share"`
	Session session.ID `json:"session"`
	Label   string     `json:"label,omitempty"`
	Creator string     `json:"creator"`
	// Listener is the origin of the listener that serves the share, so a restart
	// closes only the rows its own listener left open.
	Listener string    `json:"listener"`
	Created  time.Time `json:"created"`
	Until    time.Time `json:"until"`
	Joined   time.Time `json:"joined,omitzero"`
	Ended    time.Time `json:"ended,omitzero"`
	Reason   EndReason `json:"reason,omitempty"`
	// StoppedBy is the peer that stopped the share; empty for any other end.
	StoppedBy string `json:"stoppedBy,omitempty"`
}

// Open reports whether the row records no end.
func (r AuditRow) Open() bool { return r.Ended.IsZero() }

// audit is the session-share namespace.
type audit struct {
	ns   *kv.Namespace[AuditRow]
	kept int
}

func openAudit(ctx context.Context, db kv.DB, kept int) (*audit, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[AuditRow]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &audit{ns: ns, kept: kept}, nil
}

// put writes r.
func (a *audit) put(ctx context.Context, r AuditRow) error {
	return a.ns.Update(ctx, func(tx *kv.Txn[AuditRow]) error { return tx.Put(string(r.Share), r) })
}

// edit rewrites the row of id through fn; a missing row is written from base.
func (a *audit) edit(ctx context.Context, base AuditRow, fn func(*AuditRow)) error {
	return a.ns.Update(ctx, func(tx *kv.Txn[AuditRow]) error {
		r, ok, err := tx.Get(string(base.Share))
		if err != nil {
			return err
		}
		if !ok {
			r = base
		}
		fn(&r)
		return tx.Put(string(r.Share), r)
	})
}

// start closes the rows listener left open as HostStopped at now and trims the
// table to its kept count, oldest first.
func (a *audit) start(ctx context.Context, listener string, now time.Time) error {
	return a.ns.Update(ctx, func(tx *kv.Txn[AuditRow]) error {
		var rows []AuditRow
		for _, k := range tx.Keys() {
			r, ok, err := tx.Get(k)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if r.Open() && r.Listener == listener {
				r.Ended, r.Reason = now, HostStopped
				if err := tx.Put(k, r); err != nil {
					return err
				}
			}
			rows = append(rows, r)
		}
		return trim(tx, rows, a.kept)
	})
}

// trim deletes the oldest ended rows past kept; an open row is never deleted.
func trim(tx *kv.Txn[AuditRow], rows []AuditRow, kept int) error {
	if len(rows) <= kept {
		return nil
	}
	slices.SortFunc(rows, func(x, y AuditRow) int {
		return cmp.Or(x.Created.Compare(y.Created), cmp.Compare(x.Share, y.Share))
	})
	over := len(rows) - kept
	for _, r := range rows {
		if over == 0 {
			break
		}
		if r.Open() {
			continue
		}
		if err := tx.Delete(string(r.Share)); err != nil {
			return err
		}
		over--
	}
	return nil
}

// rows reads every audit row after refreshing from the database, newest first.
func (a *audit) rows(ctx context.Context) ([]AuditRow, error) {
	if err := a.ns.Fresh(ctx); err != nil {
		return nil, err
	}
	var out []AuditRow
	for _, k := range a.ns.Keys() {
		r, ok, err := a.ns.Get(k)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(x, y AuditRow) int {
		return cmp.Or(y.Created.Compare(x.Created), cmp.Compare(x.Share, y.Share))
	})
	return out, nil
}
