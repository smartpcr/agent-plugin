// Package tree is the Subagents view model (DH-D-UIWORK-4, ui-work.md §6.1
// "How a nested tree is shown"): one nested list built from the root's
// delegation ledger, each member under its creator to any depth the ledger
// holds, with its name, provider, the state of its latest run and how that
// run ended, and a link to the member's own conversation.
package tree

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// State is the state of a member's latest run: running, or the stop reason
// its settlement recorded.
type State string

// The states: StateRunning, then one per subagent.StopReason, each drawn with
// a distinct label so a failed child never looks like an idle one.
const (
	StateRunning     State = "running"
	StateCompleted   State = State(subagent.StopCompleted)
	StateAborted     State = State(subagent.StopAborted)
	StateError       State = State(subagent.StopError)
	StateStartFailed State = State(subagent.StopStartFailed)
	StateMaxTokens   State = State(subagent.StopMaxTokens)
	StateInterrupted State = State(subagent.StopInterrupted)
)

// Node is one member of the tree.
type Node struct {
	Session  session.ID
	Name     string
	Provider string
	// Kind is how its latest run began: spawn, fork or resume.
	Kind  string
	Depth int
	// Runs is how many runs the ledger holds for the member.
	Runs  int
	State State
	// Diagnostic explains an error, an abort's cause or a failed cleanup.
	Diagnostic    string
	CleanupFailed bool
	// Link is the member's conversation page.
	Link     string
	Children []Node
}

// Tree is the Subagents section of one root.
type Tree struct {
	Root    session.ID
	Members []Node
	// Running is how many members have a run in flight: the panel indicator.
	Running int
}

// Build is the tree of root from its delegation ledger l: members in the
// order of their first start, each under its creator; a member whose creator
// is not in the ledger sits under the root. Its state is that of its latest
// run.
func Build(root session.ID, l subagent.Ledger) Tree {
	t := Tree{Root: root}
	var order []session.ID
	nodes := map[session.ID]*Node{}
	parent := map[session.ID]session.ID{}
	for _, r := range l.Runs {
		n, ok := nodes[r.Child]
		if !ok {
			n = &Node{Session: r.Child, Link: work.SessionLink(r.Child)}
			nodes[r.Child] = n
			order = append(order, r.Child)
			parent[r.Child] = r.Creator
		}
		n.Runs++
		n.Name, n.Provider, n.Kind, n.Depth = r.Name, r.Provider, r.Kind, r.Depth
		n.State, n.Diagnostic, n.CleanupFailed = StateRunning, "", false
		if r.Settled {
			n.State, n.Diagnostic = State(r.Stop), r.Diagnostic
			n.CleanupFailed = r.Cleanup == subagent.CleanupFailed
		}
	}
	kids := map[session.ID][]session.ID{}
	for _, id := range order {
		p := parent[id]
		if _, known := nodes[p]; !known || p == id {
			p = root
		}
		kids[p] = append(kids[p], id)
		if nodes[id].State == StateRunning {
			t.Running++
		}
	}
	var grow func(id session.ID, seen map[session.ID]bool) []Node
	grow = func(id session.ID, seen map[session.ID]bool) []Node {
		var out []Node
		for _, c := range kids[id] {
			if seen[c] {
				continue
			}
			seen[c] = true
			n := *nodes[c]
			n.Children = grow(c, seen)
			out = append(out, n)
		}
		return out
	}
	seen := map[session.ID]bool{root: true}
	t.Members = grow(root, seen)
	// A creator loop a sound ledger cannot hold still never hides a member.
	for _, id := range order {
		if !seen[id] {
			seen[id] = true
			n := *nodes[id]
			n.Children = grow(id, seen)
			t.Members = append(t.Members, n)
		}
	}
	return t
}
