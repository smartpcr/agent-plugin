package sqlite_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// DH-O-2, `dsh store check` writes nothing: Inspect reads a home where a dead
// instance left a deletion half done and leaves the tombstone, its spill files
// and run/ as they were, registers no instance and refuses every write; Open
// still finishes the deletion afterwards. A home with no database is
// ErrNoDatabase and gets none.
func TestInspectChangesNothing(t *testing.T) {
	path := dbPath(t)
	dir := filepath.Dir(path)
	spill, run := filepath.Join(dir, "spill"), filepath.Join(dir, "run")
	if _, err := sqlite.Inspect(bg, path); !errors.Is(err, sqlite.ErrNoDatabase) {
		t.Fatalf("Inspect of a missing database = %v, want ErrNoDatabase", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Inspect created the database: %v", err)
	}
	s, err := sqlite.Open(bg, path, sqlite.WithSpillDir(spill))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"doomed", "kept"} {
		if err := s.Seed(bg, store.Header{ID: id}, stamped(t, 3, time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh(t, path).Exec(`UPDATE sessions SET state = 'deleting' WHERE id = 'doomed'`); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(spill, sqlite.SpillName("doomed"))
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	runBefore, _ := os.ReadDir(run)

	in, err := sqlite.Inspect(bg, path, sqlite.WithSpillDir(spill))
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	rep, err := in.Check(bg)
	if err != nil || !rep.Clean() || rep.Sessions != 1 || !slices.Equal(rep.Deleting, []string{"doomed"}) {
		t.Fatalf("Check through Inspect = %+v, %v; want one clean session and doomed still deleting", rep, err)
	}
	if sum, err := in.Stat(bg, "kept"); err != nil || sum.Durable != 3 {
		t.Errorf("Stat(kept) = %+v, %v", sum, err)
	}
	if n := countWhere(t, fresh(t, path), `SELECT count(*) FROM hosts`); n != 0 {
		t.Errorf("Inspect registered %d instance(s)", n)
	}
	if err := in.Delete(bg, "kept", store.DeleteOptions{}); err == nil {
		t.Error("Inspect's store deleted a session")
	}
	if err := in.Close(bg); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(leftover); err != nil {
		t.Errorf("Inspect removed the spill files of the tombstone: %v", err)
	}
	if runAfter, _ := os.ReadDir(run); len(runAfter) != len(runBefore) {
		t.Errorf("Inspect changed run/: %d entries before, %d after", len(runBefore), len(runAfter))
	}
	if n := countWhere(t, fresh(t, path), `SELECT count(*) FROM sessions WHERE id = 'doomed' AND state = 'deleting'`); n != 1 {
		t.Fatalf("Inspect finished the deletion (%d tombstones)", n)
	}

	s, err = sqlite.Open(bg, path, sqlite.WithSpillDir(spill))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(bg)
	if n := countWhere(t, fresh(t, path), `SELECT count(*) FROM sessions WHERE id = 'doomed'`); n != 0 {
		t.Errorf("the writing Open left the tombstone (%d rows)", n)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Errorf("the writing Open left the tombstone's spill files: %v", err)
	}
}

// DH-O-2 on a crash-left WAL: a writer that committed and died without closing
// leaves its commits in dsh.db-wal. Inspect reads them (live-WAL visibility) but,
// opened read-only, never checkpoints them into dsh.db nor removes the WAL on
// Close: both files keep their bytes.
func TestInspectLeavesACrashLeftWAL(t *testing.T) {
	path := dbPath(t)
	s, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Seed(bg, store.Header{ID: "base"}, stamped(t, 2, time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	// A second writer commits into the WAL; the files are snapshotted while it
	// is still open, which is what a process killed at that point leaves.
	s, err = sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Seed(bg, store.Header{ID: "walonly"}, stamped(t, 4, time.Now())); err != nil {
		t.Fatal(err)
	}
	crash := filepath.Join(t.TempDir(), "dsh.db")
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(crash+suffix, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	db, wal := read(crash), read(crash+"-wal")
	if len(wal) == 0 {
		t.Fatal("the crash left an empty WAL; the test needs commits in it")
	}

	in, err := sqlite.Inspect(bg, crash)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if sum, err := in.Stat(bg, "walonly"); err != nil || sum.Durable != 4 {
		t.Errorf("Stat(walonly), committed only in the WAL = %+v, %v", sum, err)
	}
	if rep, err := in.Check(bg); err != nil || !rep.Clean() || rep.Sessions != 2 {
		t.Errorf("Check = %+v, %v", rep, err)
	}
	if err := in.Close(bg); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(crash), db) {
		t.Error("Inspect wrote into dsh.db (checkpointed the WAL)")
	}
	if !bytes.Equal(read(crash+"-wal"), wal) {
		t.Error("Inspect changed or removed dsh.db-wal")
	}
}
