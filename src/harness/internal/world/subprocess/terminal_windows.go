//go:build windows

package subprocess

import (
	"os/exec"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// attachTerminal has nothing to set on the command: the pseudoconsole is given to
// CreateProcess by the job owner (bindTerminal, createInJob).
func attachTerminal(*exec.Cmd, *proc.PTY) {}

// bindTerminal hands the pseudoconsole to the job owner, which creates the
// program attached to it inside the job in one CreateProcess call.
func bindTerminal(o treeOwner, t *proc.PTY) {
	if j, ok := o.(*jobOwner); ok {
		j.console = t.Console()
	}
}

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
