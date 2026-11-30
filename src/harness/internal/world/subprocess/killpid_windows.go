//go:build windows

package subprocess

import (
	"errors"
	"fmt"
	"strconv"

	"golang.org/x/sys/windows"
)

// KillPid hard-kills the process with pid (TerminateProcess: no clean stop),
// for a caller that holds only a recorded pid, not the Process that started it.
// It reports whether a running process was killed; a pid with no running
// process is (false, nil), and any other failure is returned. A non-empty start
// is the recorded start identity (PidStart): a process whose identity differs is
// another that reused the pid and is left running, (false, nil).
func KillPid(pid int, start string) (bool, error) {
	if pid <= 0 {
		return false, fmt.Errorf("subprocess: kill pid %d: not a pid", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("subprocess: kill pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false, fmt.Errorf("subprocess: kill pid %d: %w", pid, err)
	}
	if code != stillActive {
		return false, nil
	}
	if start != "" {
		var created, exited, kernel, user windows.Filetime
		if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err == nil && strconv.FormatInt(created.Nanoseconds(), 10) != start {
			return false, nil
		}
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		if windows.GetExitCodeProcess(h, &code) == nil && code != stillActive {
			return false, nil
		}
		return false, fmt.Errorf("subprocess: kill pid %d: %w", pid, err)
	}
	if _, err := windows.WaitForSingleObject(h, windows.INFINITE); err != nil {
		return true, fmt.Errorf("subprocess: kill pid %d: wait: %w", pid, err)
	}
	return true, nil
}
