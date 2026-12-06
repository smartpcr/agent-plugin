//go:build windows

package search

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
	//lint:ignore typeassert NtCreateFile needs unsafe.Sizeof(OBJECT_ATTRIBUTES), and GetFileInformationByHandleEx (FileAttributeTagInfo, FileIdBothDirectoryInfo) takes a raw buffer pointer whose FILE_ID_BOTH_DIR_INFO records are read with unsafe.Pointer/unsafe.Slice
	"unsafe"

	"golang.org/x/sys/windows"
)

// DirSource is a Source over a directory of the local filesystem: no name, ".."
// or symbolic link reaches outside it.
//
// On Windows os.Root opens every component of a name from the root, one
// NtCreateFile and CloseHandle each, which made the open of each file the cost of
// a search. DirSource keeps a bounded cache of open directory handles and opens
// only the final component of a plain name relative to its cached parent, never
// following a reparse point: a name with any reparse point on it goes to
// os.Root's own Open.
//
// Confinement is therefore checked when a directory handle is opened, not on
// every use as os.Root does. A cached handle follows its directory, so if another
// process moves a directory out of the root while its handle is cached, later
// names under it are read from the moved directory instead of failing as
// not-found. A handle is held until it is evicted from the cache, until the
// search ends or is cancelled (releaseHandles), or until Close. Search only reads,
// and reads are not fenced, so this window is accepted in exchange for speed.
type DirSource struct {
	root  *os.Root
	top   *os.File // the root directory; the parent of top-level names
	cache *handleCache
}

// dirCacheSize bounds the directory handles a DirSource holds.
const dirCacheSize = 256

// listBufSize is the size of one directory-listing batch.
const listBufSize = 64 << 10

// OpenDir opens dir as a Source. Close it when done.
func OpenDir(dir string) (*DirSource, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	top, err := r.Open(".")
	if err != nil {
		r.Close()
		return nil, err
	}
	cache := newHandleCache(dirCacheSize, closeHandle)
	cache.setRoot(top.Fd())
	return &DirSource{root: r, top: top, cache: cache}, nil
}

// ReadDir lists name's entries.
func (d *DirSource) ReadDir(name string) ([]fs.DirEntry, error) {
	if !plainName(name) {
		return d.rootReadDir(name)
	}
	h, err := d.acquire(name)
	if errors.Is(err, errReparse) {
		return d.rootReadDir(name)
	}
	if err != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: err}
	}
	defer d.cache.release(h)
	h.list.Lock()
	entries, err := listDir(windows.Handle(h.h))
	h.list.Unlock()
	if errors.Is(err, errNoDirInfo) {
		return d.rootReadDir(name)
	}
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	return entries, nil
}

// Open opens name for reading.
func (d *DirSource) Open(name string) (io.ReadCloser, error) {
	if !plainName(name) || name == "." {
		return d.root.Open(name)
	}
	parent, err := d.acquire(path.Dir(name))
	if errors.Is(err, errReparse) {
		return d.root.Open(name)
	}
	if err != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: err}
	}
	h, err := openAt(windows.Handle(parent.h), path.Base(name), false)
	d.cache.release(parent)
	if errors.Is(err, errReparse) {
		return d.root.Open(name)
	}
	if err != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}

// Close releases the directory.
func (d *DirSource) Close() error {
	d.cache.drop()
	d.top.Close()
	return d.root.Close()
}

// releaseHandles closes the cached directory handles no call is using, so a
// finished or cancelled search holds none open.
func (d *DirSource) releaseHandles() { d.cache.drop() }

