//go:build windows

package dirbrowse

import (
	"io/fs"
	"strings"
	"syscall"
)

// hidden is a dot prefix or FILE_ATTRIBUTE_HIDDEN (syscall/types_windows.go). info
// is the resolved target of a link; otherwise the entry's own information is read,
// which for an OS directory comes with the listing and costs no further call.
func hidden(name string, info fs.FileInfo, d fs.DirEntry) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	if info == nil && d != nil {
		var err error
		if info, err = d.Info(); err != nil {
			return false
		}
	}
	if info == nil {
		return false
	}
	a, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && a != nil && a.FileAttributes&syscall.FILE_ATTRIBUTE_HIDDEN != 0
}
