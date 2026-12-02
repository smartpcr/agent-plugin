package builtin_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/observe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// fs.observe booted from the build catalogue beside the cycle C-3 unit, as the
// core bundle mounts it: with the policy off (the shipped default) a model
// call's read is still recorded and an unread overwrite goes through; the same
// entry reconfigured enabled refuses an overwrite of an unread file.
func TestFSObserveBootsRecordingAndEnforcesWhenEnabled(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	dir := project(t, filepath.Join(base, "P"))
	b := bootCycleC3(t, ctx, filepath.Join(base, "sessions.db"))
	apply := func(enabled bool) {
		t.Helper()
		cfg, _ := json.Marshal(observe.Config{Enabled: enabled})
		es := append(entries(loader.EntryOptions{}), loader.EntryOptions{ID: observe.Name, Name: observe.Name, Config: cfg})
		if err := b.ldr.Apply(es); err != nil {
			t.Fatal(err)
		}
	}
	apply(false)
	obs := get(t, b.root, observe.Key)
	if obs.Enabled() {
		t.Fatal("fs.observe enforces by default")
	}

	h, err := b.svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{Cwd: dir}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	id := h.ID()
	w, err := b.wd.Attach(ctx, h, nil)
	if err != nil {
		t.Fatal(err)
	}
	read, unread := filepath.Join(w.Path, "read.txt"), filepath.Join(w.Path, "unread.txt")
	for _, p := range []string{read, unread} {
		if err := os.WriteFile(p, []byte("v1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	o := get(t, b.root, ops.Key)
	call := ops.Call{Session: id, CallID: "call-1"}
	rc, _, err := o.Open(ctx, call, fs.Ref{Path: read})
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	got, err := obs.Observations(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != 1 {
		t.Fatalf("observations with the policy off = %+v, want the one read", got)
	}
	if _, err := o.Write(ctx, ops.Call{Session: id, CallID: "call-2"}, fs.Ref{Path: unread}, []byte("v2\n"), fs.NoGuard); err != nil {
		t.Fatalf("policy off refused an unread overwrite: %v", err)
	}

	apply(true)
	obs = get(t, b.root, observe.Key)
	if !obs.Enabled() {
		t.Fatal("the enabled config did not reach fs.observe")
	}
	o = get(t, b.root, ops.Key)
	if err := os.WriteFile(unread, []byte("v3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = o.Write(ctx, ops.Call{Session: id, CallID: "call-3"}, fs.Ref{Path: unread}, []byte("v4\n"), fs.NoGuard)
	if herr.Kind(err) != fs.CodeStaleVersion {
		t.Fatalf("overwrite of a file changed since it was written: %v (%s), want %s", err, herr.Kind(err), fs.CodeStaleVersion)
	}
	if _, err := o.Write(ctx, ops.Call{Session: id, CallID: "call-4"}, fs.Ref{Path: read}, []byte("v2\n"), fs.NoGuard); err != nil {
		t.Fatalf("overwrite of a file read while the policy was off: %v", err)
	}
}
