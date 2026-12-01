// Package tools is the model's list_session and list_workspace tools
// (DH-D-VIEW-7): read-only, keyset-paged, bounded by query.MaxLimit and scoped
// to what the calling agent's principal may see.
package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The model-facing names.
const (
	ListSession   = "list_session"
	ListWorkspace = "list_workspace"
)

// maxRounds bounds the store pages one list_session call reads, so a call's
// work is bounded even when few candidates pass the caller's filter; the page
// then holds fewer items and a cursor to go on.
const maxRounds = 16

// Sessions lists sessions as caller c; Over adapts a query.Service.
type Sessions func(ctx context.Context, c query.Caller, o query.ListOptions) (query.Page, error)

// Over is the Sessions of svc: its List as c.
func Over(svc *query.Service) Sessions {
	return func(ctx context.Context, c query.Caller, o query.ListOptions) (query.Page, error) {
		return svc.As(c).List(ctx, o)
	}
}

// Workspaces lists the workspace registry; (*workspace.Registry).List is one.
type Workspaces func(ctx context.Context) ([]workspace.Workspace, error)

// Policy is what the agent a call is attributed to (run.Agent) may see. A nil
// Policy, like the zero query.Caller, sees nothing.
type Policy func(ctx context.Context, run htools.Run) (query.Caller, error)

// SessionIn is list_session's input.
type SessionIn struct {
	// WorkspaceID lists only that workspace's sessions; "" every one the
	// caller may see.
	WorkspaceID string `json:"workspace_id,omitempty"`
	// Archived lists archived sessions instead of the others.
	Archived bool `json:"archived,omitempty"`
	// IncludeBlank lists sessions with no prompt too.
	IncludeBlank bool `json:"include_blank,omitempty"`
	// Limit is the page size, 20 by default and at most 100.
	Limit int `json:"limit,omitempty" dsh:"min=0,max=100"`
	// Cursor continues from a previous page's next_cursor.
	Cursor string `json:"cursor,omitempty"`
}

