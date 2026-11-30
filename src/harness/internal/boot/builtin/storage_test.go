package builtin

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
)

// mountSpill loads storage.spill on a fresh root, the launch's home provided
// when layout is not nil, and returns the root and the load's error.
func mountSpill(t *testing.T, layout *home.Layout) (*cordis.Context, error) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	if layout != nil {
		if _, err := home.Key.Provide(root, *layout); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(spillStore, SpillConfig{MaxSaveBytes: 1 << 10})
	if err == nil {
		err = f.Wait()
	}
	return root, err
}

// K16: storage.spill provides a local store over the launch's home spill/ under
// spill.Key, with its config applied, and refuses to load without a home.
func TestSpillItemProvidesTheHomeStore(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	root, err := mountSpill(t, &l)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := spill.Key.Lookup(root)
	if !ok {
		t.Fatalf("storage.spill provides no %s", spill.Key.Name())
	}
	_, ref, err := spill.Save(t.Context(), s, "s1", "out.txt", []byte("0123456789"), 2)
	if err != nil || ref == nil {
		t.Fatalf("Save = %+v, %v", ref, err)
	}
	host, ok := s.(interface{ HostPath(string) (string, bool) }).HostPath(ref.Path)
	if !ok || !strings.HasPrefix(host, l.Spill()) {
		t.Fatalf("the store saves %s at %q, want under %s", ref.Path, host, l.Spill())
	}
	if _, _, err := spill.Save(t.Context(), s, "s1", "big.txt", make([]byte, 2<<10), 1); err == nil {
		t.Fatal("a file over the configured MaxSaveBytes was saved")
	}

	if _, err := mountSpill(t, nil); err == nil || !strings.Contains(err.Error(), home.Key.Name()) {
		t.Fatalf("storage.spill without a home = %v, want an error naming %s", err, home.Key.Name())
	}
}
