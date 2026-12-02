package scenario

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// Home is an initialized private home while its test runs -- every layout
// directory exists and Ensure and the boot check pass on it as they stand -- and
// it no longer exists once the test ends.
func TestHome(t *testing.T) {
	var root string
	t.Run("use", func(t *testing.T) {
		root = Home(t)
		l := home.New(root)
		for _, dir := range l.Dirs() {
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatalf("layout directory %s: %v", dir, err)
			}
			if !info.IsDir() {
				t.Fatalf("layout path %s is not a directory", dir)
			}
		}
		if err := home.Check(l); err != nil {
			t.Fatalf("the home fails the boot check: %v", err)
		}
		if err := home.Ensure(l); err != nil {
			t.Fatalf("Ensure on the initialized home: %v", err)
		}
	})
	if root == "" {
		t.Fatal("Home returned no root")
	}
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the home %s survives its test (%v)", root, err)
	}
}

// fixedTemp is a testing.TB whose TempDir is dir, as lane_test.go's shortT
// shortens the path a home is made under.
type fixedTemp struct {
	*testing.T
	dir string
}

func (f fixedTemp) TempDir() string { return f.dir }

// Home makes the home under the TempDir of the testing.TB it is given, so a
// wrapper still decides where the home lives.
func TestHomeUsesTheCallersTempDir(t *testing.T) {
	parent := t.TempDir()
	var root string
	t.Run("use", func(t *testing.T) {
		root = Home(fixedTemp{t, parent})
		rel, err := filepath.Rel(parent, root)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			t.Fatalf("the home %s is not under the caller's TempDir %s", root, parent)
		}
	})
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the home %s survives its test (%v)", root, err)
	}
}
