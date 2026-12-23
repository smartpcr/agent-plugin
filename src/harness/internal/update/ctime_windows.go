package update

import (
	"os"
	"time"
	//lint:ignore typeassert GetFileInformationByHandleEx(FileBasicInfo) fills a FILE_BASIC_INFO passed as a *byte made with unsafe.Pointer, sized by unsafe.Sizeof
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileBasicInfo is FILE_BASIC_INFO: 100 ns counts since 1601.
type fileBasicInfo struct {
	creation, access, write, change int64
	attributes                      uint32
	_                               uint32
}

// changeTime is f's NTFS change time, which SetFileTime does not touch; zero
// when the file system keeps none.
func changeTime(f *os.File) time.Time {
	var b fileBasicInfo
	err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo, (*byte)(unsafe.Pointer(&b)), uint32(unsafe.Sizeof(b)))
	if err != nil || b.change == 0 {
		return time.Time{}
	}
	ft := windows.Filetime{LowDateTime: uint32(b.change), HighDateTime: uint32(b.change >> 32)}
	return time.Unix(0, ft.Nanoseconds())
}
