package conversation

import "github.com/smartpcr/agent-plugin/src/harness/internal/agent"

// SetReleaseHook runs f between Release's idle check and the disposal, until
// the test ends.
func SetReleaseHook(t interface{ Cleanup(func()) }, f func(agent.Agent)) {
	releaseHook = f
	t.Cleanup(func() { releaseHook = nil })
}
