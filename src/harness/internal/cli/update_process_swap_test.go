//go:build !windows

package cli

import "testing"

// Scenario "Running host keeps its image (off Windows, P-27)": `dsh update
// --yes` from the copy a running host was started from swaps the file; the
// host still reports N with RestartPending, and once restarted reports N+1.
func TestARunningHostKeepsItsImageUntilRestarted(t *testing.T) {
	procSwapKeepsTheImage(t, procBuild(t, procN), procBuild(t, procNext), procStartHost)
}
