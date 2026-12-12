//go:build windows

package local_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/internal/mint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestComponentGrantsWithDatabaseProvidedAfterLoad: sandbox.local declares no
// dependency on storage.db, and storage.db waits for session.store, so on a
// host's boot the sandbox loads first. A write root granted once the home
// database is provided goes through the grant journal: the start writes in its
// scratch and the journal holds the grant, rather than every confined start
// being refused sandbox/unavailable for want of a journal.
//
//dsh:test DH-T-SANDBOX-7
func TestComponentGrantsWithDatabaseProvidedAfterLoad(t *testing.T) {
	ctx := context.Background()
	env := []string{reexecEnv + "=1"}
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	local.SetProbeEnv(t, env...)

	root := cordis.New()
	t.Cleanup(root.Dispose)
	// The probe's limit here only bounds a hang: this test is about the grant
	// journal, not about how fast the host starts a stage. The probe starts
	// this binary again under the restricted token, which takes 0.07-0.2 s on
	// an idle host; during a full `go test ./...` the 5 s default ran out, the
	// backend was reported unavailable and Prepare was refused. Prepare now
	// asks again after a probe cut short
	// (TestPrepareAsksAgainAfterAProbeCutShort); this limit keeps the test from
	// needing that second probe to fit in another 5 s.
	f, err := root.Use(local.Component, local.Config{ProbeTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	if _, err := kv.DBKey.Provide(root, db); err != nil {
		t.Fatal(err)
	}
	svc, err := sandbox.ServiceKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}

	journal, err := winacl.Open(ctx, db, winacl.System{})
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(ctx) })
	policy := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Network: true,
		Roots: []mint.Root{{Path: scratch, Source: string(sandbox.SourceScratch)}}})
	marker := filepath.Join(scratch, "marker")
	argv := []string{command(t)[0], markerRole, marker}
	l, err := svc.Prepare(ctx, policy, argv)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	p, err := start(t, l, argv)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := p.Wait(); err != nil || !exists(t, marker) {
		t.Fatalf("the start in its scratch: Wait = %v, marker exists %v; want it to run", err, exists(t, marker))
	}
	rows, err := journal.Rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Path != scratch || rows[0].State != winacl.Applied {
		t.Fatalf("journal = %+v; want the scratch's one applied grant", rows)
	}
}
