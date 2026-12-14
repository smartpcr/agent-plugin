//go:build windows

package local

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// isSwapTransient reports whether err is one a link swap on the path can
// surface as on Windows (errno 32, 303, 1920, 1921, 4390; errno 5 only when
// a recorded side is a reparse point).
func isSwapTransient(err error, rec *attemptRec) bool { return swapErrno(err, rec) }

// classify is the terminal mapping of mutate: a swap-transient error is
// classified against the sides the attempt recorded, anything else is mapErr.
//
// An access denial under a directory that is being deleted is settled first.
// Windows gives ERROR_ACCESS_DENIED for every call below such a directory
// until the last handle on it closes. A link removed from the path stayed in
// that state for longer than mutate's whole budget (twice on the loaded
// Windows test lane), and the write ended fs/permission-denied, a code no
// fenced call may give for a swap. The directory is as good as gone and cannot
// be made again until its delete finishes, so the call ends as it does for any
// missing component: fs/not-found.
func classify(err error, what string, rec *attemptRec) error {
	if d, ok := deleting(err, rec); ok {
		return herr.Wrap(fs.CodeNotFound, cause(err), what+": the directory "+d+" on the path is being deleted")
	}
	if !isSwapTransient(err, rec) {
		return mapErr(err, what)
	}
	return classifyWith(err, what, rec, func(s side) (ident, error) { return reresolve(rec.pin, s) })
}

// reresolve resolves s.path again without following its final link (s.path is
// the canonical path the attempt captured, read by identIn as itself) and reads
// its identity the way capture did: under s.dir, the write root the attempt
// captured under. The pinned policy is consulted only as the sandbox check;
// which root rootFor picks is ignored.
func reresolve(pin *pinned, s side) (ident, error) {
	q, err := resolve(s.path, true)
	if err != nil {
		return ident{}, err
	}
	if pin != nil {
		if err := pin.fence(fs.OpWrite, q); err != nil {
			return ident{}, err
		}
		if _, err := pin.rootFor(q); err != nil {
			return ident{}, err
		}
	}
	if !fs.Within(s.dir, q) || key(q) != key(s.path) {
		return ident{}, errSwapped
	}
	root, err := openRootAt(s.dir, false)
	if err != nil {
		return ident{}, err
	}
	defer root.Close()
	name, err := rel(s.dir, q)
	if err != nil {
		return ident{}, err
	}
	return identIn(root, name)
}
