package claudecode_test

import (
	"os"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/clientroute/listing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// The stand-in's settings (testkit/claudestandin/standin), passed through the
// route's Config.Env. None of the names is one the route removes.
const (
	roleEnv    = standin.RoleEnv    // "claude" selects the stand-in
	recordEnv  = standin.RecordEnv  // the directory it records what it saw in
	fixtureEnv = standin.FixtureEnv // the recorded lines it replays
	versionEnv = standin.VersionEnv // its --version line
	modeEnv    = standin.ModeEnv    // "hang": stall after the lines; "call": ask the listing server to run a tool
	stderrEnv  = standin.StderrEnv  // its standard error
	exitEnv    = standin.ExitEnv    // its exit status
)

// TestMain is the test binary and, re-executed, the listing-only MCP server
// (as cmd/dsh serves it) or the stand-in `claude` (EN-4), played by
// testkit/claudestandin/standin.
func TestMain(m *testing.M) {
	if code, ok := listing.ServeIfAsked(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	if standin.Selected() {
		os.Exit(standin.Main())
	}
	subprocesstest.Main(m)
}

// seen is what the stand-in recorded of one run.
type seen = standin.Seen
