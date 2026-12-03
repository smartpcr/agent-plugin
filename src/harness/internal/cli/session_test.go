package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// holdSession creates session id in the store of root through a store of its own,
// so the admin command meets it as held by another live instance; the returned
// func releases the lease.
func holdSession(t *testing.T, root, id string) func() {
	t.Helper()
	ctx := context.Background()
	// dsh makes the home private on first use; the holder then opens it as is.
	if r := adminRun(t, "", "--home", root, "store", "check"); r.status != output.OK {
		t.Fatalf("store check on a new home: %+v", r)
	}
	s, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	w, err := s.Create(ctx, store.Header{ID: id, CreatedAt: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)}, store.CreateOptions{})
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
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
	root := t.TempDir()
	release := holdSession(t, root, "S1")

	r := adminRun(t, "", "--home", root, "session", "list", "--json")
	var docs []sessionDoc
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &docs) != nil || len(docs) != 1 || docs[0].ID != "S1" || docs[0].Holder == nil {
		t.Fatalf("session list: %+v", r)
	}
	if traceLine(t, r.stderr) != writeTrace {
		t.Errorf("session list trace = %q, want %s", traceLine(t, r.stderr), writeTrace)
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
}
