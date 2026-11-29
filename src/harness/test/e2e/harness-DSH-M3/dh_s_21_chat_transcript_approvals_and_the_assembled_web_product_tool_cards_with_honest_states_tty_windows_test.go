//go:build e2e && windows

package e2e

import (
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf16"
	//lint:ignore typeassert UpdateProcThreadAttribute takes the pseudo console handle as an unsafe.Pointer and STARTUPINFOEX needs its own size; package windows has no typed wrapper for them
	"unsafe"

	"golang.org/x/sys/windows"
)

// tchHostTerminal runs bin with args on a new pseudoconsole (a child of this
// process, so inside the launcher's Job Object), copies what the console
// renders to this process's standard error and returns bin's exit code; 125
// is a failure before bin ran. It is testkit/scenarios' terminal host without
// the interactive input, which this suite does not type.
func tchHostTerminal(bin string, args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "terminal host:", err)
		return 125
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer inW.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	var pc windows.Handle
	// Wide enough that a launch link is never wrapped.
	if err := windows.CreatePseudoConsole(windows.Coord{X: 512, Y: 64}, windows.Handle(inR.Fd()), windows.Handle(outW.Fd()), 0, &pc); err != nil {
		return fail(err)
	}
	_, _ = inR.Close(), outW.Close()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(os.Stderr, outR)
	}()
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(pc)
		return fail(err)
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&pc)), unsafe.Sizeof(pc)); err != nil {
		windows.ClosePseudoConsole(pc)
		return fail(err)
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Null standard handles, so bin's streams are the console's and not this
	// process's redirected pipes.
	si.Flags = windows.STARTF_USESTDHANDLES
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{bin}, args...)))
	if err != nil {
		windows.ClosePseudoConsole(pc)
		return fail(err)
	}
	var block []uint16
	for _, kv := range tchWithoutTerminalHost(os.Environ()) {
		block = append(append(block, utf16.Encode([]rune(kv))...), 0)
	}
	block = append(block, 0)
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &block[0], nil, &si.StartupInfo, &pi); err != nil {
		windows.ClosePseudoConsole(pc)
		return fail(err)
	}
	defer windows.CloseHandle(pi.Process)
	_ = windows.CloseHandle(pi.Thread)
	_, _ = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	var code uint32
	if err := windows.GetExitCodeProcess(pi.Process, &code); err != nil {
		windows.ClosePseudoConsole(pc)
		return fail(err)
	}
	windows.ClosePseudoConsole(pc)
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
	}
	return int(code)
}
