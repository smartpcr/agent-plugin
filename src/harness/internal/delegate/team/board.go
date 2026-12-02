// Package team is the agent team board (DH-D-SUBAGENT-9, subagent-team.md
// §6.2 "Team rules"): a task list a delegation tree shares, kept as
// log-only, state-carrying records in the tree root's log. team/mode switches
// the board on or off; team/task carries one whole task at one revision, with
// the actor that made it, so the teamBoard fold is the last record of each
// task. A mutation is validated under the root's mutex against the folded
// board, appended and flushed; a failed flush is team/persistence-unconfirmed
// with the id and revision it would have had. No mutation wakes an agent.
//
// An actor is an agent of the tree or an owner principal (the person or
// program owning the root conversation, which acts with the root's
// authority). Write scopes are advisory: the board stores them and enforces
// nothing.
package team

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Status is a task's state.
type Status string

const (
	StatusPending    Status = "pending"
	StatusInProgress Status = "in_progress"
	StatusCompleted  Status = "completed"
)

// Actor is who changes the board: an agent of the tree, or an owner
// principal acting with the root's authority.
type Actor struct {
	Agent     session.ID `json:"agent,omitempty"`
	Principal string     `json:"principal,omitempty"`
}

func (a Actor) String() string {
	if a.Principal != "" {
		return "principal " + strconv.Quote(a.Principal)
	}
	return "agent " + strconv.Quote(string(a.Agent))
}

// Task is one task at one revision, as team/task records it.
type Task struct {
	ID          string     `json:"id"`
	Revision    int        `json:"revision"`
	Subject     string     `json:"subject"`
	Description string     `json:"description,omitempty"`
	Status      Status     `json:"status"`
	Owner       session.ID `json:"owner,omitempty"`
	BlockedBy   []string   `json:"blockedBy,omitempty"`
	WriteScopes []string   `json:"writeScopes,omitempty"`
	Deleted     bool       `json:"deleted,omitempty"`
	// Actor made this revision; empty for a release the board made itself.
	Actor Actor `json:"actor,omitzero"`
	// Cause names why the board released the owner (releaseOnOwnerFailure).
	Cause string `json:"cause,omitempty"`
}

// Mode is team/mode: the board switched on or off.
type Mode struct {
	On    bool  `json:"on"`
	Actor Actor `json:"actor"`
}

// The board's events: log-only, Detached records in the tree root's log. The
// names are literals for the inventory scan.
var (
	ModeType = event.MustDefine(event.Default(), event.Spec[Mode]{Name: "team/mode", Version: 1,
		Detached: true, NoSources: true,
		Validate: func(m Mode) error {
			if m.Actor == (Actor{}) {
				return errors.New("team/mode: an actor is required")
			}
			return nil
		}})
	TaskType = event.MustDefine(event.Default(), event.Spec[Task]{Name: "team/task", Version: 1,
		Detached: true, NoSources: true,
		Validate: func(t Task) error {
			if t.ID == "" || t.Revision < 1 || t.Status == "" {
				return errors.New("team/task: id, a revision from 1 and status are required")
			}
			if t.Actor == (Actor{}) && t.Cause == "" {
				return errors.New("team/task: an actor or a release cause is required")
			}
			return nil
		}})
)

// Code is a board refusal's reason.
type Code string

const (
	CodeStale       Code = "team/stale-revision"
	CodeCycle       Code = "team/cycle"
	CodeNotReady    Code = "team/not-ready"
	CodeNotAllowed  Code = "team/not-allowed"
	CodeNotFound    Code = "team/not-found"
	CodeInvalid     Code = "team/invalid"
	CodeModeOff     Code = "team/mode-off"
	CodeConfirm     Code = "team/confirm-needed"
	CodeUnconfirmed Code = "team/persistence-unconfirmed"
	CodeUnavailable Code = "team/board-unavailable"
)

// Error is a refused or unconfirmed board call. ID and Revision name the
// task and its current revision (stale-revision) or the revision a mutation
// would have had (persistence-unconfirmed).
type Error struct {
	Code     Code
	Msg      string
	ID       string
	Revision int
	Err      error
}

