//go:build windows

package local

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// msysDLLs are the runtimes whose programs share one namespace per installation
// (msys2 and Git for Windows, Cygwin). The runtime names its kernel objects
// after a hash of the directory it was loaded from.
var msysDLLs = []string{"msys-2.0.dll", "cygwin1.dll"}

// msysEnvs are the msys2 environments whose bin a Git for Windows launcher puts
// before usr\bin on PATH, in the order they are looked for.
var msysEnvs = []string{"ucrt64", "mingw64", "clang64", "clangarm64", "mingw32"}

// msysProgram is the runtime program argv0 starts: argv0 itself when the
// directory holding it holds an msys runtime, or usr\bin\<name> of the
// installation for a Git for Windows launcher (<git>\bin\bash.exe, sh.exe),
// which only starts that program. bin is the runtime's directory and root the
// installation (bin less its trailing bin and usr). ok is false for any other
// program.
func msysProgram(argv0 string) (program, bin, root string, ok bool) {
	dir := filepath.Dir(argv0)
	if hasMsysDLL(dir) {
		return argv0, dir, msysRoot(dir), true
	}
	if strings.EqualFold(filepath.Base(dir), "bin") {
		usrBin := filepath.Join(filepath.Dir(dir), "usr", "bin")
		real := filepath.Join(usrBin, filepath.Base(argv0))
		if hasMsysDLL(usrBin) && isFile(real) {
			return real, usrBin, msysRoot(usrBin), true
		}
	}
	return "", "", "", false
}

