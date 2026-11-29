//go:build windows

package local

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// isSwapTransient reports whether err is one a link swap on the path can
// surface as on Windows (errno 32, 303, 1920, 1921, 4390; errno 5 only when
// a recorded side is a reparse point).
func isSwapTransient(err error, rec *attemptRec) bool { return swapErrno(err, rec) }

// classify is the terminal mapping of mutate: a swap-transient error is
// classified against the sides the attempt recorded, anything else is mapErr.
func classify(err error, what string, rec *attemptRec) error {
	if !isSwapTransient(err, rec) {
		return mapErr(err, what)
	}
	return classifyWith(err, what, rec, func(s side) (ident, error) { return reresolve(rec.pin, s) })
}

// reresolve resolves s.path again and reads its identity the way capture did:
// under s.dir, the write root the attempt captured under, and with the
// final-link rule the attempt resolved with (s.follow), so a Write target
// swapped for a link that leaves the root is fenced. The pinned policy is
// consulted only as the sandbox check; which root rootFor picks is ignored.
func reresolve(pin *pinned, s side) (ident, error) {
	q, err := resolve(s.path, !s.follow)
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
