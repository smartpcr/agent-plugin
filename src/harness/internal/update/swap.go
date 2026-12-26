package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	// ReasonNotOwned refuses a program file the user does not own or that a
	// package manager installed: that manager, not dsh, updates it.
	ReasonNotOwned herr.Reason = "update/not-owned"
	// ReasonSwap is a failed install. The old program file is in place, unless
	// putting it back failed too: the error then names where it is.
	ReasonSwap herr.Reason = "update/swap"
	// ReasonDeclined is an install nobody said yes to.
	ReasonDeclined herr.Reason = "update/declined"

	// MaxBinaryBytes bounds the program file taken from an archive.
	MaxBinaryBytes = 512 << 20
)

// managed are path fragments of locations a package manager owns.
var managed = []string{
	"/cellar/", "/linuxbrew/", "/nix/store/", "/snap/", "/windowsapps/",
	"/scoop/apps/", "/chocolatey/", "/winget/packages/",
}

// system are directories only the system's package manager writes.
var system = []string{"/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/local/cellar"}

// Owned refuses exe unless the user owns it, no package manager does, and its
// directory takes a new file (the swap renames within it).
func Owned(exe string) error {
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return herr.Wrap(ReasonNotOwned, err, "cannot resolve the program file")
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() {
		return herr.Newf(ReasonNotOwned, "%s is not a regular program file", real)
	}
	slashed := strings.ToLower(filepath.ToSlash(real))
	for _, m := range managed {
		if strings.Contains(slashed, m) {
			return herr.Newf(ReasonNotOwned, "%s was installed by a package manager; update it there", real)
		}
	}
	dir := filepath.Dir(slashed)
	for _, s := range system {
		if dir == s {
			return herr.Newf(ReasonNotOwned, "%s is in a system directory; update it with the system's package manager", real)
		}
	}
	if err := ownedByUser(real, info); err != nil {
		return herr.Wrap(ReasonNotOwned, err, real+" is not owned by this user")
	}
	probe, err := os.CreateTemp(filepath.Dir(real), ".dsh-update-probe-*")
	if err != nil {
		return herr.Wrap(ReasonNotOwned, err, "cannot write beside "+real)
	}
	probe.Close()
	os.Remove(probe.Name())
	return nil
}

// Install replaces one program file with the one in a verified archive.
type Install struct {
	// Exe is the program file to replace; Archive the archive Source.Archive
	// verified; GOOS selects its format (zip holding dsh.exe on Windows, else
	// tar.gz holding dsh).
	Exe, Archive, GOOS string
	// Version is the release's version; Probe runs the new file and returns the
	// version it reports, which must equal Version. Probe is required: an
	// Install without one refuses (ProbeVersion is the production probe).
	Version string
	Probe   func(ctx context.Context, path string) (string, error)
	// Publisher names a program file's verified Authenticode signer, "" for an
	// unsigned file; nil is the platform's (Windows reads the signature, other
	// systems have none). The new file must name the running file's signer
	// (DH-LIB-ELECTRONUPDATER-R1), and on Windows that signer must not be "".
	Publisher func(path string) (string, error)

	rename func(oldpath, newpath string) error
}

// Run checks ownership, takes the program out of the archive into a new file
// beside Exe, probes it, then swaps: Exe is renamed aside to the returned
// previous path and the new file renamed into its place. A running process
// keeps its loaded image. On a failure the new file is removed and the old one
// is in place, renamed back if it was already aside. When that rename fails as
// well, nothing is at Exe and the error names the previous path holding it.
func (in Install) Run(ctx context.Context) (previous string, err error) {
	rename := in.rename
	if rename == nil {
		rename = os.Rename
	}
	if err := Owned(in.Exe); err != nil {
		return "", err
	}
	exe, err := filepath.EvalSymlinks(in.Exe)
	if err != nil {
		return "", herr.Wrap(ReasonSwap, err, "cannot resolve the program file")
	}
	fresh, err := in.extract(filepath.Dir(exe))
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.Remove(fresh)
		}
	}()
	if err := in.samePublisher(exe, fresh); err != nil {
		return "", err
	}
	if in.Probe == nil {
		return "", herr.New(ReasonSwap, "the new program cannot be run before it replaces the old one")
	}
	got, perr := in.Probe(ctx, fresh)
	if perr != nil {
		return "", herr.Wrap(ReasonSwap, perr, "the new program does not run")
	}
	if strings.TrimPrefix(got, "v") != strings.TrimPrefix(in.Version, "v") {
		return "", herr.Newf(ReasonSwap, "the new program reports version %q, the release says %q", got, in.Version)
	}
	previous = aside(exe)
	if err := rename(exe, previous); err != nil {
		return "", herr.Wrap(ReasonSwap, err, "cannot move the old program aside")
	}
	if err := rename(fresh, exe); err != nil {
		if rerr := rename(previous, exe); rerr != nil {
			return "", herr.Wrap(ReasonSwap, errors.Join(err, rerr),
				fmt.Sprintf("cannot put the new program in place, and the old one is left at %s", previous))
		}
		return "", herr.Wrap(ReasonSwap, err, "cannot put the new program in place")
	}
	return previous, nil
}

