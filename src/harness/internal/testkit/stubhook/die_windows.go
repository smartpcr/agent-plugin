package stubhook

import "golang.org/x/sys/windows"

// die ends this process with STATUS_ACCESS_VIOLATION, the status Windows gives a
// process that crashed; TerminateProcess leaves the killer's own code. Not the
// status of an interrupted process: bash turns that into a plain 130, which a
// script's own exit 130 also is.
func die() {
	_ = windows.TerminateProcess(windows.CurrentProcess(), uint32(windows.STATUS_ACCESS_VIOLATION))
}
