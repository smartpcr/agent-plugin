package host_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
)

// TestPurgeRefusesALiveOwner: while any process holds a plugin's ownership
// lock, Purge refuses and the approved copy and state stay; once released,
// Purge removes the whole root, and purging nothing is not an error.
func TestPurgeRefusesALiveOwner(t *testing.T) {
	home := t.TempDir()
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
	lock, err := fsx.TryLock(filepath.Join(root, "state", host.LockFile))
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
