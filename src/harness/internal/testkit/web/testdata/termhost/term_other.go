//go:build !linux && !windows

package main

import (
	"fmt"
	"runtime"
)

// hostTerminal has no pseudo-terminal on this OS, so web.Start fails here (it
// never skips); the lane's runners are linux and windows.
func hostTerminal(string, []string) int {
	return fail(fmt.Errorf("no pseudo-terminal implementation on %s", runtime.GOOS))
}
