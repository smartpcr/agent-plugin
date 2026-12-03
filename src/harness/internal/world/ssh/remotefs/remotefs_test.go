package remotefs_test

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

var fake string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakessh")
	if err != nil {
		panic(err)
	}
	if fake, err = fakessh.BuildTo(dir); err != nil {
		_ = os.RemoveAll(dir)
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// The provider answers from the host's tree: Stat, Open and ReadDir see the
// remote workspace, ".." is resolved before the helper, targets are keyed by
// host, and a write under no policy is refused.
func TestReadsComeFromTheHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"a.txt": "remote a\n", "b.txt": "bb", "sub/c.txt": "c"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{}.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	f := remotefs.New(c)

	in, err := f.Stat(ctx, wfs.Ref{Path: "sub/../a.txt", Dir: ws})
	if err != nil {
		t.Fatal(err)
	}
	if !in.Exists || in.Type != wfs.TypeFile || in.Size != 9 || in.Version.Meta == "" || !strings.HasPrefix(string(in.Target.Key), "ssh://scratch/") {
		t.Fatalf("Stat = %+v", in)
	}
	if in, err := f.Stat(ctx, wfs.Ref{Path: "missing", Dir: ws}); err != nil || in.Exists {
		t.Fatalf("Stat of a missing file = %+v, %v", in, err)
	}

	rc, opened, err := f.Open(ctx, wfs.Ref{Path: "a.txt", Dir: ws})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(b) != "remote a\n" {
		t.Fatalf("Open read %q, %v", b, err)
	}
	// The Info of Open carries the digest of the bytes it yielded.
	if want := sha256.Sum256(b); !opened.Version.HasDigest || opened.Version.Digest != want || opened.Size != int64(len(b)) || opened.Version.Meta != in.Version.Meta {
		t.Fatalf("Open info %+v, want the digest %x of the bytes read and the unchanged meta", opened, want)
	}
	if _, _, err := f.Open(ctx, wfs.Ref{Path: "sub", Dir: ws}); !herr.Has(err, wfs.CodeNotRegularFile) {
		t.Fatalf("Open of a directory: %v", err)
	}
	if _, _, err := f.Open(ctx, wfs.Ref{Path: "missing", Dir: ws}); !herr.Has(err, wfs.CodeNotFound) {
		t.Fatalf("Open of a missing file: %v", err)
	}

	ents, truncated, err := f.ReadDir(ctx, wfs.Ref{Path: ws}, 2)
	if err != nil || !truncated || len(ents) != 2 || ents[0].Name != "a.txt" {
		t.Fatalf("ReadDir = %+v, %t, %v", ents, truncated, err)
	}
	if _, _, err := f.ReadDir(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, 0); !herr.Has(err, wfs.CodeNotDirectory) {
		t.Fatalf("ReadDir of a file: %v", err)
	}

	if _, err := f.Write(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, []byte("x"), wfs.NoGuard, sandbox.Policy{}); !herr.Has(err, sandbox.CodeUnavailable) {
		t.Fatalf("Write under no policy: %v, want %s", err, sandbox.CodeUnavailable)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "a.txt")); string(b) != "remote a\n" {
		t.Fatalf("a refused write changed the file: %q", b)
	}
}

// Mutations are fenced on the host with the call's policy and confined by the
// helper to its workspace: read-only refuses, a policy whose root lies outside
// the workspace passes the host's fence but the helper refuses, and inside the
// workspace write, guards, move and delete change the host's tree.
func TestMutationsAreFencedAndConfined(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws, outside := t.TempDir(), t.TempDir()
	for p, body := range map[string]string{filepath.Join(ws, "a.txt"): "a", filepath.Join(outside, "o.txt"): "o"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{}.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	f := remotefs.New(c)
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	if _, err := f.Write(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, []byte("x"), wfs.NoGuard, sandboxtest.Policy(sandbox.ReadOnly)); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("Write under read-only: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	wide := sandboxtest.Policy(sandbox.WorkspaceWrite, ws, outside)
	if _, err := f.Write(ctx, wfs.Ref{Path: filepath.Join(outside, "o.txt")}, []byte("x"), wfs.NoGuard, wide); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("Write outside the helper's workspace: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	if _, err := f.Move(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, wfs.Ref{Path: filepath.Join(outside, "a.txt")}, wfs.MoveOptions{}, wide); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("Move out of the helper's workspace: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	if read(filepath.Join(outside, "o.txt")) != "o" || read(filepath.Join(ws, "a.txt")) != "a" {
		t.Fatal("a refused mutation changed a file")
	}

	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, ws)
	out, err := f.Write(ctx, wfs.Ref{Path: "new/n.txt", Dir: ws}, []byte("new"), wfs.CreateIfAbsent, pol)
	if err != nil || !out.Created || out.Version.Digest != sha256.Sum256([]byte("new")) || read(filepath.Join(ws, "new", "n.txt")) != "new" {
		t.Fatalf("Write of a new file = %+v, %v", out, err)
	}
	if _, err := f.Write(ctx, wfs.Ref{Path: "new/n.txt", Dir: ws}, []byte("x"), wfs.CreateIfAbsent, pol); !herr.Has(err, wfs.CodeAlreadyExists) {
		t.Fatalf("CreateIfAbsent on an existing file: %v", err)
	}
	stale := wfs.ReplaceIfVersion{Version: wfs.Version{Digest: sha256.Sum256([]byte("other")), HasDigest: true}}
	if _, err := f.Write(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, []byte("x"), stale, pol); !herr.Has(err, wfs.CodeStaleVersion) || read(filepath.Join(ws, "a.txt")) != "a" {
		t.Fatalf("Write with a stale version: %v", err)
	}
	rc, in, err := f.Open(ctx, wfs.Ref{Path: "a.txt", Dir: ws})
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if out, err := f.Write(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, []byte("a2"), wfs.ReplaceIfVersion{Version: in.Version}, pol); err != nil || out.Created || read(filepath.Join(ws, "a.txt")) != "a2" {
		t.Fatalf("Write with the read version = %+v, %v", out, err)
	}
	mv, err := f.Move(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, wfs.Ref{Path: "new/n.txt", Dir: ws}, wfs.MoveOptions{}, pol)
	if !herr.Has(err, wfs.CodeAlreadyExists) {
		t.Fatalf("Move onto an existing file without Overwrite = %+v, %v", mv, err)
	}
	if mv, err = f.Move(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, wfs.Ref{Path: "new/n.txt", Dir: ws}, wfs.MoveOptions{Overwrite: true}, pol); err != nil || !mv.Replaced || read(filepath.Join(ws, "new", "n.txt")) != "a2" {
		t.Fatalf("Move with Overwrite = %+v, %v", mv, err)
	}
	if d, err := f.Delete(ctx, wfs.Ref{Path: "new/n.txt", Dir: ws}, wfs.NoGuard, pol); err != nil || !d.Existed {
		t.Fatalf("Delete = %+v, %v", d, err)
	}
	if d, err := f.Delete(ctx, wfs.Ref{Path: "new/n.txt", Dir: ws}, wfs.NoGuard, pol); err != nil || d.Existed {
		t.Fatalf("Delete of a missing file = %+v, %v", d, err)
	}
	if ents, _ := os.ReadDir(filepath.Join(ws, "new")); len(ents) != 0 {
		t.Fatalf("the workspace keeps %v after the delete (a staging file?)", ents)
	}
}
