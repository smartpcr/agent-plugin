//go:build unix

package subprocess

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// termEnd is the terminal's end a child gets: the tty it opens as its standard
// streams and controlling terminal.
type termEnd = *os.File

// terminalEnd takes the PTY's child end. A PTY that was closed, or whose child
// end was already handed to a program, has none, and the start is refused before
// anything is created.
func terminalEnd(t *proc.PTY) (termEnd, error) {
	tty := t.Child()
	if tty == nil {
		return nil, herr.Wrap(ReasonTerminal, herr.New(proc.ReasonClosed, "the terminal is closed or already in use"), "start in a terminal")
	}
	return tty, nil
}

// attachTerminal makes the PTY's child end the program's standard streams and
// marks the command for a session whose controlling terminal it is; the owner's
// start keeps the mark (ttyAttr).
func attachTerminal(cmd *exec.Cmd, tty termEnd) {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
}

// ignoreCtrlC is Windows' (Spec.IgnoreCtrlC); a POSIX program gets SIGINT.
func ignoreCtrlC(*exec.Cmd) {}

// bindTerminal has nothing to do on POSIX: the streams carry the terminal.
func bindTerminal(treeOwner, termEnd) error { return nil }

// ttyAttr is the owner's attributes a for cmd. For a terminal program the new
// process group becomes a new session, led by the child, with the terminal on
// descriptor 0 as its controlling terminal. A shell with job control puts each
// job in a process group of its own inside that session, so the leader's group
// alone is not the tree: the process-group owner tracks the session instead
// (sessionOf, signalSession, sessionLeft, sessionMember).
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
