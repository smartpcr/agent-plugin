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
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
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

// Connect is the grant of the tool endpoint's directory (DH-D-SANDBOX-7): an
// allow of read and write inherited by the files in it only (connecting to a
// Unix socket needs write on its file) and the Low label. The directory itself
// gets nothing: a start cannot add, delete or replace a file in it.
const Connect = "allow-write-files,low-label"

// State is a journal row's state.
type State string

// The states.
const (
	// Intent is written before the change; a row left in it is litter of a
	// crash or of a failed revert.
	Intent State = "intent"
	// Applied is written once the change is made.
	Applied State = "applied"
	// Revoking is written, with the revoking process as Holder, before a
	// grant is taken back: the row is that process's alone until it is
	// deleted, so no other cleanup reverts the directory and no start grants
	// it again meanwhile (the per-directory lock, kept in the journal row).
	Revoking State = "revoking"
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
	// Rights names the edits made (Edits, or Connect for the endpoint).
	Rights string `json:"rights"`
	// Original is the descriptor before the change (SDDL of the access list
	// and the label); restoring it undoes the grant exactly.
	Original string    `json:"original"`
	State    State     `json:"state"`
	Owner    Owner     `json:"owner"`
	At       time.Time `json:"at"`
	// Holder is the preparing process: its pid, a per-journal nonce and, where
	// the system gives one, its start time. An intent row whose holder
	// still runs is mid-grant and cleanup leaves it.
	Holder string `json:"holder,omitempty"`
}

// PID is the process id in g's Holder, 0 when there is none.
func (g Grant) PID() int {
	pid, _, _ := strings.Cut(g.Holder, ":")
	n, _ := strconv.Atoi(pid)
	return n
}

// holderStart is the start time of the process in g's Holder, "" when the row
// has none: one written before holders carried it, or on a system that gives
// none.
func (g Grant) holderStart() string {
	f := strings.SplitN(g.Holder, ":", 3)
	if len(f) < 3 {
		return ""
	}
	return f[2]
}

// Key is the row's key in the namespace.
func (g Grant) Key() string { return fmt.Sprintf("%020d", g.Seq) }

// ACL is the access-control API the grants go through.
type ACL interface {
	// Canonical is the directory's one name: links, junctions and short names
	// resolved, in its file system's own case, so every spelling of it gets
	// one SID and one journal row.
	Canonical(path string) (string, error)
	// Identity is the directory's volume and file identity.
	Identity(path string) (string, error)
	// Descriptor is the directory's descriptor as text.
	Descriptor(path string) (string, error)
	// Grant makes the edits rights names (Edits or Connect) for sid on path in
	// one call.
	Grant(path, sid, rights string) error
	// Revoke removes only what Grant added for sid: its explicit entries and,
	// when dropLabel is set, the Low label, which is replaced by the label
	// original had (none, Medium, ...). Entries added by anyone else since stay. original is the
	// descriptor journalled before the grant; one with no access list gets it
	// back once sid's entries are gone.
	Revoke(path, sid, original string, dropLabel bool) error
}

// HasLabel reports whether a descriptor's text carries a mandatory label.
func HasLabel(desc string) bool { return strings.Contains(desc, "(ML;") }

// Root is one directory a start needs granted.
type Root struct {
	Path  string
	Owner Owner
	// Consented is set by `dsh sandbox prepare`, whose user has just agreed to
	// the grant: an OwnerRoot directory replaced since its grant is granted
	// again instead of refused.
	Consented bool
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
	ns     *kv.Namespace[Grant]
	acl    ACL
	now    func() time.Time
	holder string
	// alive reports whether the process pid that started at start still runs
	// (processAlive); an empty start is a holder with no start time.
	alive func(pid int, start string) bool
}

// Open opens the journal in db, with acl making the changes.
func Open(ctx context.Context, db kv.DB, acl ACL) (*Journal, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Grant]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	holder := holderOf(os.Getpid(), hex.EncodeToString(nonce[:]), processStart(os.Getpid()))
	return &Journal{ns: ns, acl: acl, now: time.Now, holder: holder, alive: processAlive}, nil
}

