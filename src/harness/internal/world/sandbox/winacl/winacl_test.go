package winacl_test

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

var bg = context.Background()

// fakeACL is an access-control API over descriptors held as text. A grant
// adds an entry for the SID and sets the Low label in place of any other, as
// System does; onGrant runs
// first and may fail or end the calling goroutine. onIdentity runs before an
// identity is read, the last step before a start reserves its row;
// onDescriptor just after a descriptor is read.
type fakeACL struct {
	mu           sync.Mutex
	desc         map[string]string
	ident        map[string]string
	onGrant      func(path string) error
	onDescriptor func(path string)
	onIdentity   func(path string)
	// alias maps another spelling of a directory (a link) to its canonical path.
	alias map[string]string
}

const lowLabel = "S:(ML;OICI;NW;;;LW)"

func newFake(paths ...string) *fakeACL {
	f := &fakeACL{desc: map[string]string{}, ident: map[string]string{}}
	for i, p := range paths {
		f.desc[p] = "D:(A;OICI;FA;;;OW)"
		f.ident[p] = "vol1:" + string(rune('a'+i))
	}
	return f
}

func entry(sid string) string { return "(A;OICI;0x1301bf;;;" + sid + ")" }

func (f *fakeACL) Canonical(p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.alias[p]; ok {
		return c, nil
	}
	return p, nil
}

func (f *fakeACL) Identity(p string) (string, error) {
	if f.onIdentity != nil {
		f.onIdentity(p)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ident[p], nil
}

func (f *fakeACL) Descriptor(p string) (string, error) {
	f.mu.Lock()
	d := f.desc[p]
	f.mu.Unlock()
	if f.onDescriptor != nil {
		f.onDescriptor(p)
	}
	return d, nil
}

func (f *fakeACL) Grant(p, sid, _ string) error {
	if f.onGrant != nil {
		if err := f.onGrant(p); err != nil {
			return err
		}
	}
	f.add(p, entry(sid))
	f.mu.Lock()
	defer f.mu.Unlock()
	d, _, _ := strings.Cut(f.desc[p], "S:")
	f.desc[p] = d + lowLabel
	return nil
}

// add puts an entry at the end of p's access list, before any label.
func (f *fakeACL) add(p, ace string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, label, _ := strings.Cut(f.desc[p], "S:")
	if label != "" {
		label = "S:" + label
	}
	f.desc[p] = d + ace + label
}

func (f *fakeACL) Revoke(p, sid, original string, dropLabel bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.desc[p] = strings.ReplaceAll(f.desc[p], entry(sid), "")
	if dropLabel {
		d, _, _ := strings.Cut(f.desc[p], "S:")
		_, label, ok := strings.Cut(original, "S:")
		if ok {
			d += "S:" + label
		}
		f.desc[p] = d
	}
	return nil
}
func (f *fakeACL) get(p string) string {
	d, _ := f.Descriptor(p)
	return d
}

func openStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(bg) })
	return s
}

