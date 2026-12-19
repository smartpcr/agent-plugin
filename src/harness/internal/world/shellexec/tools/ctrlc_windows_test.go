//go:build windows

package tools_test

import "golang.org/x/sys/windows"

// handleCtrlC makes the test host handle Ctrl+C, as a host started by a service
// or WMI does (the Windows lane), whatever it inherited from whoever started the
// test. A shell started without Spec.IgnoreCtrlC then inherits a handled
// Ctrl+C, so TestPersistentTimeoutInterruptsAndKeepsTheShell proves the
// interrupt keeps the shell on any host. Only the host calls it: a launch stage
// (launch.ServeIfAsked) keeps the flag its own start gave it.
func handleCtrlC() {
	r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler").Call(0, 0)
	if r == 0 {
		panic("SetConsoleCtrlHandler(NULL, FALSE): " + err.Error())
	}
}
