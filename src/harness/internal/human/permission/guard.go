package permission

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// GuardName is the auto guard's catalogue name and its id in tool results.
const GuardName = "permission.guard"

// The auto guard's refusals.
const (
	// CodeNoReviewer refuses a call of an auto session that no reviewer passed.
	CodeNoReviewer tools.Code = "permission/no-reviewer"
	// CodeUnreadable refuses a call whose session's selection cannot be read.
	CodeUnreadable tools.Code = "permission/selection-unreadable"
)

// Reviewer is the review layer of the preset auto (x.autoreview).
type Reviewer interface {
	// Reviewed reports whether the call id of ag was reviewed and not refused,
	// and forgets it: one review passes one call.
	Reviewed(ag agent.Ref, id string) bool
}

// ReviewerKey is the service a review layer provides.
var ReviewerKey = cordis.NewServiceKey[Reviewer]("permission.reviewer")

// Selections answers whether a session's tool calls need a review, reading each
// session's log once and then only what was added.
type Selections struct {
	mu   sync.Mutex
	seen map[session.ID]*selection
}

type selection struct {
	mu    sync.Mutex
	next  session.Offset
	state State
	auto  bool
}

// SelectionsKey is the service permission.guard provides. The agent driver waits
// for it, so no agent runs a tool before the guard is filed.
var SelectionsKey = cordis.NewServiceKey[*Selections]("permission.selections")

// NewSelections is an empty Selections.
func NewSelections() *Selections { return &Selections{seen: map[session.ID]*selection{}} }

// Auto reports whether rs is an auto session: its last selection is auto, or a
// switch away from auto has not recorded its sandbox mode yet, so a switch whose
// mode write was refused does not leave auto's access without its review.
func (s *Selections) Auto(ctx context.Context, rs session.ReadSession) (bool, error) {
	s.mu.Lock()
	e := s.seen[rs.ID()]
	if e == nil {
		e = &selection{}
		s.seen[rs.ID()] = e
	}
	s.mu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if rs.Len() < e.next {
		e.next, e.state, e.auto = 0, State{}, false
	}
	evs, err := rs.Read(ctx, e.next, 0)
	if err != nil {
		return false, fmt.Errorf("permission: read the log of session %s: %w", rs.ID(), err)
	}
	for _, ev := range evs {
		e.next = ev.Seq() + 1
		if !slices.Contains(knobTypes, ev.Type()) {
			continue
		}
		st, ok := apply(e.state, ev)
		if !ok {
			// Skipping it could miss a selection of auto.
			e.next = ev.Seq()
			return false, fmt.Errorf("permission: event %d (%s) of session %s does not decode", ev.Seq(), ev.Type(), rs.ID())
		}
		e.state = st
		switch {
		case st.Selected == Auto:
			e.auto = true
		case st.Mode == st.SelectedMode:
			e.auto = false
		}
	}
	return e.auto, nil
}

// wasAuto is the last answer of Auto for id, false when it has none.
func (s *Selections) wasAuto(id session.ID) bool {
	s.mu.Lock()
	e := s.seen[id]
	s.mu.Unlock()
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.auto
}

func (s *Selections) forget(id session.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seen, id)
}

// OfferAuto adds the preset auto (danger-full-access, ask) to the table while
// ctx's fiber lives; only a review layer calls it. An entry the operator named
// auto stands in its place. A second offer is refused.
func (s *Service) OfferAuto(ctx *cordis.Context) (*cordis.EffectHandle, error) {
	return ctx.Effect("permission.offer-auto", func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.auto {
			return nil, errors.New("permission: the preset auto is already offered")
		}
		s.auto = true
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.auto = false
			return nil
		}, nil
	})
}

func autoPreset() Preset {
	return Preset{Name: Auto, Mode: sandbox.DangerFullAccess, Approval: approval.PolicyAsk,
		Description: "Everything the user can do; a model reviews each tool call and a refused one is asked"}
}

// GuardComponent is permission.guard, mounted in every profile: a tool call of
// an auto session runs only when the mounted Reviewer passed it. A session that
// recorded auto therefore runs no tool once the review layer is gone, and a
// subagent of an auto session is itself recorded auto when it is created.
var GuardComponent = cordis.Define(GuardName, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	sel := NewSelections()
	if _, err := svc.Guard(ctx, GuardName, func(cctx context.Context, c tools.Call) *tools.Denial {
		return sel.check(cctx, ctx, sessions, c)
	}); err != nil {
		return err
	}
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		return sel.inherit(context.Background(), sessions, n)
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		sel.forget(n.Ref.Session)
		return nil
	}); err != nil {
		return err
	}
	_, err = SelectionsKey.Provide(ctx, sel)
	return err
}, cordis.WithInject(tools.Key.Name(), session.Key.Name()))

func (s *Selections) check(ctx context.Context, owner *cordis.Context, sessions Sessions, c tools.Call) *tools.Denial {
	h, ok := sessions.Get(c.Agent().Session)
	if !ok {
		// A session that never was live here recorded no preset; one that ended is
		// refused while its last reading is auto.
		if !s.wasAuto(c.Agent().Session) {
			return nil
		}
		return &tools.Denial{Code: CodeUnreadable, Reason: "the permission preset of this session cannot be read: the session is not live"}
	}
	auto, err := s.Auto(ctx, h)
	if err != nil {
		return &tools.Denial{Code: CodeUnreadable, Reason: "the permission preset of this session cannot be read: " + err.Error()}
	}
	if !auto {
		return nil
	}
	if r, ok := ReviewerKey.Lookup(owner); ok && r.Reviewed(c.Agent(), c.ID()) {
		return nil
	}
	return &tools.Denial{Code: CodeNoReviewer,
		Reason: "this session's permission preset is auto and no reviewer passed the call; switch to another preset with /permission"}
}

// inherit records auto on the session of a new subagent whose parent is auto,
// with the knobs the subagent already has: its sandbox is unchanged.
func (s *Selections) inherit(ctx context.Context, sessions Sessions, n agent.CreatedNotice) error {
	if n.Parent.IsZero() || n.Resume {
		return nil
	}
	parent, ok := sessions.Get(n.Parent.Session)
	if !ok {
		return fmt.Errorf("%w: parent session %s is not live", ErrNoSession, n.Parent.Session)
	}
	auto, err := s.Auto(ctx, parent)
	if err != nil || !auto {
		return err
	}
	child, ok := sessions.Get(n.Agent.Ref().Session)
	if !ok {
		return fmt.Errorf("%w: session %s is not live", ErrNoSession, n.Agent.Ref().Session)
	}
	ps, err := fold(ctx, parent)
	if err != nil {
		return err
	}
	cs, err := fold(ctx, child)
	if err != nil {
		return err
	}
	p := PresetSet{Preset: Auto, Mode: cs.Mode, Approval: cs.Approval, By: approval.By{Principal: PrincipalHarness}}
	if p.Mode == "" {
		p.Mode = ps.SelectedMode
	}
	if p.Approval == "" {
		p.Approval = ps.SelectedApproval
	}
	d, err := PresetType.Draft(p)
	if err == nil {
		_, err = child.Append(ctx, d)
	}
	if err != nil {
		return fmt.Errorf("permission: record auto on the subagent session %s: %w", child.ID(), err)
	}
	return nil
}
