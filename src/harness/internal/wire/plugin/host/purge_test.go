package host_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
)

func seedPluginRoot(t *testing.T, home string) []string {
	t.Helper()
	root := filepath.Join(home, "plugins", "hello")
	files := []string{filepath.Join(root, "code", "sha", "run"), filepath.Join(root, "state", "data.json")}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// TestPurgeRefusesALiveOwner: while any process holds a plugin's ownership
// lock, Purge refuses and the approved copy and state stay; once released,
// Purge removes the whole root, and purging nothing is not an error.
func TestPurgeRefusesALiveOwner(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "plugins", "hello")
	files := seedPluginRoot(t, home)
	lock, err := fsx.TryLock(host.LockPath(home, "hello"))
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Purge(home, "hello"); !herr.Has(err, plugin.ReasonUnavailable) {
		t.Fatalf("purge under a live owner = %v, want %s", err, plugin.ReasonUnavailable)
	}
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("purge refused yet %s is gone: %v", f, err)
		}
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := host.Purge(home, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("purge left %s: %v", root, err)
	}
	if err := host.Purge(home, "hello"); err != nil {
		t.Fatalf("purging nothing: %v", err)
	}
	if err := host.Purge(home, "../x"); err == nil {
		t.Fatal("purge accepted a path as an id")
	}
}

// TestPurgeKeepsTheLockIdentity: a start that opened the ownership lock before
// a purge and locks it only afterwards must still exclude a start that opens
// the path after the purge. The purge therefore never replaces the lock file:
// the handle opened before it and the path after it name the same file, and
// two owners through them conflict.
func TestPurgeKeepsTheLockIdentity(t *testing.T) {
	home := t.TempDir()
	seedPluginRoot(t, home)
	path := host.LockPath(home, "hello")
	early, err := fsx.TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := early.Unlock(); err != nil {
		t.Fatal(err)
	}
	opened, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if err := host.Purge(home, "hello"); err != nil {
		t.Fatal(err)
	}
	before, err := opened.Stat()
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("purge removed the ownership lock: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("purge replaced the ownership lock: a start paused after open would lock a different file")
	}
	first, err := fsx.TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Unlock()
	if _, err := fsx.TryLock(path); !errors.Is(err, fsx.ErrLocked) {
		t.Fatalf("second owner after a purge = %v, want %v", err, fsx.ErrLocked)
	}
}
