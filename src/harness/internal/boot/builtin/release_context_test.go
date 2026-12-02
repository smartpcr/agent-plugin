package builtin_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
)

// DH-T-CONTEXT-7 (25.1) and 25.3: a release dsh whose layer adds
// context.clock and compact.basic to the standard preset mounts both beside
// context.instructions (they inject its request pipeline), and the step's
// request carries the clock's reading. No zone is configured or sent by the
// carrier, so the reading says the zone is unknown rather than using the
// host's; the terminal location is not added.
func TestReleaseClockAndCompactionMountInThePreset(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "no instructions here\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	layer := replayLayer(t, root, replayScenario(t, root), req)
	text, err := os.ReadFile(layer)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, layer, string(text)+fmt.Sprintf("      %s: {}\n      %s: {}\n", builtin.ClockName, builtin.CompactName))
	code, out := headlessRun(t, workdir, layer, releaseHome(root), "hello")
	if code != 0 || strings.Contains(out, "agentpreset/") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r := readRequest(t, req)
	if !strings.Contains(r, "The current time is") || !strings.Contains(r, "time zone is unknown") {
		t.Fatalf("the request lacks the clock's reading:\n%s", r)
	}
	if strings.Contains(r, "tmux") {
		t.Fatalf("the request carries a terminal location:\n%s", r)
	}
}
