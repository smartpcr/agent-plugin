package search

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
)

// slowSource is an in-memory Source whose listings take longer the earlier their
// directory sorts, so read-ahead listings finish out of order. Each listing holds
// a fake handle while it runs.
type slowSource struct {
	fsys    fstest.MapFS
	delay   func(dir string) time.Duration
	open    atomic.Int64 // fake handles held
	most    atomic.Int64 // most listings at once
	started atomic.Int64 // listings begun
	mu      sync.Mutex
	order   []string // directories in the order their listing began
	after   func()   // runs as each listing begins
}

func (s *slowSource) ReadDir(name string) ([]fs.DirEntry, error) {
	n := s.open.Add(1)
	defer s.open.Add(-1)
	for m := s.most.Load(); n > m && !s.most.CompareAndSwap(m, n); m = s.most.Load() {
	}
	s.started.Add(1)
	s.mu.Lock()
	s.order = append(s.order, name)
	s.mu.Unlock()
	if s.after != nil {
		s.after()
	}
	if s.delay != nil {
		// Every test that sets delay runs in a clock.Run bubble, so this
		// wait is on virtual time.
		<-time.After(s.delay(name))
	}
	return fs.ReadDir(s.fsys, name)
}

func (s *slowSource) Open(name string) (io.ReadCloser, error) { return s.fsys.Open(name) }

// wideTree is 3 levels of 6 directories, each with two files.
func wideTree() fstest.MapFS {
	m := fstest.MapFS{}
	var add func(dir string, depth int)
	add = func(dir string, depth int) {
		for _, f := range []string{"a.txt", "b.txt"} {
			m[path.Join(dir, f)] = &fstest.MapFile{Data: []byte("x\n")}
		}
		if depth == 3 {
			return
		}
		for i := range 6 {
			add(path.Join(dir, fmt.Sprintf("d%d", i)), depth+1)
		}
	}
	add(".", 0)
	return m
}

func walkPaths(t *testing.T, ctx context.Context, src Source, readAhead int, visit func(string) bool) ([]string, error) {
	t.Helper()
	var sum Summary
	w := &walker{ctx: ctx, src: src, sum: &sum, opt: walkOptions{noIgnore: true, readAhead: readAhead}}
	var got []string
	err := w.walk(".", func(f file) bool {
		got = append(got, f.path)
		return visit == nil || visit(f.path)
	})
	return got, err
}

// TestReadAheadKeepsWalkOrder: with listings finishing out of order, the
// read-ahead walk visits the files in the reference walk's order, and no more
// than readAhead listings run at once.
func TestReadAheadKeepsWalkOrder(t *testing.T) { clock.Run(t, testReadAheadKeepsWalkOrder) }

func testReadAheadKeepsWalkOrder(t *testing.T) {
	fsys := wideTree()
	ref := &slowSource{fsys: fsys}
	want, err := walkPaths(t, context.Background(), ref, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ref.most.Load() != 1 {
		t.Fatalf("reference walk ran %d listings at once", ref.most.Load())
	}
	src := &slowSource{fsys: fsys, delay: func(dir string) time.Duration {
		// d0 slowest, d5 fastest: later siblings finish first.
		if b := path.Base(dir); strings.HasPrefix(b, "d") {
			return time.Duration(6-int(b[1]-'0')) * time.Millisecond
		}
		return 0
	}}
	got, err := walkPaths(t, context.Background(), src, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("read-ahead walk order differs:\n%q\nwant\n%q", got, want)
	}
	if m := src.most.Load(); m < 2 || m > 8 {
		t.Fatalf("%d listings at once, want 2..8", m)
	}
	if src.open.Load() != 0 {
		t.Fatalf("%d fake handles held after the walk", src.open.Load())
	}
}

// TestReadAheadStopsOnCancel: cancelling mid-walk ends the visits at once, no
// listing is consumed afterwards and no fake handle is held when walk returns.
func TestReadAheadStopsOnCancel(t *testing.T) { clock.Run(t, testReadAheadStopsOnCancel) }

func testReadAheadStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &slowSource{fsys: wideTree(), delay: func(string) time.Duration { return time.Millisecond }}
	var cancelled atomic.Bool
	var lateStarts atomic.Int64
	src.after = func() {
		if cancelled.Load() {
			lateStarts.Add(1)
		}
	}
	visits, afterCancel := 0, 0
	_, err := walkPaths(t, ctx, src, 8, func(string) bool {
		if cancelled.Load() {
			afterCancel++
		}
		visits++
		if visits == 20 {
			cancel()
			cancelled.Store(true)
		}
		return true
	})
	var serr *Error
	if !errors.As(err, &serr) || serr.reason != ReasonAborted {
		t.Fatalf("walk returned %v, want an aborted search", err)
	}
	if afterCancel != 0 {
		t.Fatalf("%d files visited after cancel", afterCancel)
	}
	// A listing already past its cancellation check may still begin; the walk
	// starts none once it has seen the cancel, so at most readAhead do.
	if n := lateStarts.Load(); n > 8 {
		t.Fatalf("%d listings began after cancel, more than the 8 in flight", n)
	}
	if n, all := src.started.Load(), int64(1+6+36+216); n >= all {
		t.Fatalf("%d of %d directories listed: the walk did not stop", n, all)
	}
	if src.open.Load() != 0 {
		t.Fatalf("%d fake handles held after the walk returned", src.open.Load())
	}
}

