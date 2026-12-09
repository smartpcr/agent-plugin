// Package interaction is ui.interaction (C81, DH-D-UICONV-6, flow F4): the web
// UI's answerer for the human registry. It registers the "ui" channel, draws
// each pending approval or question of the channel as an interaction event
// with "Allow once" focused, redraws the item as a settled row once any tab (or
// any other path) settles it, and draws the session grants: a transcript notice
// for each grant/created and grant/ended, and the grant strip of a session's
// live incarnation. Answers and revokes are the host's interaction.answer,
// grant.list and grant.revoke routes (Stage 2.10); this package only draws.
package interaction

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Channel is the human registry channel the web UI answers on; the host's
// interaction.answer route answers as it.
const Channel = "ui"

// Option is one answer an item offers. Scope is the subject an
// allowed-session answer grants, nil for every other outcome.
type Option struct {
	Outcome human.Outcome
	Scope   *approval.Subject
}

// Item is one interaction as the UI draws it: its options in the order they
// are drawn and the one focused when it appears.
type Item struct {
	ID human.ID
	// Session is the asking agent's session; Root the root session whose
	// region lists it (Session itself for a root agent), set by the drawer.
	Session session.ID
	Root    session.ID
	Agent   agent.Ref
	Kind    human.Kind
	// Tool is the tool an approval is for; Text a question's text and Choices
	// the answers it suggests.
	Tool    string
	Text    string
	Choices []string
	// Intent types a question for its answerer (question.Prompt.Intent):
	// plan.IntentReview draws the plan review card.
	Intent string
	// The approval's context (DH-ADR-UICONV-7): the call and the call that
	// started it, who asked for it, the policy's reason, what the call shows
	// and the sandbox mode it asks for.
	Call, Parent, Origin, Reason, Display, Mode string
	Subject                                     *approval.Subject
	Options                                     []Option
	Default                                     human.Outcome
}

// Build is it as the UI draws it. An approval offers "Allow once" (the
// default), "Allow for this session" scoped to its subject when the approval
// service could grant it (approval.Grantable), and "Deny"; a question offers
// its answer and "Deny".
func Build(it human.Item) Item {
	out := Item{ID: it.ID, Session: it.Session, Root: it.Session, Agent: it.To.Agent, Kind: it.Kind, Call: it.Call}
	switch it.Kind {
	case human.KindApproval:
		p := approvalPrompt(it.Payload)
		out.Tool, out.Subject = p.Tool, p.Subject
		if p.Call != "" {
			out.Call = p.Call
		}
		out.Parent, out.Origin, out.Reason, out.Display, out.Mode = p.Parent, p.Origin, p.Reason, p.Display, p.Mode
		out.Options = []Option{{Outcome: human.OutcomeAllowedOnce}}
		if approval.Grantable(p.Kind, p.Subject) {
			s := *p.Subject
			out.Options = append(out.Options, Option{Outcome: human.OutcomeAllowedSession, Scope: &s})
		}
		out.Options = append(out.Options, Option{Outcome: human.OutcomeDenied})
		out.Default = human.OutcomeAllowedOnce
	case human.KindQuestion:
		p := questionPrompt(it.Payload)
		out.Text, out.Choices, out.Intent = p.Question, p.Choices, p.Intent
		out.Options = []Option{{Outcome: human.OutcomeAnswered}, {Outcome: human.OutcomeDenied}}
		out.Default = human.OutcomeAnswered
	}
	return out
}

func approvalPrompt(v any) approval.Prompt {
	switch p := v.(type) {
	case approval.Prompt:
		return p
	case *approval.Prompt:
		if p != nil {
			return *p
		}
	}
	return approval.Prompt{}
}

func questionPrompt(v any) question.Prompt {
	switch p := v.(type) {
	case question.Prompt:
		return p
	case *question.Prompt:
		if p != nil {
			return *p
		}
	}
	return question.Prompt{}
}

// ScopeLabel is how a subject is shown: its label, else its path, else its
// provider and application.
func ScopeLabel(s approval.Subject) string {
	switch {
	case s.Label != "":
		return s.Label
	case s.Path != "":
		return s.Path
	case s.Provider != "" || s.App != "":
		return s.Provider + ":" + s.App
	case s.Origin != "":
		return s.Origin
	}
	return string(s.Kind)
}