func hasMsysDLL(dir string) bool {
	return slices.ContainsFunc(msysDLLs, func(n string) bool { return isFile(filepath.Join(dir, n)) })
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// msysRoot is the installation of a runtime in bin: bin's parent, less a
// trailing usr (msys2 keeps its runtime in usr\bin, Cygwin in bin).
func msysRoot(bin string) string {
	root := filepath.Dir(bin)
	if strings.EqualFold(filepath.Base(root), "usr") {
		root = filepath.Dir(root)
	}
	return root
}

// msysBase is the directory the private runtimes are kept in: the home's cache,
// else the user's cache directory.
func msysBase(h Host) (string, error) {
	if h.Home != "" {
		return filepath.Join(h.Home, home.CacheDir, "msys"), nil
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dsh", "msys"), nil
}

// msysStart is the program a confined start of argv runs (launch.Plan.Program)
// and the directories put first on its PATH when argv starts an msys program;
// ok is false, and nothing is made, for any other program.
//
// The runtime cannot share the namespace its installation's own processes made:
// those were created at Medium integrity, so a Low-integrity start may not open
// it (NtCreateDirectoryObject 0xC0000022). The start therefore runs the
// program from the harness's private copy of the runtime (msysRuntime), whose
// namespace only confined starts ever create.
func msysStart(h Host, argv []string) (program string, pathFirst []string, ok bool, err error) {
	if len(argv) == 0 {
		return "", nil, false, nil
	}
	prog, bin, root, ok := msysProgram(argv[0])
	if !ok {
		return "", nil, false, nil
	}
	base, err := msysBase(h)
	if err != nil {
		return "", nil, true, herr.Wrap(sandbox.CodePreparationFailed, err, "find the directory for the private msys runtime")
	}
	private, err := msysRuntime(base, root, bin)
	if err != nil {
		return "", nil, true, herr.Wrap(sandbox.CodePreparationFailed, err, "prepare the private copy of the msys runtime in "+bin)
	}
	rel, err := filepath.Rel(root, prog)
	if err != nil {
		return "", nil, true, herr.Wrap(sandbox.CodePreparationFailed, err, "place "+prog+" in the private msys runtime")
	}
	relBin, err := filepath.Rel(root, bin)
	if err != nil {
		return "", nil, true, herr.Wrap(sandbox.CodePreparationFailed, err, "place "+bin+" in the private msys runtime")
	}
	for _, env := range msysEnvs {
		if d := filepath.Join(private, env, "bin"); isDir(d) {
			pathFirst = append(pathFirst, d)
			break
		}
	}
	pathFirst = append(pathFirst, filepath.Join(private, relBin))
	return filepath.Join(private, rel), pathFirst, true, nil
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// staleBuild is how old an unfinished build directory must be before another
// start removes it.
const staleBuild = time.Hour

// msysRuntime is the private copy, under base, of the runtime in bin of the
// installation root: a directory named for what bin holds now (msysStamp), with
// a copy of bin's files at bin's place and, for every other directory of the
// installation on the way to bin, a junction to it, so the runtime finds its
// etc, share and lib where it expects them. Only bin's files are copied: the
// runtime hashes the directory its DLL was loaded from, resolving junctions,
// so a copy is the only way to a namespace of its own. The copy is built
// beside its final name and renamed into place, so a start never sees half of
// one; a start that loses the race to another uses the other's. It is never
// written to after that, and a Low-integrity start cannot write it.
func msysRuntime(base, root, bin string) (string, error) {
	stamp, err := msysStamp(root, bin)
	if err != nil {
		return "", err
	}
	final := filepath.Join(base, stamp)
	if isDir(final) {
		return final, nil
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	removeStaleBuilds(base)
	tmp, err := os.MkdirTemp(base, stamp+".build-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := buildMsysRuntime(tmp, root, bin); err != nil {
		return "", err
	}
	if err := renameBusy(tmp, final, renameWait); err != nil {
		if isDir(final) {
			return final, nil
		}
		return "", err
	}
	return final, nil
}

// renameWait bounds renameBusy: how long a just-built copy may stay busy.
const renameWait = 30 * time.Second

// renameBusy renames from to to, retrying while Windows refuses because a
// file in from is still open: an antivirus scanner reads the programs just
// copied there, and a directory with an open file inside cannot be moved
// (ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION). Any other error, or one
// that lasts past wait, is returned.
func renameBusy(from, to string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for delay := 50 * time.Millisecond; ; delay = min(2*delay, time.Second) {
		err := os.Rename(from, to)
		if err == nil || !busy(err) || isDir(to) || time.Now().Add(delay).After(deadline) {
			return err
		}
		time.Sleep(delay)
	}
}

func busy(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

// msysStamp names a private runtime: a hash of the installation's path and of
// the name, size and time of every file in bin, so an updated installation gets
// a new copy.
func msysStamp(root, bin string) (string, error) {
	entries, err := os.ReadDir(bin)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, _ = io.WriteString(h, strings.ToLower(filepath.Clean(root))+"\x00"+strings.ToLower(filepath.Clean(bin))+"\x00")
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return "", err
		}
		var b [16]byte
		binary.LittleEndian.PutUint64(b[:8], uint64(fi.Size()))
		binary.LittleEndian.PutUint64(b[8:], uint64(fi.ModTime().UnixNano()))
		_, _ = io.WriteString(h, strings.ToLower(e.Name())+"\x00")
		_, _ = h.Write(b[:])
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// removeStaleBuilds removes build directories under base that a start which
// ended before renaming its copy left behind.
func removeStaleBuilds(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.Contains(e.Name(), ".build-") {
			continue
		}
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > staleBuild {
			_ = os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
}

// buildMsysRuntime lays out, in dst, the private runtime of bin in root: each
// directory from root down to bin is made, its other directories are junctions
// to the installation's, and bin's files are copied (its directories are
// junctions too).
func buildMsysRuntime(dst, root, bin string) error {
	rel, err := filepath.Rel(root, bin)
	if err != nil {
		return err
	}
	if rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("%s does not lie below %s", bin, root)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	src, out := root, dst
	for _, part := range parts {
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() || strings.EqualFold(e.Name(), part) {
				continue
			}
			if err := junction(filepath.Join(out, e.Name()), filepath.Join(src, e.Name())); err != nil {
				return err
			}
		}
		src, out = filepath.Join(src, part), filepath.Join(out, part)
		if err := os.Mkdir(out, 0o755); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(bin)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from, to := filepath.Join(bin, e.Name()), filepath.Join(out, e.Name())
		switch {
		case e.IsDir():
			err = junction(to, from)
		case e.Type().IsRegular():
			err = copyFile(to, from)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func copyFile(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chtimes(dst, fi.ModTime(), fi.ModTime())
}

// junction makes link a directory junction (an NTFS mount point) to target, an
// absolute path. Removing link removes the junction, never what it points to.
func junction(link, target string) (err error) {
	if !filepath.IsAbs(target) {
		return fmt.Errorf("junction target %s is not absolute", target)
	}
	if err := os.Mkdir(link, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(link)
		}
	}()
	sub := utf16.Encode([]rune(`\??\` + filepath.Clean(target)))
	printName := utf16.Encode([]rune(filepath.Clean(target)))
	// REPARSE_DATA_BUFFER for a mount point: tag, data length, reserved, then
	// the substitute and print names' offsets and lengths, then both names,
	// each NUL-terminated.
	names := append(append(append(sub, 0), printName...), 0)
	dataLen := 8 + 2*len(names)
	buf := make([]byte, 8+dataLen)
	binary.LittleEndian.PutUint32(buf[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buf[4:], uint16(dataLen))
	binary.LittleEndian.PutUint16(buf[8:], 0)
	binary.LittleEndian.PutUint16(buf[10:], uint16(2*len(sub)))
	binary.LittleEndian.PutUint16(buf[12:], uint16(2*(len(sub)+1)))
	binary.LittleEndian.PutUint16(buf[14:], uint16(2*len(printName)))
	for i, c := range names {
		binary.LittleEndian.PutUint16(buf[16+2*i:], c)
	}
	name, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: link, Err: err}
	}
	defer windows.CloseHandle(h)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil); err != nil {
		return &fs.PathError{Op: "junction", Path: link, Err: err}
	}
	return nil
}