func (e *Error) Error() string {
	s := string(e.Code) + ": " + e.Msg
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches on Code, so errors.Is(err, &Error{Code: c}) tests the reason.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

func refuse(c Code, id string, rev int, format string, args ...any) *Error {
	return &Error{Code: c, ID: id, Revision: rev, Msg: fmt.Sprintf(format, args...)}
}

// Op is a team_task_update operation.
type Op string

const (
	OpClaim    Op = "claim"
	OpRelease  Op = "release"
	OpEdit     Op = "edit"
	OpSetDeps  Op = "set_dependencies"
	OpComplete Op = "complete"
	OpReopen   Op = "reopen"
	OpReassign Op = "reassign"
	OpDelete   Op = "delete"
)

// Update is one team_task_update call.
type Update struct {
	ID               string
	Op               Op
	ExpectedRevision int
	// Edit's fields; a nil value keeps the current one.
	Subject     *string
	Description *string
	WriteScopes []string
	// BlockedBy is set_dependencies' new blocker list.
	BlockedBy []string
	// Owner is reassign's new owner.
	Owner session.ID
}

// New is one team_task_create call.
type New struct {
	Subject     string
	Description string
	BlockedBy   []string
	WriteScopes []string
}

// Filter is a team_task_list query; zero fields match everything.
type Filter struct {
	Status  Status
	Owner   session.ID
	Unowned bool
	Ready   bool
}

// View is a task as the tools show it: the owner by name.
type View struct {
	Task
	OwnerName string `json:"ownerName,omitempty"`
	Ready     bool   `json:"ready"`
}

// MembersFunc lists the tree of root (subagent.Runtime.Tree); the first
// member is the root.
type MembersFunc func(ctx context.Context, root session.ID) ([]subagent.Member, error)

// Board is the service behind team.Key.
type Board struct {
	sessions session.Service
	members  MembersFunc
	// flushFault, when set, replaces the flush's result (tests).
	flushFault func() error
	// maxTasks bounds the live tasks; 0 is DefaultMaxTasks.
	maxTasks int
	// release is releaseOnOwnerFailure: the first read of a root in this
	// process (its resume) releases the tasks of owners that failed while no
	// board watched, and every settlement does it again (Settle).
	release bool

	mu      sync.Mutex
	roots   map[session.ID]*sync.Mutex
	resumed map[session.ID]bool
}

// NewBoard is a board over sessions. members, when set, restricts actors and
// new owners to the root's tree and names owners in views.
func NewBoard(sessions session.Service, members MembersFunc) *Board {
	return &Board{sessions: sessions, members: members, roots: map[session.ID]*sync.Mutex{}, resumed: map[session.ID]bool{}}
}

// ReleasingOnOwnerFailure turns releaseOnOwnerFailure on and returns b.
func (b *Board) ReleasingOnOwnerFailure() *Board { b.release = true; return b }

func (b *Board) lock(root session.ID) func() {
	b.mu.Lock()
	m, ok := b.roots[root]
	if !ok {
		m = &sync.Mutex{}
		b.roots[root] = m
	}
	b.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// withRoot calls fn with root's log, held or opened for reading.
func (b *Board) withRoot(ctx context.Context, root session.ID, fn func(session.ReadSession) error) error {
	if b.sessions == nil {
		return refuse(CodeUnavailable, "", 0, "no session service keeps the board")
	}
	if s, ok := b.sessions.Get(root); ok {
		return fn(s)
	}
	r, done, err := b.sessions.OpenRead(ctx, root)
	if err != nil {
		return &Error{Code: CodeUnavailable, Msg: fmt.Sprintf("reading root %q", root), Err: err}
	}
	defer done()
	return fn(r)
}

// read is root's board; the caller holds root's lock. With release on, the
// first read of root in this process runs the release derivation over its
// ledger, so a tree resumed after its owner failed unwatched is released
// before anyone sees it.
func (b *Board) read(ctx context.Context, root session.ID) (State, error) {
	var s State
	var l subagent.Ledger
	b.mu.Lock()
	resume := b.release && !b.resumed[root]
	b.mu.Unlock()
	err := b.withRoot(ctx, root, func(r session.ReadSession) error {
		var err error
		if s, err = ReadBoard(ctx, r); err != nil || !resume {
			return err
		}
		l, err = subagent.ReadLedger(ctx, r)
		return err
	})
	if err != nil || !resume {
		return s, err
	}
	if _, err := b.releaseFailed(ctx, root, &s, l); err != nil {
		return s, err
	}
	b.mu.Lock()
	b.resumed[root] = true
	b.mu.Unlock()
	return s, nil
}

func member(ms []subagent.Member, id session.ID) bool {
	return slices.ContainsFunc(ms, func(m subagent.Member) bool { return m.Session == id })
}

// access is an admitted actor's standing in one root's tree.
type access struct {
	members []subagent.Member // nil without a members seam
	root    bool              // root authority: the root agent or a principal
}

// admit checks a belongs to root's tree.
func (b *Board) admit(ctx context.Context, root session.ID, a Actor) (access, error) {
	var ac access
	if b.members != nil {
		ms, err := b.members(ctx, root)
		if err != nil {
			return ac, &Error{Code: CodeUnavailable, Msg: fmt.Sprintf("listing the tree of %q", root), Err: err}
		}
		ac.members = ms
	}
	switch {
	case a.Principal != "" && a.Agent != "":
		return ac, refuse(CodeInvalid, "", 0, "an actor is an agent or a principal, not both")
	case a.Principal != "" || (a.Agent != "" && a.Agent == root):
		ac.root = true
	case a.Agent == "":
		return ac, refuse(CodeInvalid, "", 0, "an actor is required")
	case ac.members != nil && !member(ac.members, a.Agent):
		return ac, refuse(CodeNotAllowed, "", 0, "%s is not in the tree of %q", a, root)
	}
	return ac, nil
}

// open admits a and reads the board, which must be on.
func (b *Board) open(ctx context.Context, root session.ID, a Actor) (access, State, error) {
	ac, err := b.admit(ctx, root, a)
	if err != nil {
		return ac, State{}, err
	}
	s, err := b.read(ctx, root)
	if err != nil {
		return ac, State{}, err
	}
	if !s.On {
		return ac, State{}, refuse(CodeModeOff, "", 0, "team mode is off for the tree of %q", root)
	}
	return ac, s, nil
}

// commit appends d to root's log and flushes it.
func (b *Board) commit(ctx context.Context, root session.ID, d event.Draft, id string, rev int) error {
	out, err := b.sessions.RecordLogOnly(ctx, root, []event.Draft{d}, session.LogOnlyOptions{})
	if err == nil && out.Route != session.LogOnlyApplied {
		err = fmt.Errorf("the root's log took the change as %s", out.Route)
	}
	if err != nil {
		return &Error{Code: CodeUnavailable, ID: id, Revision: rev, Msg: "the root's log did not take the change; nothing changed", Err: err}
	}
	if b.flushFault != nil {
		err = b.flushFault()
	} else if s, ok := b.sessions.Get(root); ok {
		_, err = s.Flush(ctx)
	}
	if err != nil {
		return &Error{Code: CodeUnconfirmed, ID: id, Revision: rev, Msg: "the change was appended but its flush failed", Err: err}
	}
	return nil
}

func (b *Board) commitTask(ctx context.Context, root session.ID, t Task) error {
	d, err := TaskType.Draft(t)
	if err != nil {
		return &Error{Code: CodeInvalid, ID: t.ID, Revision: t.Revision, Msg: "drafting team/task", Err: err}
	}
	return b.commit(ctx, root, d, t.ID, t.Revision)
}

// Mode reports whether the board of root is on.
func (b *Board) Mode(ctx context.Context, root session.ID) (bool, error) {
	unlock := b.lock(root)
	defer unlock()
	s, err := b.read(ctx, root)
	return s.On, err
}

// SetMode switches the board of root; only root authority switches. Once the
// root has recorded a model request, a switch changes the tools of a
// conversation in progress, so it needs confirmed (team/confirm-needed).
func (b *Board) SetMode(ctx context.Context, root session.ID, a Actor, on, confirmed bool) error {
	unlock := b.lock(root)
	defer unlock()
	ac, err := b.admit(ctx, root, a)
	if err != nil {
		return err
	}
	if !ac.root {
		return refuse(CodeNotAllowed, "", 0, "only the root or an owner principal switches team mode")
	}
	s, err := b.read(ctx, root)
	if err != nil || s.On == on {
		return err
	}
	if s.Requested && !confirmed {
		return refuse(CodeConfirm, "", 0, "root %q has made a model request; switching team mode changes its tools", root)
	}
	d, err := ModeType.Draft(Mode{On: on, Actor: a})
	if err != nil {
		return err
	}
	return b.commit(ctx, root, d, "", 0)
}

// Create adds an unowned pending task at revision 1.
func (b *Board) Create(ctx context.Context, root session.ID, a Actor, n New) (View, error) {
	unlock := b.lock(root)
	defer unlock()
	ac, s, err := b.open(ctx, root, a)
	if err != nil {
		return View{}, err
	}
	if n.Subject == "" {
		return View{}, refuse(CodeInvalid, "", 0, "a task needs a subject")
	}
	limit := b.maxTasks
	if limit <= 0 {
		limit = DefaultMaxTasks
	}
	if live := s.live(); live >= limit {
		return View{}, refuse(CodeInvalid, "", 0, "the board holds its maximum of %d tasks", limit)
	}
	t := Task{ID: strconv.Itoa(len(s.Tasks) + 1), Revision: 1, Subject: n.Subject, Description: n.Description,
		Status: StatusPending, BlockedBy: slices.Clone(n.BlockedBy), WriteScopes: slices.Clone(n.WriteScopes), Actor: a}
	if err := s.checkDeps(t.ID, n.BlockedBy); err != nil {
		return View{}, err
	}
	if err := b.commitTask(ctx, root, t); err != nil {
		return View{}, err
	}
	s.put(t)
	return s.view(t, ac.members), nil
}

// Get reads one live task.
func (b *Board) Get(ctx context.Context, root session.ID, a Actor, id string) (View, error) {
	unlock := b.lock(root)
	defer unlock()
	ac, s, err := b.open(ctx, root, a)
	if err != nil {
		return View{}, err
	}
	t, ok := s.Task(id)
	if !ok || t.Deleted {
		return View{}, refuse(CodeNotFound, id, 0, "no task %q", id)
	}
	return s.view(t, ac.members), nil
}

// List is every live task f matches, in creation order.
func (b *Board) List(ctx context.Context, root session.ID, a Actor, f Filter) ([]View, error) {
	unlock := b.lock(root)
	defer unlock()
	ac, s, err := b.open(ctx, root, a)
	if err != nil {
		return nil, err
	}
	var out []View
	for _, t := range s.Tasks {
		v := s.view(t, ac.members)
		if t.Deleted || (f.Status != "" && t.Status != f.Status) || (f.Owner != "" && t.Owner != f.Owner) ||
			(f.Unowned && t.Owner != "") || (f.Ready && !v.Ready) {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

// Update applies one operation at u.ExpectedRevision; a stale one is refused
// with the task's current revision.
func (b *Board) Update(ctx context.Context, root session.ID, a Actor, u Update) (View, error) {
	unlock := b.lock(root)
	defer unlock()
	ac, s, err := b.open(ctx, root, a)
	if err != nil {
		return View{}, err
	}
	t, ok := s.Task(u.ID)
	if !ok || t.Deleted {
		return View{}, refuse(CodeNotFound, u.ID, 0, "no task %q", u.ID)
	}
	if u.ExpectedRevision != t.Revision {
		return View{}, refuse(CodeStale, t.ID, t.Revision, "task %q is at revision %d, not %d", t.ID, t.Revision, u.ExpectedRevision)
	}
	owner := a.Agent != "" && t.Owner == a.Agent
	if u.Op != OpClaim && !ac.root && !owner {
		return View{}, refuse(CodeNotAllowed, t.ID, t.Revision, "only the owner or the root may %s task %q", u.Op, t.ID)
	}
	next := t
	next.Revision, next.Actor, next.Cause = t.Revision+1, a, ""
	switch u.Op {
	case OpClaim:
		switch {
		case a.Agent == "":
			return View{}, refuse(CodeNotAllowed, t.ID, t.Revision, "only an agent claims a task")
		case t.Owner != "" || t.Status != StatusPending:
			return View{}, refuse(CodeNotAllowed, t.ID, t.Revision, "task %q is %s and owned by %q", t.ID, t.Status, t.Owner)
		case !s.ready(t):
			return View{}, refuse(CodeNotReady, t.ID, t.Revision, "task %q has unfinished blockers", t.ID)
		}
		next.Owner, next.Status = a.Agent, StatusInProgress
	case OpRelease:
		next.Owner, next.Status = "", releasedStatus(t.Status)
	case OpEdit:
		if u.Subject != nil {
			if *u.Subject == "" {
				return View{}, refuse(CodeInvalid, t.ID, t.Revision, "a task needs a subject")
			}
			next.Subject = *u.Subject
		}
		if u.Description != nil {
			next.Description = *u.Description
		}
		if u.WriteScopes != nil {
			next.WriteScopes = slices.Clone(u.WriteScopes)
		}
	case OpSetDeps:
		if err := s.checkDeps(t.ID, u.BlockedBy); err != nil {
			return View{}, err
		}
		next.BlockedBy = slices.Clone(u.BlockedBy)
	case OpComplete:
		switch {
		case t.Status == StatusCompleted:
			return View{}, refuse(CodeInvalid, t.ID, t.Revision, "task %q is already completed", t.ID)
		case !s.ready(t):
			return View{}, refuse(CodeNotReady, t.ID, t.Revision, "task %q has unfinished blockers", t.ID)
		}
		next.Status = StatusCompleted
	case OpReopen:
		if t.Status != StatusCompleted {
			return View{}, refuse(CodeInvalid, t.ID, t.Revision, "task %q is not completed", t.ID)
		}
		next.Status = StatusPending
		if t.Owner != "" {
			next.Status = StatusInProgress
		}
	case OpReassign:
		switch {
		case !ac.root:
			return View{}, refuse(CodeNotAllowed, t.ID, t.Revision, "only the root reassigns task %q", t.ID)
		case u.Owner == "":
			return View{}, refuse(CodeInvalid, t.ID, t.Revision, "reassign needs an owner")
		case ac.members != nil && !member(ac.members, u.Owner):
			return View{}, refuse(CodeNotAllowed, t.ID, t.Revision, "%q is not in the tree of %q", u.Owner, root)
		}
		next.Owner = u.Owner
		if next.Status == StatusPending {
			next.Status = StatusInProgress
		}
	case OpDelete:
		next.Deleted = true
	default:
		return View{}, refuse(CodeInvalid, t.ID, t.Revision, "unknown operation %q", u.Op)
	}
	if err := b.commitTask(ctx, root, next); err != nil {
		return View{}, err
	}
	s.put(next)
	return s.view(next, ac.members), nil
}

func releasedStatus(s Status) Status {
	if s == StatusInProgress {
		return StatusPending
	}
	return s
}

// ReleaseFailedOwners is releaseOnOwnerFailure: every live, unfinished task
// whose owner's latest run in l settled as anything but completed gets one
// release revision naming the cause. It runs at a settlement and when a
// resumed tree is found with such a task; a released task has no owner, so a
// second call over the same ledger records nothing.
func (b *Board) ReleaseFailedOwners(ctx context.Context, root session.ID, l subagent.Ledger) ([]Task, error) {
	unlock := b.lock(root)
	defer unlock()
	s, err := b.read(ctx, root)
	if err == nil {
		var out []Task
		if out, err = b.releaseFailed(ctx, root, &s, l); err == nil {
			return out, nil
		}
	}
	b.Rederive(root)
	return nil, err
}

// Rederive makes the next read of root run the release derivation again, so
// a settlement whose release failed (a transient read or commit error) is
// released then instead of being lost until a restart.
func (b *Board) Rederive(root session.ID) {
	b.mu.Lock()
	delete(b.resumed, root)
	b.mu.Unlock()
}

// releaseFailed is ReleaseFailedOwners over s; the caller holds root's lock.
func (b *Board) releaseFailed(ctx context.Context, root session.ID, s *State, l subagent.Ledger) ([]Task, error) {
	latest := map[session.ID]subagent.Run{}
	for _, r := range l.Runs {
		latest[r.Child] = r
	}
	var out []Task
	for _, t := range s.Tasks {
		r, ok := latest[t.Owner]
		if t.Deleted || t.Owner == "" || t.Status == StatusCompleted || !ok || !r.Settled || r.Stop == subagent.StopCompleted {
			continue
		}
		next := t
		next.Revision, next.Actor = t.Revision+1, Actor{}
		next.Owner, next.Status = "", releasedStatus(t.Status)
		next.Cause = fmt.Sprintf("owner %q run %s settled %s", r.Name, r.Run, r.Stop)
		if err := b.commitTask(ctx, root, next); err != nil {
			return out, err
		}
		s.put(next)
		out = append(out, next)
	}
	return out, nil
}
