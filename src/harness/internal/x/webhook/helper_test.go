package webhook_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
)

// helperArg marks a run of the test binary as the program of a command rule: a child
// gets none of the harness's own environment.
const helperArg = "webhook-helper"

func executable() (string, error) { return os.Executable() }

// fakeHooks is the x.hooks service reduced to its real runner.
type fakeHooks struct {
	hooks.Service
	run *hooks.Runner
}

func (f fakeHooks) Run(ctx context.Context, c hooks.Command, stdin []byte, o hooks.RunOptions) (hooks.Output, time.Duration) {
	return f.run.Run(ctx, c, stdin, o)
}

// heldHooks is an x.hooks service whose command runs until release is closed and
// then prints say.
type heldHooks struct {
	hooks.Service
	entered, release chan struct{}
	say              string
}

func (h heldHooks) Run(ctx context.Context, _ hooks.Command, _ []byte, _ hooks.RunOptions) (hooks.Output, time.Duration) {
	close(h.entered)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	exit := 0
	return hooks.Output{Exit: &exit, Context: h.say}, 0
}

// TestHelperCommand is the program of a command rule: it prints the say field of
// the delivery's payload, or exits 3 when that asks for it.
func TestHelperCommand(t *testing.T) {
	if flag.Arg(0) != helperArg {
		t.Skip("run by TestCommandRule only")
	}
	var d struct {
		Kind    string `json:"kind"`
		Payload struct {
			Say string `json:"say"`
		} `json:"payload"`
	}
	b, err := io.ReadAll(os.Stdin)
	if err != nil || json.Unmarshal(b, &d) != nil || d.Kind != "github" {
		os.Exit(4)
	}
	if d.Payload.Say == "exit 3" {
		os.Exit(3)
	}
	fmt.Print(d.Payload.Say)
	os.Exit(0)
}