// SessionItem is one listed session.
type SessionItem struct {
	ID string `json:"id"`
	// Title is the session's prompt preview.
	Title string `json:"title"`
	// TitleState is current, behind or pending (no usable summary yet).
	TitleState  string    `json:"title_state"`
	WorkspaceID string    `json:"workspace_id"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// SessionOut is list_session's result.
type SessionOut struct {
	Items      []SessionItem `json:"items"`
	NextCursor string        `json:"next_cursor"`
	// AsOf is the cut the listing reads as of; every later page keeps it.
	AsOf time.Time `json:"as_of"`
}

// WorkspaceIn is list_workspace's input.
type WorkspaceIn struct {
	// Limit is the page size, 20 by default and at most 100.
	Limit int `json:"limit,omitempty" dsh:"min=0,max=100"`
	// Cursor continues from a previous page's next_cursor.
	Cursor string `json:"cursor,omitempty"`
}

// WorkspaceItem is one listed workspace.
type WorkspaceItem struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Path      string    `json:"path"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WorkspaceOut is list_workspace's result.
type WorkspaceOut struct {
	Items      []WorkspaceItem `json:"items"`
	NextCursor string          `json:"next_cursor"`
}

func caller(ctx context.Context, p Policy, run htools.Run) (query.Caller, error) {
	if p == nil {
		return query.Caller{}, nil
	}
	return p(ctx, run)
}

func limit(n int) int {
	if n <= 0 {
		return query.DefaultLimit
	}
	return min(n, query.MaxLimit)
}

func badCursor(tool string) error {
	return &htools.Error{Code: htools.CodeInvalidArguments, Tool: tool, Msg: "cursor: not one this tool issued"}
}

// RunSessions is list_session's body. It reads the store's keyset pages as of
// one cut, each asking only for what the page still needs, so the cursor of
// the last page read never skips a session; every entry is checked again
// against what the caller may see, so a Sessions that over-answers still leaks
// nothing. Subagent sessions are never listed.
func RunSessions(ctx context.Context, list Sessions, policy Policy, now func() time.Time, in SessionIn, run htools.Run) (SessionOut, error) {
	if list == nil {
		return SessionOut{}, errors.New("list_session: no session query is mounted")
	}
	c, err := caller(ctx, policy, run)
	if err != nil {
		return SessionOut{}, fmt.Errorf("list_session: %w", err)
	}
	asOf, cursor := now().UTC(), ""
	if in.Cursor != "" {
		ns, rest, ok := strings.Cut(in.Cursor, "|")
		n, err := strconv.ParseInt(ns, 10, 64)
		if !ok || err != nil || rest == "" {
			return SessionOut{}, badCursor(ListSession)
		}
		asOf, cursor = time.Unix(0, n).UTC(), rest
	}
	want := limit(in.Limit)
	out := SessionOut{Items: []SessionItem{}, AsOf: asOf}
	for round := 0; round < maxRounds && len(out.Items) < want; round++ {
		p, err := list(ctx, c, query.ListOptions{IncludeBlank: in.IncludeBlank, Limit: want - len(out.Items), Cursor: cursor, AsOf: asOf})
		if err != nil {
			return SessionOut{}, err
		}
		for _, e := range p.Entries {
			if len(out.Items) < want && admits(c, in, e) {
				out.Items = append(out.Items, item(e))
			}
		}
		if cursor = p.Next; cursor == "" {
			break
		}
	}
	if cursor != "" {
		out.NextCursor = strconv.FormatInt(asOf.UnixNano(), 10) + "|" + cursor
	}
	return out, nil
}

func admits(c query.Caller, in SessionIn, e query.Entry) bool {
	switch {
	case !c.Sees(e.Workspace, e.Flags), e.Header.Origin == "subagent",
		in.WorkspaceID != "" && e.Workspace != in.WorkspaceID,
		in.Archived != (e.Flags.Archive == workspace.ArchiveArchived),
		!in.IncludeBlank && e.SummaryState != views.Pending && e.Summary.Blank:
		return false
	}
	return true
}

func item(e query.Entry) SessionItem {
	state := "current"
	switch e.SummaryState {
	case views.Behind:
		state = "behind"
	case views.Pending:
		state = "pending"
	}
	return SessionItem{ID: string(e.ID), Title: e.Summary.Preview, TitleState: state, WorkspaceID: e.Workspace,
		CreatedAt: e.Header.CreatedAt.UTC(), UpdatedAt: e.LastEventAt.UTC()}
}

// RunWorkspaces is list_workspace's body: the workspaces whose sessions the
// caller sees, in registry order, keyset-paged on (position, id).
func RunWorkspaces(ctx context.Context, list Workspaces, policy Policy, in WorkspaceIn, run htools.Run) (WorkspaceOut, error) {
	if list == nil {
		return WorkspaceOut{}, errors.New("list_workspace: no workspace registry is mounted")
	}
	c, err := caller(ctx, policy, run)
	if err != nil {
		return WorkspaceOut{}, fmt.Errorf("list_workspace: %w", err)
	}
	var after workspace.Workspace
	if in.Cursor != "" {
		ps, id, ok := strings.Cut(in.Cursor, "|")
		n, err := strconv.Atoi(ps)
		if !ok || err != nil || id == "" {
			return WorkspaceOut{}, badCursor(ListWorkspace)
		}
		after = workspace.Workspace{Position: n, ID: id}
	}
	all, err := list(ctx)
	if err != nil {
		return WorkspaceOut{}, err
	}
	order := func(a, b workspace.Workspace) int {
		return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(all, order)
	want := limit(in.Limit)
	out := WorkspaceOut{Items: []WorkspaceItem{}}
	var last workspace.Workspace
	for _, w := range all {
		if in.Cursor != "" && order(w, after) <= 0 || !c.Sees(w.ID, workspace.Flags{}) {
			continue
		}
		if len(out.Items) == want {
			out.NextCursor = strconv.Itoa(last.Position) + "|" + last.ID
			break
		}
		out.Items = append(out.Items, WorkspaceItem{ID: w.ID, Title: w.Title, Path: w.Path,
			CreatedAt: w.CreatedAt.UTC(), UpdatedAt: w.UpdatedAt.UTC()})
		last = w
	}
	return out, nil
}

// Declare is the two declarations over sessions, workspaces and policy; now is
// the clock of a first page's cut (nil: time.Now).
func Declare(sessions Sessions, workspaces Workspaces, policy Policy, now func() time.Time) []*htools.Declaration {
	if now == nil {
		now = time.Now
	}
	return []*htools.Declaration{
		htools.Define(htools.Spec[SessionIn, SessionOut]{
			Name: ListSession,
			Description: "List the sessions you may see, newest prompt first, at most 100 per page (20 by default). " +
				"Pass next_cursor back as cursor for the next page; subagent sessions are never listed.",
			Run: func(ctx context.Context, in SessionIn, run htools.Run) (SessionOut, error) {
				return RunSessions(ctx, sessions, policy, now, in, run)
			},
			Overlap: func(SessionIn) htools.Overlap { return htools.Free },
			Effects: []htools.Effect{htools.EffectNone},
		}),
		htools.Define(htools.Spec[WorkspaceIn, WorkspaceOut]{
			Name:        ListWorkspace,
			Description: "List the workspaces you may see, in registry order, at most 100 per page (20 by default).",
			Run: func(ctx context.Context, in WorkspaceIn, run htools.Run) (WorkspaceOut, error) {
				return RunWorkspaces(ctx, workspaces, policy, in, run)
			},
			Overlap: func(WorkspaceIn) htools.Overlap { return htools.Free },
			Effects: []htools.Effect{htools.EffectNone},
		}),
	}
}
