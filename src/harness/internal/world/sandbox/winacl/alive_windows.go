//go:build windows

package winacl

import (
	"strconv"

	"golang.org/x/sys/windows"
)

// stillActive is STILL_ACTIVE, the exit code of a running process.
const stillActive = 259

// processAlive reports whether the process pid that started at start still
// runs. A running process with that pid and another start time is a later one
// the system gave the pid to, so the one asked about is dead. A process that
// cannot be opened for another reason than not existing, or whose start time
// cannot be read, counts as running, and so does any running pid when start is
// empty (a row with no start time): cleanup errs towards leaving a row.
func processAlive(pid int, start string) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return err != windows.ERROR_INVALID_PARAMETER
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	if code != stillActive {
		return false
	}
	if start == "" {
		return true
	}
	now := creation(h)
	return now == "" || now == start
}

// processStart is the start time of the running process pid, "" when it cannot
// be read. With the pid it names one process for good.
func processStart(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	return creation(h)
}

// creation is the creation time of the process behind h as text.
func creation(h windows.Handle) string {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return ""
	}
	return strconv.FormatInt(created.Nanoseconds(), 10)
}
