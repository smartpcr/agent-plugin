package watch_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
)

// notifiers are the real notifiers: what NewFSNotifier returns here, and the
// per-directory one it returns on Windows, so both are tested on every system.
var notifiers = []struct {
	name string
	make func() (watch.Notifier, error)
}{
	{"NewFSNotifier", watch.NewFSNotifier},
	{"per-directory", watch.NewDirNotifier},
}

// TestFSNotifier: the real notifier refuses a directory that does not exist,
// names the changed path inside an added directory, and closes without hanging
// when nobody reads its events: Close returns and both channels end.
func TestFSNotifier(t *testing.T) {
	for _, c := range notifiers {
		t.Run(c.name, func(t *testing.T) {
			n, err := c.make()
			if err != nil {
				t.Skipf("no change notification here: %v", err)
			}
			// Released by the bounded Close below once it has started; before that, here.
			closing := false
			t.Cleanup(func() {
				if !closing {
					n.Close()
				}
			})
			dir := canon(t, t.TempDir())
			if err := n.Add(filepath.Join(dir, "missing")); err == nil {
				t.Fatal("Add of a missing directory succeeded")
			}
			if err := n.Add(dir); err != nil {
				t.Fatal(err)
			}
			f := filepath.Join(dir, "f")
			write(t, f, "1")
			for got := ""; got != f; {
				select {
				case got = <-n.Events():
					got = filepath.Clean(got)
				case <-time.After(deadline):
					t.Fatalf("no event for %s within %v", f, deadline)
				}
			}
			if err := n.Remove(filepath.Join(dir, "never-added")); err == nil {
				t.Fatal("Remove of a directory never added succeeded")
			}

			// Leave more events unread than the notifier buffers, so its pump is blocked
			// handing one over when Close is called.
			for i := range 300 {
				write(t, filepath.Join(dir, "e"+strconv.Itoa(i)), "x")
			}
			done := make(chan error, 1)
			closing = true
			go func() { done <- n.Close() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Close: %v", err)
				}
			case <-time.After(deadline):
				t.Fatalf("Close blocked for %v with events unread", deadline)
			}
			drain(t, n.Events(), "events")
			drain(t, n.Errors(), "errors")
		})
	}
}

// TestFSNotifierRemoveWhileChanging: a directory whose entries keep changing is
// added and removed again and again, and the notifier stays sound: no error but an
// overflow arrives, and a directory added afterwards still reports its changes.
// fsnotify's own Remove fails this on Windows: a change that completes while the
// Remove runs is read after the directory's handle was closed, and fsnotify closes
// the handle again, which it reports as "CloseHandle: The handle is invalid" when
// the value is still free; when the process has reused it, the second close ends a
// handle it does not own (the Go runtime's own, seen as a fatal
// "runtime.semawakeup" or a world that never stops).
func TestFSNotifierRemoveWhileChanging(t *testing.T) {
	const cycles = 300
	for _, c := range notifiers {
		t.Run(c.name, func(t *testing.T) {
			n, err := c.make()
			if err != nil {
				t.Skipf("no change notification here: %v", err)
			}
			t.Cleanup(func() { _ = n.Close() })
			// The reader ends when Close ends both channels.
			var (
				mu     sync.Mutex
				failed []error
			)
			after := filepath.Join(canon(t, t.TempDir()), "after")
			if err := os.Mkdir(after, 0o700); err != nil {
				t.Fatal(err)
			}
			seen := make(chan struct{}, 1)
			go func() {
				events, errs := n.Events(), n.Errors()
				for events != nil || errs != nil {
					select {
					case p, ok := <-events:
						if !ok {
							events = nil
						} else if filepath.Dir(filepath.Clean(p)) == after {
							select {
							case seen <- struct{}{}:
							default:
							}
						}
					case err, ok := <-errs:
						if !ok {
							errs = nil
						} else if !errors.Is(err, watch.ErrOverflow) {
							mu.Lock()
							failed = append(failed, err)
							mu.Unlock()
						}
					}
				}
			}()

			dir := canon(t, t.TempDir())
			stop, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					_ = os.WriteFile(filepath.Join(dir, "f"+strconv.Itoa(i%8)), []byte(strconv.Itoa(i)), 0o600)
				}
			}()
			t.Cleanup(func() {
				close(stop)
				<-stopped
			})
			for i := range cycles {
				if err := n.Add(dir); err != nil {
					t.Fatalf("cycle %d: Add: %v", i, err)
				}
				if err := n.Remove(dir); err != nil {
					t.Fatalf("cycle %d: Remove: %v", i, err)
				}
			}
			if err := n.Add(after); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(after, "f"), "1")
			select {
			case <-seen:
			case <-time.After(deadline):
				t.Fatalf("no event within %v for a directory added after %d removals", deadline, cycles)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(failed) > 0 {
				t.Fatalf("%d errors over %d removals while the directory changed, first %v", len(failed), cycles, failed[0])
			}
		})
	}
}

// drain reads ch until it is closed, bounded by deadline.
func drain[T any](t *testing.T, ch <-chan T, name string) {
	t.Helper()
	stop := time.After(deadline)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-stop:
			t.Fatalf("%s channel not closed within %v of Close", name, deadline)
		}
	}
}
