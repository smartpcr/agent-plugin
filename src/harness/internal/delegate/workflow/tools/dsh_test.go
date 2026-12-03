package tools_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// realDsh is the dsh binary built from this checkout and a temp home for it.
func realDsh(t *testing.T) (bin, home string) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the dsh binary")
	}
	return launcher.Build(t, filepath.Join("..", "..", "..", ".."), "./cmd/dsh"), temphome.New(t).Root()
}

// dshScript is a script that calls read_file through the real dsh, keeps its
// endpoint and token in keep, then does the rest.
func dshScript(bin, home, keep string, rest ...string) string {
	return strings.Join(append([]string{"dshbin " + bin, "dshhome " + home,
		`dsh read_file {"path":"a.txt"}`, "keep " + keep}, rest...), "\n")
}

// oldTokenCall runs the real dsh with the token the script kept, after its
// run, and returns its exit status and standard error.
func oldTokenCall(t *testing.T, bin, home, keep string) (int, string) {
	t.Helper()
	b, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	address, token, _ := strings.Cut(string(b), "\n")
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "DSH_") {
			env = append(env, kv)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "tool", "call", "read_file", "--args", `{"path":"late"}`)
	cmd.Env = append(env, "DSH_HOME="+home, tools.EnvEndpoint+"="+address, tools.EnvToken+"="+token)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	err = cmd.Run()
	if _, ok := err.(*exec.ExitError); err != nil && !ok {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), errOut.String()
}

// TC-17 with the real dsh binary on a temp home: a workflow script's
// `dsh tool call` works while its run lives, and the next call with its old
// token is token-rejected once the run finished and once it was stopped.
func TestRealDshTokenRejectedAfterTheRun(t *testing.T) {
	bin, home := realDsh(t)
	t.Run("completed", func(t *testing.T) {
		r := newRig(t, wtools.Config{}, true)
		keep := filepath.Join(t.TempDir(), "token")
		res := r.call(t, context.Background(), dshScript(bin, home, keep))
		if res.IsError || !strings.Contains(res.Text, "contents of a.txt") {
			t.Fatalf("workflow: %s %s", res.Code, res.Text)
		}
		if st, errOut := oldTokenCall(t, bin, home, keep); st != output.Unavailable || !strings.Contains(errOut, "tools/token-rejected") {
			t.Fatalf("old token after completion: exit %d %s", st, errOut)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		r := newRig(t, wtools.Config{}, true)
		keep := filepath.Join(t.TempDir(), "token")
		ctx, cancel := context.WithCancelCause(context.Background())
		go func() {
			deadline := time.Now().Add(time.Minute)
			for time.Now().Before(deadline) {
				if b, err := os.ReadFile(keep); err == nil && strings.Contains(string(b), "\n") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel(errors.New("operator stop"))
		}()
		res := r.call(t, ctx, dshScript(bin, home, keep, "hang"))
		if !res.IsError {
			t.Fatalf("a stopped workflow succeeded: %s", res.Text)
		}
		if st, errOut := oldTokenCall(t, bin, home, keep); st != output.Unavailable || !strings.Contains(errOut, "tools/token-rejected") {
			t.Fatalf("old token after stop: exit %d %s", st, errOut)
		}
	})
}
