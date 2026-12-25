package stubhook

import "golang.org/x/sys/windows"

// die ends this process with STATUS_ACCESS_VIOLATION, the status Windows gives a
// process that crashed; TerminateProcess leaves the killer's own code.
func die() { end(windows.STATUS_ACCESS_VIOLATION) }

// interrupt ends this process with the status a console event leaves.
func interrupt() { end(windows.STATUS_CONTROL_C_EXIT) }

func end(s windows.NTStatus) {
	_ = windows.TerminateProcess(windows.CurrentProcess(), uint32(s))
}