func openJournal(t *testing.T, db *sqlite.Store, acl winacl.ACL) *winacl.Journal {
	t.Helper()
	j, err := winacl.Open(bg, db, acl)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func rows(t *testing.T, j *winacl.Journal) []winacl.Grant {
	t.Helper()
	rs, err := j.Rows(bg)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// RootSID is 160 bits under S-1-9, stable, case-folded and distinct per path.
func TestRootSID(t *testing.T) {
	a, b := winacl.RootSID(`C:\work\a`), winacl.RootSID(`C:\work\b`)
	if !strings.HasPrefix(a, "S-1-9-") || strings.Count(a, "-") != 7 {
		t.Errorf("RootSID = %s, want S-1-9 with five sub-authorities", a)
	}
	if a == b || a != winacl.RootSID(`c:\WORK\a`) {
		t.Errorf("RootSID not distinct per path or not case-folded: %s %s", a, b)
	}
}

// DH-T-SANDBOX-8: intent is journalled before each change, and a grant is
// marked applied after; a failure rolls back that attempt only, leaving an
// earlier attempt's grant; cleanup restores every original descriptor and
// empties the journal.
//
//dsh:test DH-T-SANDBOX-8
func TestJournalBeforeGrantAndRollback(t *testing.T) {
	db := openStore(t, filepath.Join(t.TempDir(), "dsh.db"))
	early, p1, p2 := `C:\early`, `C:\work\one`, `C:\work\two`
	acl := newFake(early, p1, p2)
	orig := acl.get(p1)
	j := openJournal(t, db, acl)
	watcher := openJournal(t, db, acl)
	acl.onGrant = func(p string) error {
		rs := rows(t, watcher)
		if len(rs) == 0 || rs[len(rs)-1].Path != p || rs[len(rs)-1].State != winacl.Intent || rs[len(rs)-1].Original != acl.get(p) {
			t.Errorf("grant of %s with journal %+v; want its intent row, holding the original descriptor, first", p, rs)
		}
		return nil
	}
	if _, err := j.Apply(bg, []winacl.Root{{Path: early, Owner: winacl.OwnerRoot}}); err != nil {
		t.Fatal(err)
	}
	if rs := rows(t, j); len(rs) != 1 || rs[0].State != winacl.Applied || rs[0].SID != winacl.RootSID(early) || rs[0].Rights != winacl.Edits {
		t.Fatalf("after one grant the journal is %+v, want one applied row", rs)
	}
	earlyGranted := acl.get(early)

	acl.onGrant = func(p string) error {
		if p == p2 {
			return errors.New("access denied")
		}
		return nil
	}
	_, err := j.Apply(bg, []winacl.Root{{Path: p1, Owner: winacl.OwnerRoot}, {Path: p2, Owner: winacl.OwnerScratch}})
	if herr.Kind(err) != sandbox.CodePreparationFailed {
		t.Fatalf("Apply with a failing grant = %v, want %s", err, sandbox.CodePreparationFailed)
	}
	if acl.get(p1) != orig || acl.get(p2) != orig {
		t.Errorf("the failed attempt left changes: %q %q", acl.get(p1), acl.get(p2))
	}
	if rs := rows(t, j); len(rs) != 1 || rs[0].Path != early || acl.get(early) != earlyGranted {
		t.Errorf("the rollback touched another attempt: journal %+v", rs)
	}

	acl.onGrant = nil
	if _, err := j.Apply(bg, []winacl.Root{{Path: early}, {Path: p1}}); err != nil {
		t.Fatal(err)
	}
	if rs := rows(t, j); len(rs) != 2 {
		t.Fatalf("a root already granted was granted again: %+v", rs)
	}
	rep, err := j.Cleanup(bg)
	if err != nil || len(rep.Undone) != 2 || len(rep.Left) != 0 || rep.Undone[0].Path != p1 {
		t.Fatalf("Cleanup = %+v, %v; want both rows undone, newest first", rep, err)
	}
	if acl.get(early) != orig || acl.get(p1) != orig || len(rows(t, j)) != 0 {
		t.Errorf("after cleanup: %q %q, journal %+v", acl.get(early), acl.get(p1), rows(t, j))
	}
}

// DH-T-SANDBOX-8, INV-5: the preparing process dies between the journal insert
// and the grant. The intent row survives a reopen of the home, the directory's
// descriptor is its pre-run one, and cleanup leaves it so and empties the
// journal.
//
//dsh:test DH-T-SANDBOX-8
func TestCrashBetweenJournalAndGrantIsCleanedUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	db, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	dir := `C:\scratch`
	acl := newFake(dir)
	before := acl.get(dir)
	acl.onGrant = func(string) error { runtime.Goexit(); return nil }
	j := openJournal(t, db, acl)
	// The goroutine stands for a process; once it ends, its holder is dead.
	winacl.SetAlive(j, func(int) bool { return false })
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		_, _ = j.Apply(bg, []winacl.Root{{Path: dir, Owner: winacl.OwnerScratch}})
		t.Error("Apply returned; the crash should have ended it inside the grant")
	}()
	<-done
	if err := db.Close(bg); err != nil {
		t.Fatal(err)
	}

	acl.onGrant = nil
	j = openJournal(t, openStore(t, path), acl)
	winacl.SetAlive(j, func(int) bool { return false })
	rs := rows(t, j)
	if len(rs) != 1 || rs[0].State != winacl.Intent || rs[0].Path != dir || rs[0].Original != before {
		t.Fatalf("after the crash the journal is %+v, want one intent row for %s", rs, dir)
	}
	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	if acl.get(dir) != before || len(rows(t, j)) != 0 {
		t.Errorf("after cleanup: descriptor %q (want %q), journal %+v", acl.get(dir), before, rows(t, j))
	}
}

