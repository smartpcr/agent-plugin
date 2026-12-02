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

// Ceilings is the bookkeeping of a Capper; the zero value is ready.
type Ceilings struct {
	mu sync.Mutex
	m  map[session.ID][]*Mode
}

// Cap implements Capper.
func (c *Ceilings) Cap(s session.ID, ceiling Mode) (func(), error) {
	if !ceiling.Valid() {
		return nil, herr.Newf(CodeInvalidMode, "ceiling %q is not a mode", ceiling)
	}
	p := &ceiling
	c.mu.Lock()
	if c.m == nil {
		c.m = map[session.ID][]*Mode{}
	}
	c.m[s] = append(c.m[s], p)
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.m[s] = slices.DeleteFunc(c.m[s], func(x *Mode) bool { return x == p }); len(c.m[s]) == 0 {
				delete(c.m, s)
			}
		})
	}, nil
}

// Check refuses mode m for session s when it is wider than a ceiling of s.
func (c *Ceilings) Check(s session.ID, m Mode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.m[s] {
		if m.Wider(*p) {
			return herr.Newf(CodeCeiling, "session %s runs at most at %s, not %s", s, *p, m)
		}
	}
	return nil
}
