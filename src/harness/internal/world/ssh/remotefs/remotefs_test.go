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
// host, and every mutation is refused until remote policy exists.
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

	if _, err := f.Write(ctx, wfs.Ref{Path: "a.txt", Dir: ws}, []byte("x"), wfs.NoGuard, sandbox.Policy{}); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("Write: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "a.txt")); string(b) != "remote a\n" {
		t.Fatalf("a refused write changed the file: %q", b)
	}
}
