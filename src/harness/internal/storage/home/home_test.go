package home

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// TC-06b / DH-D-STORAGE-2: an empty home is created private, cache/ and
// cache/request-images/ included (K15 of DSH-M2-GAPS); loosening secrets/ makes
// the next check fail naming secrets/.
//
//dsh:test DH-T-STORAGE-4
func TestHomeCreatedPrivate(t *testing.T) {
	l := New(t.TempDir())
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	if dirs := l.Dirs(); !slices.Contains(dirs, l.Cache()) || !slices.Contains(dirs, l.CacheRequestImages()) {
		t.Fatalf("Dirs() = %q lacks cache/ or cache/request-images/", dirs)
	}
	for _, dir := range l.Dirs() {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("%s: %v", dir, err)
		}
		if err := CheckPrivate(dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if err := Check(l); err != nil {
		t.Fatal(err)
	}
	loosen(t, l.Secrets())
	err := Check(l)
	if !herr.Has(err, ReasonNotPrivate) || !strings.Contains(err.Error(), "secrets/") {
		t.Fatalf("after loosening secrets/: %v", err)
	}
	if err := Ensure(l); !herr.Has(err, ReasonNotPrivate) {
		t.Fatalf("Ensure repaired or accepted a loosened directory: %v", err)
	}
}

// K15 (settled s18-storage6-spill-refusal A): a loosened spill/ is left to the
// spill store, so Check and Ensure accept the home while CheckPrivate still
// reports spill/; every other directory, cache/ among them, still refuses it.
//
//dsh:test DH-T-STORAGE-4
func TestCheckLeavesSpillToTheSpillStore(t *testing.T) {
	l := New(t.TempDir())
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	loosen(t, l.Spill())
	if err := Check(l); err != nil {
		t.Fatalf("a loosened spill/ refused the home: %v", err)
	}
	if err := Ensure(l); err != nil {
		t.Fatalf("Ensure over a loosened spill/: %v", err)
	}
	if problem, err := PrivateProblem(l.Spill()); err != nil || problem == "" {
		t.Fatalf("PrivateProblem(spill/) = %q, %v; want the loosening named", problem, err)
	}
	if err := CheckPrivate(l.Spill()); !herr.Has(err, ReasonNotPrivate) {
		t.Fatalf("CheckPrivate(spill/) = %v", err)
	}
	for _, dir := range []string{l.Cache(), l.CacheRequestImages()} {
		other := New(t.TempDir())
		if err := Ensure(other); err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(l.Root(), dir)
		loosen(t, filepath.Join(other.Root(), rel))
		if err := Check(other); !herr.Has(err, ReasonNotPrivate) || !strings.Contains(err.Error(), filepath.ToSlash(rel)+"/") {
			t.Errorf("after loosening %s/: %v", rel, err)
		}
	}
}

// K15: a home made by the layout before cache/ existed is upgraded in place:
// Ensure adds cache/ and cache/request-images/ private and leaves what was there.
//
//dsh:test DH-T-STORAGE-4
func TestEnsureAddsTheCacheToAnOlderHome(t *testing.T) {
	l := New(t.TempDir())
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{l.CacheRequestImages(), l.Cache()} {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(l.Secrets(), "keep")
	if err := os.WriteFile(kept, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{l.Cache(), l.CacheRequestImages()} {
		if err := CheckPrivate(dir); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "kept" {
		t.Fatalf("the older home's file: %q, %v", b, err)
	}
}

// A world-readable home that already holds data is reported, not repaired.
//
//dsh:test DH-T-STORAGE-4
func TestEnsureRefusesLoosenedExistingHome(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	loosen(t, root)
	if err := Ensure(New(root)); !herr.Has(err, ReasonNotPrivate) || !strings.Contains(err.Error(), "the home") {
		t.Fatalf("loosened existing home: %v", err)
	}
}

//dsh:test DH-T-STORAGE-4
func TestEnsureCreatesMissingParents(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "a", "home"))
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(l); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
}

// Several processes may start on one new home at the same moment (a scenario's
// two hosts, two first launches): each Ensure skips the directories another is
// creating and checks them at once, so every one must find them private and the
// home must stay usable. On Windows a directory created first and made private
// after was found inheriting its parent's access list. Every other round the
// home exists and is empty, so each Ensure may adopt it.
//
//dsh:test DH-T-STORAGE-4
func TestConcurrentEnsureOfANewHome(t *testing.T) {
	base := t.TempDir()
	for round := range 50 {
		l := New(filepath.Join(base, strconv.Itoa(round)))
		if round%2 == 1 {
			if err := os.Mkdir(l.Root(), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		start := make(chan struct{})
		errs := make([]error, 4)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				<-start
				errs[i] = Ensure(l)
			})
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Errorf("round %d: Ensure %d of %d at once: %v", round, i+1, len(errs), err)
			}
		}
		if err := Ensure(l); err != nil {
			t.Fatalf("round %d: the home is refused after the concurrent starts: %v", round, err)
		}
	}
}

