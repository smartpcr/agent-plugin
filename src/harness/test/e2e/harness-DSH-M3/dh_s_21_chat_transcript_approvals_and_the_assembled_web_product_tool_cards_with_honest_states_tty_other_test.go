//go:build e2e && !linux && !windows

package e2e

import (
	"fmt"
	"os"
	"runtime"
)

// tchHostTerminal has no pseudo-terminal on this OS, so the restart scenario
// fails here (it never skips); the gate's hosts are linux and windows.
func tchHostTerminal(string, []string) int {
	fmt.Fprintln(os.Stderr, "terminal host: no pseudo-terminal implementation on", runtime.GOOS)
	return 125
}