// A directory replaced under a granted path is not restored from the row; the
// row stays and is reported.
//
//dsh:test DH-T-SANDBOX-8
func TestCleanupLeavesAReplacedDirectory(t *testing.T) {
	j0 := openStore(t, filepath.Join(t.TempDir(), "dsh.db"))
	dir := `C:\work\w`
	acl := newFake(dir)
	j := openJournal(t, j0, acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
		t.Fatal(err)
	}
	acl.ident[dir] = "vol1:other"
	granted := acl.get(dir)
	rep, err := j.Cleanup(bg)
	if err != nil || len(rep.Undone) != 0 || len(rep.Left) != 1 || !strings.Contains(rep.Left[0], dir) {
		t.Fatalf("Cleanup = %+v, %v; want the row left and reported", rep, err)
	}
	if acl.get(dir) != granted || len(rows(t, j)) != 1 {
		t.Errorf("a replaced directory was changed or its row dropped")
	}
}

// Two homes open on one database prepare at once. The second claims its
// directory while the first has read its identity but not yet journalled:
// both rows survive with their own keys. A directory the other start has
// journalled but not yet granted is refused, not granted twice; one it has
// granted is reused.
//
//dsh:test DH-T-SANDBOX-8
func TestConcurrentPreparersShareTheJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	a, b, c := `C:\work\a`, `C:\work\b`, `C:\work\c`
	acl := newFake(a, b, c)
	ja, jb := openJournal(t, openStore(t, path), acl), openJournal(t, openStore(t, path), acl)

	raced := false
	acl.onIdentity = func(p string) {
		if p == a && !raced {
			raced = true
			if _, err := jb.Apply(bg, []winacl.Root{{Path: b}, {Path: a}}); err != nil {
				t.Errorf("the second start: %v", err)
			}
		}
	}
	if _, err := ja.Apply(bg, []winacl.Root{{Path: a}}); err != nil {
		t.Fatal(err)
	}
	acl.onIdentity = nil
	rs := rows(t, ja)
	if len(rs) != 2 || rs[0].Path != b || rs[1].Path != a || rs[0].Seq == rs[1].Seq {
		t.Fatalf("journal after two starts: %+v; want one row for each directory", rs)
	}
	if n := strings.Count(acl.get(a), entry(winacl.RootSID(a))); n != 1 {
		t.Errorf("%s granted %d times, want once: %s", a, n, acl.get(a))
	}

	acl.onGrant = func(p string) error {
		if p == c {
			_, err := ja.Apply(bg, []winacl.Root{{Path: c}})
			if herr.Kind(err) != sandbox.CodePreparationFailed || !strings.Contains(err.Error(), "dsh sandbox cleanup") {
				t.Errorf("a start claiming a directory mid-grant = %v, want %s", err, sandbox.CodePreparationFailed)
			}
		}
		return nil
	}
	if _, err := jb.Apply(bg, []winacl.Root{{Path: c}}); err != nil {
		t.Fatal(err)
	}
	if rs := rows(t, ja); len(rs) != 3 || strings.Count(acl.get(c), entry(winacl.RootSID(c))) != 1 {
		t.Errorf("after the refused claim: journal %+v, %s %s", rs, c, acl.get(c))
	}
}

