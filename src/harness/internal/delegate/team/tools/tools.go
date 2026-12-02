// Package teamtools is team.tools (DH-D-SUBAGENT-9): the four task tools
// over team.Key and the team policy section. Visibility is resolved per step
// from the caller's root: while the root's team mode is off the tools and the
// policy are absent for the whole tree, and a call that still arrives is
// refused by the board with team/mode-off.
package teamtools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The tools' names.
const (
	CreateName = "team_task_create"
	GetName    = "team_task_get"
	ListName   = "team_task_list"
	UpdateName = "team_task_update"
)

// The bounds of a team_task_list page.
const (
	DefaultListLimit = 50
	MaxListLimit     = 100
)

// Policy is the team policy section's text, shown while the mode is on.
const Policy = `# Team board
Your delegation tree shares a task board. Use team_task_list to see the tasks and which are ready, team_task_create to add one, and team_task_update to claim, release, edit, complete, reopen or delete one; every update names the expected_revision it read, and a stale one is refused with the current revision, so read again and retry. Claim a ready unowned task before working on it, and complete it when done. Only the lead reassigns a task. Write scopes are advisory: keep your edits inside the scopes of the task you own. A board change does not wake anyone; send a message when another agent must act.`

// RootFunc is the root of agent's delegation tree. An agent outside any tree
// is an error that Is ErrNoTree (or subagent/not-in-tree); any other error is
// a failure to find out.
type RootFunc func(ctx context.Context, agent session.ID) (session.ID, error)

// ErrNoTree reports an agent outside any delegation tree.
var ErrNoTree = errors.New("teamtools: not in a delegation tree")

// Tools are the task tools of one composition.
type Tools struct {
	board *team.Board
	root  RootFunc
}

// New is the task tools over board.
func New(board *team.Board, root RootFunc) *Tools { return &Tools{board: board, root: root} }

// On reports whether agent's tree has the board on; an agent outside any tree
// has it off. A root or a board that cannot be read is an error, never "off":
// a storage failure fails the step's view (tools/activation-failed) rather
// than silently drop the team's tools and policy.
func (t *Tools) On(ctx context.Context, agent session.ID) (bool, error) {
	if agent == "" {
		return false, nil
	}
	root, err := t.root(ctx, agent)
	if errors.Is(err, ErrNoTree) || errors.Is(err, &subagent.Error{Code: subagent.CodeNotInTree}) {
		return false, nil
	}
	if err == nil && root == "" {
		return false, nil
	}
	if err != nil {
		return false, &team.Error{Code: team.CodeUnavailable, Msg: fmt.Sprintf("finding the tree of %q", agent), Err: err}
	}
	return t.board.Mode(ctx, root)
}

// PolicyFor is the policy text for agent: Policy while its tree's mode is
// on, otherwise empty, which leaves the section out; a failure to read the
// mode is the section's error.
func (t *Tools) PolicyFor(ctx context.Context, agent session.ID) (string, error) {
	on, err := t.On(ctx, agent)
	if err != nil || !on {
		return "", err
	}
	return Policy, nil
}

// call is the caller's root and actor.
func (t *Tools) call(ctx context.Context, run tools.Run) (session.ID, team.Actor, error) {
	root, err := t.root(ctx, run.Agent.Session)
	if err != nil {
		return "", team.Actor{}, &team.Error{Code: team.CodeUnavailable, Msg: fmt.Sprintf("finding the tree of %q", run.Agent.Session), Err: err}
	}
	return root, team.Actor{Agent: run.Agent.Session}, nil
}

// TaskOut is one task as the tools show it.
type TaskOut struct {
	ID          string   `json:"id"`
	Revision    int      `json:"revision"`
	Subject     string   `json:"subject"`
	Description string   `json:"description,omitempty"`
	Status      string   `json:"status"`
	Owner       string   `json:"owner,omitempty"`
	OwnerName   string   `json:"ownerName,omitempty"`
	BlockedBy   []string `json:"blockedBy,omitempty"`
	WriteScopes []string `json:"writeScopes,omitempty"`
	Ready       bool     `json:"ready"`
}

func out(v team.View) TaskOut {
	return TaskOut{ID: v.ID, Revision: v.Revision, Subject: v.Subject, Description: v.Description, Status: string(v.Status),
		Owner: string(v.Owner), OwnerName: v.OwnerName, BlockedBy: v.BlockedBy, WriteScopes: v.WriteScopes, Ready: v.Ready}
}

// CreateIn is team_task_create's arguments. A model-facing input type names
// one JSON type per field, which a Go slice does not, so lists are
// comma-separated.
type CreateIn struct {
	Subject     string `json:"subject" jsonschema:"what the task is, in a few words"`
	Description string `json:"description,omitempty"`
	BlockedBy   string `json:"blocked_by,omitempty" jsonschema:"comma-separated ids of the tasks that must complete first"`
	WriteScopes string `json:"write_scopes,omitempty" jsonschema:"comma-separated paths or globs the task will write (advisory)"`
}

