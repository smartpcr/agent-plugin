package remotefs_test

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// The helper pins its workspace when it starts: a workspace, or a directory
// above it, swapped for a link to another tree afterwards does not carry the
// confinement along, nor does a helper started after the swap (a reconnect).
// The host's fence resolves the policy root through the link too and lets the
// write pass; the helper refuses it and the other tree is unchanged.
func TestASwappedWorkspaceDoesNotMoveTheConfinement(t *testing.T) {
	for _, swapped := range []string{"workspace", "ancestor", "reconnect"} {
		t.Run(swapped, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			base := t.TempDir()
			ws, other := filepath.Join(base, "a", "ws"), filepath.Join(base, "other", "ws")
			for _, d := range []string{ws, other} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(other, "f.txt"), []byte("other"), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{}.Env(), Lease: 5 * time.Second}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close(ctx)
			f := remotefs.New(c)
			// The helper starts, and pins its workspace, with the first call.
			if _, err := f.Stat(ctx, wfs.Ref{Path: ws}); err != nil {
				t.Fatal(err)
			}

			from, to := ws, other
			if swapped != "workspace" {
				from, to = filepath.Dir(ws), filepath.Dir(other)
			}
			if err := os.Rename(from, from+".was"); err != nil {
				t.Fatal(err)
			}
			if err := linkDir(to, from); err != nil {
				t.Fatal(err)
			}
			if swapped == "reconnect" {
				// A new helper started after the swap resolves the workspace
				// through the link; the connection holds it to the first pin.
				h, _ := c.Hello()
				if p, err := os.FindProcess(h.Pid); err != nil || p.Kill() != nil {
					t.Fatalf("kill the helper %d: %v", h.Pid, err)
				}
				for c.Dials() < 2 && ctx.Err() == nil {
					_, _ = f.Stat(ctx, wfs.Ref{Path: ws})
				}
				if h2, ok := c.Hello(); !ok || h2.Pid == h.Pid || h2.Workspace != "" {
					t.Fatalf("the new helper's hello = %+v, %t; want another instance confining nothing", h2, ok)
				}
			}
			pol := sandboxtest.Policy(sandbox.WorkspaceWrite, ws)
			for name, call := range map[string]func() error{
				"write": func() error {
					_, err := f.Write(ctx, wfs.Ref{Path: filepath.Join(ws, "f.txt")}, []byte("x"), wfs.NoGuard, pol)
					return err
				},
				"create": func() error {
					_, err := f.Write(ctx, wfs.Ref{Path: filepath.Join(ws, "new.txt")}, []byte("x"), wfs.CreateIfAbsent, pol)
					return err
				},
				"delete": func() error {
					_, err := f.Delete(ctx, wfs.Ref{Path: filepath.Join(ws, "f.txt")}, wfs.NoGuard, pol)
					return err
				},
			} {
				if err := call(); !herr.Has(err, wfs.CodeSandboxDenied) {
					t.Errorf("%s through the swapped %s: %v, want %s", name, swapped, err, wfs.CodeSandboxDenied)
				}
			}
			if ents, err := os.ReadDir(other); err != nil || len(ents) != 1 || ents[0].Name() != "f.txt" {
				t.Fatalf("the other tree holds %v (%v), want f.txt alone", ents, err)
			}
			if b, _ := os.ReadFile(filepath.Join(other, "f.txt")); string(b) != "other" {
				t.Fatalf("the other tree's file reads %q", b)
			}
		})
	}
}

