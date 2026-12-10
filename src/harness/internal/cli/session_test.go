package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// holdSession creates session id in the store of root through a store of its own,
// so the admin command meets it as held by another live instance; the returned
// func releases the lease.
func holdSession(t *testing.T, root, id string, events int) func() {
	t.Helper()
	ctx := context.Background()
	// dsh makes the home private on first use; the holder then opens it as is.
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatalf("make the home: %v", err)
	}
	s, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	w, err := s.Create(ctx, store.Header{ID: id, CreatedAt: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)}, store.CreateOptions{})
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
	recs := make([]store.Record, events)
	for i := range recs {
		m, err := vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(fmt.Sprintf("q%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		if err != nil {
			t.Fatal(err)
		}
		if recs[i], err = d.Stamp(store.Seq(i), time.Date(2025, 1, 2, 3, 4, 5+i, 0, time.UTC).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	if events > 0 {
		if err := w.Append(ctx, store.Batch{First: 0, Records: recs}); err != nil {
			t.Fatalf("append to %s: %v", id, err)
		}
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		if err := w.Close(ctx); err != nil {
			t.Errorf("release %s: %v", id, err)
		}
		if err := s.Close(ctx); err != nil {
			t.Errorf("close the store: %v", err)
		}
	}
	t.Cleanup(release)
	return release
}

// DH-D-CLI-7 (C149), the lease rule (M4-C-23): `dsh session delete` beside a live
// holder is refused session/owned (status 6) and the session stays; once the
// holder lets go the same command deletes it, and a second delete finds nothing
// (status 5). `dsh session list` and `dsh store check` see the store as it is.
func TestSessionDeleteKeepsTheLeaseRule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	release := holdSession(t, root, "S1", 0)

	r := adminRun(t, "", "--home", root, "session", "list", "--json")
	var docs []sessionDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &docs) != nil || len(docs) != 1 || docs[0].ID != "S1" || docs[0].Holder == nil {
		t.Fatalf("session list: %+v", r)
	}
	if traceLine(t, r.stderr) != readTrace {
		t.Errorf("session list trace = %q, want %s", traceLine(t, r.stderr), readTrace)
	}

	r = adminRun(t, "", "--home", root, "session", "delete", "S1")
	if r.status != output.Busy || !strings.Contains(r.stderr, "session/owned") {
		t.Fatalf("delete of a held session: %+v", r)
	}
	r = adminRun(t, "", "--home", root, "session", "delete", "S1", "--json")
	if r.status != output.Busy || !strings.Contains(r.stdout, `"session/owned"`) {
		t.Fatalf("delete --json of a held session: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "list"); r.status != output.OK || !strings.HasPrefix(r.stdout, "S1  ") {
		t.Fatalf("the refused delete changed the store: %+v", r)
	}

	release()
	r = adminRun(t, "", "--home", root, "session", "delete", "S1", "--json")
	var del deleteDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &del) != nil || del != (deleteDoc{ID: "S1", Deleted: true}) {
		t.Fatalf("delete of a released session: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "delete", "S1"); r.status != output.Invalid || !strings.Contains(r.stderr, "session/not-found") {
		t.Errorf("second delete: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "list"); r.status != output.OK || r.stdout != "no sessions in this home\n" {
		t.Errorf("list after delete: %+v", r)
	}

	r = adminRun(t, "", "--home", root, "store", "check", "--json")
	var check checkDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &check) != nil || !check.Clean || check.Sessions != 0 {
		t.Errorf("store check: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "store", "check"); r.status != output.OK || r.stdout != "ok: 0 session(s) checked\n" {
		t.Errorf("store check text: %+v", r)
	}
}

// The admin session commands work on a home no process has used: an empty list,
// a not-found delete and a usage error for a missing id.
func TestSessionCommandsOnAFreshHome(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if r := adminRun(t, "", "--home", root, "session", "list", "--json"); r.status != output.OK || strings.TrimSpace(r.stdout) != "[]" {
		t.Errorf("list: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "delete", "nope"); r.status != output.Invalid {
		t.Errorf("delete of an unknown session: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "delete"); r.status != output.Usage {
		t.Errorf("delete without an id: %+v", r)
	}
	// --verify reads only: on a home nothing has used it creates no file.
	root = t.TempDir()
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--verify"); r.status != output.OK || r.stdout != "ok: 0 session(s) verified\n" {
		t.Errorf("rebuild --verify: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--verify", "--session", "nope"); r.status != output.Invalid || !strings.Contains(r.stderr, "session/not-found") {
		t.Errorf("rebuild --verify of an unknown session: %+v", r)
	}
	if ents, err := os.ReadDir(root); err != nil || len(ents) != 0 {
		t.Errorf("the read-only commands wrote into the fresh home: %v %v", ents, err)
	}
}

// sessionEvents is the event count `dsh session show --json` reports for id in root.
func sessionEvents(t *testing.T, root, id string) int64 {
	t.Helper()
	r := adminRun(t, "", "--home", root, "session", "show", id, "--json")
	var d sessionDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &d) != nil || d.ID != id {
		t.Fatalf("session show %s: %+v", id, r)
	}
	return d.Events
}

// DH-E-CLI-4 in small: exports of an idle and of a held session, plain, gzip and
// on standard output, import into an empty home with the same event counts; an
// id the home holds is refused session/exists (6), --id stores a copy, a file
// that is no export is refused store/invalid-export (5).
func TestSessionExportImportRoundTrip(t *testing.T) {
	t.Parallel()
	src, dst, dir := t.TempDir(), t.TempDir(), t.TempDir()
	holdSession(t, src, "A", 3)()
	holdSession(t, src, "B", 2) // stays held: export reads its durable events

	plain, gz := filepath.Join(dir, "a.dshx"), filepath.Join(dir, "b.dshx.gz")
	r := adminRun(t, "", "--home", src, "session", "export", "A", "--out", plain, "--json")
	var ex exportDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &ex) != nil || ex != (exportDoc{ID: "A", Out: plain, Events: 3}) {
		t.Fatalf("export A: %+v", r)
	}
	if r := adminRun(t, "", "--home", src, "session", "export", "B", "--out", gz); r.status != output.OK {
		t.Fatalf("export B: %+v", r)
	}
	if f, err := os.Open(gz); err != nil {
		t.Fatal(err)
	} else if _, err := gzip.NewReader(f); err != nil {
		t.Errorf("%s is not gzip: %v", gz, err)
		f.Close()
	} else {
		f.Close()
	}
	stdout := adminRun(t, "", "--home", src, "session", "export", "A")
	if want, _ := os.ReadFile(plain); stdout.status != output.OK || !bytes.Equal([]byte(stdout.stdout), want) {
		t.Errorf("export A to standard output differs from the file: %+v", stdout.status)
	}
	if r := adminRun(t, "", "--home", src, "session", "export", "A", "--json"); r.status != output.Usage {
		t.Errorf("export --json to standard output: %+v", r)
	}

	if r := adminRun(t, "", "--home", dst, "session", "import", plain); r.status != output.OK || r.stdout != "imported A (3 events)\n" {
		t.Fatalf("import A: %+v", r)
	}
	r = adminRun(t, "", "--home", dst, "session", "import", gz, "--json")
	var im importDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &im) != nil || im != (importDoc{ID: "B", Events: 2}) {
		t.Fatalf("import B: %+v", r)
	}
	for id, n := range map[string]int64{"A": 3, "B": 2} {
		if got := sessionEvents(t, dst, id); got != n {
			t.Errorf("imported %s has %d events, want %d", id, got, n)
		}
	}
	if r := adminRun(t, "", "--home", dst, "session", "import", plain); r.status != output.Busy || !strings.Contains(r.stderr, "session/exists") {
		t.Errorf("import of a held id: %+v", r)
	}
	if r := adminRun(t, stdout.stdout, "--home", dst, "session", "import", "--id", "A2", "-"); r.status != output.OK {
		t.Errorf("import --id from standard input: %+v", r)
	} else if got := sessionEvents(t, dst, "A2"); got != 3 {
		t.Errorf("A2 has %d events, want 3", got)
	}
	junk := filepath.Join(dir, "junk")
	if err := os.WriteFile(junk, []byte("not an export\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := adminRun(t, "", "--home", dst, "session", "import", junk, "--json"); r.status != output.Invalid || !strings.Contains(r.stdout, `"store/invalid-export"`) {
		t.Errorf("import of a junk file: %+v", r)
	}
	if r := adminRun(t, "", "--home", dst, "session", "show", "nope"); r.status != output.Invalid || !strings.Contains(r.stderr, "session/not-found") {
		t.Errorf("show of an unknown session: %+v", r)
	}
	if r := adminRun(t, "", "--home", t.TempDir(), "session", "export", "A", "--out", filepath.Join(dir, "none")); r.status != output.Invalid {
		t.Errorf("export from a home without a store: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused export left its file: %v", err)
	}
}

// The commands that only look change nothing (DH-O-2): a deletion a dead process
// left half done is reported by dsh store check, not finished, its spill files
// stay, and no process registers itself in the store; the next writing command
// finishes it.
func TestStoreCheckChangesNothing(t *testing.T) {
	root := t.TempDir()
	holdSession(t, root, "doomed", 1)()
	l := home.New(root)
	db, err := sql.Open("sqlite", l.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE sessions SET state = 'deleting' WHERE id = 'doomed'`); err != nil {
		t.Fatal(err)
	}
	spill := filepath.Join(l.Spill(), sqlite.SpillName("doomed"))
	if err := os.MkdirAll(spill, 0o700); err != nil {
		t.Fatal(err)
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	hosts := count(`SELECT count(*) FROM hosts`)

	r := adminRun(t, "", "--home", root, "store", "check", "--json")
	var check checkDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &check) != nil || len(check.Deleting) != 1 || check.Deleting[0] != "doomed" {
		t.Fatalf("store check: %+v", r)
	}
	if traceLine(t, r.stderr) != readTrace {
		t.Errorf("store check trace = %q, want %s", traceLine(t, r.stderr), readTrace)
	}
	for _, args := range [][]string{{"session", "list"}, {"session", "show", "doomed"}, {"session", "export", "doomed"}} {
		adminRun(t, "", append([]string{"--home", root}, args...)...)
	}
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--verify"); r.status != output.OK || traceLine(t, r.stderr) != readTrace {
		t.Errorf("store rebuild --verify beside a deletion: %+v", r)
	}
	if n := count(`SELECT count(*) FROM sessions WHERE id = 'doomed'`); n != 1 {
		t.Errorf("a read-only command finished the deletion (%d rows)", n)
	}
	if _, err := os.Stat(spill); err != nil {
		t.Errorf("a read-only command removed the spill files: %v", err)
	}
	if n := count(`SELECT count(*) FROM hosts`); n != hosts {
		t.Errorf("a read-only command registered in the store: %d hosts, was %d", n, hosts)
	}

	if r := adminRun(t, "", "--home", root, "session", "delete", "doomed"); r.status != output.Invalid {
		t.Errorf("delete of a session being deleted: %+v", r)
	}
	if n := count(`SELECT count(*) FROM sessions WHERE id = 'doomed'`); n != 0 {
		t.Errorf("the writing mount left the tombstone (%d rows)", n)
	}
	if _, err := os.Stat(spill); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the writing mount left the spill files: %v", err)
	}
}

// Another process holding the store's write lock past the busy timeout is
// store/busy, status 6, whether the writing mount or the command meets it; the
// read-only commands are not blocked by it.
func TestSessionCommandsOnABusyStore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holdSession(t, root, "S1", 1)()
	db, err := sql.Open("sqlite", home.New(root).DB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), `ROLLBACK`)

	r := adminRun(t, "", "--home", root, "session", "delete", "S1", "--json")
	if r.status != output.Busy || !strings.Contains(r.stdout, `"store/busy"`) {
		t.Errorf("delete on a busy store: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "session", "list"); r.status != output.OK || !strings.HasPrefix(r.stdout, "S1  ") {
		t.Errorf("list on a busy store: %+v", r)
	}
}

// storeErr gives a store code its reason however deep the code sits and
// whatever reason an outer layer wrapped around it.
func TestStoreErrMapsTheStoreCode(t *testing.T) {
	t.Parallel()
	for code, want := range storeReasons {
		inner := fmt.Errorf("write: %w", &store.Error{Code: code, Msg: "append"})
		err := storeErr(herr.Wrap("boot/required", inner, "mount the admin tree"))
		if got := herr.Kind(err); got != want {
			t.Errorf("%s: reason %q, want %q", code, got, want)
		}
		if output.Status(err) == output.Failed {
			t.Errorf("%s: status Failed", code)
		}
		if !errors.Is(err, &store.Error{Code: code}) || !strings.Contains(err.Error(), "mount the admin tree") {
			t.Errorf("%s: %v lost its cause", code, err)
		}
	}
	owned := storeErr(fmt.Errorf("delete: %w", &store.OwnedError{ID: "S"}))
	if herr.Kind(owned) != reasonSessionOwned || output.Status(owned) != output.Busy || !errors.Is(owned, store.ErrOwned) {
		t.Errorf("owned: %v (%s)", owned, herr.Kind(owned))
	}
	plain := io.ErrUnexpectedEOF
	if storeErr(plain) != plain || storeErr(nil) != nil {
		t.Error("storeErr changed an error without a store code")
	}
}

// DH-D-CLI-7, DH-D-STORE-6: `dsh store rebuild --verify` reports a session whose
// core checkpoint is missing or tampered with (status 1) and changes nothing;
// `dsh store rebuild` refolds it from the events so a second verify is clean, and
// an unknown --session is session/not-found (status 5).
func TestStoreRebuildRefoldsTheCoreCheckpoint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	holdSession(t, root, "S1", 3)()
	coreState := func() string {
		db, err := sql.Open("sqlite", home.New(root).DB())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var s string
		if err := db.QueryRow(`SELECT state FROM checkpoints WHERE key = 'core/surface'`).Scan(&s); err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return s
	}

	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--verify"); r.status != output.Failed || !strings.Contains(r.stderr, "S1") {
		t.Fatalf("verify without a checkpoint: %+v", r)
	}
	if coreState() != "" {
		t.Fatal("verify wrote a checkpoint")
	}
	r := adminRun(t, "", "--home", root, "store", "rebuild", "--json")
	var doc rebuildDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &doc) != nil || doc.Sessions != 1 || len(doc.Differences) != 1 || len(doc.Conflicts) != 0 {
		t.Fatalf("rebuild: %+v", r)
	}
	if traceLine(t, r.stderr) != writeTrace {
		t.Errorf("rebuild trace = %q, want %s", traceLine(t, r.stderr), writeTrace)
	}
	good := coreState()
	if good == "" {
		t.Fatal("rebuild wrote no core checkpoint")
	}
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--verify"); r.status != output.OK || r.stdout != "ok: 1 session(s) verified\n" {
		t.Fatalf("verify after rebuild: %+v", r)
	}

	db, err := sql.Open("sqlite", home.New(root).DB())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE checkpoints SET state = '{}' WHERE key = 'core/surface'`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--session", "S1", "--verify", "--json"); r.status != output.Failed || !strings.Contains(r.stdout, `"store/damaged"`) {
		t.Fatalf("verify of a tampered checkpoint: %+v", r)
	}
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--session", "S1"); r.status != output.OK || r.stdout != "rebuilt 1 session(s), 1 derived row(s) replaced\n" {
		t.Fatalf("rebuild of one session: %+v", r)
	}
	if coreState() != good {
		t.Error("the rebuilt checkpoint differs from the first refold")
	}
	if r := adminRun(t, "", "--home", root, "store", "rebuild", "--session", "nope"); r.status != output.Invalid || !strings.Contains(r.stderr, "session/not-found") {
		t.Errorf("rebuild of an unknown session: %+v", r)
	}
}
