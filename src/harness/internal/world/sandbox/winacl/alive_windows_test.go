//go:build windows

package winacl_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// A preparer that died between its intent row and its grant leaves a row that
// names its pid, and Windows gives a dead process's pid to a later one. That
// pid runs, but as another process: cleanup undoes the row instead of leaving
// it as "being granted" for as long as the newcomer lives. This test's process
// stands for the newcomer: the row names its pid with another start time. The
// same pid with this process's own start time is a live preparer and is left.
//
//dsh:test DH-T-SANDBOX-8
func TestCleanupTellsADeadPreparerFromItsReusedPid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	dir := `C:\work\reused`
	acl := newFake(dir)
	orig := acl.get(dir)
	prep, clean := openJournal(t, openStore(t, path), acl), openJournal(t, openStore(t, path), acl)

	// Cleanup runs inside the grant, while the row is in intent.
	var rep winacl.Report
	acl.onGrant = func(string) (err error) {
		rep, err = clean.Cleanup(bg)
		return err
	}
	if _, err := prep.Apply(bg, []winacl.Root{{Path: dir}}); err != nil {
		t.Fatal(err)
	}
	if len(rep.Undone) != 0 || len(rep.Left) != 1 || !strings.Contains(rep.Left[0], "being granted") {
		t.Fatalf("Cleanup during this process's own grant = %+v; want the row left", rep)
	}
	acl.onGrant = nil
	if rep, err := clean.Cleanup(bg); err != nil || len(rep.Undone) != 1 || acl.get(dir) != orig {
		t.Fatalf("Cleanup after the grant = %+v, %v; %s", rep, err, acl.get(dir))
	}

	winacl.SetHolder(prep, os.Getpid(), "1")
	acl.onGrant = func(string) (err error) {
		rep, err = clean.Cleanup(bg)
		return err
	}
	_, err := prep.Apply(bg, []winacl.Root{{Path: dir}})
	if len(rep.Undone) != 1 || len(rep.Left) != 0 {
		t.Fatalf("Cleanup of a row whose holder's pid runs as another process = %+v; want it undone", rep)
	}
	if err == nil || !strings.Contains(err.Error(), "removed while") {
		t.Fatalf("Apply whose row was cleaned = %v; want it to find the row gone", err)
	}
	if acl.get(dir) != orig || len(rows(t, prep)) != 0 {
		t.Errorf("after the cleanup: %s %q (want %q), journal %+v", dir, acl.get(dir), orig, rows(t, prep))
	}
}