// The helper confines a change to the call's own write roots, not its whole
// workspace. A call granted only ws/allowed writes there; once the host has
// checked it, ws/allowed swapped for a link to the ungranted ws/private does
// not let the change through: the helper refuses it and private is unchanged.
func TestAGrantedDirectorySwappedForALinkIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	allowed, private := filepath.Join(ws, "allowed"), filepath.Join(ws, "private")
	for _, d := range []string{allowed, private} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(private, "f.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{}.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	f := remotefs.New(c)
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, allowed)
	if _, err := f.Write(ctx, wfs.Ref{Path: filepath.Join(allowed, "f.txt")}, []byte("granted"), wfs.NoGuard, pol); err != nil {
		t.Fatalf("a write in the granted directory: %v", err)
	}
	if _, err := f.Write(ctx, wfs.Ref{Path: filepath.Join(private, "f.txt")}, []byte("x"), wfs.NoGuard, pol); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a write beside the granted directory: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	// What the host's fence resolved, before the swap.
	root, err := c.Stat(ctx, ssh.StatParams{Path: allowed})
	if err != nil {
		t.Fatal(err)
	}
	target, err := c.Stat(ctx, ssh.StatParams{Path: filepath.Join(allowed, "f.txt")})
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{root.Path}

	if err := os.Rename(allowed, allowed+".was"); err != nil {
		t.Fatal(err)
	}
	if err := linkDir(private, allowed); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"write": func() error {
			_, err := c.Write(ctx, ssh.WriteParams{Path: target.Path, Data: []byte("x"), Roots: roots})
			return err
		},
		"create": func() error {
			_, err := c.Write(ctx, ssh.WriteParams{Path: filepath.Join(root.Path, "new.txt"), Data: []byte("x"), Guard: ssh.Guard{Kind: ssh.GuardAbsent}, Roots: roots})
			return err
		},
		"delete": func() error {
			_, err := c.Delete(ctx, ssh.DeleteParams{Path: target.Path, Roots: roots})
			return err
		},
		"move": func() error {
			_, err := c.Move(ctx, ssh.MoveParams{From: target.Path, To: filepath.Join(root.Path, "g.txt"), Roots: roots})
			return err
		},
	} {
		if err := call(); !herr.Has(err, wfs.CodeSandboxDenied) {
			t.Errorf("%s through the swapped granted directory: %v, want %s", name, err, wfs.CodeSandboxDenied)
		}
	}
	if ents, err := os.ReadDir(private); err != nil || len(ents) != 1 || ents[0].Name() != "f.txt" {
		t.Fatalf("the ungranted directory holds %v (%v), want f.txt alone", ents, err)
	}
	if b, _ := os.ReadFile(filepath.Join(private, "f.txt")); string(b) != "private" {
		t.Fatalf("the ungranted file reads %q", b)
	}
	// Roots outside the workspace are not the helper's to grant.
	if _, err := c.Write(ctx, ssh.WriteParams{Path: filepath.Join(private, "f.txt"), Data: []byte("x"), Roots: []string{filepath.Dir(ws) + string(filepath.Separator) + "elsewhere"}}); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a write under a root outside the workspace: %v, want %s", err, wfs.CodeSandboxDenied)
	}
}

