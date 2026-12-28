//go:build unix || windows

package update_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// The change time is the file system's own: setting a file's times does not
// set it, so a rewrite cannot hide behind a restored timestamp.
func TestChangeTimeIsNotTheSettableTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh")
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := errors.Join(os.WriteFile(path, []byte("program"), 0o755), os.Chtimes(path, old, old)); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := update.SystemChangeTime(f); time.Since(got).Abs() > time.Hour {
		t.Fatalf("change time = %v, want about now", got)
	}
}
