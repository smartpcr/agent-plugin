// Package scheduletools is tool.schedule (DH-D-JOBS-6): schedule_create,
// schedule_list, schedule_view and schedule_edit over the schedule service,
// with the authority of DH-ADR-JOBS-8. A session manages the schedules it
// created or receives (authority/other-session); a delegated agent is not
// shown the tools and the store refuses it; a change is allowed in a human
// turn, a turn a schedule's delivery opened may change that schedule only,
// and anything else is an Ask, which with no answerer is denied.
package scheduletools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/authority"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The model-facing names.
const (
	CreateName = "schedule_create"
	ListName   = "schedule_list"
	ViewName   = "schedule_view"
	EditName   = "schedule_edit"
)

// PolicyName is the tools' policy listener in tools.Decide.
const PolicyName = "tool.schedule/authority"

// The target words schedule_create takes.
const (
	TargetThisSession = "this_session"
	TargetNewOnce     = "new_once"
	TargetNew         = "new"
)

// ViewDeliveries is how many deliveries schedule_view shows.
const ViewDeliveries = 5

// Depth is a live agent's delegation depth.
type Depth func(agent.Ref) (int, error)

// Set is the four tools over one service.
type Set struct {
	svc   *schedule.Service
	depth Depth
	turns *Turns
}

// New is the tool set over svc; depth finds a caller's delegation depth and
// turns what opened its turn.
func New(svc *schedule.Service, depth Depth, turns *Turns) *Set {
	return &Set{svc: svc, depth: depth, turns: turns}
}

// CreateIn is schedule_create's input.
type CreateIn struct {
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
	// RRule is an RFC 5545 rule with its DTSTART line.
	RRule              string `json:"rrule"`
	Target             string `json:"target"`
	ExpireAfterSeconds int    `json:"expire_after_seconds,omitempty"`
}

// ListIn is schedule_list's input.
type ListIn struct {
	Active bool `json:"active,omitempty"`
	Limit  int  `json:"limit,omitempty"`
	Offset int  `json:"offset,omitempty"`
}

// ViewIn is schedule_view's input.
type ViewIn struct {
	ID string `json:"id"`
}

// EditIn is schedule_edit's input; an update changes the fields that are not
// empty.
type EditIn struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Title  string `json:"title,omitempty"`
	Prompt string `json:"prompt,omitempty"`
	RRule  string `json:"rrule,omitempty"`
	// ExpireAfterSeconds, when positive, replaces the expiry.
	ExpireAfterSeconds int   `json:"expire_after_seconds,omitempty"`
	ExpectedRevision   int64 `json:"expectedRevision,omitempty"`
}

