//go:build testhook && windows

package crashtest

import (
	"os"
	//lint:ignore typeassert VirtualAlloc returns the reserved page as a uintptr; reading it needs a pointer made with unsafe.Add
	"unsafe"

	"golang.org/x/sys/windows"
)

// unmapped returns a pointer to a page that is reserved but never committed
// (MEM_RESERVE, PAGE_NOACCESS): no memory backs it, so reading it raises an
// access violation.
func unmapped() (*byte, error) {
	addr, err := windows.VirtualAlloc(0, uintptr(os.Getpagesize()), windows.MEM_RESERVE, windows.PAGE_NOACCESS)
	if err != nil {
		return nil, err
	}
	return (*byte)(unsafe.Add(unsafe.Pointer(nil), addr)), nil
}
