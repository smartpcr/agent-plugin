//go:build unix

package subprocess

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"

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

// sessionOf reports whether the attributes a start the child as a session leader.
func sessionOf(a *syscall.SysProcAttr) bool { return a != nil && a.Setsid }

// sessionProc is a live process of a session and its process group.
type sessionProc struct{ pid, pgid int }

// signalSession sends sig to every live process of the session leader leads, and
// to each process group among them, so a job a shell put in a group of its own
// (a background job, a foreground command that ignores SIGINT) is reached. A
// signal other than SIGKILL is followed by SIGCONT so a stopped job acts on it. A
// process forked while the list was read is caught by the next pass; passes end
// when one finds nothing it had not signalled.
func signalSession(leader int, sig syscall.Signal) error {
	pids, groups := map[int]bool{}, map[int]bool{}
	for range 8 {
		procs, err := sessionProcs(leader)
		if err != nil {
			return err
		}
		fresh := false
		for _, p := range procs {
			if p.pgid > 0 && !groups[p.pgid] {
				groups[p.pgid], fresh = true, true
				_ = syscall.Kill(-p.pgid, sig)
				if sig != syscall.SIGKILL {
					_ = syscall.Kill(-p.pgid, syscall.SIGCONT)
				}
			}
			if !pids[p.pid] {
				pids[p.pid], fresh = true, true
				_ = syscall.Kill(p.pid, sig)
			}
		}
		if !fresh {
			return nil
		}
	}
	return nil
}

// sessionLeft reports whether no live process of the leader's session is left.
// The kernel does not reuse the leader's pid while a member of its session runs.
func sessionLeft(leader int) (bool, error) {
	procs, err := sessionProcs(leader)
	return len(procs) == 0, err
}

// sessionMembers is the live processes of the leader's session, for describe.
func sessionMembers(leader int) []int {
	procs, _ := sessionProcs(leader)
	out := make([]int, 0, len(procs))
	for _, p := range procs {
		out = append(out, p.pid)
	}
	return out
}

// sessionMember reports whether pid runs in the leader's session.
func sessionMember(leader, pid int) bool {
	sid, err := unix.Getsid(pid)
	return err == nil && sid == leader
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