// holderOf is the Holder of the process pid that started at start. The pid
// alone does not name the process for long: once it has died the system gives
// its pid to a later one (Windows within seconds on a busy machine, and to
// anything after a restart), and a row that named only the pid would be left as
// mid-grant for as long as that other process runs, its directory refused to
// every start and to cleanup. The start time settles which process is meant.
func holderOf(pid int, nonce, start string) string {
	h := strconv.Itoa(pid) + ":" + nonce
	if start != "" {
		h += ":" + start
	}
	return h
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
// marked applied after. Claiming a directory is one write transaction of the
// home database, which allocates the row's Seq and refuses a SID that already
// has a row, so two processes preparing at once never share a key and never
// grant one directory twice: a directory already applied is reused, one still
// in intent (another start mid-grant, or a crash) refuses this start. When a
// step fails, this attempt's changes are reverted newest first and their rows
// removed; a row that cannot be reverted stays for cleanup and is named in the
// error (sandbox/preparation-failed). Rows of scratch and endpoint directories
// deleted since are dropped first (prune).
func (j *Journal) Apply(ctx context.Context, roots []Root) ([]Grant, error) {
	j.prune(ctx)
	var done []Grant
	for _, r := range roots {
		g, journalled, err := j.grant(ctx, r)
		if journalled {
			done = append(done, g)
		}
		if err != nil {
			_, left, _ := j.undo(ctx, done, nil)
			msg := "prepare the Windows grant of " + r.Path
			if len(left) > 0 {
				msg += "; not reverted, left journalled for cleanup: " + strings.Join(left, ", ")
			}
			return nil, herr.Wrap(sandbox.CodePreparationFailed, err, msg)
		}
	}
	return done, nil
}

// grant claims, then applies, one root; journalled is true once its intent row
// is committed by this call.
func (j *Journal) grant(ctx context.Context, r Root) (g Grant, journalled bool, err error) {
	if r.Path, err = j.acl.Canonical(r.Path); err != nil {
		return Grant{}, false, err
	}
	sid := RootSID(r.Path)
	id, err := j.acl.Identity(r.Path)
	if err != nil {
		return Grant{}, false, err
	}
	rights := Edits
	if r.Owner == OwnerEndpoint {
		rights = Connect
	}
	g = Grant{Path: r.Path, Identity: id, SID: sid, Rights: rights, State: Intent, Owner: r.Owner, At: j.now().UTC(), Holder: j.holder}
	reuse := false
	var replaced *Grant
	err = j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error {
		var seq int64
		replaced = nil
		for _, k := range tx.Keys() {
			row, ok, err := tx.Get(k)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			seq = max(seq, row.Seq)
			if row.SID != sid {
				continue
			}
			if row.State == Applied && row.Identity == id {
				reuse = true
				return nil
			}
			if row.State == Applied {
				// The directory was deleted and recreated under the same name
				// (a re-cloned workspace, a scratch directory of a reused
				// session id): the new one holds neither the entry nor the
				// label, so the row no longer describes it and is dropped.
				// There is nothing to revert on the new directory.
				if err := tx.Delete(k); err != nil {
					return err
				}
				stale := row
				replaced = &stale
				continue
			}
			return fmt.Errorf("%s has an unfinished grant (journal row %d, %s): another process is granting or revoking it, or one died; run `dsh sandbox cleanup`", r.Path, row.Seq, row.State)
		}
		if replaced != nil && r.Owner == OwnerRoot && !r.Consented {
			// Committed without a new row: the stale row is gone, and the
			// replaced root waits for a new `dsh sandbox prepare`.
			return nil
		}
		// The original descriptor is read here, inside the write transaction
		// that reserves the row: a cleanup claims its row and deletes it in
		// transactions of its own, so this read comes either before its claim
		// (the row is still there and reused above), while it is Revoking
		// (refused above), or after its delete, when the directory no longer
		// holds the grant it removed. Read earlier, it could hold that grant.
		orig, err := j.acl.Descriptor(r.Path)
		if err != nil {
			return err
		}
		g.Seq, g.Original = seq+1, orig
		return tx.Put(g.Key(), g)
	})
	if err != nil || reuse {
		return Grant{}, false, err
	}
	if replaced != nil && r.Owner == OwnerRoot && !r.Consented {
		return Grant{}, false, herr.Newf(sandbox.CodeConsentDenied,
			"write root %s was replaced since it was granted (identity %s, journalled %s) and holds no grant; its stale journal row was dropped. Run `dsh sandbox prepare` for it again",
			r.Path, id, replaced.Identity)
	}
	if err := j.acl.Grant(r.Path, sid, rights); err != nil {
		return g, true, err
	}
	intent := g
	g.State = Applied
	lost := false
	err = j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error {
		if row, ok, err := tx.Get(g.Key()); err != nil || !ok || !same(row, intent) {
			lost = err == nil
			return err
		}
		return tx.Put(g.Key(), g)
	})
	if lost {
		// The row was cleaned up under this grant: no row may describe the
		// change, so it is taken back here and the start refused.
		err = fmt.Errorf("the journal row of %s was removed while it was being granted", r.Path)
		if rerr := j.acl.Revoke(r.Path, sid, g.Original, true); rerr != nil {
			err = fmt.Errorf("%w; revoking it failed, the directory keeps the grant untracked: %v", err, rerr)
		}
		return Grant{}, false, err
	}
	return g, true, err
}

