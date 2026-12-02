//go:build unix

package subprocess_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

const termType = "xterm-256color"

func shellSpec(t *testing.T, script string, args ...string) subprocess.Spec {
	t.Helper()
	env := subprocess.Env{"PATH=" + os.Getenv("PATH"), "TERM=" + termType}
	sh, err := subprocess.Lookup("sh", env)
	if err != nil {
		t.Fatal(err)
	}
	argv := append([]string{sh, "-c", script, "sh"}, args...)
	return subprocess.Spec{Argv: argv, Env: env, Launch: subprocesstest.Launch}
}

// sizeProbe reports its terminal type and size, then the size after the first
// SIGWINCH, and exits.
func sizeProbe(t *testing.T) subprocess.Spec {
	return shellSpec(t, `size() { s=$(stty size); echo "size=${s#* }x${s% *}"; }
trap 'size; exit 0' WINCH
echo "ready"; echo "term=$TERM"; tty; size
while :; do sleep 0.05; done`)
}

func sleeper(t *testing.T) subprocess.Spec {
	return shellSpec(t, `echo ready; sleep 60 & wait`)
}

// markerSpec creates the file path when it runs.
func markerSpec(t *testing.T, path string) subprocess.Spec {
	return shellSpec(t, `: > "$1"`+"\n", path)
}

func checkTerminalType(t *testing.T, out *screenLog) {
	t.Helper()
	out.waitFor(t, "term="+termType, "/dev/pts/")
}

// The program is the leader of its own session with the terminal as its
// controlling terminal, so it is the foreground group, and Interrupt reaches it
// as SIGINT.
//
//dsh:test DH-T-NODEPTY-5
func TestTerminalInterruptReachesTheForegroundGroup(t *testing.T) {
	term := startTerminal(t, shellSpec(t, `trap 'echo got-int; exit 3' INT; echo ready; while :; do sleep 0.05; done`), proc.Size{Cols: 80, Rows: 24})
	out := readAll(term)
	out.waitFor(t, "ready")
	pgid, err := term.ForegroundGroup()
	if err != nil || pgid != term.Pid() {
		t.Fatalf("foreground group = %d, %v; want the program's pid %d", pgid, err, term.Pid())
	}
	if err := term.Signal(subprocess.Interrupt); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, "got-int")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = term.Wait(ctx)
	if code := term.Process().ExitCode(); code != 3 {
		t.Fatalf("exit code after the interrupt = %d; want 3", code)
	}
}
