// Package plan is plan.mode (DH-D-JOBS-9, DH-ADR-JOBS-11): a logged
// per-agent state in which the agent may read but not change, left through
// a plan a person reviews. This file is the state: the log-only plan/mode
// event, appended when the selection is made (with or without an open
// turn), its strict fold, and the controller over the live sessions.
package plan

import (
	"context"
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// FoldKey is the key of the plan fold.
const FoldKey = "plan"

// By is the origin of a plan/mode change.
type By string

// The origins of a plan/mode change.
const (
	ByCommand   By = "command"
	ByUI        By = "ui"
	ByCreation  By = "creation"
	ByInherited By = "inherited"
	ByReview    By = "review"
)

// Valid reports whether b is one of the closed origins.
func (b By) Valid() bool {
	switch b {
	case ByCommand, ByUI, ByCreation, ByInherited, ByReview:
		return true
	}
	return false
}

// Mode is the plan/mode payload: the whole state and where it came from;
// Call is the exit_plan_mode call an approved review answers.
type Mode struct {
	Active bool   `json:"active"`
	By     By     `json:"by"`
	Call   string `json:"call,omitempty"`
}

func (m Mode) validate() error {
	switch {
	case !m.By.Valid():
		return fmt.Errorf("by %q is not command, ui, creation, inherited or review", m.By)
	case m.By == ByReview && m.Active:
		return fmt.Errorf("a review only leaves plan mode")
	case m.By == ByReview && m.Call == "":
		return fmt.Errorf("a review names its exit_plan_mode call")
	case m.By != ByReview && m.Call != "":
		return fmt.Errorf("only a review names a call")
	}
	return nil
}

var modeType = event.MustDefine(event.Default(), event.Spec[Mode]{Name: "plan/mode", Version: 1})

// ModeType is the name of the plan/mode event.
func ModeType() string { return modeType.Name() }

// The plan error codes.
const (
	// CodeStateCorrupt is a plan fold that met a malformed record.
	CodeStateCorrupt herr.Reason = "plan/state-corrupt"
	// CodeInvalid is a malformed selection.
	CodeInvalid herr.Reason = "plan/invalid"
	// CodeNoSession is a session that is not live here.
	CodeNoSession herr.Reason = "plan/no-session"
)

// State is the plan fold: whether plan mode is on, the origin of the change
// that set it, and whether it was ever on (exit_plan_mode stays offered once
// it was). Once corrupt it stays corrupt.
type State struct {
	Active     bool   `json:"active,omitempty"`
	EverActive bool   `json:"everActive,omitempty"`
	By         By     `json:"by,omitempty"`
	Corrupt    string `json:"corrupt,omitempty"`
}

func (s State) apply(m Mode) State {
	return State{Active: m.Active, EverActive: s.EverActive || m.Active, By: m.By}
}

// Fold is the plan fold: strict, stored, rebuilt from the log.
func Fold() views.Definition[State] {
	return views.Definition[State]{
		Key: FoldKey, Version: 1, Stored: true, Types: []string{modeType.Name()},
		Init: func(session.Header) State { return State{} },
		Apply: func(s State, ev event.Event) (State, bool) {
			if s.Corrupt != "" {
				return s, false
			}
			m, err := modeType.As(ev)
			if err == nil {
				err = m.validate()
			}
			if err != nil {
				return State{Corrupt: fmt.Sprintf("malformed plan/mode: %v", err)}, true
			}
			return s.apply(m), true
		},
	}
}

// Sessions finds a live session; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Controller is plan.Key's service: the plan state of each live session and
// its changes, each appended at once.
type Controller struct {
	reg      *views.Registry
	h        views.Handle[State]
	sessions Sessions
	mu       sync.Mutex
	// OnChange, when set, follows each appended change.
	OnChange func(id session.ID, st State)

	subMu   sync.Mutex
	subNext int
	subs    map[int]func(id session.ID, st State)
}

// OnChanged calls fn after each appended change, after OnChange; the func
// it returns stops the calls.
func (c *Controller) OnChanged(fn func(id session.ID, st State)) func() {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	if c.subs == nil {
		c.subs = map[int]func(session.ID, State){}
	}
	k := c.subNext
	c.subNext++
	c.subs[k] = fn
	return func() {
		c.subMu.Lock()
		defer c.subMu.Unlock()
		delete(c.subs, k)
	}
}

func (c *Controller) changed(id session.ID, st State) {
	if c.OnChange != nil {
		c.OnChange(id, st)
	}
	c.subMu.Lock()
	fns := make([]func(session.ID, State), 0, len(c.subs))
	for _, fn := range c.subs {
		fns = append(fns, fn)
	}
	c.subMu.Unlock()
	for _, fn := range fns {
		fn(id, st)
	}
}

// New is the controller over the live sessions, registering the plan fold
// on reg.
func New(reg *views.Registry, sessions Sessions) (*Controller, error) {
	h, err := views.Ensure(reg, Fold())
	if err != nil {
		return nil, err
	}
	return &Controller{reg: reg, h: h, sessions: sessions}, nil
}

// State is the plan state of session id; a corrupt fold is
// plan/state-corrupt.
func (c *Controller) State(ctx context.Context, id session.ID) (State, error) {
	_, st, err := c.state(ctx, id)
	return st, err
}

func (c *Controller) state(ctx context.Context, id session.ID) (session.Session, State, error) {
	sess, ok := c.sessions.Get(id)
	if !ok || sess == nil {
		return nil, State{}, herr.Newf(CodeNoSession, "session %s is not live here", id)
	}
	st, err := c.Stored(ctx, sess)
	return sess, st, err
}

// Stored is the plan state of sess, live here or not, as its log holds it:
// what a page shows before the session is resumed.
func (c *Controller) Stored(ctx context.Context, sess session.ReadSession) (State, error) {
	snap, err := c.reg.Read(ctx, sess, FoldKey)
	if err != nil {
		return State{}, err
	}
	st, err := c.h.Get(snap)
	if err != nil {
		return State{}, err
	}
	if st.Corrupt != "" {
		return State{}, herr.Newf(CodeStateCorrupt, "%s", st.Corrupt)
	}
	return st, nil
}

// Set appends m to session id at once, open turn or not; a selection that
// changes nothing appends nothing. It reports the state after.
func (c *Controller) Set(ctx context.Context, id session.ID, m Mode) (State, error) {
	if err := m.validate(); err != nil {
		return State{}, herr.Wrap(CodeInvalid, err, "the plan mode selection is malformed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	sess, st, err := c.state(ctx, id)
	if err != nil {
		return State{}, err
	}
	if st.Active == m.Active {
		return st, nil
	}
	d, err := modeType.Draft(m)
	if err == nil {
		_, err = sess.Append(ctx, d)
	}
	if err != nil {
		return State{}, err
	}
	st = st.apply(m)
	c.changed(id, st)
	return st, nil
}