// A granted directory that does not exist yet stays the call's root: the host
// sends the path it would have, and a link created there between the host's
// check and the helper's change is refused, not followed to a sibling. A call
// whose roots are all filtered out is refused, not widened to the workspace.
func TestAMissingGrantedDirectoryCreatedAsALinkIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	granted, private := filepath.Join(ws, "new"), filepath.Join(ws, "private")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "f.txt"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{}.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	f := remotefs.New(c)
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, granted)
	if _, err := f.Write(ctx, wfs.Ref{Path: filepath.Join(private, "f.txt")}, []byte("x"), wfs.NoGuard, pol); !herr.Has(err, wfs.CodeSandboxDenied) {
		t.Fatalf("a write beside the missing granted directory: %v, want %s", err, wfs.CodeSandboxDenied)
	}
	// What the host's fence resolved while the root was missing.
	root, err := c.Stat(ctx, ssh.StatParams{Path: granted})
	if err != nil || root.Exists || root.Path == "" {
		t.Fatalf("stat of the missing root: %+v, %v", root, err)
	}
	roots := []string{root.Path}
	if err := linkDir(private, granted); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root.Path, "f.txt")
	for name, call := range map[string]func() error{
		"write": func() error {
			_, err := c.Write(ctx, ssh.WriteParams{Path: target, Data: []byte("x"), Roots: roots})
			return err
		},
		"create": func() error {
			_, err := c.Write(ctx, ssh.WriteParams{Path: filepath.Join(root.Path, "n.txt"), Data: []byte("x"), Guard: ssh.Guard{Kind: ssh.GuardAbsent}, Roots: roots})
			return err
		},
		"delete": func() error {
			_, err := c.Delete(ctx, ssh.DeleteParams{Path: target, Roots: roots})
			return err
		},
		"move": func() error {
			_, err := c.Move(ctx, ssh.MoveParams{From: target, To: filepath.Join(root.Path, "g.txt"), Roots: roots})
			return err
		},
		"no roots": func() error {
			_, err := c.Write(ctx, ssh.WriteParams{Path: filepath.Join(private, "f.txt"), Data: []byte("x")})
			return err
		},
	} {
		if err := call(); !herr.Has(err, wfs.CodeSandboxDenied) {
			t.Errorf("%s through the linked missing root: %v, want %s", name, err, wfs.CodeSandboxDenied)
		}
	}
	if ents, err := os.ReadDir(private); err != nil || len(ents) != 1 || ents[0].Name() != "f.txt" {
		t.Fatalf("the ungranted directory holds %v (%v), want f.txt alone", ents, err)
	}
	if b, _ := os.ReadFile(filepath.Join(private, "f.txt")); string(b) != "private" {
		t.Fatalf("the ungranted file reads %q", b)
	}
}

// Two helpers of two installs on one account and workspace (two connections,
// two remote processes, production lock arguments: no Config.Locks) apply
// guards atomically with the change: of two racing creates exactly one wins,
// and of two writes judged against the same version exactly one lands; the
// file holds the winner's bytes. Their locks are the account's one default
// (the fake's Locks), never one per install.
func TestGuardsHoldAcrossHelpers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ws := t.TempDir()
	host := fakessh.Options{Root: t.TempDir(), Locks: t.TempDir()}
	var fss [2]*remotefs.FS
	for i, hp := range []string{"/opt/a/bin/dsh", "/opt/b/bin/dsh"} {
		c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: hp, Workspace: ws, Program: fake, Env: host.Env(), Lease: 5 * time.Second}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		fss[i] = remotefs.New(c)
	}
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, ws)
	race := func(p string, g func(i int) wfs.Guard, loser herr.Reason) {
		t.Helper()
		var errs [2]error
		var wg sync.WaitGroup
		for i := range fss {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = fss[i].Write(ctx, wfs.Ref{Path: p}, []byte(strconv.Itoa(i)), g(i), pol)
			}()
		}
		wg.Wait()
		won := -1
		for i, err := range errs {
			switch {
			case err == nil && won < 0:
				won = i
			case err == nil:
				t.Fatalf("%s: both helpers' guarded writes landed", p)
			case !herr.Has(err, loser):
				t.Fatalf("%s: helper %d: %v, want %s", p, i, err, loser)
			}
		}
		if b, _ := os.ReadFile(p); won < 0 || string(b) != strconv.Itoa(won) {
			t.Fatalf("%s holds %q; winner %d", p, b, won)
		}
	}
	for round := range 8 {
		p := filepath.Join(ws, "c"+strconv.Itoa(round))
		race(p, func(int) wfs.Guard { return wfs.CreateIfAbsent }, wfs.CodeAlreadyExists)

		p = filepath.Join(ws, "s"+strconv.Itoa(round))
		if err := os.WriteFile(p, []byte("base"), 0o600); err != nil {
			t.Fatal(err)
		}
		var vs [2]wfs.Version
		for i := range fss {
			rc, in, err := fss[i].Open(ctx, wfs.Ref{Path: p})
			if err != nil {
				t.Fatal(err)
			}
			_ = rc.Close()
			vs[i] = in.Version
		}
		race(p, func(i int) wfs.Guard { return wfs.ReplaceIfVersion{Version: vs[i]} }, wfs.CodeStaleVersion)
	}
}