//dsh:test DH-T-STORAGE-4
func TestCheckMissingAndNotDirectory(t *testing.T) {
	l := New(t.TempDir())
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(l.Reports()); err != nil {
		t.Fatal(err)
	}
	if err := Check(l); !herr.Has(err, ReasonIO) || !strings.Contains(err.Error(), "reports/") {
		t.Fatalf("missing reports/: %v", err)
	}
	if err := os.WriteFile(l.Reports(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Check(l); !herr.Has(err, ReasonNotDirectory) || !strings.Contains(err.Error(), "reports/") {
		t.Fatalf("file as reports/: %v", err)
	}
}

// A database file that others can read fails the check, naming dsh.db.
//
//dsh:test DH-T-STORAGE-4
func TestCheckDatabaseFile(t *testing.T) {
	l := New(t.TempDir())
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.DB(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Check(l); err != nil {
		t.Fatalf("private dsh.db: %v", err)
	}
	loosen(t, l.DB())
	if err := Check(l); !herr.Has(err, ReasonNotPrivate) || !strings.Contains(err.Error(), DBName) {
		t.Fatalf("loosened dsh.db: %v", err)
	}
}

func TestLayoutPaths(t *testing.T) {
	root := filepath.FromSlash("/h/.dsh")
	l := New(root + string(filepath.Separator))
	for got, want := range map[string]string{
		l.Root(): root, l.DB(): filepath.Join(root, "dsh.db"), l.Run(): filepath.Join(root, "run"),
		l.Spill(): filepath.Join(root, "spill"), l.Blobs(): filepath.Join(root, "blobs"),
		l.Config(): filepath.Join(root, "config"), l.Reports(): filepath.Join(root, "reports"),
		l.Secrets(): filepath.Join(root, "secrets"), l.Cache(): filepath.Join(root, "cache"),
		l.CacheRequestImages(): filepath.Join(root, "cache", "request-images"),
	} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

//dsh:test DH-T-STORAGE-4
func TestPrivateDirAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "p")
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatalf("an existing private directory: %v", err)
	}
	f, err := CreatePrivateFile(filepath.Join(dir, "f"))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateFile(f); err != nil {
		t.Fatalf("a created private file: %v", err)
	}
	f.Close()
	if _, err := CreatePrivateFile(filepath.Join(dir, "f")); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("creating an existing file = %v", err)
	}
	if err := EnsurePrivateDir(filepath.Join(dir, "f")); !herr.Has(err, ReasonNotDirectory) {
		t.Fatalf("EnsurePrivateDir over a file = %v", err)
	}
}

