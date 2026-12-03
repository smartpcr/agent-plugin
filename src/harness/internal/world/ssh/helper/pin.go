package helper

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// A confined program's backend grants its write roots by path, so the path
// must still name the directory the call was granted when the backend binds
// it. Two things keep it so:
//
//   - pinned walks every component from the root ("/") down to each root: each one that
//     exists must be a real directory (a link or file in its place is refused),
//     and the workspace must still be the directory the helper pinned when it
//     started (same identity), so neither the workspace nor a directory above
//     it nor one between it and the root can be swapped for a link before the
//     start;
//   - pins excludes, through kernel locks in the lock directory (shared by every
//     helper on the account), the only writers a confined start cannot see:
//     other confined programs. A running confined program holds its roots
//     shared for its life; a start holds every directory above its roots (up
//     to "/", across workspaces and helpers) shared from the check until its
//     backend has bound them; a root inside another of the same start is
//     covered by it and dropped before locking, checking and binding alike. A start whose
//     root is below a live program's root, or above a starting program's
//     root, could have that directory renamed under it and is refused. So no
//     confined program can move a granted root between the check and the bind.
//
// Programs started danger-full-access and the account's own user are not
// confined and stay outside this guarantee.

// pinned refuses a write root that is, or sits below, a link or file, or whose
// workspace ws is no longer the directory id (recorded when the helper
// started). A missing tail below the workspace is fine: nothing to follow, and
// the backend grants only what exists.
func pinned(ws string, id os.FileInfo, roots []string) error {
	for _, r := range roots {
		vol, sep := filepath.VolumeName(r), string(filepath.Separator)
		p := vol + sep
		for i, c := range append([]string{""}, strings.Split(strings.TrimPrefix(r[len(vol):], sep), sep)...) {
			p = filepath.Join(p, c)
			fi, err := os.Lstat(p)
			if errors.Is(err, fs.ErrNotExist) && i > 0 && wfs.Within(ws, p) && p != ws {
				break
			}
			if err != nil {
				return herr.Wrap(wfs.CodeSandboxDenied, err, "check write root "+r)
			}
			if !fi.IsDir() {
				return herr.Newf(wfs.CodeSandboxDenied, "write root %s: %s is not a directory (a link or file in its place is refused)", r, p)
			}
			if p == ws && (id == nil || !os.SameFile(id, fi)) {
				return herr.Newf(wfs.CodeSandboxDenied, "write root %s: the workspace %s is not the directory the helper started in", r, ws)
			}
		}
	}
	return nil
}

// pins is the locks of one confined start: life is held until the program has
// ended, window until its backend has bound the roots.
type pins struct {
	life, window []*fsx.FileLock
}

// pin takes the locks of a confined start with write roots roots (none inside
// another: outermost), or refuses it (fs/sandbox-denied) when a live or starting
// confined program could move one of them; dir is the lock directory (empty is
// the account's default).
func pin(dir string, roots []string) (*pins, error) {
	if dir == "" {
		dir = local.DefaultLockDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, herr.Wrap(wfs.CodeIO, err, "create the lock directory")
	}
	lock := func(kind, p string) string {
		h := sha256.Sum256([]byte(p))
		return filepath.Join(dir, "pin-"+kind+"-"+hex.EncodeToString(h[:16])+".lock")
	}
	pn := &pins{}
	fail := func(err error) (*pins, error) {
		pn.launched()
		pn.end()
		return nil, err
	}
	take := func(path string, into *[]*fsx.FileLock) error {
		l, err := fsx.TryLockShared(path)
		if err == nil {
			*into = append(*into, l)
		}
		return err
	}
	// The shared locks first, then the probes: of two conflicting starts at
	// least one sees the other and refuses.
	for _, r := range roots {
		if err := take(lock("root", r), &pn.life); err != nil {
			return fail(busy(r, err))
		}
		for _, a := range above(r) {
			if err := take(lock("above", a), &pn.window); err != nil {
				return fail(busy(r, err))
			}
		}
	}
	probe := func(path, r string) error {
		l, err := fsx.TryLock(path)
		if err != nil {
			return busy(r, err)
		}
		return l.Unlock()
	}
	for _, r := range roots {
		if err := probe(lock("above", r), r); err != nil {
			return fail(err)
		}
		for _, a := range above(r) {
			if err := probe(lock("root", a), r); err != nil {
				return fail(err)
			}
		}
	}
	return pn, nil
}

// above is every directory strictly above r, up to the filesystem root: not
// just up to this helper's workspace, since another helper on the account may
// serve a workspace above or below it, and its confined programs must see
// this one's roots.
func above(r string) []string {
	var out []string
	for p := filepath.Dir(r); p != r; r, p = p, filepath.Dir(p) {
		out = append(out, p)
	}
	return out
}

// outermost is roots without those inside another of them: the grant of the
// outer one already covers them, locking both would make a start conflict
// with itself, and binding the inner one would open a directory that a program
// sharing the outer root may swap. bounded applies it to the locks, the walk
// and the issued policy alike.
func outermost(roots []string) []string {
	var out []string
	for i, r := range roots {
		inner := false
		for j, o := range roots {
			if i != j && wfs.Within(o, r) && (o != r || j < i) {
				inner = true
				break
			}
		}
		if !inner {
			out = append(out, r)
		}
	}
	return out
}

func busy(r string, err error) error {
	if errors.Is(err, fsx.ErrLocked) {
		return herr.Newf(wfs.CodeSandboxDenied, "write root %s: another confined program's roots nest with it and could move it", r)
	}
	return herr.Wrap(wfs.CodeIO, err, "lock write root "+r)
}

// launched releases the locks of the start window; nil-safe.
func (p *pins) launched() {
	if p == nil {
		return
	}
	for _, l := range p.window {
		_ = l.Unlock()
	}
	p.window = nil
}

// end releases every lock; nil-safe.
func (p *pins) end() {
	if p == nil {
		return
	}
	p.launched()
	for _, l := range p.life {
		_ = l.Unlock()
	}
	p.life = nil
}
