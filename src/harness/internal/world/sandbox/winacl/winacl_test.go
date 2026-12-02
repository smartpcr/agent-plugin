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
// appends an entry for the SID; onGrant runs first and may fail or end the
// calling goroutine.
type fakeACL struct {
	mu      sync.Mutex
	desc    map[string]string
	ident   map[string]string
	onGrant func(path string) error
}

func newFake(paths ...string) *fakeACL {
	f := &fakeACL{desc: map[string]string{}, ident: map[string]string{}}
	for i, p := range paths {
		f.desc[p] = "D:(A;OICI;FA;;;OW)"
		f.ident[p] = "vol1:" + string(rune('a'+i))
	}
	return f
}

func (f *fakeACL) Identity(p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ident[p], nil
}

func (f *fakeACL) Descriptor(p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.desc[p], nil
}

func (f *fakeACL) Grant(p, sid string) error {
	if f.onGrant != nil {
		if err := f.onGrant(p); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.desc[p] += "(A;OICI;0x1301bf;;;" + sid + ")S:(ML;OICI;NW;;;LW)"
	return nil
}

func (f *fakeACL) Restore(p, original string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.desc[p] = original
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
	done := make(chan struct{})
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
