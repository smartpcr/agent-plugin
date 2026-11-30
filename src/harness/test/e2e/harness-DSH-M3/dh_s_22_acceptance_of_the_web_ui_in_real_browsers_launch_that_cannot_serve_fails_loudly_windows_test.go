//go:build e2e && windows

package e2e

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// Windows has no SIGTERM to send: the termination signal is closing the console,
// which the Go runtime delivers to dsh as syscall.SIGTERM (CTRL_CLOSE_EVENT). The
// step-2 host is started in a hidden console of its own and closed from a re-exec
// of this test binary, since attaching this process would close it too
// (scenarios/terminate_windows_test.go).

const s54CloseConsoleEnv = "S54_CLOSE_CONSOLE_OF"

var (
	s54Kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	s54FreeConsole      = s54Kernel32.NewProc("FreeConsole")
	s54AttachConsole    = s54Kernel32.NewProc("AttachConsole")
	s54GetConsoleWindow = s54Kernel32.NewProc("GetConsoleWindow")
	s54PostMessage      = windows.NewLazySystemDLL("user32.dll").NewProc("PostMessageW")
)

const (
	s54WMClose            = 0x0010
	s54StatusControlCExit = 0xC000013A
)

func init() {
	if pid := os.Getenv(s54CloseConsoleEnv); pid != "" {
		if err := s54CloseConsoleOf(pid); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
}

func s54CloseConsoleOf(pid string) error {
	n, err := strconv.ParseUint(pid, 10, 32)
	if err != nil {
		return err
	}
	_, _, _ = s54FreeConsole.Call()
	// The close reaches this process too once attached; a notified SIGTERM lets it
	// exit 0 instead of being ended by the event.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGTERM, os.Interrupt)
	if r, _, err := s54AttachConsole.Call(uintptr(n)); r == 0 {
		return fmt.Errorf("attach to the console of %s: %w", pid, err)
	}
	defer s54FreeConsole.Call()
	hwnd, _, _ := s54GetConsoleWindow.Call()
	if hwnd == 0 {
		return fmt.Errorf("process %s has no console window", pid)
	}
	if r, _, err := s54PostMessage.Call(hwnd, s54WMClose, 0, 0); r == 0 {
		return fmt.Errorf("close the console of %s: %w", pid, err)
	}
	return nil
}

func s54Start(bin string, args ...string) (*s54Proc, error) {
	p := &s54Proc{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	p.cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	return p, nil
}

func s54Terminate(p *s54Proc) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	closer := exec.Command(self)
	closer.Env = append(os.Environ(), s54CloseConsoleEnv+"="+strconv.Itoa(p.cmd.Process.Pid))
	if out, err := closer.CombinedOutput(); err != nil {
		// STATUS_CONTROL_C_EXIT: the closer was ended by the very close it posted.
		var exit *exec.ExitError
		if errors.As(err, &exit) && uint32(exit.ExitCode()) == s54StatusControlCExit {
			return nil
		}
		return fmt.Errorf("closing the console: %v: %s", err, out)
	}
	return nil
}

func s54Windows11() bool { return windows.RtlGetVersion().BuildNumber >= 22000 }

func s54OSVersion() string {
	v := windows.RtlGetVersion()
	return fmt.Sprintf("Windows %d.%d build %d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}