// TestHandleCacheEviction: the cache holds at most its bound, closes the least
// recently used idle handle, defers closing one in use until its release, and
// drop closes every idle one.
func TestHandleCacheEviction(t *testing.T) {
	var closed []uintptr
	c := newHandleCache(2, func(h uintptr) { closed = append(closed, h) })
	a := c.put("a", 1)
	c.release(a)
	b := c.put("b", 2) // held
	if got := c.get("a"); got == nil || got.h != 1 {
		t.Fatal("a not cached")
	} else {
		c.release(got) // a is now the most recent
	}
	d := c.put("c", 3) // evicts b, in use: not closed yet
	if len(closed) != 0 {
		t.Fatalf("closed %v while b was in use", closed)
	}
	if c.get("b") != nil {
		t.Fatal("b still cached after eviction")
	}
	c.release(b)
	if !slices.Equal(closed, []uintptr{2}) {
		t.Fatalf("closed %v, want [2] at b's release", closed)
	}
	if dup := c.put("c", 4); dup != d {
		t.Fatal("second put of c did not return the cached handle")
	} else {
		c.release(dup)
	}
	if !slices.Equal(closed, []uintptr{2, 4}) {
		t.Fatalf("closed %v, want the duplicate 4 closed", closed)
	}
	c.release(d)
	c.drop()
	slices.Sort(closed)
	if !slices.Equal(closed, []uintptr{1, 2, 3, 4}) || c.handles() != 0 {
		t.Fatalf("after drop closed %v, %d open", closed, c.handles())
	}
	c.setRoot(9)
	r := c.rootHandle()
	c.release(r)
	c.drop()
	if len(closed) != 4 {
		t.Fatal("the root handle was closed")
	}
}

// TestReferenceOptionListsSerially: Local{noReadAhead: true} is the reference
// walk the differential tests compare against, so through both Files and Grep it
// runs one listing at once, and the default Local runs several.
func TestReferenceOptionListsSerially(t *testing.T) { clock.Run(t, testReferenceOptionListsSerially) }

func testReferenceOptionListsSerially(t *testing.T) {
	ctx := context.Background()
	slow := func(string) time.Duration { return time.Millisecond }
	for _, c := range []struct {
		name string
		l    Local
		ref  bool
	}{{"reference", Local{noReadAhead: true}, true}, {"default", Local{}, false}} {
		if got := c.l.readAhead(); (got == 0) != c.ref {
			t.Fatalf("%s: readAhead() = %d", c.name, got)
		}
		files := &slowSource{fsys: wideTree(), delay: slow}
		if _, err := c.l.Files(ctx, FilesQuery{From: files, NoIgnore: true}, func(string) bool { return true }); err != nil {
			t.Fatal(err)
		}
		grep := &slowSource{fsys: wideTree(), delay: slow}
		if _, err := c.l.Grep(ctx, GrepQuery{From: grep, Pattern: "x", NoIgnore: true}, func(Match) bool { return true }); err != nil {
			t.Fatal(err)
		}
		for op, s := range map[string]*slowSource{"Files": files, "Grep": grep} {
			if m := s.most.Load(); c.ref && m != 1 || !c.ref && m < 2 {
				t.Errorf("%s %s: %d listings at once", c.name, op, m)
			}
		}
	}
}
