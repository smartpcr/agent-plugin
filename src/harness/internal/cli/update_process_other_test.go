//go:build !windows && !linux

package cli

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// procStartHost starts the host on a pseudo-terminal; stop sends SIGTERM to the
// terminal's foreground group, the host's own.
func procStartHost(t *testing.T, exe, home string) *procHost {
	t.Helper()
	return procStartInTerminal(t, exe, home, func(term *subprocess.Terminal) error {
		return term.Signal(subprocess.Terminate)
	})
}