// Summary is one schedule as a tool shows it.
type Summary struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Prompt   string `json:"prompt,omitempty"`
	Rule     string `json:"rule"`
	Target   string `json:"target"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	NextAt   string `json:"next_at,omitempty"`
	Revision int64  `json:"revision"`
	Error    string `json:"error,omitempty"`
}

// CreateOut is schedule_create's result.
type CreateOut struct {
	Schedule Summary `json:"schedule"`
	// Firing says whether this host fires schedules; when not, a delivery
	// waits for a host that does.
	Firing bool `json:"firing"`
}

// ListOut is schedule_list's result.
type ListOut struct {
	Schedules []Summary `json:"schedules"`
}

// DeliveryOut is one delivery as schedule_view shows it.
type DeliveryOut struct {
	Occurrence string `json:"occurrence"`
	State      string `json:"state"`
	Session    string `json:"session,omitempty"`
	Missed     int    `json:"missed,omitempty"`
}

// ViewOut is schedule_view's result.
type ViewOut struct {
	Schedule   Summary       `json:"schedule"`
	HostTime   string        `json:"host_time"`
	Deliveries []DeliveryOut `json:"deliveries"`
}

// EditOut is schedule_edit's result: the schedule, or for a delete Deleted
// and whether a queued message was retracted.
type EditOut struct {
	Schedule  *Summary `json:"schedule,omitempty"`
	Deleted   bool     `json:"deleted,omitempty"`
	Retracted bool     `json:"retracted,omitempty"`
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func summary(s schedule.Schedule) Summary {
	rule := string(s.Timing.Kind)
	if r, err := s.Timing.Rule(); err == nil {
		rule = r.Expression()
	}
	target := string(s.Target.Kind)
	if s.Target.Kind == schedule.TargetSession {
		target = s.Target.Session
	}
	return Summary{ID: string(s.ID), Title: s.Title, Prompt: s.Prompt, Rule: rule, Target: target,
		Status: string(s.Status), Reason: s.StatusReason, NextAt: stamp(s.NextAt), Revision: s.Revision, Error: s.Err}
}

// caller is the schedule caller ref is: its session and delegation depth.
func (s *Set) caller(ref agent.Ref) (schedule.Caller, error) {
	d, err := s.depth(ref)
	if err != nil {
		return schedule.Caller{}, err
	}
	return schedule.Caller{Session: string(ref.Session), Depth: d}, nil
}

// Create is schedule_create's body.
func (s *Set) Create(ctx context.Context, in CreateIn, run tools.Run) (CreateOut, error) {
	by, err := s.caller(run.Agent)
	if err != nil {
		return CreateOut{}, err
	}
	var t schedule.Target
	switch in.Target {
	case TargetThisSession, "":
		t = schedule.Target{Kind: schedule.TargetSession, Session: by.Session}
	case TargetNewOnce:
		t = schedule.Target{Kind: schedule.TargetNewOnce}
	case TargetNew:
		t = schedule.Target{Kind: schedule.TargetNew}
	default:
		// A session id: the store refuses any but the caller's own
		// (authority/other-session).
		t = schedule.Target{Kind: schedule.TargetSession, Session: in.Target}
	}
	if in.ExpireAfterSeconds < 0 {
		return CreateOut{}, schedule.Errorf(schedule.CodeInvalid, "expire_after_seconds is negative")
	}
	st := s.svc.Store()
	sch, err := st.Create(ctx, by, schedule.CreateRequest{Title: in.Title, Prompt: in.Prompt, Target: t,
		Timing:      schedule.Timing{Kind: schedule.KindRRule, Expr: in.RRule},
		ExpireAfter: time.Duration(in.ExpireAfterSeconds) * time.Second})
	if err != nil {
		return CreateOut{}, err
	}
	s.svc.Wake()
	return CreateOut{Schedule: summary(sch), Firing: st.Config().Fire}, nil
}

// List is schedule_list's body: the caller's schedules, without prompts.
func (s *Set) List(ctx context.Context, in ListIn, run tools.Run) (ListOut, error) {
	by, err := s.caller(run.Agent)
	if err != nil {
		return ListOut{}, err
	}
	q := schedule.Query{Limit: in.Limit, Offset: in.Offset}
	if in.Active {
		q.Status = schedule.StatusActive
	}
	rows, err := s.svc.Store().List(ctx, by, q)
	if err != nil {
		return ListOut{}, err
	}
	out := ListOut{Schedules: []Summary{}}
	for _, r := range rows {
		out.Schedules = append(out.Schedules, summary(r))
	}
	return out, nil
}

// View is schedule_view's body.
func (s *Set) View(ctx context.Context, in ViewIn, run tools.Run) (ViewOut, error) {
	by, err := s.caller(run.Agent)
	if err != nil {
		return ViewOut{}, err
	}
	st := s.svc.Store()
	sch, err := st.Get(ctx, by, schedule.ID(in.ID))
	if err != nil {
		return ViewOut{}, err
	}
	hist, err := st.History(ctx, by, sch.ID, ViewDeliveries)
	if err != nil {
		return ViewOut{}, err
	}
	out := ViewOut{Schedule: summary(sch), HostTime: stamp(st.Now()), Deliveries: []DeliveryOut{}}
	for _, d := range hist {
		out.Deliveries = append(out.Deliveries, DeliveryOut{Occurrence: stamp(d.Occurrence), State: string(d.State),
			Session: d.TargetSession, Missed: d.Missed})
	}
	return out, nil
}

// Edit is schedule_edit's body.
func (s *Set) Edit(ctx context.Context, in EditIn, run tools.Run) (EditOut, error) {
	by, err := s.caller(run.Agent)
	if err != nil {
		return EditOut{}, err
	}
	r := schedule.EditRequest{ID: schedule.ID(in.ID), Action: schedule.Action(in.Action),
		ExpectedRevision: in.ExpectedRevision}
	if in.Title != "" {
		r.Title = &in.Title
	}
	if in.Prompt != "" {
		r.Prompt = &in.Prompt
	}
	if in.RRule != "" {
		r.Timing = &schedule.Timing{Kind: schedule.KindRRule, Expr: in.RRule}
	}
	if in.ExpireAfterSeconds > 0 {
		d := time.Duration(in.ExpireAfterSeconds) * time.Second
		r.ExpireAfter = &d
	}
	sch, n, err := s.svc.Edit(ctx, by, r)
	if err != nil {
		return EditOut{}, err
	}
	if r.Action == schedule.ActionDelete {
		return EditOut{Deleted: true, Retracted: n > 0}, nil
	}
	sum := summary(sch)
	return EditOut{Schedule: &sum, Retracted: n > 0}, nil
}

// Visible is the tools' When: a delegated agent is not shown them.
func (s *Set) Visible(t tools.Target) (bool, error) {
	d, err := s.depth(t.Agent)
	if err != nil {
		return false, err
	}
	return d == 0, nil
}

func editOf(v any) (EditIn, bool) {
	switch in := v.(type) {
	case EditIn:
		return in, true
	case *EditIn:
		if in != nil {
			return *in, true
		}
	}
	return EditIn{}, false
}

// Policy is the tools' policy listener (DH-ADR-JOBS-8): schedule_create and
// schedule_edit are allowed in a human turn; in a turn a delivery of
// schedule S opened, schedule_edit of S is allowed; a delegated agent is
// denied; any other change is an Ask. Reads are not its concern.
func (s *Set) Policy(_ context.Context, c tools.Call) tools.Decision {
	if c.Name() != CreateName && c.Name() != EditName {
		return tools.Allow()
	}
	d, err := s.depth(c.Agent())
	if err != nil {
		return tools.Deny(tools.Code(authority.CodeDelegated), err.Error())
	}
	if err := authority.Undelegated(authority.Principal{Session: string(c.Agent().Session), Depth: d}); err != nil {
		return tools.Deny(tools.Code(authority.CodeDelegated), err.Error())
	}
	turn := s.turns.Of(c.Agent())
	if turn.Human {
		return tools.Allow()
	}
	in, isEdit := editOf(c.Input())
	if c.Name() == EditName && isEdit && turn.Schedule != "" && in.ID == string(turn.Schedule) {
		return tools.Allow()
	}
	what := "create a schedule"
	if isEdit {
		what = fmt.Sprintf("%s schedule %s", in.Action, in.ID)
	}
	return tools.Ask("a schedule change outside a human turn needs approval", "The agent asks to "+what+".")
}

// Declarations are the four tools, hidden from a delegated agent.
func (s *Set) Declarations() []*tools.Declaration {
	free := tools.Free
	return []*tools.Declaration{
		tools.Define(tools.Spec[CreateIn, CreateOut]{Name: CreateName,
			Description: "Create a schedule that sends prompt to a session on an RFC 5545 rule (DTSTART and RRULE lines). " +
				"target is this_session, new_once (one new session, reused) or new (a new session each time).",
			Run: s.Create, When: s.Visible, Effects: []tools.Effect{tools.EffectSession}}),
		tools.Define(tools.Spec[ListIn, ListOut]{Name: ListName,
			Description: "List the schedules this session created or receives, without their prompts.",
			Run:         s.List, When: s.Visible, Overlap: func(ListIn) tools.Overlap { return free },
			Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[ViewIn, ViewOut]{Name: ViewName,
			Description: "Show one schedule with the host time, its next occurrence and its last five deliveries.",
			Run:         s.View, When: s.Visible, Overlap: func(ViewIn) tools.Overlap { return free },
			Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[EditIn, EditOut]{Name: EditName,
			Description: "Change a schedule: action update (title, prompt, rrule, expire_after_seconds), pause, resume or delete. " +
				"expectedRevision refuses the change when the schedule changed since you read it.",
			Run: s.Edit, When: s.Visible, Effects: []tools.Effect{tools.EffectSession}}),
	}
}

// Turn is what opened an agent's open turn.
type Turn struct {
	// Human: a message with source kind user entered the turn.
	Human bool
	// Schedule is the schedule whose delivery opened the turn, "" for none.
	Schedule schedule.ID
}

// Turns follows the inboxes of the agents it watches: a claim of a next-turn
// message opens a turn, and a user message claimed into it makes it human.
// An agent it does not watch, or a turn opened before it watched, is neither.
type Turns struct {
	mu    sync.Mutex
	lists map[string]agent.List // message id -> the list it was sent on
	open  map[agent.Ref]Turn
	stops map[agent.Ref]func()
}

// NewTurns is an empty tracker.
func NewTurns() *Turns {
	return &Turns{lists: map[string]agent.List{}, open: map[agent.Ref]Turn{}, stops: map[agent.Ref]func(){}}
}

// Of is ref's open turn as far as t has seen.
func (t *Turns) Of(ref agent.Ref) Turn {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.open[ref]
}

// Watch follows in, ref's inbox, until Unwatch.
func (t *Turns) Watch(ref agent.Ref, in *agent.Inbox) {
	stopSend := in.OnSend(func(l agent.List, m agent.InboxMessage) {
		t.mu.Lock()
		t.lists[m.ID] = l
		t.mu.Unlock()
	})
	stopClaim := in.OnClaim(func(ms []agent.InboxMessage) { t.claimed(ref, ms) })
	t.mu.Lock()
	for _, l := range []agent.List{agent.ListNextTurn, agent.ListNextStep} {
		for _, m := range in.Pending(l) {
			t.lists[m.ID] = l
		}
	}
	t.stops[ref] = func() { stopSend(); stopClaim() }
	t.mu.Unlock()
}

// Unwatch stops following ref.
func (t *Turns) Unwatch(ref agent.Ref) {
	t.mu.Lock()
	stop := t.stops[ref]
	delete(t.stops, ref)
	delete(t.open, ref)
	t.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (t *Turns) claimed(ref agent.Ref, ms []agent.InboxMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range ms {
		l, known := t.lists[m.ID]
		delete(t.lists, m.ID)
		cur := t.open[ref]
		// An unknown list is taken as a new turn: it cannot carry over a
		// human or waking mark it did not see.
		if !known || l == agent.ListNextTurn {
			cur = Turn{}
			if m.Source == schedule.SourceSchedule {
				cur.Schedule = schedule.ID(strings.TrimPrefix(m.By, "schedule:"))
			}
		}
		if authority.HumanTurn(m.Source) {
			cur.Human = true
		}
		t.open[ref] = cur
	}
}