// Two cleanups read the same applied row; the first reverts and deletes it and
// a start grants the directory again. The second, acting on its stale read,
// must not touch the new grant: it claims a row before reverting anything, and
// the row it read is gone. A start meanwhile cannot grant a directory whose
// row is being revoked.
//
//dsh:test DH-T-SANDBOX-8
func TestStaleCleanupLeavesTheRegrant(t *testing.T) {
	dir := `C:\work\dir`
	acl := newFake(dir)
	db := openStore(t, filepath.Join(t.TempDir(), "dsh.db"))
	prep, second := openJournal(t, db, acl), openJournal(t, db, acl)
	if _, err := prep.Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
		t.Fatal(err)
	}
	stale := rows(t, second)

	acl.onGrant = func(string) error { t.Error("a directory being revoked was granted"); return nil }
	revoking := false
	first := openJournal(t, db, &revokeHook{fakeACL: acl, during: func() {
		revoking = true
		if _, err := prep.Apply(bg, []winacl.Root{{Path: dir}}); herr.Kind(err) != sandbox.CodePreparationFailed {
			t.Errorf("a start granting a directory mid-revoke = %v, want %s", err, sandbox.CodePreparationFailed)
		}
	}})
	if rep, err := first.Cleanup(bg); err != nil || len(rep.Undone) != 1 || !revoking {
		t.Fatalf("first cleanup: %+v, %v", rep, err)
	}
	acl.onGrant = nil
	if _, err := prep.Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
		t.Fatal(err)
	}
	regrant := rows(t, prep)
	if undone, left := winacl.Undo(second, stale); len(undone) != 0 || len(left) != 0 {
		t.Fatalf("the stale cleanup undid %+v, left %v; want it to skip the row it no longer holds", undone, left)
	}
	if got := rows(t, prep); len(got) != 1 || got[0].State != winacl.Applied || got[0].Seq != regrant[0].Seq {
		t.Errorf("journal after the stale cleanup: %+v; want the regrant %+v", got, regrant)
	}
	if !strings.Contains(acl.get(dir), entry(winacl.RootSID(dir))) || !strings.Contains(acl.get(dir), lowLabel) {
		t.Errorf("the stale cleanup reverted the regrant: %s", acl.get(dir))
	}
}

// revokeHook runs during before each revoke.
type revokeHook struct {
	*fakeACL
	during func()
}

func (r *revokeHook) Revoke(p, sid, original string, dropLabel bool) error {
	r.during()
	return r.fakeACL.Revoke(p, sid, original, dropLabel)
}

