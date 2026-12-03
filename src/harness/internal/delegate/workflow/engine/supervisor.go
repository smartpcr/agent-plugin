package engine

import (
	"context"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Clock is the engine's time: the budget timer and the ladder's waits. Tests
// pass a fake to run in virtual time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Launch is what the supervisor starts: the interpreter on the script file.
type Launch struct {
	Run  workflow.RunID
	Argv []string
	Dir  string
	// Env is the whole environment: the scrubbed base, the script environment
	// and the three workflow variables.
	Env []string
	// Policy is the hosting session's sandbox policy the plan is made under.
	Policy sandbox.Policy
	// MaxStdout bounds the collected standard output.
	MaxStdout int
	// Narrate receives standard error line by line.
	Narrate func(line string)
	// Grace is the engine's wait between its interrupt and its kill; a
	// supervisor's own stop must not force the tree before it.
	Grace time.Duration
}

// Supervisor starts a run's process tree. The production one goes through
// world/subprocess under the session's launch plan; tests pass a fake.
type Supervisor interface {
	Launch(ctx context.Context, l Launch) (Tree, error)
}

// Tree is one started script and every process it started. The engine owns
// its stop: it never relies on the start context to end it.
type Tree interface {
	// Exited is closed when the interpreter has exited by itself or was stopped.
	Exited() <-chan struct{}
	// ExitCode is the interpreter's status, -1 while it runs or when it did not
	// exit by itself.
	ExitCode() int
	// Gone is closed once no process of the tree is left.
	Gone() <-chan struct{}
	// Interrupt is the polite stop: every member is asked to end.
	Interrupt() error
	// Kill stops every member of the tree now.
	Kill() error
	// Survivors describes what is left of the tree; empty once it is gone.
	Survivors() []string
	// Stdout is the collected standard output, its full size and whether it
	// was cut at Launch.MaxStdout.
	Stdout() (data []byte, total int64, truncated bool)
	// Sandbox is the confinement the start was confirmed under.
	Sandbox() workflow.Sandbox
	// Close releases what the supervisor holds for the tree; the engine calls it
	// once, after the stop ladder.
	Close()
}