func (d *DirSource) rootReadDir(name string) ([]fs.DirEntry, error) {
	f, err := d.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// acquire returns the open handle of directory dir, opening it relative to its
// parent's when it is not cached. Release it when done.
func (d *DirSource) acquire(dir string) (*dirHandle, error) {
	if dir == "." {
		return d.cache.rootHandle(), nil
	}
	if h := d.cache.get(dir); h != nil {
		return h, nil
	}
	parent, err := d.acquire(path.Dir(dir))
	if err != nil {
		return nil, err
	}
	raw, err := openAt(windows.Handle(parent.h), path.Base(dir), true)
	d.cache.release(parent)
	if err != nil {
		return nil, err
	}
	return d.cache.put(dir, uintptr(raw)), nil
}

// plainName reports whether name can take the relative-open path: a clean slash
// path of ordinary components. Anything else (an escape, a stream, a device or
// a component Win32 would rewrite) goes to os.Root.
func plainName(name string) bool {
	if name == "." {
		return true
	}
	if name == "" || strings.ContainsAny(name, `\:`) || path.Clean(name) != name || path.IsAbs(name) {
		return false
	}
	for c := range strings.SplitSeq(name, "/") {
		if c == "." || c == ".." || strings.HasSuffix(c, ".") || strings.HasSuffix(c, " ") || reservedName(c) {
			return false
		}
	}
	return true
}

// reservedName reports whether c is a DOS device name (CON, NUL, COM1, ...),
// with or without an extension.
func reservedName(c string) bool {
	base, _, _ := strings.Cut(c, ".")
	switch len(base) {
	case 3:
		switch strings.ToUpper(base) {
		case "CON", "PRN", "AUX", "NUL":
			return true
		}
	case 4:
		u := strings.ToUpper(base)
		return (u[:3] == "COM" || u[:3] == "LPT") && u[3] >= '0' && u[3] <= '9'
	}
	return false
}

// errReparse: the name has a reparse point on it, so os.Root must resolve it.
var errReparse = errors.New("reparse point")

// errNoDirInfo: the filesystem does not list by FileIdBothDirectoryInfo.
var errNoDirInfo = errors.New("directory information class not supported")

// openAt opens name, one component, relative to the directory parent, as
// os.Root's Openat does but without following a reparse point: one found is
// closed and reported as errReparse.
//
// A symbolic link to a file is itself a file, so opening it as a directory
// fails as not-a-directory before its reparse point is seen. That failure is
// checked for a reparse point on the name, as os.Root's openat checks ENOTDIR
// for a link, so the name still goes to os.Root, which follows or refuses the
// link; otherwise a root that is a link to a file would fail where os.Root's
// answer is wanted.
func openAt(parent windows.Handle, name string, dir bool) (windows.Handle, error) {
	access := uint32(windows.SYNCHRONIZE | windows.FILE_GENERIC_READ | windows.FILE_READ_ATTRIBUTES)
	options := uint32(windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_FOR_BACKUP_INTENT | windows.FILE_OPEN_REPARSE_POINT)
	if dir {
		access |= windows.FILE_LIST_DIRECTORY
		options |= windows.FILE_DIRECTORY_FILE
	}
	h, err := ntOpenAt(parent, name, access, options)
	if dir && errors.Is(err, windows.STATUS_NOT_A_DIRECTORY) {
		probe, perr := ntOpenAt(parent, name, windows.SYNCHRONIZE|windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_FOR_BACKUP_INTENT|windows.FILE_OPEN_REPARSE_POINT)
		if perr == nil {
			reparse, rerr := isReparsePoint(probe)
			windows.CloseHandle(probe)
			if rerr == nil && reparse {
				return 0, errReparse
			}
		}
	}
	if err != nil {
		if st, ok := err.(windows.NTStatus); ok {
			if st == windows.STATUS_REPARSE_POINT_ENCOUNTERED {
				return 0, errReparse
			}
			return 0, st.Errno()
		}
		return 0, err
	}
	reparse, err := isReparsePoint(h)
	if err != nil || reparse {
		windows.CloseHandle(h)
		if err != nil {
			return 0, err
		}
		return 0, errReparse
	}
	return h, nil
}

// ntOpenAt is NtCreateFile of the one component name relative to parent, never
// creating it.
func ntOpenAt(parent windows.Handle, name string, access, options uint32) (windows.Handle, error) {
	objName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		Length:        uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})),
		RootDirectory: parent,
		ObjectName:    objName,
		Attributes:    windows.OBJ_CASE_INSENSITIVE,
	}
	var h windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, access, &oa, &iosb, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		windows.FILE_OPEN, options, 0, 0)
	return h, err
}

// isReparsePoint reports whether the open file h is a reparse point.
func isReparsePoint(h windows.Handle) (bool, error) {
	var tag fileAttributeTagInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo,
		(*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag))); err != nil {
		return false, err
	}
	return tag.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}

// ioReparseTagAFUnix is IO_REPARSE_TAG_AF_UNIX.
const ioReparseTagAFUnix = 0x80000023

