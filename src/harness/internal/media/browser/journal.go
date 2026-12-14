package browser

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// StateKey is the fold browser.state: how many browser/state events a
// session's log holds, a resumed or forked session's copied prefix included.
const StateKey = "browser.state"

// StateFold is the browser.state fold.
func StateFold() views.Definition[int] {
	return views.Definition[int]{
		Key: StateKey, Version: 1,
		Types: []string{StateType.Name()},
		Init:  func(session.Header) int { return 0 },
		Apply: func(n int, _ event.Event) (int, bool) { return n + 1, true },
	}
}

// LogJournal is the Journal over the session service: Record appends
// browser/state log-only, Recorded reads the browser.state fold.
type LogJournal struct {
	reg      *views.Registry
	h        views.Handle[int]
	sessions func() (session.Service, bool)
}

// NewLogJournal registers the fold on reg (once, however often the component
// loads) and reaches sessions through the service sessions returns.
func NewLogJournal(reg *views.Registry, sessions func() (session.Service, bool)) (*LogJournal, error) {
	h, err := views.Ensure(reg, StateFold())
	if err != nil {
		return nil, err
	}
	return &LogJournal{reg: reg, h: h, sessions: sessions}, nil
}

// Record appends r to ref's session log.
func (j *LogJournal) Record(ctx context.Context, ref agent.Ref, r StateRecord) error {
	svc, ok := j.sessions()
	if !ok || svc == nil {
		return fmt.Errorf("browser: no session service records %s's browser/state", ref)
	}
	d, err := StateType.Draft(r)
	if err != nil {
		return err
	}
	_, err = svc.RecordLogOnly(ctx, ref.Session, []event.Draft{d}, session.LogOnlyOptions{})
	return err
}

// Recorded says whether ref's session log holds a browser/state event. With no
// session service, or the session not live here, the log cannot be read: that
// is an error, not an empty log.
func (j *LogJournal) Recorded(ctx context.Context, ref agent.Ref) (bool, error) {
	svc, ok := j.sessions()
	if !ok || svc == nil {
		return false, fmt.Errorf("browser: no session service holds %s's log", ref)
	}
	sess, ok := svc.Get(ref.Session)
	if !ok || sess == nil {
		return false, fmt.Errorf("browser: session %s is not live", ref.Session)
	}
	snap, err := j.reg.Read(ctx, sess, StateKey)
	if err != nil {
		return false, err
	}
	n, err := j.h.Get(snap)
	return n > 0, err
}