// A start journals as a directory's original only a descriptor read in the
// transaction that reserves its row. Read earlier, a cleanup between the read
// and the reservation leaves it journalling a descriptor that still holds the
// grant the cleanup removed, and its own cleanup later restores a low label
// the directory never had. Two interleavings, each with the cleanup released
// at the moment the start reads the descriptor: an applied row cleaned up
// whole, and a cleanup already revoking. The start must never read the
// original of a directory that still carries a harness grant, and the
// directory must end exactly as it began.
//
//dsh:test DH-T-SANDBOX-8
func TestGrantReadsTheOriginalUnderTheJournal(t *testing.T) {
	for _, paused := range []bool{false, true} {
		name := "cleanup of the applied row"
		if paused {
			name = "cleanup already revoking"
		}
		t.Run(name, func(t *testing.T) {
			dir := `C:\work\dir`
			acl := newFake(dir)
			pristine := acl.get(dir)
			path := filepath.Join(t.TempDir(), "dsh.db")
			db := openStore(t, path)
			if _, err := openJournal(t, db, acl).Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
				t.Fatal(err)
			}
			claimed, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			pause := paused
			cleaner := openJournal(t, db, &revokeHook{fakeACL: acl, during: func() {
				if pause {
					pause = false
					close(claimed)
					<-release
				}
			}})
			winacl.SetAlive(cleaner, func(int) bool { return false })
			// started counts the racing cleanups begun; each closes done.
			var started sync.WaitGroup
			t.Cleanup(started.Wait)
			clean := func() {
				defer started.Done()
				defer close(done)
				if rep, err := cleaner.Cleanup(bg); err != nil || len(rep.Undone) != 1 {
					t.Errorf("the racing cleanup = %+v, %v", rep, err)
				}
			}
			if paused {
				started.Add(1)
				go clean()
				<-claimed
			}

			sid := winacl.RootSID(dir)
			reads := 0
			acl.onDescriptor = func(p string) {
				if p != dir {
					return
				}
				reads++
				acl.mu.Lock()
				d := acl.desc[p]
				acl.mu.Unlock()
				if strings.Contains(d, entry(sid)) || strings.Contains(d, lowLabel) {
					t.Errorf("the start read the original of %s while it held a harness grant: %s", p, d)
				}
				if reads == 1 {
					if paused {
						close(release)
					} else {
						started.Add(1)
						go clean()
					}
					<-done
				}
			}
			start := openJournal(t, openStore(t, path), acl)
			_, err := start.Apply(bg, []winacl.Root{{Path: dir}})
			acl.onDescriptor = nil
			if paused && reads == 0 {
				if herr.Kind(err) != sandbox.CodePreparationFailed {
					t.Errorf("a start on a directory being revoked = %v, want %s", err, sandbox.CodePreparationFailed)
				}
				close(release)
			} else if err != nil {
				t.Fatal(err)
			}
			if !paused && reads == 0 {
				started.Add(1)
				go clean()
			}
			<-done
			for _, g := range rows(t, start) {
				if g.Original != pristine {
					t.Errorf("journalled original %q, want the directory's own %q", g.Original, pristine)
				}
			}
			if rep, err := cleaner.Cleanup(bg); err != nil || len(rep.Left) != 0 {
				t.Fatalf("final cleanup = %+v, %v", rep, err)
			}
			if got := acl.get(dir); got != pristine || len(rows(t, cleaner)) != 0 {
				t.Errorf("after cleanup: descriptor %q, journal %+v; want %q and no rows", got, rows(t, cleaner), pristine)
			}
		})
	}
}

// A directory named through a link and by its own path is one root: one SID,
// one journal row, under the canonical path (DH-D-SANDBOX-6).
//
//dsh:test DH-T-SANDBOX-8
func TestALinkAndItsTargetShareOneGrant(t *testing.T) {
	dir, link := `C:\work\dir`, `C:\link`
	acl := newFake(dir)
	acl.alias = map[string]string{link: dir}
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: link}}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
		t.Fatal(err)
	}
	rs := rows(t, j)
	if len(rs) != 1 || rs[0].Path != dir || rs[0].SID != winacl.RootSID(dir) {
		t.Fatalf("journal: %+v; want one row for %s", rs, dir)
	}
	if n := strings.Count(acl.get(dir), entry(winacl.RootSID(dir))); n != 1 {
		t.Errorf("%s granted %d times: %s", dir, n, acl.get(dir))
	}
	if rep, err := j.Cleanup(bg); err != nil || len(rep.Undone) != 1 || acl.get(dir) != "D:(A;OICI;FA;;;OW)" {
		t.Errorf("cleanup: %+v, %v; %s", rep, err, acl.get(dir))
	}
}

