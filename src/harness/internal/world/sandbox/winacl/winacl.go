// Package winacl is the Windows grant side of the restricted-token backend
// (docs/harness/areas/sandbox-ssh.md DH-D-SANDBOX-6, DH-ADR-SANDBOX-6, C117):
// every write root gets its own capability identifier (SID), the directory's
// access list gets the three-edit grant for it, and every change is journalled
// as `intent`, with the original descriptor, before it is made (INV-5).
//
// The journal is a typed table of the home's database (storage/kv, A07), so a
// crash between the journal write and the grant leaves a row that `dsh sandbox
// cleanup` replays: it puts the original descriptor back and removes the row.
//
// The access-control calls sit behind ACL. The Windows files implement it over
// golang.org/x/sys/windows; every other lane, and DH-T-SANDBOX-8, drives the
// same journal logic through a fake.
package winacl

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Namespace is the journal's table in the home database.
const Namespace = "sandbox.acl-grants"

// Edits are the three edits of one grant (DH-D-SANDBOX-6): an inheritable
// allow entry for the root's SID, a deny of delete-child on the directory, and
// the Low mandatory label.
const Edits = "allow-write,deny-delete-child,low-label"

// State is a journal row's state.
type State string

// The states.
const (
	// Intent is written before the change; a row left in it is litter of a
	// crash or of a failed revert.
	Intent State = "intent"
	// Applied is written once the change is made.
	Applied State = "applied"
)

// Owner says why the harness granted a directory.
type Owner string

// The owners.
const (
	OwnerRoot     Owner = "root"
	OwnerScratch  Owner = "scratch"
	OwnerEndpoint Owner = "endpoint"
)

// Grant is one journal row.
type Grant struct {
	// Seq orders grants; cleanup undoes them newest first.
	Seq int64 `json:"seq"`
	// Path is the canonical directory path.
	Path string `json:"path"`
	// Identity is the directory's volume and file identity, so a directory
	// replaced under the same name is never restored from another's row.
	Identity string `json:"identity"`
	// SID is the root's capability identifier.
	SID string `json:"sid"`
	// Rights names the edits made (Edits).
	Rights string `json:"rights"`
	// Original is the descriptor before the change (SDDL of the access list
	// and the label); restoring it undoes the grant exactly.
	Original string    `json:"original"`
	State    State     `json:"state"`
	Owner    Owner     `json:"owner"`
	At       time.Time `json:"at"`
}

// Key is the row's key in the namespace.
func (g Grant) Key() string { return fmt.Sprintf("%020d", g.Seq) }

// ACL is the access-control API the grants go through.
type ACL interface {
	// Identity is the directory's volume and file identity.
	Identity(path string) (string, error)
	// Descriptor is the directory's descriptor as text.
	Descriptor(path string) (string, error)
	// Grant makes the three edits for sid on path in one call.
	Grant(path, sid string) error
	// Restore sets path's descriptor back to original.
	Restore(path, original string) error
}

// Root is one directory a start needs granted.
type Root struct {
	Path  string
	Owner Owner
}

// RootSID is the capability identifier of a canonical directory path: 160 bits
// of its SHA-256 as five sub-authorities under the resource-manager authority
// (S-1-9), so two roots never share one and a token carries exactly its roots.
// The path is case-folded, as NTFS names are.
func RootSID(path string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(path)))
	var b strings.Builder
	b.WriteString("S-1-9")
	for i := 0; i < 5; i++ {
		b.WriteString("-" + strconv.FormatUint(uint64(binary.BigEndian.Uint32(sum[i*4:])), 10))
	}
	return b.String()
}

// Journal is the grant journal over the home database.
type Journal struct {
	ns  *kv.Namespace[Grant]
	acl ACL
	now func() time.Time
}

// Open opens the journal in db, with acl making the changes.
func Open(ctx context.Context, db kv.DB, acl ACL) (*Journal, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Grant]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &Journal{ns: ns, acl: acl, now: time.Now}, nil
}

