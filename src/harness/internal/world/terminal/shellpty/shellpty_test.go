package shellpty_test

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

func TestUnknownDialectRefused(t *testing.T) {
	if _, err := shellpty.New(shellpty.Config{Dialect: "fish"}); err == nil {
		t.Fatal("an unknown dialect was accepted")
	}
}

// A real shell in a PTY behind the terminal service: bash on POSIX prints $TERM,
// pwsh on Windows echoes ready; a second reader attached before the command sees
// the same output, a resize reaches the screen, and Close ends the shell.
func TestShellSession(t *testing.T) {
	dialect, cmd, want := shellpty.Bash, "echo \"term=$TERM\"\r", "term="+shellpty.TermType
	if runtime.GOOS == "windows" {
		dialect, cmd, want = shellpty.Pwsh, "'re' + 'ady'\r", "ready"
	}
	env := subprocess.Env(os.Environ())
	if _, err := subprocess.Lookup(string(dialect), env); err != nil {
		t.Skipf("no %s on PATH: %v", dialect, err)
	}
	b, err := shellpty.New(shellpty.Config{Dialect: dialect, Env: env, Launch: subprocesstest.Launch})
	if err != nil {
		t.Fatal(err)
	}
	s := terminal.New(map[string]terminal.Backend{"shell": b}, terminal.Options{SendTimeout: 30 * time.Second})
	ctx := context.Background()
	info, err := s.Open(ctx, "shell", terminal.StartRequest{Owner: "run-1", Size: proc.Size{Cols: 100, Rows: 30}})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	viewer, err := s.Attach("run-1", info.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Send(ctx, "run-1", info.ID, terminal.SendRequest{Input: []byte(cmd), Idle: 10 * time.Second})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if r.Ready != terminal.Prompt || !strings.Contains(r.Text, want) {
		t.Fatalf("Send = %s %q; want the prompt after %q", r.Ready, r.Text, want)
	}
	var seen strings.Builder
	for seen.Len() == 0 || !strings.Contains(seen.String(), want) {
		select {
		case ev, ok := <-viewer.C:
			if !ok {
				t.Fatalf("the viewer was dropped; saw %q", seen.String())
			}
			seen.Write(ev.Bytes)
			viewer.Ack(len(ev.Bytes))
		case <-time.After(10 * time.Second):
			t.Fatalf("the second reader never saw %q; saw %q", want, seen.String())
		}
	}

	if err := s.Resize("run-1", info.ID, proc.Size{Cols: 90, Rows: 25}); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if got := s.List("run-1"); len(got) != 1 || got[0].Size != (proc.Size{Cols: 90, Rows: 25}) {
		t.Errorf("List after resize = %+v", got)
	}
	if err := s.Close(ctx, "run-1", info.ID); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := s.List("run-1"); len(got) != 0 {
		t.Errorf("closed session still listed: %v", got)
	}
}