// Cleanup removes only the journalled entry. An entry someone added after the
// grant stays; a label the directory had before the grant (which replaced it
// with Low) is put back; Low is left, and reported, while another grant on the
// same directory still needs it.
//
//dsh:test DH-T-SANDBOX-8
func TestCleanupRemovesOnlyJournalledEntries(t *testing.T) {
	plain, labelled, alias := `C:\work\plain`, `C:\work\labelled`, `C:\link\plain`
	acl := newFake(plain, labelled, alias)
	acl.desc[labelled] += "S:(ML;;NW;;;ME)"
	acl.ident[alias] = acl.ident[plain]
	j := openJournal(t, openStore(t, filepath.Join(t.TempDir(), "dsh.db")), acl)
	if _, err := j.Apply(bg, []winacl.Root{{Path: plain}, {Path: labelled}}); err != nil {
		t.Fatal(err)
	}
	acl.add(plain, "(A;;FR;;;WD)")
	wantPlain, wantLabelled := "D:(A;OICI;FA;;;OW)(A;;FR;;;WD)", "D:(A;OICI;FA;;;OW)S:(ML;;NW;;;ME)"
	if acl.get(labelled) != "D:(A;OICI;FA;;;OW)"+entry(winacl.RootSID(labelled))+lowLabel {
		t.Fatalf("the grant did not replace the Medium label with Low: %s", acl.get(labelled))
	}
	if _, err := j.Apply(bg, []winacl.Root{{Path: alias}}); err != nil {
		t.Fatal(err)
	}

	rep, err := j.Cleanup(bg)
	if err != nil || len(rep.Undone) != 3 || len(rep.Left) != 0 {
		t.Fatalf("Cleanup = %+v, %v", rep, err)
	}
	if acl.get(plain) != wantPlain {
		t.Errorf("%s after cleanup = %q, want %q (the later entry kept, ours and the label gone)", plain, acl.get(plain), wantPlain)
	}
	if acl.get(labelled) != wantLabelled {
		t.Errorf("%s after cleanup = %q, want %q (its Medium label back)", labelled, acl.get(labelled), wantLabelled)
	}
	if strings.Join(rep.Shared, ",") != alias {
		t.Errorf("Shared = %v, want only the alias (its directory still had a grant)", rep.Shared)
	}
	if len(rows(t, j)) != 0 {
		t.Errorf("rows left: %+v", rows(t, j))
	}
}

// Cleanup in another process while a start is between its intent row and the
// grant: with the preparer alive the row and directory are left alone and the
// grant completes; with the preparer reported dead the row is cleaned and its
// key reused by another start, and the preparer, finding its row gone, takes
// its grant back rather than leave it untracked.
//
//dsh:test DH-T-SANDBOX-8
func TestCleanupDuringAGrant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	dir, other := `C:\work\busy`, `C:\work\other`
	acl := newFake(dir, other)
	orig := acl.get(dir)
	prep, clean := openJournal(t, openStore(t, path), acl), openJournal(t, openStore(t, path), acl)

	acl.onGrant = func(p string) error {
		if p != dir {
			return nil
		}
		rep, err := clean.Cleanup(bg)
		if err != nil || len(rep.Undone) != 0 || len(rep.Left) != 1 || !strings.Contains(rep.Left[0], "being granted") {
			t.Errorf("Cleanup during a live grant = %+v, %v; want the row left", rep, err)
		}
		return nil
	}
	if _, err := prep.Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
		t.Fatal(err)
	}
	if rs := rows(t, prep); len(rs) != 1 || rs[0].State != winacl.Applied {
		t.Fatalf("journal after the grant: %+v", rs)
	}
	if rep, err := clean.Cleanup(bg); err != nil || len(rep.Undone) != 1 || acl.get(dir) != orig {
		t.Fatalf("Cleanup = %+v, %v; %s", rep, err, acl.get(dir))
	}

	winacl.SetAlive(clean, func(int) bool { return false })
	acl.onGrant = func(p string) error {
		if p != dir {
			return nil
		}
		if rep, err := clean.Cleanup(bg); err != nil || len(rep.Undone) != 1 {
			t.Errorf("Cleanup of a dead holder's row = %+v, %v", rep, err)
		}
		if _, err := clean.Apply(bg, []winacl.Root{{Path: other}}); err != nil {
			t.Error(err)
		}
		return nil
	}
	_, err := prep.Apply(bg, []winacl.Root{{Path: dir}})
	if herr.Kind(err) != sandbox.CodePreparationFailed || !strings.Contains(err.Error(), "removed while") {
		t.Fatalf("Apply whose row was cleaned = %v, want %s", err, sandbox.CodePreparationFailed)
	}
	rs := rows(t, prep)
	if acl.get(dir) != orig || len(rs) != 1 || rs[0].Path != other || rs[0].Seq != 1 {
		t.Errorf("after the lost row: %s %q, journal %+v; want the grant taken back and only the other start's row", dir, acl.get(dir), rs)
	}
}
