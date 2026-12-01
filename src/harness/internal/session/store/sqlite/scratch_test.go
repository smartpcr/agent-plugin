package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// A scratch database lives in a private directory under dir that Close
// removes.
func TestScratchCloseRemovesItsFile(t *testing.T) {
	dir := t.TempDir()
	sc, err := sqlite.OpenScratch(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sc.DB().Exec(`CREATE TABLE t (x INTEGER); INSERT INTO t VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	made, _ := filepath.Glob(filepath.Join(dir, "*", "scratch.db"))
	if len(made) != 1 {
		t.Fatalf("scratch files %v, want one under %s", made, dir)
	}
	if err := sc.Close(); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("Close left %d entries in %s", len(left), dir)
	}
}
