//go:build e2e && windows

package e2e

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestS73RemoteScriptRunsTheUnit runs the remote Windows backend's script
// (tjRemoteScript) through the same encoded PowerShell command a Linux
// controller sends over ssh, but on this Windows host: a checkout at another
// commit is refused, and at this commit the unit's go test runs and passes.
func TestS73RemoteScriptRunsTheUnit(t *testing.T) {
	repo, err := psRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	head, err := tjHead()
	if err != nil {
		t.Fatal(err)
	}
	u := tjUnit{pkg: "./internal/cli/output/", run: "^TestStatus"}
	run := func(head string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		c := tjRemoteCommand(ctx, "", tjRemoteScript(repo, head, u, nil))
		c = exec.CommandContext(ctx, "powershell", c.Args[len(c.Args)-4:]...)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := run(strings.Repeat("0", 40)); err == nil || !strings.Contains(out, "is at "+head+", not ") {
		t.Fatalf("a checkout at another commit was not refused: %v\n%s", err, out)
	}
	out, err := run(head)
	if err != nil || !strings.Contains(out, "ok  \t"+tjHarnessModule+"/internal/cli/output\t") {
		t.Fatalf("the unit did not pass through the remote script: %v\n%s", err, out)
	}
}
