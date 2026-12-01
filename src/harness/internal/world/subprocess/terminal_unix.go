//go:build unix

package subprocess

import (
	"os/exec"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// attachTerminal makes the PTY's child end the program's standard streams and
// marks the command for a session whose controlling terminal it is; the owner's
// start keeps the mark (ttyAttr).
func attachTerminal(cmd *exec.Cmd, t *proc.PTY) {
	tty := t.Child()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
}

// bindTerminal has nothing to do on POSIX: the streams carry the terminal.
func bindTerminal(treeOwner, *proc.PTY) {}

// ttyAttr is the owner's attributes a for cmd. For a terminal program the new
// process group becomes a new session (which is also a process group, led by the
// child, so the owner's group signals still reach it) with the terminal on
// descriptor 0 as its controlling terminal.
func ttyAttr(cmd *exec.Cmd, a *syscall.SysProcAttr) *syscall.SysProcAttr {
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setctty {
		return a
	}
	a.Setpgid = false
	a.Setsid = true
	a.Setctty = true
	a.Ctty = 0
	return a
}

func signalTerminal(t *Terminal, sig TermSignal) error {
	var s syscall.Signal
	switch sig {
	case Interrupt:
		s = syscall.SIGINT
	case Terminate:
		s = syscall.SIGTERM
	case Hangup:
		s = syscall.SIGHUP
	default:
		return herr.Newf(ReasonTerminal, "unknown terminal signal %d", sig)
	}
	pgid, err := t.pty.ForegroundGroup()
	if err != nil {
		return herr.Wrap(ReasonTerminal, err, "find the terminal's foreground group")
	}
	if pgid <= 0 {
		return herr.Newf(ReasonTerminal, "the terminal has no foreground group (%d)", pgid)
	}
	return syscall.Kill(-pgid, s)
}