// samePublisher refuses a new file whose signer differs from the running
// file's, or whose signer cannot be read; it runs before the new file does.
// On Windows both files must carry a verified Authenticode signer: two
// unsigned files are not the same publisher (DH-LIB-ELECTRONUPDATER-R1 (d);
// macOS is out of M5 under P-5).
func (in Install) samePublisher(exe, fresh string) error {
	publisher := in.Publisher
	if publisher == nil {
		publisher = signer
	}
	was, err := publisher(exe)
	if err != nil {
		return herr.Wrap(ReasonSignature, err, "cannot read the running program's publisher")
	}
	now, err := publisher(fresh)
	if err != nil {
		return herr.Wrap(ReasonSignature, err, "the new program's signature does not verify")
	}
	if in.GOOS == "windows" && (was == "" || now == "") {
		return herr.Newf(ReasonSignature, "the running program (%q) and the new one (%q) must both carry a verified Authenticode signature", was, now)
	}
	if was != now {
		return herr.Newf(ReasonSignature, "the new program is signed by %q, the running one by %q", now, was)
	}
	return nil
}

// aside names the old program's place: exe.previous, or a free numbered
// variant when an earlier one is still held open.
func aside(exe string) string {
	p := exe + ".previous"
	for n := 1; ; n++ {
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
		if os.Remove(p) == nil {
			return p
		}
		p = fmt.Sprintf("%s.previous-%d", exe, n)
	}
}

// extract writes the archive's program entry to a new executable file in dir.
func (in Install) extract(dir string) (string, error) {
	name, ext := "dsh", ""
	if in.GOOS == "windows" {
		name, ext = "dsh.exe", ".exe"
	}
	f, err := os.CreateTemp(dir, ".dsh-update-*"+ext)
	if err != nil {
		return "", herr.Wrap(ReasonSwap, err, "cannot write the new program")
	}
	err = in.copyEntry(name, f)
	if err == nil {
		err = f.Chmod(0o755)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		if _, ok := herr.ReasonOf(err); !ok {
			err = herr.Wrap(ReasonSwap, err, "cannot write the new program")
		}
		return "", err
	}
	return f.Name(), nil
}

func (in Install) copyEntry(name string, w io.Writer) error {
	missing := herr.Newf(ReasonSwap, "the archive holds no %s", name)
	if in.GOOS == "windows" {
		zr, err := zip.OpenReader(in.Archive)
		if err != nil {
			return herr.Wrap(ReasonSwap, err, "cannot read the archive")
		}
		defer zr.Close()
		for _, e := range zr.File {
			if e.Name == name && e.Mode().IsRegular() {
				r, err := e.Open()
				if err != nil {
					return herr.Wrap(ReasonSwap, err, "cannot read the archive")
				}
				defer r.Close()
				return bounded(w, r)
			}
		}
		return missing
	}
	af, err := os.Open(in.Archive)
	if err != nil {
		return herr.Wrap(ReasonSwap, err, "cannot read the archive")
	}
	defer af.Close()
	gz, err := gzip.NewReader(af)
	if err != nil {
		return herr.Wrap(ReasonSwap, err, "cannot read the archive")
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return missing
		}
		if err != nil {
			return herr.Wrap(ReasonSwap, err, "cannot read the archive")
		}
		if h.Name == name && h.Typeflag == tar.TypeReg {
			return bounded(w, tr)
		}
	}
}

func bounded(w io.Writer, r io.Reader) error {
	n, err := io.Copy(w, io.LimitReader(r, MaxBinaryBytes+1))
	if err != nil {
		return herr.Wrap(ReasonSwap, err, "cannot write the new program")
	}
	if n > MaxBinaryBytes {
		return herr.Newf(ReasonSwap, "the program in the archive is over %d bytes", MaxBinaryBytes)
	}
	if n == 0 {
		return herr.New(ReasonSwap, "the program in the archive is empty")
	}
	return nil
}
