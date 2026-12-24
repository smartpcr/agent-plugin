package stubhook

import "golang.org/x/sys/windows"

// die ends this process with STATUS_CONTROL_C_EXIT, the status Windows gives a
// process a console event killed; TerminateProcess leaves the killer's own code.
func die() {
	_ = windows.TerminateProcess(windows.CurrentProcess(), uint32(windows.STATUS_CONTROL_C_EXIT))
}
