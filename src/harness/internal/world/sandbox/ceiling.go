package sandbox

import (
	"slices"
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

// Ceilings is the bookkeeping of a Capper and a Clamper; the zero value is
// ready.
type Ceilings struct {
	mu sync.Mutex
	m  map[session.ID][]*ceiling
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
