// Package board is the Shared tasks view model (DH-D-UIWORK-5): a team's
// task board beside the conversation, built from the root's teamBoard fold.
// Tasks are grouped as upstream orders them (in progress, pending,
// completed); a task whose blockers are not all completed carries the blocked
// marker; write scopes are labelled advisory because nothing enforces them.
package board

import (
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// Order is the order of the groups.
var Order = []team.Status{team.StatusInProgress, team.StatusPending, team.StatusCompleted}

// Card is one task as the board draws it.
type Card struct {
	ID       string
	Revision int
	Subject  string
	Status   team.Status
	// Owner is the owning member's session; OwnerName its name in the tree,
	// or the session id when the tree does not name it (the owner fallback).
	Owner     session.ID
	OwnerName string
	OwnerLink string
	// Blocked is whether a blocker is not yet completed; BlockedBy lists them.
	Blocked     bool
	BlockedBy   []string
	WriteScopes []string
}

// Group is the cards of one status, in creation order.
type Group struct {
	Status team.Status
	Cards  []Card
}

// Board is the Shared tasks section of one root.
type Board struct {
	Root session.ID
	// On is whether teamwork is switched on.
	On     bool
	Groups []Group
	// Empty is true when no task is live: the section says so.
	Empty bool
}

// Build is the board of root from its teamBoard fold s, naming owners through
// the tree members ms (subagent.Runtime.Tree). Deleted tasks are left out; a
// group with no card is left out.
func Build(root session.ID, s team.State, ms []subagent.Member) Board {
	b := Board{Root: root, On: s.On}
	byStatus := map[team.Status][]Card{}
	for _, t := range s.Tasks {
		if t.Deleted {
			continue
		}
		c := Card{ID: t.ID, Revision: t.Revision, Subject: t.Subject, Status: t.Status,
			BlockedBy: slices.Clone(t.BlockedBy), WriteScopes: slices.Clone(t.WriteScopes)}
		if t.Owner != "" {
			c.Owner, c.OwnerName, c.OwnerLink = t.Owner, string(t.Owner), work.SessionLink(t.Owner)
			if i := slices.IndexFunc(ms, func(m subagent.Member) bool { return m.Session == t.Owner }); i >= 0 && ms[i].Name != "" {
				c.OwnerName = ms[i].Name
			}
		}
		for _, id := range t.BlockedBy {
			if d, ok := s.Task(id); ok && !d.Deleted && d.Status != team.StatusCompleted {
				c.Blocked = true
				break
			}
		}
		byStatus[t.Status] = append(byStatus[t.Status], c)
	}
	for _, st := range Order {
		if cs := byStatus[st]; len(cs) > 0 {
			b.Groups = append(b.Groups, Group{Status: st, Cards: cs})
		}
	}
	b.Empty = len(b.Groups) == 0
	return b
}
