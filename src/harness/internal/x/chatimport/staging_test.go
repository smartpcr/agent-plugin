package chatimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

// logged is what the code under test logged.
type logged struct {
	mu    sync.Mutex
	lines []string
}

func (l *logged) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// want checks that n lines were logged and that none names a path of s or one of
// the other private words, and forgets them.
func (l *logged) want(t *testing.T, s *staging, n int, private ...string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lines) != n {
		t.Errorf("logged %d lines, want %d: %q", len(l.lines), n, l.lines)
	}
	text := strings.Join(l.lines, "\n")
	for _, p := range append(private, s.dir, filepath.Dir(s.dir), ".zip") {
		if strings.Contains(text, p) {
			t.Errorf("the log names %q: %s", p, text)
		}
	}
	l.lines = nil
}

func newTestStaging(t *testing.T) (*staging, *logged) {
	t.Helper()
	log := &logged{}
	return newStaging(temphome.New(t), log.printf), log
}

// files is the names in the staging folder.
func (s *staging) files(t *testing.T) []string {
	t.Helper()
	names := []string{}
	entries, err := os.ReadDir(s.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// left puts a file of a dead host in the staging folder.
func (s *staging) left(t *testing.T, name string) {
	t.Helper()
	if err := home.EnsurePrivateDir(s.dir); err != nil {
		t.Fatal(err)
	}
	f := must(home.CreatePrivateFile(filepath.Join(s.dir, name)))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// holdGuard takes the guard as another host would, until release or the test's end.
func (s *staging) holdGuard(t *testing.T) (release func()) {
	t.Helper()
	guard, err := fsx.TryLock(s.dir + guardSuffix)
	if err != nil {
		t.Fatal(err)
	}
	release = func() { guard.Unlock() }
	t.Cleanup(release)
	return release
}

// A sweep removes the file whose lock is free and leaves the one an import
// holds, which the next import's creation leaves too.
//
//dsh:test DH-T-XINSPECT-13
func TestSweepRemovesOnlyUnlockedFiles(t *testing.T) {
	s, log := newTestStaging(t)
	live := must(s.create(t.Context()))
	name := filepath.Base(live.path)
	for _, path := range []string{s.dir, live.path} {
		if err := home.CheckPrivate(path); err != nil {
			t.Error(err)
		}
	}
	s.left(t, "dead")
	s.sweep(t.Context())
	if got := s.files(t); len(got) != 1 || got[0] != name {
		t.Fatalf("after the sweep the folder holds %q, want only the live %q", got, name)
	}
	s.left(t, "dead")
	next := must(s.create(t.Context()))
	if got := s.files(t); len(got) != 2 || next.path == live.path {
		t.Errorf("after the next creation the folder holds %q, want the two live files", got)
	}
	if !live.discard() || !next.discard() || len(s.files(t)) != 0 {
		t.Errorf("after both cleanups the folder holds %q", s.files(t))
	}
	log.want(t, s, 0)
}

// While another host holds the guard for too long, a sweep gives up with a log
// line and an upload is refused without a file; the cleanup of a file does not
// need the guard.
//
//dsh:test DH-T-XINSPECT-13
func TestGuardHeldElsewhere(t *testing.T) {
	s, log := newTestStaging(t)
	s.guardWait = 20 * time.Millisecond
	live := must(s.create(t.Context()))
	s.left(t, "dead")
	release := s.holdGuard(t)
	s.sweep(t.Context())
	log.want(t, s, 1)
	if f, err := s.create(t.Context()); !errors.Is(err, errGuardHeld) || strings.Contains(err.Error(), s.dir) {
		t.Errorf("create = %v, %v; want %v without a path", f, err, errGuardHeld)
	}
	if !live.discard() {
		t.Error("the cleanup failed while another host held the guard")
	}
	if got := s.files(t); len(got) != 1 || got[0] != "dead" {
		t.Errorf("the folder holds %q, want only the dead file", got)
	}
	release()
	s.sweep(t.Context())
	if got := s.files(t); len(got) != 0 {
		t.Errorf("the next sweep left %q", got)
	}
	log.want(t, s, 0)
}

// An upload whose request ends while it waits for the guard is refused.
func TestCreateEndsWithItsRequest(t *testing.T) {
	s, _ := newTestStaging(t)
	s.holdGuard(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.create(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("create = %v", err)
	}
}

// The file is cut at the limit, which a file of exactly that size does not pass;
// an upload that breaks is told apart from a disk that fails.
//
//dsh:test DH-T-XINSPECT-14
func TestStagedFileIsCutAtTheLimit(t *testing.T) {
	const limit = 1 << 16
	s, _ := newTestStaging(t)
	size := func(f *staged) int64 { return must(os.Stat(f.path)).Size() }
	f := must(s.create(t.Context()))
	defer f.discard()
	if err := f.write(bytes.NewReader(make([]byte, limit)), limit); err != nil || size(f) != limit {
		t.Errorf("a file of the limit: %v, %d bytes stored", err, size(f))
	}
	err := f.write(bytes.NewReader(make([]byte, 2*limit)), limit)
	if reasonOf(err) != ReasonArchiveTooLarge || size(f) != limit {
		t.Errorf("a file over the limit: %v, %d bytes stored", err, size(f))
	}
	broken := errors.New("connection reset")
	err = f.write(iotest.ErrReader(broken), limit)
	if up, ok := errors.AsType[*uploadError](err); !ok || !errors.Is(up, broken) {
		t.Errorf("a broken upload = %v", err)
	}
	gone := &staged{in: s, path: filepath.Join(s.dir, "missing", "file")}
	err = gone.write(bytes.NewReader(nil), limit)
	if _, ok := errors.AsType[*uploadError](err); err == nil || ok || strings.Contains(err.Error(), s.dir) {
		t.Errorf("a disk that fails = %v", err)
	}
	if !f.discard() || len(s.files(t)) != 0 {
		t.Errorf("the folder holds %q after the cleanup", s.files(t))
	}
}

// A file whose removal fails is tried again until the time is over; then it is
// logged once, its lock is free and the next creation sweeps it.
//
//dsh:test DH-T-XINSPECT-13
func TestRemovalThatFails(t *testing.T) {
	s, log := newTestStaging(t)
	tries := 0
	refuse := func(path string) error {
		tries++
		return &os.PathError{Op: "remove", Path: path, Err: errors.New("in use")}
	}
	f := must(s.create(t.Context()))
	s.removeWait = 5 * time.Minute // the third try succeeds, however slow the machine
	s.remove = func(path string) error {
		if tries == 2 {
			return os.Remove(path)
		}
		return refuse(path)
	}
	if !f.discard() || tries != 2 {
		t.Errorf("a removal that succeeds at the third try was given up after %d", tries)
	}
	log.want(t, s, 0)

	s.remove, s.removeWait = refuse, 0
	f = must(s.create(t.Context()))
	if f.discard() {
		t.Error("discard says that a file it could not remove is gone")
	}
	log.want(t, s, 1)
	s.sweep(t.Context())
	log.want(t, s, 1)
	s.remove = os.Remove
	next := must(s.create(t.Context()))
	defer next.discard()
	if got := s.files(t); len(got) != 1 || got[0] != filepath.Base(next.path) {
		t.Errorf("the next creation left %q", got)
	}
}