// undo revokes and forgets rows newest first; keep are rows that stay (their
// labels are not removed from under them). Each row is first claimed (claim):
// one that changed since rows were read (another cleanup took it, or the
// directory was granted again) is not this call's and is skipped, its directory
// untouched. It returns the rows undone, for each row it could not undo (which
// stays journalled) its path and why, and the paths whose label was left
// because it was not the harness's alone.
func (j *Journal) undo(ctx context.Context, rows, keep []Grant) (undone []Grant, left, shared []string) {
	for i := len(rows) - 1; i >= 0; i-- {
		g := rows[i]
		others := append(slices.Clone(rows[:i]), keep...)
		needed := slices.ContainsFunc(others, func(o Grant) bool {
			return o.Seq != g.Seq && (o.Identity == g.Identity || strings.EqualFold(o.Path, g.Path))
		})
		mine, claimed, err := j.claim(ctx, g)
		if err == nil && !claimed {
			continue
		}
		if err == nil {
			if err = j.revoke(g, !needed); err != nil {
				_ = j.release(ctx, mine, g)
			}
		}
		if err == nil {
			err = j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error {
				if row, ok, err := tx.Get(g.Key()); err != nil || !ok || !same(row, mine) {
					return err
				}
				return tx.Delete(g.Key())
			})
		}
		if err != nil {
			left = append(left, g.Path+" ("+err.Error()+")")
			keep = append(keep, g)
			continue
		}
		if needed {
			shared = append(shared, g.Path)
		}
		undone = append(undone, g)
	}
	return undone, left, shared
}

// same reports whether row is still the one a was read as.
func same(row, a Grant) bool {
	return row.Seq == a.Seq && row.SID == a.SID && row.Holder == a.Holder && row.State == a.State && row.At.Equal(a.At)
}

// claim takes g for revoking in one write transaction: the row must still be
// exactly g, and it becomes Revoking under this journal. claimed is false when
// the row changed or is gone.
func (j *Journal) claim(ctx context.Context, g Grant) (mine Grant, claimed bool, err error) {
	err = j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error {
		row, ok, err := tx.Get(g.Key())
		if err != nil || !ok || !same(row, g) {
			return err
		}
		row.State, row.Holder = Revoking, j.holder
		mine, claimed = row, true
		return tx.Put(g.Key(), row)
	})
	return mine, claimed, err
}

// release gives a claimed row back as it was read, after its revoke failed.
func (j *Journal) release(ctx context.Context, mine, g Grant) error {
	return j.ns.Update(ctx, func(tx *kv.Txn[Grant]) error {
		if row, ok, err := tx.Get(g.Key()); err != nil || !ok || !same(row, mine) {
			return err
		}
		return tx.Put(g.Key(), g)
	})
}

// revoke removes g's grant from the directory it was made on; a directory
// whose identity changed is not touched. A directory that no longer exists
// holds no grant, so it counts as revoked and its row is dropped.
func (j *Journal) revoke(g Grant, dropLabel bool) error {
	id, err := j.acl.Identity(g.Path)
	if gone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if id != g.Identity {
		return fmt.Errorf("no longer the directory granted (identity %s, journalled %s)", id, g.Identity)
	}
	return j.acl.Revoke(g.Path, g.SID, g.Original, dropLabel)
}

// gone reports whether err says the directory does not exist. On Windows
// ERROR_FILE_NOT_FOUND and ERROR_PATH_NOT_FOUND match fs.ErrNotExist.
func gone(err error) bool { return err != nil && errors.Is(err, fs.ErrNotExist) }

// prune drops the applied rows of short-lived directories (a session's
// scratch, a process's tool endpoint) that have since been deleted, so the
// journal does not grow by a row per session or process between cleanups.
// It is best effort: a row it cannot drop stays for `dsh sandbox cleanup`.
func (j *Journal) prune(ctx context.Context) {
	rows, err := j.Rows(ctx)
	if err != nil {
		return
	}
	var stale, keep []Grant
	for _, g := range rows {
		if g.State == Applied && (g.Owner == OwnerScratch || g.Owner == OwnerEndpoint) {
			if _, err := j.acl.Identity(g.Path); gone(err) {
				stale = append(stale, g)
				continue
			}
		}
		keep = append(keep, g)
	}
	if len(stale) > 0 {
		_, _, _ = j.undo(ctx, stale, keep)
	}
}

// Report is what Cleanup did.
type Report struct {
	// Undone are the rows reverted and removed, newest first.
	Undone []Grant
	// Left names the rows that could not be reverted; they stay journalled.
	Left []string
	// Shared are directories whose Low label was left in place because another
	// grant on the same directory still needs it.
	Shared []string
}

// Cleanup replays the journal newest first (`dsh sandbox cleanup`): every
// applied row, and every intent row whose preparing process has died, has its
// entries removed, its original label put back unless another grant still
// needs Low, and is deleted. Entries others added since stay. An intent or
// revoking row whose holder still runs is mid-change: it is left, named in
// Left, and its directory is untouched. Each row is claimed before its
// directory is touched, so two cleanups at once never revert one grant twice.
func (j *Journal) Cleanup(ctx context.Context) (Report, error) {
	rows, err := j.Rows(ctx)
	if err != nil {
		return Report{}, err
	}
	var todo, busy []Grant
	var left []string
	for _, g := range rows {
		if (g.State == Intent || g.State == Revoking) && g.PID() != 0 && j.alive(g.PID(), g.holderStart()) {
			busy = append(busy, g)
			verb := "granted"
			if g.State == Revoking {
				verb = "revoked"
			}
			left = append(left, fmt.Sprintf("%s (being %s by process %d)", g.Path, verb, g.PID()))
			continue
		}
		todo = append(todo, g)
	}
	undone, failed, shared := j.undo(ctx, todo, busy)
	return Report{Undone: undone, Left: append(left, failed...), Shared: shared}, nil
}
