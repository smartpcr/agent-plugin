//go:build windows

package retention_test

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"unicode/utf16"
	//lint:ignore typeassert DeviceIoControl(FSCTL_SET_REPARSE_POINT) takes the reparse buffer as a *byte made with unsafe.Pointer
	"unsafe"

	"golang.org/x/sys/windows"
)

// linkDir makes link point at the directory target: a symbolic link when the
// process may create one, else a directory junction (a mount point reparse
// point), which the collector must refuse to walk just the same.
func linkDir(target, link string) error {
	err := os.Symlink(target, link)
	if err == nil || !errors.Is(err, windows.Errno(1314)) { // ERROR_PRIVILEGE_NOT_HELD
		return err
	}
	if err := os.Mkdir(link, 0o700); err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	sub := utf16.Encode([]rune(`\??\` + filepath.Clean(target)))
	print := utf16.Encode([]rune(filepath.Clean(target)))
	dataLen := 8 + (len(sub)+1+len(print)+1)*2
	buf := make([]byte, 8+dataLen)
	le := binary.LittleEndian
	le.PutUint32(buf[0:], 0xA0000003) // IO_REPARSE_TAG_MOUNT_POINT
	le.PutUint16(buf[4:], uint16(dataLen))
	le.PutUint16(buf[10:], uint16(len(sub)*2))
	le.PutUint16(buf[12:], uint16(len(sub)*2+2))
	le.PutUint16(buf[14:], uint16(len(print)*2))
	off := 16
	for _, c := range append(append(sub, 0), append(print, 0)...) {
		le.PutUint16(buf[off:], c)
		off += 2
	}
	var ret uint32
	return windows.DeviceIoControl(h, 0x000900A4, (*byte)(unsafe.Pointer(&buf[0])), uint32(len(buf)), nil, 0, &ret, nil) // FSCTL_SET_REPARSE_POINT
}