// Rows are the journal's rows, oldest first, read fresh from the database.
func (j *Journal) Rows(ctx context.Context) ([]Grant, error) {
	if err := j.ns.Fresh(ctx); err != nil {
		return nil, err
	}
	var out []Grant
	for _, k := range j.ns.Keys() {
		g, ok, err := j.ns.Get(k)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(a, b Grant) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, nil
}

// Apply grants roots. Each change is journalled as intent before it is made and
// marked applied after. A directory already holding an applied grant for the
// same SID is left alone. When a step fails, this attempt's changes are
// reverted newest first and their rows removed; a row that cannot be reverted
// stays for cleanup and is named in the error (sandbox/preparation-failed).
func (j *Journal) Apply(ctx context.Context, roots []Root) ([]Grant, error) {
	rows, err := j.Rows(ctx)
	if err != nil {
		return nil, herr.Wrap(sandbox.CodePreparationFailed, err, "read the grant journal")
	}
	seq := int64(0)
	for _, g := range rows {
		seq = max(seq, g.Seq)
	}
	var done []Grant
	for _, r := range roots {
		sid := RootSID(r.Path)
		if slices.ContainsFunc(rows, func(g Grant) bool { return g.State == Applied && g.SID == sid }) {
			continue
		}
		seq++
		g, journalled, err := j.grant(ctx, r, sid, seq)
		if journalled {
			done = append(done, g)
		}
		if err != nil {
			_, left := j.undo(ctx, done)
			msg := "prepare the Windows grant of " + r.Path
			if len(left) > 0 {
				msg += "; not reverted, left journalled for cleanup: " + strings.Join(left, ", ")
			}
			return nil, herr.Wrap(sandbox.CodePreparationFailed, err, msg)
		}
	}
	return done, nil
}

// grant journals, then applies, one root; journalled is true once its intent
// row is committed.
func (j *Journal) grant(ctx context.Context, r Root, sid string, seq int64) (g Grant, journalled bool, err error) {
	id, err := j.acl.Identity(r.Path)
	if err != nil {
		return Grant{}, false, err
	}
	orig, err := j.acl.Descriptor(r.Path)
	if err != nil {
		return Grant{}, false, err
	}
	g = Grant{Seq: seq, Path: r.Path, Identity: id, SID: sid, Rights: Edits, Original: orig, State: Intent, Owner: r.Owner, At: j.now().UTC()}
	if err := j.put(ctx, g); err != nil {
		return Grant{}, false, err
	}
	if err := j.acl.Grant(r.Path, sid); err != nil {
		return g, true, err
	}
	g.State = Applied
	return g, true, j.put(ctx, g)
}

func (j *Journal) put(ctx context.Context, g Grant) error {
	return j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error { return tx.Put(g.Key(), g) })
}

// undo restores and forgets rows newest first. It returns the rows undone and,
// for each row it could not undo (which stays journalled), its path and why.
func (j *Journal) undo(ctx context.Context, rows []Grant) (undone []Grant, left []string) {
	for i := len(rows) - 1; i >= 0; i-- {
		g := rows[i]
		err := j.restore(g)
		if err == nil {
			err = j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error { return tx.Delete(g.Key()) })
		}
		if err != nil {
			left = append(left, g.Path+" ("+err.Error()+")")
			continue
		}
		undone = append(undone, g)
	}
	return undone, left
}

// restore puts g's original descriptor back on the directory it was taken
// from; a directory whose identity changed is not touched.
func (j *Journal) restore(g Grant) error {
	id, err := j.acl.Identity(g.Path)
	if err != nil {
		return err
	}
	if id != g.Identity {
		return fmt.Errorf("no longer the directory granted (identity %s, journalled %s)", id, g.Identity)
	}
	return j.acl.Restore(g.Path, g.Original)
}

// Report is what Cleanup did.
type Report struct {
	// Undone are the rows reverted and removed, newest first.
	Undone []Grant
	// Left names the rows that could not be reverted; they stay journalled.
	Left []string
}

// Cleanup replays the journal newest first: every row, intent or applied, gets
// its original descriptor back and is removed (`dsh sandbox cleanup`).
func (j *Journal) Cleanup(ctx context.Context) (Report, error) {
	rows, err := j.Rows(ctx)
	if err != nil {
		return Report{}, err
	}
	undone, left := j.undo(ctx, rows)
	return Report{Undone: undone, Left: left}, nil
}
