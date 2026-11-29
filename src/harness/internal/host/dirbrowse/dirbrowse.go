// Package dirbrowse is the directory browser seam of docs/harness/areas/host-telemetry.md
// §6.1 (DH-D-HOST-8, C63): the owner chooses a directory of the host machine from the
// browser, a level at a time, under the configured roots. The contract is here and
// the provider over the OS filesystem is dirbrowse/local, so that a remote world can
// browse its own machine through the same interface.
//
// A listing is one level, directories only, read through a bounded window sorted by
// case-folded name (Scan), so memory follows the window and not the directory. The
// path "" is the roots level: it lists Roots().
package dirbrowse

import (
	"context"
	"math"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Key is the directory browser the directory routes and workspace creation call.
var Key = cordis.NewServiceKey[Browser]("dirbrowse")

// The reasons a Browser raises. The routes map them to problems: outside-roots and
// denied are 403, not-found is 404, exists is 409 and invalid is 422.
const (
	// ReasonOutsideRoots is a path that is not under any root, lexically or after
	// its links are resolved (a ".." or a symbolic link out of a root).
	ReasonOutsideRoots herr.Reason = "dirbrowse/outside-roots"
	// ReasonNotFound is a path that does not name an existing directory.
	ReasonNotFound herr.Reason = "dirbrowse/not-found"
	// ReasonExists is a child Create would make that already exists.
	ReasonExists herr.Reason = "dirbrowse/exists"
	// ReasonDenied is a directory the operating system refuses to read or write.
	ReasonDenied herr.Reason = "dirbrowse/denied"
	// ReasonInvalid is a path that is not absolute, or a name that is not one
	// path segment (empty, ".", "..", or containing a separator).
	ReasonInvalid herr.Reason = "dirbrowse/invalid"
)

// Sentinels for errors.Is.
var (
	ErrOutsideRoots = herr.New(ReasonOutsideRoots, "")
	ErrNotFound     = herr.New(ReasonNotFound, "")
	ErrExists       = herr.New(ReasonExists, "")
	ErrDenied       = herr.New(ReasonDenied, "")
	ErrInvalid      = herr.New(ReasonInvalid, "")
)

// DefaultMaxEntries bounds a window whose Config gives no MaxEntries.
const DefaultMaxEntries = 1000

// Config is the browser's configuration (host-telemetry.md §6.2).
type Config struct {
	// MaxEntries bounds Window.Limit; 0 is DefaultMaxEntries.
	MaxEntries int `json:"maxEntries,omitempty"`
	// Roots are directories the browser may list and create under, beside the
	// user's home and the registered workspaces. "~" expands to the user's home.
	Roots []string `json:"roots,omitempty"`
}

// Max is c's bound on a window.
func (c Config) Max() int {
	if c.MaxEntries <= 0 {
		return DefaultMaxEntries
	}
	return c.MaxEntries
}

// Window is the part of a listing to return: Limit entries from Offset, counting
// directories in sorted order. A Limit of 0 or above the bound is the bound.
type Window struct {
	Offset int `json:"offset,omitempty"`
	Limit  int `json:"limit,omitempty"`
}

// Bounded is w with Offset not negative and Limit in [1, max].
func (w Window) Bounded(max int) Window {
	if max <= 0 {
		max = DefaultMaxEntries
	}
	if w.Offset < 0 {
		w.Offset = 0
	}
	if w.Limit <= 0 || w.Limit > max {
		w.Limit = max
	}
	return w
}

// End is Offset+Limit, the index just past the window, saturating at math.MaxInt
// so that an offset near the top of int does not wrap negative.
func (w Window) End() int {
	if w.Limit > 0 && w.Offset > math.MaxInt-w.Limit {
		return math.MaxInt
	}
	return w.Offset + w.Limit
}

// Entry is one directory of a listing.
type Entry struct {
	// Name is the base name; at the roots level it is the root's path.
	Name string `json:"name"`
	// Path is absolute: the listed directory joined with Name. Listing a link's
	// Path resolves it and fences the result again.
	Path string `json:"path"`
	// Hidden is a dot prefix, or on Windows the hidden attribute.
	Hidden bool `json:"hidden,omitempty"`
}

// Listing is one window of one level.
type Listing struct {
	// Path is the listed directory, absolute with links resolved; "" is the roots
	// level.
	Path string `json:"path"`
	// Parent is the level above Path: a directory under the same root, or "" (the
	// roots level) when Path is a root.
	Parent string `json:"parent"`
	// Ancestors is the chain from the root down to Path's parent, for breadcrumbs.
	Ancestors []string `json:"ancestors,omitempty"`
	// Home is the user's home directory, when it is a root.
	Home string `json:"home,omitempty"`
	// Entries are the window's directories in case-folded name order.
	Entries []Entry `json:"entries"`
	// Window is the bounded window that was read.
	Window Window `json:"window"`
	// More marks directories beyond the window.
	More bool `json:"more,omitempty"`
}

// Browser lists and creates directories of the host machine under its roots. Every
// path is absolute; the context bounds the read.
type Browser interface {
	// List returns window w of path's directories; "" lists Roots().
	List(ctx context.Context, path string, w Window) (Listing, error)
	// Create makes the directory name (one path segment) in parent and returns its
	// absolute path.
	Create(ctx context.Context, parent, name string) (string, error)
	// Roots are the absolute directories the browser serves, links resolved.
	Roots() []string
}
