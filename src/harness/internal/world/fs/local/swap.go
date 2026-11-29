package local

import (
	"errors"
	iofs "io/fs"
	"os"
	"runtime"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// The Windows swap classifier (filesystem.md "Windows swap mapping"; K19). A
// link swapped on a path while a mutation runs makes Windows fail the call with
// errors that say nothing about the swap (a sharing violation, a delete
// pending, ...). mutate's terminal branches hand such an error to classify,
// which re-resolves every side the attempt captured and maps a changed path
// into the refusals of a fenced call (fs/sandbox-denied, fs/not-found,
// fs/not-directory). A side found stable keeps mapErr's code (INV-G6).

// objectID is the FILE_ID_INFO of a handle: volume serial and 128-bit file ID.
type objectID struct {
	volume uint64
	file   [16]byte
}

// ident is what identIn read for one name under a write root: the immediate
// parent's and the target's IDs, whether each exists, and whether the target
// is a reparse point.
type ident struct {
	parent, target       objectID
	parentExists, exists bool
	reparse              bool
}

// side is one name a mutation attempt addressed: path is its canonical path,
// dir the pinned write root the attempt worked under, name rel(dir, path).
type side struct {
	role, path, dir, name string
	id                    ident
	recorded              bool
}

// attemptRec is one attempt's context for classify, reset by mutate before each
// attempt; pin is the policy pinned when the call started.
type attemptRec struct {
	pin   *pinned
	sides [2]side
	n     int
}

func (r *attemptRec) reset() {
	pin := r.pin
	*r = attemptRec{pin: pin}
}

// capture records the identity of name (the canonical path under the write
// root dir, whose handle is root) for role. A later capture of the same role
// replaces the earlier one. Off Windows it does nothing; a failed capture
// leaves the side unrecorded, so classify never rewrites its error.
func (r *attemptRec) capture(role string, root *os.Root, path, dir, name string) {
	if r == nil || runtime.GOOS != "windows" {
		return
	}
	i := 0
	for i < r.n && r.sides[i].role != role {
		i++
	}
	if i == len(r.sides) {
		return
	}
	if i == r.n {
		r.n++
	}
	id, err := identIn(root, name)
	r.sides[i] = side{role: role, path: path, dir: dir, name: name, id: id, recorded: err == nil}
}

// swapErrnos are the Windows errors a link swap on the path can surface as:
// ERROR_SHARING_VIOLATION, ERROR_DELETE_PENDING, ERROR_CANT_ACCESS_FILE,
// ERROR_CANT_RESOLVE_FILENAME and ERROR_NOT_A_REPARSE_POINT.
var swapErrnos = []syscall.Errno{32, 303, 1920, 1921, 4390}

// errAccessDenied is ERROR_ACCESS_DENIED: transient only on a recorded reparse
// point, never on an ordinary file.
const errAccessDenied = syscall.Errno(5)

// swapErrno is the OS-independent half of isSwapTransient: err carries one of
// swapErrnos, or ERROR_ACCESS_DENIED while some recorded side is a reparse
// point.
func swapErrno(err error, rec *attemptRec) bool {
	for _, e := range swapErrnos {
		if errors.Is(err, e) {
			return true
		}
	}
	if !errors.Is(err, errAccessDenied) || rec == nil {
		return false
	}
	for _, s := range rec.sides[:rec.n] {
		if s.recorded && s.id.reparse {
			return true
		}
	}
	return false
}

// errSwapped is what a re-resolution reports for a side whose canonical path
// differs from the captured one or is no longer within its write root.
var errSwapped = errors.New("the path resolves elsewhere than when it was captured")

// classifyWith maps the terminal error err of a mutation of what by the four
// rules of the swap mapping. reresolve re-runs resolution for one recorded
// side, measured under that side's captured write root; it returns the new
// identity, errSwapped, or the error resolution, the fence or the re-open
// failed with.
func classifyWith(err error, what string, rec *attemptRec, reresolve func(side) (ident, error)) error {
	if err == nil || !swapErrno(err, rec) || rec == nil {
		return mapErr(err, what)
	}
	recorded, swapped := false, false
	for _, s := range rec.sides[:rec.n] {
		if !s.recorded {
			continue
		}
		recorded = true
		now, rerr := reresolve(s)
		if rerr == nil {
			swapped = swapped || !stable(s.id, now)
			continue
		}
		if errors.Is(rerr, errSwapped) {
			swapped = true
			continue
		}
		switch code := refusal(rerr); code {
		case fs.CodeSandboxDenied, fs.CodeNotFound, fs.CodeNotDirectory:
			return swapRefusal(code, err, what, s)
		}
		// Any other failure (a sharing violation or access denial while
		// re-opening, ...) observes no change: an unchanged object held by
		// another process fails the same way, so it proves no swap (INV-G6).
	}
	if !recorded || !swapped {
		return mapErr(err, what)
	}
	return herr.Wrap(fs.CodeNotFound, cause(err), what+": the path was changed by a link swap while the call ran")
}

// refusal is the rule (1, 2 or 3) a re-resolution error falls under, or "".
func refusal(err error) herr.Reason {
	switch {
	case relinked(err):
		return fs.CodeSandboxDenied
	}
	switch k := herr.Kind(err); k {
	case fs.CodeSandboxDenied, fs.CodeNotFound, fs.CodeNotDirectory:
		return k
	}
	switch {
	case errors.Is(err, iofs.ErrNotExist):
		return fs.CodeNotFound
	case errors.Is(err, syscall.ENOTDIR):
		return fs.CodeNotDirectory
	}
	return ""
}

func swapRefusal(code herr.Reason, err error, what string, s side) error {
	msg := map[herr.Reason]string{
		fs.CodeSandboxDenied: "now leaves its write root",
		fs.CodeNotFound:      "now has a missing component",
		fs.CodeNotDirectory:  "now has a parent that is not a directory",
	}[code]
	return herr.Wrap(code, cause(err), what+": the "+s.role+" "+s.path+" "+msg+" (a link was swapped while the call ran)")
}

// cause is the OS error under err without its fs code, so the refusal's code is
// the innermost one of the chain.
func cause(err error) error {
	var e syscall.Errno
	if errors.As(err, &e) {
		return e
	}
	return errors.New(err.Error())
}

// stable reports whether a side re-resolved to the same object: same parent
// (or still none), and the same target (or still none: the create case).
func stable(was, now ident) bool {
	if was.parentExists != now.parentExists || (was.parentExists && was.parent != now.parent) {
		return false
	}
	if was.exists != now.exists || (was.exists && was.target != now.target) {
		return false
	}
	return true
}
