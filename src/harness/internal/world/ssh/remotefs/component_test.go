package remotefs_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

// fs.ssh, mounted over the home database holding the host's install receipt,
// provides the filesystem seam: a session's read through fs/ops comes from the
// host's workspace, as any file tool's would, and a workspace-write call changes
// the host's file while a read-only one is refused. A host never installed
// refuses the mount.
func TestComponentServesTheInstalledHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	remote := t.TempDir()
	body := []byte("#!/bin/sh\necho a helper build\n")
	sum := sha256.Sum256(body)
	// FAKE_SSH_LOCKS stands for the account's default lock directory, which a
	// config naming its own (a guarded run's scratch) must leave untouched.
	account := t.TempDir()
	for k, v := range map[string]string{"FAKE_SSH_ROOT": remote, "FAKE_SSH_DIGEST": hex.EncodeToString(sum[:]), "FAKE_SSH_LOCKS": account} {
		t.Setenv(k, v)
	}
	build := filepath.Join(t.TempDir(), "dsh-linux-amd64")
	if err := os.WriteFile(build, body, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(context.Background())
	rs, err := install.OpenReceipts(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := install.Install(ctx, install.Options{
		Config:   ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Program: fake, Env: fakessh.Options{Root: remote}.Env()},
		Binary:   func(string, string) (string, error) { return build, nil },
		Receipts: rs,
	}); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("on the host\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	if _, err := kv.DBKey.Provide(root, st); err != nil {
		t.Fatal(err)
	}
	if f, err := root.Use(remotefs.Component, remotefs.Config{Host: "never", Program: fake, Workspace: ws}); err == nil && f.Wait() == nil {
		t.Fatal("fs.ssh mounted for a host never installed")
	}
	f, err := root.Use(remotefs.Component, remotefs.Config{Host: "scratch", Program: fake, Workspace: ws, Locks: "/scratch/locks"})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	provider, err := wfs.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	svc := ops.New(root, provider, &sandboxtest.Resolver{Default: sandbox.ReadOnly, Scratch: ws}, ops.Options{})
	call := ops.Call{Session: "s-remote", CallID: "c1"}
	rc, in, err := svc.Open(ctx, call, wfs.Ref{Path: filepath.Join(ws, "notes.txt")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(b) != "on the host\n" || !in.Version.HasDigest || !strings.HasPrefix(string(in.Target.Key), "ssh://scratch/") {
		t.Fatalf("read %q (%v) with info %+v, want the host's file keyed by host", b, err, in)
	}
	if _, err := svc.Write(ctx, ops.Call{Session: "s-remote", CallID: "c2"}, wfs.Ref{Path: filepath.Join(ws, "notes.txt")}, []byte("x"), wfs.NoGuard); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a remote write under read-only: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	if _, err := svc.Write(ctx, ops.Call{Session: "s-remote", CallID: "c3", Mode: sandbox.WorkspaceWrite}, wfs.Ref{Path: filepath.Join(ws, "notes.txt")}, []byte("changed on the host\n"), wfs.NoGuard); err != nil {
		t.Fatalf("a remote write under workspace-write: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "notes.txt")); string(b) != "changed on the host\n" {
		t.Fatalf("the host's file is %q after the write", b)
	}
	// The write's lock lives in the lock directory the config names, so the
	// host's / holds the install and that scratch alone, and the account's
	// default is untouched: removing the scratch removes everything the run made.
	var made []string
	if err := filepath.WalkDir(remote, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel, _ := filepath.Rel(remote, p); !d.IsDir() {
			made = append(made, filepath.ToSlash(rel))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	locks := 0
	for _, m := range made {
		switch {
		case m == "opt/dsh/bin/dsh":
		case strings.HasPrefix(m, "scratch/locks/"):
			locks++
		default:
			t.Errorf("the host holds %s after the write; want only the helper and the named locks", m)
		}
	}
	if locks == 0 {
		t.Errorf("the host holds %v: no lock in the named directory", made)
	}
	if ents, err := os.ReadDir(account); err != nil || len(ents) != 0 {
		t.Errorf("the account's default lock directory holds %v (%v), want nothing", ents, err)
	}
}
