package shellexec

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// SwapStart replaces the starter for one test and returns the restore; the
// tests that use it do not run in parallel.
func SwapStart(f func(context.Context, subprocess.Spec) (*subprocess.Process, error)) (restore func()) {
	prev := startProcess
	startProcess = f
	return func() { startProcess = prev }
}
