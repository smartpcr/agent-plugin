//go:build windows

package winacl

import "golang.org/x/sys/windows"

// processAlive reports whether pid still runs. A process that cannot be
// opened for another reason than not existing counts as running, so cleanup
// errs towards leaving a row.
func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return err != windows.ERROR_INVALID_PARAMETER
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == 259 // STILL_ACTIVE
}