// split is a comma-separated list's items, trimmed, without empty ones.
func split(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Create is team_task_create.
func (t *Tools) Create(ctx context.Context, in CreateIn, run tools.Run) (TaskOut, error) {
	root, a, err := t.call(ctx, run)
	if err != nil {
		return TaskOut{}, err
	}
	v, err := t.board.Create(ctx, root, a, team.New{Subject: in.Subject, Description: in.Description, BlockedBy: split(in.BlockedBy), WriteScopes: split(in.WriteScopes)})
	return out(v), err
}

// GetIn is team_task_get's arguments.
type GetIn struct {
	ID string `json:"id"`
}

// Get is team_task_get.
func (t *Tools) Get(ctx context.Context, in GetIn, run tools.Run) (TaskOut, error) {
	root, a, err := t.call(ctx, run)
	if err != nil {
		return TaskOut{}, err
	}
	v, err := t.board.Get(ctx, root, a, in.ID)
	return out(v), err
}

// ListIn is team_task_list's arguments.
type ListIn struct {
	Status  string `json:"status,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Unowned bool   `json:"unowned,omitempty"`
	Ready   bool   `json:"ready,omitempty"`
	Cursor  string `json:"cursor,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// ListOut is a page of tasks and the cursor of the next one.
type ListOut struct {
	Tasks  []TaskOut `json:"tasks"`
	Cursor string    `json:"cursor,omitempty"`
}

// List is team_task_list, a page at a time.
func (t *Tools) List(ctx context.Context, in ListIn, run tools.Run) (ListOut, error) {
	root, a, err := t.call(ctx, run)
	if err != nil {
		return ListOut{}, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, MaxListLimit)
	from := 0
	if in.Cursor != "" {
		if from, err = strconv.Atoi(in.Cursor); err != nil || from < 0 {
			return ListOut{}, &team.Error{Code: team.CodeInvalid, Msg: fmt.Sprintf("cursor %q", in.Cursor)}
		}
	}
	vs, err := t.board.List(ctx, root, a, team.Filter{Status: team.Status(in.Status), Owner: session.ID(in.Owner), Unowned: in.Unowned, Ready: in.Ready})
	if err != nil {
		return ListOut{}, err
	}
	res := ListOut{Tasks: []TaskOut{}}
	for i := from; i < len(vs) && len(res.Tasks) < limit; i++ {
		res.Tasks = append(res.Tasks, out(vs[i]))
	}
	if next := from + len(res.Tasks); next < len(vs) {
		res.Cursor = strconv.Itoa(next)
	}
	return res, nil
}

// UpdateIn is team_task_update's arguments.
type UpdateIn struct {
	ID               string `json:"id"`
	Op               string `json:"op" dsh:"enum=claim|release|edit|set_dependencies|complete|reopen|reassign|delete"`
	ExpectedRevision int    `json:"expected_revision"`
	Subject          string `json:"subject,omitempty" jsonschema:"edit: the new subject; empty keeps it"`
	Description      string `json:"description,omitempty" jsonschema:"edit: the new description; empty keeps it"`
	WriteScopes      string `json:"write_scopes,omitempty" jsonschema:"edit: the new comma-separated write scopes; empty keeps them"`
	BlockedBy        string `json:"blocked_by,omitempty" jsonschema:"set_dependencies: the comma-separated blocker ids; empty clears them"`
	Owner            string `json:"owner,omitempty" jsonschema:"reassign: the new owner's session id"`
}

// Update is team_task_update.
func (t *Tools) Update(ctx context.Context, in UpdateIn, run tools.Run) (TaskOut, error) {
	root, a, err := t.call(ctx, run)
	if err != nil {
		return TaskOut{}, err
	}
	u := team.Update{ID: in.ID, Op: team.Op(in.Op), ExpectedRevision: in.ExpectedRevision,
		BlockedBy: split(in.BlockedBy), WriteScopes: split(in.WriteScopes), Owner: session.ID(in.Owner)}
	if in.Subject != "" {
		u.Subject = &in.Subject
	}
	if in.Description != "" {
		u.Description = &in.Description
	}
	v, err := t.board.Update(ctx, root, a, u)
	return out(v), err
}

// Declarations are the four tools, each shown only while the caller's tree
// has the board on.
func (t *Tools) Declarations() []*tools.Declaration {
	when := func(tg tools.Target) (bool, error) { return t.On(context.Background(), tg.Agent.Session) }
	return []*tools.Declaration{
		tools.Define(tools.Spec[CreateIn, TaskOut]{Name: CreateName, When: when,
			Description: "Add an unowned pending task to your team's board, optionally blocked by other tasks' ids.",
			Run:         t.Create, Effects: []tools.Effect{tools.EffectSession}}),
		tools.Define(tools.Spec[GetIn, TaskOut]{Name: GetName, When: when,
			Description: "Read one task of your team's board by id.",
			Run:         t.Get, Overlap: func(GetIn) tools.Overlap { return tools.Free }, Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[ListIn, ListOut]{Name: ListName, When: when,
			Description: "List your team's tasks, filtered by status, owner, unowned or ready; at most 100 per page, with a cursor for the next.",
			Run:         t.List, Overlap: func(ListIn) tools.Overlap { return tools.Free }, Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[UpdateIn, TaskOut]{Name: UpdateName, When: when,
			Description: "Change one task: op is claim, release, edit, set_dependencies, complete, reopen, reassign (lead only) or delete, at the expected_revision you read.",
			Run:         t.Update, Effects: []tools.Effect{tools.EffectSession}}),
	}
}
