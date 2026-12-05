// Package work is the family of work views (C156, ui-work.md): read models of
// a named owner's state that keep nothing of their own (DH-ADR-UIWORK-1).
// Each view is one subpackage whose Build is a pure function of the owner's
// fold, so the view model is tested without a host:
//
//   - tree: the subagents of a root from the delegation ledger (DH-D-UIWORK-4);
//   - board: a team's task board from the teamBoard fold (DH-D-UIWORK-5);
//   - run: a workflow run's node from the workflow.runs fold (DH-D-UIWORK-6);
//   - jobs: the background jobs a session can see (DH-D-UIWORK-7);
//   - schedules: the schedule list and its controls (DH-D-UIWORK-9).
//
// This package holds what they share.
package work

import (
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// SessionLink is the conversation page of id: a member is always a link to
// its own page, never an inlined copy of its log.
func SessionLink(id session.ID) string {
	if id == "" {
		return ""
	}
	return "/sessions/" + url.PathEscape(string(id))
}
