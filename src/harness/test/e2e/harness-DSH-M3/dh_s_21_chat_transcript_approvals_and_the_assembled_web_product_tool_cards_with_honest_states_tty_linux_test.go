//go:build e2e && linux

package e2e

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// tchHostTerminal runs bin with args, its standard error on a new pty and its
// other streams this process's, copies the pty to this process's standard
// error, forwards SIGTERM and SIGINT, and returns bin's exit code (128+n for
// signal n); 125 is a failure before bin ran. bin stays in this process's
// group, so the launcher's tree owns it whole.
func tchHostTerminal(bin string, args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "terminal host:", err)
		return 125
	}
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return fail(err)
	}
	n, err := unix.IoctlGetInt(int(ptm.Fd()), unix.TIOCGPTN)
	if err == nil {
		err = unix.IoctlSetPointerInt(int(ptm.Fd()), unix.TIOCSPTLCK, 0)
	}
	var pts *os.File
	if err == nil {
		pts, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|unix.O_NOCTTY, 0)
	}
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, pts
	cmd.Env = tchWithoutTerminalHost(os.Environ())
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	_ = pts.Close()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		// The read ends with EIO once no process holds the pty.
		_, _ = io.Copy(os.Stderr, ptm)
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	_ = cmd.Wait()
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
	}
	if code := cmd.ProcessState.ExitCode(); code >= 0 {
		return code
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return 125
}
