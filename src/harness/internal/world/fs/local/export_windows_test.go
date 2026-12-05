//go:build windows

package local

import (
	"encoding/hex"
	"fmt"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Ident is identIn's answer in a form the external tests can read.
type Ident struct {
	Parent, Target                string
	ParentExists, Exists, Reparse bool
}

func exported(id ident) Ident {
	s := func(o objectID) string { return fmt.Sprintf("%x:%s", o.volume, hex.EncodeToString(o.file[:])) }
	return Ident{Parent: s(id.parent), Target: s(id.target), ParentExists: id.parentExists, Exists: id.exists, Reparse: id.reparse}
}

// IdentIn runs the real identIn for name under the write root dir, opened as
// a mutation opens it.
func IdentIn(dir, name string) (Ident, error) {
	root, err := openRoot(dir)
	if err != nil {
		return Ident{}, err
	}
	defer root.Close()
	id, err := identIn(root, name)
	return exported(id), err
}

// Captured is one attempt's record, captured the way moveAt and writeAt
// capture it, for the real classify.
type Captured struct {
	rec  *attemptRec
	what string
}

// Capture pins pol, opens the one write root holding every path (rootOf, as
// moveAt does) and captures a side per path under it, with roles[i] for
// paths[i].
func Capture(pol sandbox.Policy, roles []string, paths ...string) (*Captured, error) {
	c := pin(pol)
	ps := make([]string, len(paths))
	for i, p := range paths {
		q, err := resolve(filepath.Clean(p), true)
		if err != nil {
			return nil, err
		}
		ps[i] = q
	}
	dir, err := c.rootOf(ps...)
	if err != nil {
		return nil, err
	}
	root, err := openRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rec := &attemptRec{pin: c}
	for i, p := range ps {
		name, err := rel(dir, p)
		if err != nil {
			return nil, err
		}
		rec.capture(roles[i], root, p, dir, name)
		if !rec.sides[i].recorded {
			return nil, fmt.Errorf("capture of %s under %s failed", p, dir)
		}
	}
	return &Captured{rec: rec, what: ps[0]}, nil
}

// Dirs is the write root each side was captured under.
func (c *Captured) Dirs() []string {
	var ds []string
	for _, s := range c.rec.sides[:c.rec.n] {
		ds = append(ds, s.dir)
	}
	return ds
}

// Classify runs the real classify for err against the captured record.
func (c *Captured) Classify(err error) error { return classify(err, c.what, c.rec) }

// pin pins pol's roots for a test as a mutation does, resolving each root.
func pin(pol sandbox.Policy) *pinned { return pinRoots(pol, false) }
