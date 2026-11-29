//go:build windows

package local_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// The Windows swap classifier on a real NTFS temp dir (E2E-G9-05, E2E-G9-06):
// identities read by the real identIn, sides captured by the real capture and
// classified by the real classify.

const errSharingViolation = syscall.Errno(32)

// swapForJunction moves dir aside and puts a junction to target in its place;
// the junction is removed (never followed) when the test ends.
func swapForJunction(t *testing.T, dir, target string) {
	t.Helper()
	if err := os.Rename(dir, dir+".keep"); err != nil {
		t.Fatalf("move %s aside: %v", dir, err)
	}
	if err := junction(target, dir); err != nil {
		t.Fatalf("junction %s -> %s: %v", dir, target, err)
	}
	t.Cleanup(func() { _ = os.Remove(dir) })
}

func TestIdentInOnNTFS(t *testing.T) {
	w := t.TempDir()
	mkdirs(t, filepath.Join(w, "sub", "deeper"), filepath.Join(w, "alt", "deeper"))
	writeFile(t, filepath.Join(w, "sub", "deeper", "file"), "a")
	writeFile(t, filepath.Join(w, "alt", "deeper", "file"), "b")
	name := filepath.Join("sub", "deeper", "file")

	a, err := local.IdentIn(w, name)
	if err != nil {
		t.Fatal(err)
	}
	b, err := local.IdentIn(w, name)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("two captures of an unchanged path differ: %+v vs %+v", a, b)
	}
	if !a.ParentExists || !a.Exists || a.Reparse {
		t.Fatalf("unchanged file: %+v, want parent and target present, no reparse point", a)
	}

	// The target replaced by another file under the same name: same parent,
	// new target ID.
	f := filepath.Join(w, name)
	if err := os.Rename(f, f+".old"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, f, "a")
	c, err := local.IdentIn(w, name)
	if err != nil {
		t.Fatal(err)
	}
	if c.Parent != a.Parent || c.Target == a.Target {
		t.Fatalf("after replacing the target: %+v, was %+v; want the same parent and a new target ID", c, a)
	}

	// sub swapped for another directory (alt renamed into its place): the
	// parent sub/deeper is now alt's.
	if err := os.Rename(filepath.Join(w, "sub"), filepath.Join(w, "sub.keep")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(w, "alt"), filepath.Join(w, "sub")); err != nil {
		t.Fatal(err)
	}
	d, err := local.IdentIn(w, name)
	if err != nil {
		t.Fatal(err)
	}
	if d.Parent == a.Parent || d.Target == c.Target {
		t.Fatalf("after the swap: %+v, was %+v; want different IDs", d, c)
	}
	// A junction is read as itself, a reparse point, never followed; a name
	// through it is refused by os.Root.
	if err := junction(filepath.Join(w, "sub.keep"), filepath.Join(w, "j")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(w, "j")) })
	j, err := local.IdentIn(w, "j")
	if err != nil {
		t.Fatal(err)
	}
	if !j.Exists || !j.Reparse {
		t.Fatalf("the junction j: %+v, want a present reparse point", j)
	}
	if _, err := local.IdentIn(w, filepath.Join("j", "deeper", "file")); err == nil {
		t.Fatal("identIn followed a junction out of the root handle")
	}

	// A missing target, and a missing parent.
	m, err := local.IdentIn(w, filepath.Join("sub", "deeper", "missing"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.ParentExists || m.Exists || m.Reparse {
		t.Fatalf("missing target: %+v, want parent present and exists=false", m)
	}
	n, err := local.IdentIn(w, filepath.Join("nowhere", "missing"))
	if err != nil {
		t.Fatal(err)
	}
	if n.ParentExists || n.Exists {
		t.Fatalf("missing parent: %+v, want parentExists=false and exists=false", n)
	}
}

// classifyAfter captures roles/paths under pol, runs swap (if any), and
// classifies an injected sharing violation with the real classify.
func classifyAfter(t *testing.T, pol sandbox.Policy, roles []string, paths []string, swap func()) error {
	t.Helper()
	c, err := local.Capture(pol, roles, paths...)
	if err != nil {
		t.Fatal(err)
	}
	if swap != nil {
		swap()
	}
	return c.Classify(&os.PathError{Op: "rename", Path: paths[0], Err: errSharingViolation})
}

func TestClassifyNestedStablePathKeepsCode(t *testing.T) {
	tmp := t.TempDir()
	r := filepath.Join(tmp, "R")
	mkdirs(t, filepath.Join(r, "sub", "deeper"))
	f := filepath.Join(r, "sub", "deeper", "file")
	writeFile(t, f, "x")
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, r)
	err := classifyAfter(t, pol, []string{"target"}, []string{f}, nil)
	wantCode(t, "nested stable path", err, fs.CodeIO)
}

func TestClassifyNestedJunctionSwapIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outside bool
		want    herr.Reason
	}{
		{"junction inside the root", false, fs.CodeNotFound},
		{"junction leaving the root", true, fs.CodeSandboxDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			r, o := filepath.Join(tmp, "R"), filepath.Join(tmp, "O")
			alt := filepath.Join(r, "alt")
			if tc.outside {
				alt = o
			}
			mkdirs(t, filepath.Join(r, "sub", "deeper"), filepath.Join(alt, "deeper"))
			f := filepath.Join(r, "sub", "deeper", "file")
			writeFile(t, f, "x")
			writeFile(t, filepath.Join(alt, "deeper", "file"), "y")
			pol := sandboxtest.Policy(sandbox.WorkspaceWrite, r)
			err := classifyAfter(t, pol, []string{"target"}, []string{f}, func() {
				swapForJunction(t, filepath.Join(r, "sub"), alt)
			})
			wantCode(t, tc.name, err, tc.want)
		})
	}
}

// Write roots W and W/sub: a move of W/sub/file to W/other captures both sides
// under W (the one root holding both), and re-resolution measures under W
// too, so an unswapped move keeps mapErr's code.
func TestClassifyMoveOverlappingRootsStable(t *testing.T) {
	w := filepath.Join(t.TempDir(), "W")
	sub := filepath.Join(w, "sub")
	mkdirs(t, sub)
	src, dst := filepath.Join(sub, "file"), filepath.Join(w, "other")
	writeFile(t, src, "x")
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, w, sub)

	c, err := local.Capture(pol, []string{"source", "destination"}, src, dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range c.Dirs() {
		if !fs.Within(d, w) || !fs.Within(w, d) {
			t.Fatalf("a side was captured under %s, want W (%s)", d, w)
		}
	}
	err = c.Classify(&os.PathError{Op: "rename", Path: src, Err: errSharingViolation})
	wantCode(t, "overlapping-roots move, no swap", err, fs.CodeIO)

	// The same move end to end: the source is held open with no sharing, so
	// every rename is a real ERROR_SHARING_VIOLATION until mutate's budget is
	// spent; nothing was swapped, so the answer is still fs/io.
	p, err := windows.UTF16PtrFromString(src)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = local.New().Move(context.Background(), fs.Ref{Path: src}, fs.Ref{Path: dst}, fs.MoveOptions{}, pol)
	_ = windows.CloseHandle(h)
	wantCode(t, "overlapping-roots move held open", err, fs.CodeIO)
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("the source moved although the rename failed: %v", err)
	}
}

func TestClassifyMoveOverlappingRootsJunctionSwap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outside bool
		want    herr.Reason
	}{
		{"junction inside W", false, fs.CodeNotFound},
		{"junction leaving every root", true, fs.CodeSandboxDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			w, o := filepath.Join(tmp, "W"), filepath.Join(tmp, "O")
			sub, alt := filepath.Join(w, "sub"), filepath.Join(w, "alt")
			if tc.outside {
				alt = o
			}
			mkdirs(t, sub, alt)
			src, dst := filepath.Join(sub, "file"), filepath.Join(w, "other")
			writeFile(t, src, "x")
			writeFile(t, filepath.Join(alt, "file"), "y")
			pol := sandboxtest.Policy(sandbox.WorkspaceWrite, w, sub)
			err := classifyAfter(t, pol, []string{"source", "destination"}, []string{src, dst}, func() {
				swapForJunction(t, sub, alt)
			})
			wantCode(t, tc.name, err, tc.want)
		})
	}
}
