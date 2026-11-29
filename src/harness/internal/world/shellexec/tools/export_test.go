package tools

import (
	"context"

	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
)

// StreamOf and Budget expose stream and budget to the external tests.
var (
	StreamOf = stream
	Budget   = budget
)

// RunBash runs the bash tool's call body on deps outside the pipeline, so a
// test can hand it a call the pipeline never would (no session).
func RunBash(ctx context.Context, deps Deps, in In, run htools.Run) (Result, error) {
	return (&shell{name: BashName, dialect: shellexec.Bash, deps: deps}).run(ctx, in, run)
}

// ResultOf is the result the tool of dialect d builds for outcome o, so a test
// can hand it an owner and a limits report no host would give it.
func ResultOf(d shellexec.Dialect, req shellexec.Request, prog shellexec.Program, pol sandbox.Policy, o shellexec.Outcome, tail int) Result {
	name := map[shellexec.Dialect]string{shellexec.Bash: BashName, shellexec.Pwsh: PwshName}[d]
	return (&shell{name: name, dialect: d}).result(req, prog, pol, o, tail)
}
