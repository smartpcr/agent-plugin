package conversation

import "github.com/smartpcr/agent-plugin/src/harness/internal/agent"

// SetReleaseHook runs f at Release's stages ("checked", "sealed") until the
// test ends.
func SetReleaseHook(t interface{ Cleanup(func()) }, f func(stage string, a agent.Agent)) {
	releaseHook = f
	t.Cleanup(func() { releaseHook = nil })
}