// ioReparseTagDedup is IO_REPARSE_TAG_DEDUP: a deduplicated regular file.
const ioReparseTagDedup = 0x80000013

// fileAttributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type fileAttributeTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

// fileIDBothDirInfo is FILE_ID_BOTH_DIR_INFO.
type fileIDBothDirInfo struct {
	NextEntryOffset uint32
	FileIndex       uint32
	CreationTime    windows.Filetime
	LastAccessTime  windows.Filetime
	LastWriteTime   windows.Filetime
	ChangeTime      windows.Filetime
	EndOfFile       uint64
	AllocationSize  uint64
	FileAttributes  uint32
	FileNameLength  uint32
	EaSize          uint32
	ShortNameLength int8
	ShortName       [12]uint16
	FileID          uint64
	FileName        [1]uint16
}

// listDir lists the directory h from its start, in 64 KiB batches.
func listDir(h windows.Handle) ([]fs.DirEntry, error) {
	// The information class needs an 8-byte aligned buffer; a []byte need not be.
	words := make([]uint64, listBufSize/8)
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), listBufSize)
	var out []fs.DirEntry
	class := uint32(windows.FileIdBothDirectoryRestartInfo)
	for {
		err := windows.GetFileInformationByHandleEx(h, class, &buf[0], uint32(len(buf)))
		class = windows.FileIdBothDirectoryInfo
		switch {
		case err == windows.ERROR_NO_MORE_FILES:
			return out, nil
		case err == windows.ERROR_INVALID_PARAMETER || err == windows.ERROR_NOT_SUPPORTED || err == windows.ERROR_INVALID_FUNCTION:
			return nil, errNoDirInfo
		case err != nil:
			return nil, err
		}
		for off := 0; ; {
			info := (*fileIDBothDirInfo)(unsafe.Pointer(&buf[off]))
			nameBytes := unsafe.Slice(&info.FileName[0], info.FileNameLength/2)
			name := windows.UTF16ToString(nameBytes)
			if name != "." && name != ".." {
				out = append(out, newDirEntry(name, info))
			}
			if info.NextEntryOffset == 0 {
				break
			}
			off += int(info.NextEntryOffset)
		}
	}
}

func closeHandle(h uintptr) { windows.CloseHandle(windows.Handle(h)) }

// dirEntry is one listed entry, typed as os.File.ReadDir types it.
type dirEntry struct{ info *dirInfo }

func newDirEntry(name string, d *fileIDBothDirInfo) dirEntry {
	return dirEntry{&dirInfo{
		name: name, size: int64(d.EndOfFile), attrs: d.FileAttributes,
		// For a reparse point EaSize holds the reparse tag.
		tag: d.EaSize,
		mod: time.Unix(0, d.LastWriteTime.Nanoseconds()),
	}}
}

func (e dirEntry) Name() string               { return e.info.name }
func (e dirEntry) IsDir() bool                { return e.info.IsDir() }
func (e dirEntry) Type() fs.FileMode          { return e.info.Mode().Type() }
func (e dirEntry) Info() (fs.FileInfo, error) { return e.info, nil }
func (e dirEntry) String() string             { return fs.FormatDirEntry(e) }

// dirInfo is the fs.FileInfo of a listed entry.
type dirInfo struct {
	name  string
	size  int64
	attrs uint32
	tag   uint32
	mod   time.Time
}

func (i *dirInfo) Name() string       { return i.name }
func (i *dirInfo) Size() int64        { return i.size }
func (i *dirInfo) ModTime() time.Time { return i.mod }
func (i *dirInfo) IsDir() bool        { return i.Mode().IsDir() }
func (i *dirInfo) Sys() any           { return nil }

// Mode follows os's Windows rules: a name-surrogate reparse point (a symbolic
// link, a junction) is never a directory.
func (i *dirInfo) Mode() fs.FileMode {
	var m fs.FileMode = 0o666
	if i.attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
		m = 0o444
	}
	reparse := i.attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
	if !(reparse && i.tag&0x20000000 != 0) && i.attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		m |= fs.ModeDir | 0o111
	}
	if reparse {
		switch i.tag {
		case windows.IO_REPARSE_TAG_SYMLINK:
			m |= fs.ModeSymlink
		case ioReparseTagAFUnix:
			m |= fs.ModeSocket
		case ioReparseTagDedup:
		default:
			m |= fs.ModeIrregular
		}
	}
	return m
}
