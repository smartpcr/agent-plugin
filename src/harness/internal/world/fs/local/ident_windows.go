//go:build windows

package local

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	//lint:ignore typeassert GetFileInformationByHandleEx fills FILE_ID_INFO and FILE_ATTRIBUTE_TAG_INFO passed as a *byte made with unsafe.Pointer, sized by unsafe.Sizeof
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileIDInfo is FILE_ID_INFO.
type fileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

// fileAttributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type fileAttributeTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

// identIn reads the identity of name under root, the handle openRoot gave for
// the write root: the immediate parent filepath.Dir(name), opened through
// root (so it cannot leave it), and the target filepath.Base(name), opened
// relative to that parent for FILE_READ_ATTRIBUTES only (no share conflict)
// and without following a reparse point, so a link is identified as itself. A
// missing parent or target is recorded as absent.
func identIn(root *os.Root, name string) (ident, error) {
	var id ident
	pr, err := root.OpenRoot(filepath.Dir(name))
	if errors.Is(err, iofs.ErrNotExist) {
		return id, nil
	}
	if err != nil {
		return id, err
	}
	defer pr.Close()
	pf, err := pr.Open(".")
	if err != nil {
		if errors.Is(err, iofs.ErrNotExist) {
			return id, nil
		}
		return id, err
	}
	defer pf.Close()
	ph := windows.Handle(pf.Fd())
	if id.parent, err = fileID(ph); err != nil {
		return id, err
	}
	id.parentExists = true

	base := filepath.Base(name)
	if base == "." {
		return id, nil
	}
	h, err := openRelative(ph, base)
	if errors.Is(err, iofs.ErrNotExist) {
		return id, nil
	}
	if err != nil {
		return id, err
	}
	defer windows.CloseHandle(h)
	if id.target, err = fileID(h); err != nil {
		return id, err
	}
	var tag fileAttributeTagInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil {
		return id, err
	}
	id.exists = true
	id.reparse = tag.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
	return id, nil
}

func fileID(h windows.Handle) (objectID, error) {
	var info fileIDInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileIdInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return objectID{}, err
	}
	return objectID{volume: info.VolumeSerialNumber, file: info.FileID}, nil
}

// openRelative opens the single component base under the directory handle dir
// for its attributes only, the reparse point itself rather than its target. A
// missing name is iofs.ErrNotExist; another NT status is its Win32 errno.
func openRelative(dir windows.Handle, base string) (windows.Handle, error) {
	h, err := ntOpenRelative(dir, base)
	if err != nil {
		var st windows.NTStatus
		if errors.As(err, &st) {
			switch st {
			case windows.STATUS_OBJECT_NAME_NOT_FOUND, windows.STATUS_OBJECT_PATH_NOT_FOUND:
				return 0, &os.PathError{Op: "open", Path: base, Err: iofs.ErrNotExist}
			}
			return 0, &os.PathError{Op: "open", Path: base, Err: st.Errno()}
		}
		return 0, err
	}
	return h, nil
}

// ntOpenRelative is openRelative's open with its failure left as the NT status:
// the Win32 errno folds statuses a caller may need apart (beingDeleted).
func ntOpenRelative(dir windows.Handle, base string) (windows.Handle, error) {
	us, err := windows.NewNTUnicodeString(base)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		RootDirectory: dir,
		ObjectName:    us,
		Attributes:    windows.OBJ_CASE_INSENSITIVE,
	}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, &oa, &iosb, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		windows.FILE_OPEN_REPARSE_POINT|windows.FILE_OPEN_FOR_BACKUP_INTENT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return 0, err
	}
	return h, nil
}
