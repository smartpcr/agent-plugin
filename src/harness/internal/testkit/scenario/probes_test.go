package scenario

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
)

// TestMountProbesWritesTheBundleAndTheControlDir: a home readied by MountProbes
// holds probe.Bundle beside the user layer and an empty control directory.
func TestMountProbesWritesTheBundleAndTheControlDir(t *testing.T) {
	home := t.TempDir()
	if err := MountProbes(home); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(filepath.Dir(profile.UserLayerPath(home)), probe.BundleFile))
	if err != nil || string(got) != probe.Bundle {
		t.Fatalf("bundle = %q, %v; want probe.Bundle", got, err)
	}
	if fi, err := os.Stat(filepath.Join(home, ProbeControlDir)); err != nil || !fi.IsDir() {
		t.Fatalf("control dir: %v", err)
	}
}
