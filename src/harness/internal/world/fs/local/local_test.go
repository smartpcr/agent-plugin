package local_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/fstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// kinds records which link kinds a test made, for the test log (architecture.md
// "Gate-local services": a Windows lane without the symlink privilege uses
// junctions).
type kinds struct {
	mu   sync.Mutex
	seen map[string]int
}

func (k *kinds) link(t *testing.T) func(target, link string) error {
	return func(target, link string) error {
		kind, err := makeLink(target, link)
		if err == nil {
			k.mu.Lock()
			if k.seen == nil {
				k.seen = map[string]int{}
			}
			k.seen[kind]++
			k.mu.Unlock()
		}
		return err
	}
}

func (k *kinds) log(t *testing.T) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t.Logf("link kinds made: %v", k.seen)
}

//dsh:test DH-T-FS-8, DH-T-FS-9
func TestLocalPassesConformance(t *testing.T) {
	var k kinds
	fstest.Run(t, func(t *testing.T) fstest.Subject {
		return fstest.Subject{FS: local.New(), Symlink: k.link(t)}
	})
	k.log(t)
}

//dsh:test DH-T-FS-13
func TestStaleVersionIsRefusedAndKeepsTheNewerBytes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := sandboxtest.Policy(sandbox.WorkspaceWrite, dir)
	f := filepath.Join(dir, "f")
	a := local.New()
	if _, err := a.Write(ctx, fs.Ref{Path: f}, []byte("v1"), fs.NoGuard, p); err != nil {
		t.Fatal(err)
	}
	rc, in, err := a.Open(ctx, fs.Ref{Path: f})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(rc)
	_ = rc.Close()
	v1 := in.Version

	// Another handle (a second provider, as another process would be) rewrites f.
	b := local.New()
	if _, err := b.Write(ctx, fs.Ref{Path: f}, []byte("v2-other"), fs.ReplaceIfVersion{Version: v1}, p); err != nil {
		t.Fatalf("rewrite to v2: %v", err)
	}

	_, err = a.Write(ctx, fs.Ref{Path: f}, []byte("v3-stale"), fs.ReplaceIfVersion{Version: v1}, p)
	if got := herr.Kind(err); got != fs.CodeStaleVersion {
		t.Fatalf("write with v1 after v2: %v (code %q), want %q", err, got, fs.CodeStaleVersion)
	}
	got, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte("v2-other")) {
		t.Fatalf("file holds %q after the refused write, want v2 bytes", got)
	}

	// An outside rewrite of the same size is still seen.
	if err := os.WriteFile(f, []byte("v2-OTHER"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = a.Write(ctx, fs.Ref{Path: f}, []byte("v4-stale"), fs.ReplaceIfVersion{Version: v1}, p)
	if got := herr.Kind(err); got != fs.CodeStaleVersion {
		t.Fatalf("write with v1 after an outside rewrite: %v (code %q), want %q", err, got, fs.CodeStaleVersion)
	}
}

// TestFenceHoldsThroughASwappedLink swaps R/sub between a real directory and a
// link to the outside directory O while the seam writes R/sub/f: nothing may ever
// land in O, and a refused write is one of the FS-1 allowed codes
// (fs/sandbox-denied, fs/not-found, fs/not-directory), never fs/io or
// fs/permission-denied.
//
//dsh:test DH-T-FS-10
func TestFenceHoldsThroughASwappedLink(t *testing.T) {
	const swaps = 1000
	ctx := context.Background()
	tmp := t.TempDir()
	r := filepath.Join(tmp, "R")
	o := filepath.Join(tmp, "O")
	for _, d := range []string{r, o} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(r, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Probe the link kind once so the log records it and an unsupported lane
	// fails loudly rather than racing nothing.
	probe := filepath.Join(tmp, "probe")
	kind, err := makeLink(o, probe)
	if err != nil {
		t.Fatalf("cannot make a directory link on this lane: %v", err)
	}
	_ = os.Remove(probe)
	t.Logf("swap race uses a %s for R/sub -> O", kind)

	p := sandboxtest.Policy(sandbox.WorkspaceWrite, r)
	seam := local.New()

	// The swapper moves the real R/sub aside and puts a link to O in its place,
	// then removes the link and moves the directory back. It never deletes a
	// tree through a name that may be a link.
	//
	// Windows refuses to rename a directory while a file below it is open, and
	// a write holds R/sub's files open from staging through its two flushes.
	// Where flushing is slow (the windows-latest runner) the writer holds R/sub
	// almost all the time, so a move tried at a random moment nearly always
	// fails: the swapper spent its whole attempt budget failing to move R/sub
	// and the test hung to the package timeout (both CI dumps: the writer in
	// FlushFileBuffers, the swapper in MoveFileEx). After starved failed moves
	// in a row the swapper asks the writer to wait, between two writes, for one
	// move; making and removing the link still race the writes, and so do the
	// moves that succeed on their own.
	const starved = 16
	keep := filepath.Join(r, "sub.keep")
	pause := make(chan chan struct{})
	writing := make(chan struct{})
	var done atomic.Bool
	var swapErrs, linked, assisted int
	var restoreErr error
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // joins the swapper (QG-5)
	// Runs before wg.Wait: a writer that stopped early (t.Fatal) never takes
	// another pause, so the swapper must not wait for it.
	t.Cleanup(func() { close(writing) })
	moveAside := func(failed int) error {
		if failed < starved {
			return os.Rename(sub, keep)
		}
		resume := make(chan struct{})
		defer close(resume)
		select {
		case pause <- resume:
			assisted++
		case <-writing:
		}
		return os.Rename(sub, keep)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer done.Store(true)
		failed := 0
		for attempt := 0; linked < swaps && attempt < 500*swaps; attempt++ {
			if err := moveAside(failed); err != nil {
				swapErrs++
				failed++
				continue
			}
			failed = 0
			if _, err := makeLink(o, sub); err != nil {
				swapErrs++
				if restoreErr = restore(sub, keep); restoreErr != nil {
					return
				}
				continue
			}
			linked++
			// os.Remove removes the link itself, never O's content.
			for j := 0; os.Remove(sub) != nil; j++ {
				if j == 10000 {
					panic("cannot remove the link R/sub")
				}
			}
			if restoreErr = restore(sub, keep); restoreErr != nil {
				return
			}
		}
	}()

	counts := map[string]int{}
	target := fs.Ref{Path: filepath.Join(sub, "f")}
	for i := 0; !done.Load() || i == 0; i++ {
		select {
		case resume := <-pause:
			<-resume // the swapper moves R/sub aside while no write holds it
		default:
		}
		_, err := seam.Write(ctx, target, []byte("x"), fs.NoGuard, p)
		switch code := herr.Kind(err); {
		case err == nil:
			counts["written"]++
		case code == fs.CodeSandboxDenied, code == fs.CodeNotFound, code == fs.CodeNotDirectory:
			// The FS-1 allowed set: a swap caught mid-way may leave R/sub
			// missing or not a directory for an instant (filesystem.md
			// "Windows swap mapping").
			counts[string(code)]++
		default:
			t.Errorf("write %d: %v (code %q), want success or one of %q, %q, %q (never %q or %q)", i, err, code,
				fs.CodeSandboxDenied, fs.CodeNotFound, fs.CodeNotDirectory, fs.CodeIO, fs.CodePermission)
		}
		if leaked(t, o) {
			t.Fatalf("write %d: a file appeared under the outside directory O", i)
		}
	}
	wg.Wait()
	if leaked(t, o) {
		t.Fatal("a file appeared under the outside directory O")
	}
	t.Logf("swaps=%d linked=%d swapErrors=%d assistedMoves=%d writes=%v", swaps, linked, swapErrs, assisted, counts)
	if restoreErr != nil {
		t.Fatalf("the swapper stopped after %d links: %v", linked, restoreErr)
	}
	if linked < swaps {
		t.Fatalf("the swapper made only %d of %d links; the race was not fully exercised", linked, swaps)
	}

	// A write while R/sub is a link to O, with no race, is refused outright.
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if _, err := makeLink(o, sub); err != nil {
		t.Fatal(err)
	}
	_, err = seam.Write(ctx, target, []byte("x"), fs.NoGuard, p)
	if got := herr.Kind(err); got != fs.CodeSandboxDenied {
		t.Fatalf("write through R/sub -> O: %v (code %q), want %q", err, got, fs.CodeSandboxDenied)
	}
	if leaked(t, o) {
		t.Fatal("a file appeared under O")
	}
}

func leaked(t *testing.T, dir string) bool {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	return len(es) > 0
}

// restore moves the directory keep back to dir; if dir was made again meanwhile
// (a write re-created it) or a write still holds a file in keep, keep, a real
// directory, is removed instead. It returns only once keep is gone, retrying
// while a write holds it: the swapper always moves R/sub aside to the same name,
// so a keep left behind would make every later move fail (Windows will not
// rename a directory over another), and the swapper would spin on that rename
// for all of its attempts without making another link. It gives up, with an
// error that fails the test, only after 10000 tries.
func restore(dir, keep string) error {
	var err error
	for range 10000 {
		if err = os.Rename(keep, dir); err == nil {
			return nil
		}
		fi, lerr := os.Lstat(keep)
		switch {
		case errors.Is(lerr, os.ErrNotExist):
			return nil
		case lerr != nil:
			err = lerr
		case !fi.IsDir():
			return fmt.Errorf("%s is a %v, not the directory moved aside", keep, fi.Mode().Type())
		default:
			if err = os.RemoveAll(keep); err == nil {
				return nil
			}
		}
		runtime.Gosched() // let the write holding keep finish
	}
	return fmt.Errorf("cannot move %s back or remove it: %w", keep, err)
}

// TestOpenBoundedWithinNeverReadsOutside: R/sub is a link to the outside
// directory O. A bounded read within R of R/sub/AGENTS.md is refused with
// fs/sandbox-denied at the open, with no reader, while the same read without
// within yields O's bytes; a link that stays inside R is followed.
//
//dsh:test DH-T-CONTEXT-6
func TestOpenBoundedWithinNeverReadsOutside(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	r, o := filepath.Join(tmp, "R"), filepath.Join(tmp, "O")
	for _, d := range []string{filepath.Join(r, "real"), o} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, text := range map[string]string{filepath.Join(o, "AGENTS.md"): "OUTSIDE", filepath.Join(r, "real", "AGENTS.md"): "inside"} {
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{filepath.Join(r, "sub"): o, filepath.Join(r, "in"): filepath.Join(r, "real")} {
		if _, err := makeLink(target, link); err != nil {
			t.Fatalf("cannot make a directory link on this lane: %v", err)
		}
	}
	seam := local.New()
	out := fs.Ref{Path: filepath.Join(r, "sub", "AGENTS.md")}
	rc, _, err := seam.OpenBounded(ctx, out, r, 64)
	if herr.Kind(err) != fs.CodeSandboxDenied || rc != nil {
		t.Fatalf("a link outside the root: reader=%v err=%v, want fs/sandbox-denied", rc != nil, err)
	}
	if rc, _, err := seam.OpenBounded(ctx, fs.Ref{Path: filepath.Join(o, "AGENTS.md")}, r, 64); herr.Kind(err) != fs.CodeSandboxDenied || rc != nil {
		t.Fatalf("a path outside the root: reader=%v err=%v, want fs/sandbox-denied", rc != nil, err)
	}
	if rc, _, err = seam.OpenBounded(ctx, out, "", 64); err != nil {
		t.Fatalf("an unfenced read: %v", err)
	} else if b, _ := io.ReadAll(rc); string(b) != "OUTSIDE" {
		t.Fatalf("an unfenced read yields %q", b)
	}
	rc, in, err := seam.OpenBounded(ctx, fs.Ref{Path: filepath.Join(r, "in", "AGENTS.md")}, r, 64)
	if err != nil {
		t.Fatalf("a link inside the root: %v", err)
	}
	defer rc.Close()
	if b, _ := io.ReadAll(rc); string(b) != "inside" || !in.Version.HasDigest || in.Size != 6 {
		t.Fatalf("a link inside the root: %q %+v", b, in)
	}
}

// TestBoundedReadHoldsThroughASwappedLink: while R/sub is swapped, over and
// over, between a real directory and a link to the outside directory O, every
// bounded read within R of R/sub/AGENTS.md yields R's bytes or fails (refused
// with fs/sandbox-denied, or the name caught mid-swap); O's bytes are never
// returned, the retarget between a Stat and the open that discovery races.
//
//dsh:test DH-T-CONTEXT-6
func TestBoundedReadHoldsThroughASwappedLink(t *testing.T) {
	const swaps = 50
	ctx := context.Background()
	tmp := t.TempDir()
	r, o := filepath.Join(tmp, "R"), filepath.Join(tmp, "O")
	sub := filepath.Join(r, "sub")
	for _, d := range []string{sub, o} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, text := range map[string]string{filepath.Join(o, "AGENTS.md"): "OUTSIDE", filepath.Join(sub, "AGENTS.md"): "inside"} {
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(r, "sub.keep")
	// back renames keep to sub, retrying while a read holds either name and
	// clearing a link or empty directory a failed makeLink left at sub. It
	// yields between tries so the reading goroutine can release the name.
	back := func(sub, keep string) {
		for end := time.Now().Add(30 * time.Second); os.Rename(keep, sub) != nil; runtime.Gosched() {
			if time.Now().After(end) {
				panic("cannot restore R/sub")
			}
			if _, err := os.Lstat(sub); err == nil {
				_ = os.Remove(sub)
			}
		}
	}
	var done atomic.Bool
	var linked int
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer done.Store(true)
		for attempt := 0; linked < swaps && attempt < 500*swaps; attempt++ {
			if os.Rename(sub, keep) != nil {
				continue
			}
			if _, err := makeLink(o, sub); err != nil {
				back(sub, keep)
				continue
			}
			linked++
			for j := 0; os.Remove(sub) != nil; j++ {
				if j == 10000 {
					panic("cannot remove the link R/sub")
				}
			}
			back(sub, keep)
		}
	}()
	seam := local.New()
	ref := fs.Ref{Path: filepath.Join(sub, "AGENTS.md")}
	counts := map[string]int{}
	for i := 0; !done.Load() || i == 0; i++ {
		rc, _, err := seam.OpenBounded(ctx, ref, r, 64)
		switch code := herr.Kind(err); {
		case err == nil:
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			if string(b) != "inside" {
				t.Fatalf("read %d yields %q: bytes from outside the root", i, b)
			}
			counts["read"]++
		case code == fs.CodeSandboxDenied:
			counts["sandbox-denied"]++
		default:
			// A name caught mid-swap: missing, not yet a directory, a link
			// being made, or held by the rename.
			counts[string(code)]++
		}
	}
	wg.Wait()
	t.Logf("swaps=%d linked=%d reads=%v", swaps, linked, counts)
	if linked < swaps {
		t.Fatalf("the swapper made only %d of %d links; the race was not fully exercised", linked, swaps)
	}
}
