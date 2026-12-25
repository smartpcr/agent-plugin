package sandbox

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// CodeCeiling: a policy wider than its session's ceiling was asked for (an
// explicit Request.Mode, the session's mode, an escalation or SetMode).
const CodeCeiling herr.Reason = "sandbox/ceiling"

// Capper is a resolver that bounds the policies it issues per session: a
// delegated child runs at most at its creator's mode (DH-D-SUBAGENT-4).
type Capper interface {
	// Cap makes ceiling the widest mode of every policy issued for session s,
	// and of every mode SetMode sets for it, until release (idempotent).
	// Several caps of one session bound it by the narrowest.
	Cap(s session.ID, ceiling Mode) (release func(), err error)
}

// Clamper is a resolver that can also narrow a session's own mode: while a
// clamp holds, a request naming no mode resolves to at most the clamp where a
// cap would refuse it, and an explicit mode, an escalation or a SetMode wider
// than the clamp is refused as under a cap. Plan mode runs commands under a
// read-only clamp (DH-D-JOBS-9): reads run, writes fail inside the sandbox.
type Clamper interface {
	Clamp(s session.ID, ceiling Mode) (release func(), err error)
}

// Confiner is a resolver that can bound where a session writes: a delegated
// child in a worktree of its own writes there and nowhere else, whatever else the
// configuration opens to every session (DH-ADR-SUBAGENT-12).
type Confiner interface {
	// Confine drops from every workspace-write policy issued for s each root that
	// is not one of dirs or below one, until release (idempotent). Two root kinds
	// stay: the session's private scratch directory, and what a person approved
	// for one call. Several confinements of one session all hold. It bounds no
	// mode: pair it with a Cap at workspace-write.
	Confine(s session.ID, dirs []string) (release func(), err error)
	// Confined are the directories s is confined to; false when it is not. Under
	// several confinements they are the newest one's.
	Confined(s session.ID) (dirs []string, ok bool)
}

// Ceilings is the bookkeeping of a Capper, a Clamper and a Confiner; the zero
// value is ready.
type Ceilings struct {
	mu   sync.Mutex
	m    map[session.ID][]*ceiling
	dirs map[session.ID][]*[]string
}

type ceiling struct {
	mode  Mode
	clamp bool
}

// Cap implements Capper.
func (c *Ceilings) Cap(s session.ID, m Mode) (func(), error) { return c.add(s, m, false) }

// Clamp implements Clamper.
func (c *Ceilings) Clamp(s session.ID, m Mode) (func(), error) { return c.add(s, m, true) }

func (c *Ceilings) add(s session.ID, m Mode, clamp bool) (func(), error) {
	if !m.Valid() {
		return nil, herr.Newf(CodeInvalidMode, "ceiling %q is not a mode", m)
	}
	p := &ceiling{mode: m, clamp: clamp}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[session.ID][]*ceiling{}
	}
	c.m[s] = append(c.m[s], p)
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.m[s] = slices.DeleteFunc(c.m[s], func(x *ceiling) bool { return x == p }); len(c.m[s]) == 0 {
				delete(c.m, s)
			}
		})
	}, nil
}

// Confine implements Confiner.
func (c *Ceilings) Confine(s session.ID, dirs []string) (func(), error) {
	if len(dirs) == 0 {
		return nil, herr.New(CodeInvalidRoot, "a confinement needs a directory")
	}
	for _, d := range dirs {
		if !filepath.IsAbs(d) || filepath.Clean(d) != d {
			return nil, herr.Newf(CodeInvalidRoot, "confinement %q is not an absolute, clean path", d)
		}
	}
	p := new([]string)
	*p = slices.Clone(dirs)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dirs == nil {
		c.dirs = map[session.ID][]*[]string{}
	}
	c.dirs[s] = append(c.dirs[s], p)
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.dirs[s] = slices.DeleteFunc(c.dirs[s], func(x *[]string) bool { return x == p }); len(c.dirs[s]) == 0 {
			delete(c.dirs, s)
		}
	}, nil
}

// Confined implements Confiner.
func (c *Ceilings) Confined(s session.ID) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ds := c.dirs[s]
	if len(ds) == 0 {
		return nil, false
	}
	return slices.Clone(*ds[len(ds)-1]), true
}

// Permits reports whether root lies inside every confinement of session s.
func (c *Ceilings) Permits(s session.ID, root string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ds := range c.dirs[s] {
		if !slices.ContainsFunc(*ds, func(d string) bool { return inside(d, root) }) {
			return false
		}
	}
	return true
}

// inside reports whether path is dir or below it, case-insensitively on Windows.
func inside(dir, path string) bool {
	if runtime.GOOS == "windows" {
		dir, path = strings.ToLower(dir), strings.ToLower(path)
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// Narrow is session s's own mode m under its clamps.
func (c *Ceilings) Narrow(s session.ID, m Mode) Mode {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.m[s] {
		if p.clamp && m.Wider(p.mode) {
			m = p.mode
		}
	}
	return m
}

// Check refuses mode m for session s when it is wider than a ceiling of s.
func (c *Ceilings) Check(s session.ID, m Mode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.m[s] {
		if m.Wider(p.mode) {
			return herr.Newf(CodeCeiling, "session %s runs at most at %s, not %s", s, p.mode, m)
		}
	}
	return nil
}