func TestSafeSegment(t *testing.T) {
	for in, want := range map[string]string{
		"report.csv": "report.csv", "": "fb", "..": "fb", "a/b": "a_b", `a\b`: "a_b",
	} {
		if got := SafeSegment(in, 20, "fb"); got != want {
			t.Errorf("SafeSegment(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"CON", "nul.txt", "com1", "LPT9.log", strings.Repeat("x", 50), "a\x00b", " . "} {
		got := SafeSegment(in, 20, "fb")
		if len(got) > 20 || strings.ContainsAny(got, "/\\\x00") || got == "." || got == ".." || isDeviceName(got) {
			t.Errorf("SafeSegment(%q) = %q", in, got)
		}
	}
}

func TestNewDirectorySyncsItsParent(t *testing.T) {
	var dirs []string
	fail := error(nil)
	old := syncDir
	syncDir = func(d string) error { dirs = append(dirs, filepath.Clean(d)); return fail }
	t.Cleanup(func() { syncDir = old })

	parent := t.TempDir()
	dir := filepath.Join(parent, "new")
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 1 || dirs[0] != filepath.Clean(parent) {
		t.Fatalf("synced %v, want the parent %s", dirs, parent)
	}
	if err := EnsurePrivateDir(dir); err != nil || len(dirs) != 2 || dirs[1] != filepath.Clean(parent) {
		t.Fatalf("adopting an existing directory = %v, synced %v; want its parent synced again", err, dirs)
	}

	// A failed sync leaves the directory behind; the retry that adopts it must
	// sync its parent before reporting success.
	fail = errors.New("sync failed")
	other := filepath.Join(parent, "other")
	if err := EnsurePrivateDir(other); !herr.Has(err, ReasonIO) {
		t.Fatalf("EnsurePrivateDir with a failing sync = %v", err)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("the directory of the failed call: %v", err)
	}
	dirs, fail = nil, nil
	if err := EnsurePrivateDir(other); err != nil || len(dirs) != 1 || dirs[0] != filepath.Clean(parent) {
		t.Fatalf("retry after a failed sync = %v, synced %v; want the parent %s", err, dirs, parent)
	}

	dirs, fail = nil, nil
	l := New(filepath.Join(t.TempDir(), "home"))
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 3 || dirs[0] != filepath.Dir(l.Root()) || dirs[1] != l.Root() || dirs[2] != l.Cache() {
		t.Fatalf("Ensure synced %v, want the home's parent, the home and cache/", dirs)
	}
	fail = errors.New("sync failed")
	l2 := New(filepath.Join(t.TempDir(), "home"))
	if err := Ensure(l2); !herr.Has(err, ReasonIO) {
		t.Fatalf("Ensure with a failing sync = %v", err)
	}
	dirs, fail = nil, nil
	if err := Ensure(l2); err != nil || len(dirs) != 3 {
		t.Fatalf("Ensure retried over the layout of a failed sync = %v, synced %v", err, dirs)
	}

	// Only cache/'s sync fails: cache/request-images/ is not yet durable, so
	// Ensure fails, and the retry that adopts the layout syncs cache/ again.
	l3 := New(filepath.Join(t.TempDir(), "home"))
	syncDir = func(d string) error {
		dirs = append(dirs, filepath.Clean(d))
		if filepath.Clean(d) == l3.Cache() {
			return errors.New("sync failed")
		}
		return nil
	}
	if err := Ensure(l3); !herr.Has(err, ReasonIO) {
		t.Fatalf("Ensure with a failing cache/ sync = %v", err)
	}
	syncDir = func(d string) error { dirs = append(dirs, filepath.Clean(d)); return nil }
	dirs = nil
	if err := Ensure(l3); err != nil || !slices.Contains(dirs, l3.Cache()) {
		t.Fatalf("Ensure retried after a failed cache/ sync = %v, synced %v; want cache/ synced", err, dirs)
	}
}

// A home whose parents are missing: every created ancestor has its parent synced,
// and an ancestor whose parent sync fails is removed, so the retry syncs it.
func TestEnsureSyncsNewAncestors(t *testing.T) {
	base := filepath.Clean(t.TempDir())
	var dirs []string
	failOn := base
	old := syncDir
	syncDir = func(d string) error {
		d = filepath.Clean(d)
		dirs = append(dirs, d)
		if d == failOn {
			return errors.New("sync failed")
		}
		return nil
	}
	t.Cleanup(func() { syncDir = old })

	a := filepath.Join(base, "a")
	b := filepath.Join(a, "b")
	l := New(filepath.Join(b, "home"))
	if err := Ensure(l); !herr.Has(err, ReasonIO) {
		t.Fatalf("Ensure with a failing ancestor sync = %v", err)
	}
	if _, err := os.Lstat(a); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the ancestor whose entry was not synced is still there: %v", err)
	}

	dirs, failOn = nil, ""
	if err := Ensure(l); err != nil {
		t.Fatal(err)
	}
	want := []string{base, a, b, l.Root(), l.Cache()}
	if len(dirs) != len(want) {
		t.Fatalf("synced %v, want %v", dirs, want)
	}
	for i := range want {
		if dirs[i] != want[i] {
			t.Fatalf("synced %v, want %v", dirs, want)
		}
	}
}
