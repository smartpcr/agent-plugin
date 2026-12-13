//go:build windows

package subprocess

import (
	"os/exec"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// termEnd is the terminal's end a child gets: the pseudoconsole handle placed in
// its process attribute list.
type termEnd = windows.Handle

// terminalEnd takes the PTY's pseudoconsole. A PTY that was closed or hung up has
// none (zero), and the start is refused before anything is created: a zero
// console would otherwise start the program without a terminal.
func terminalEnd(t *proc.PTY) (termEnd, error) {
	h := t.Console()
	if h == 0 {
		return 0, herr.Wrap(ReasonTerminal, herr.New(proc.ReasonClosed, "the terminal's pseudoconsole is closed"), "start in a terminal")
	}
	return h, nil
}

// attachTerminal has nothing to set on the command: the pseudoconsole is given to
// CreateProcess by the job owner (bindTerminal, createInJob).
func attachTerminal(*exec.Cmd, termEnd) {}

// bindTerminal hands the pseudoconsole to the job owner, which creates the
// program attached to it inside the job in one CreateProcess call. Any other
// owner could not attach it, so it is refused.
func bindTerminal(o treeOwner, console termEnd) error {
	j, ok := o.(*jobOwner)
	if !ok {
		return herr.Newf(ReasonTerminal, "a terminal program needs a job object owner, not %T", o)
	}
	j.console = console
	return nil
}

// ignoreCtrlC starts the program in a process group of its own, which Windows
// starts with Ctrl+C ignored (Spec.IgnoreCtrlC).
func ignoreCtrlC(cmd *exec.Cmd) { setFlags(cmd, windows.CREATE_NEW_PROCESS_GROUP) }

// signalTerminal sends the Ctrl-C byte for an interrupt; the console turns it
// into CTRL_C_EVENT for every program attached to it. Windows has no terminate or
// hang-up to send through a console.
func signalTerminal(t *Terminal, sig TermSignal) error {
	if sig != Interrupt {
		return herr.Wrap(ReasonTerminal, herr.New(proc.ReasonUnsupported, "only an interrupt reaches a Windows console program"), "signal the terminal")
	}
	_, err := t.pty.Write([]byte{0x03})
	return err
}
