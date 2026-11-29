package conversation

import (
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// FoldKey is the key of the continuation fold.
const FoldKey = "continuation"

// SourceRetry is the inbox source of a Continue: an empty message admitted after
// a continuable failure (DH-D-API-5).
const SourceRetry = "retry"

// ContinuableCodes are the six failure codes after which "continue" is offered
// (impl.md sec. 9.1, M3-C-10): fixed, independent of any route's retry policy. A
// new code joins by a change to the specification, never by configuration.
var ContinuableCodes = []vocab.Code{
	vocab.CodeEmptyResponse,
	vocab.CodeRateLimit,
	vocab.CodeServer,
	vocab.CodeTimeout,
	vocab.CodeTransport,
	vocab.CodeStreamClosed,
}

// Continuable reports whether c is one of ContinuableCodes.
func Continuable(c vocab.Code) bool { return slices.Contains(ContinuableCodes, c) }

// Lease is the session's writer lease as the store reports it: not folded from
// the log, filled in when the fold is read.
type Lease struct {
	Epoch uint64 `json:"epoch,omitempty"`
	Held  bool   `json:"held,omitempty"`
}

// Continuation is the continuation fold of one session (api.md sec. 6.4):
// what Create, Prompt and Continue decide by. Pending, Failure and LastRetry are
// its bookkeeping, exported so a stored row round-trips.
type Continuation struct {
	Session   session.ID           `json:"session"`
	Workspace string               `json:"workspace,omitempty"`
	Preset    string               `json:"preset,omitempty"`
	Model     agent.ModelSelection `json:"model,omitzero"`
	// LastSeq is the seq of the last event, 0 for none.
	LastSeq event.Seq `json:"lastSeq"`
	// Blank is true until the first inbox insertion.
	Blank bool  `json:"blank"`
	Lease Lease `json:"lease,omitzero"`
	// Pending counts the inbox items not yet claimed or discarded.
	Pending int `json:"pending,omitempty"`
	// Failure is the code of the last turn when it ended in a failure, "" once
	// a later turn starts.
	Failure vocab.Code `json:"failure,omitempty"`
	// LastRetry is the id of the last Continue admitted, and RetrySeq its seq.
	LastRetry string    `json:"lastRetry,omitempty"`
	RetrySeq  event.Seq `json:"retrySeq,omitempty"`
}

// Offered reports whether "continue" is offered: the last turn failed with a
// continuable code and nothing is pending.
func (c Continuation) Offered() bool { return Continuable(c.Failure) && c.Pending == 0 }

// ContinuationView is the continuation fold.
func ContinuationView() views.Definition[Continuation] {
	return views.Definition[Continuation]{
		Key: FoldKey, Version: 1, Stored: true,
		Init: func(h session.Header) Continuation {
			return Continuation{Session: session.ID(h.ID), Workspace: h.Cwd, Preset: h.Preset, Blank: true}
		},
		Apply: func(c Continuation, ev event.Event) (Continuation, bool) {
			c.LastSeq = ev.Seq()
			switch ev.Type() {
			case agentpreset.SelectedType.Name():
				if s, err := agentpreset.SelectedType.As(ev); err == nil {
					c.Preset = s.Preset
				}
			case agent.SelectionType.Name():
				if r, err := agent.SelectionType.As(ev); err == nil {
					c.Model = r.Selection
				}
			case agent.SplicedType.Name():
				s, err := agent.SplicedType.As(ev)
				if err != nil {
					break
				}
				c.Pending = max(0, c.Pending+len(s.Inserted)-s.Removed)
				for _, m := range s.Inserted {
					c.Blank = false
					if m.Source == SourceRetry {
						c.LastRetry, c.RetrySeq = m.ID, ev.Seq()
					}
				}
			case event.TurnStartType.Name():
				c.Failure = ""
			case event.TurnEndType.Name():
				if p, err := event.TurnEndType.As(ev); err == nil && p.Reason.Failure != nil {
					c.Failure = p.Reason.Failure.Code
				}
			}
			return c, true
		},
	}
}

// RegisterView registers the continuation fold in r, area A06's registry.
func RegisterView(r *views.Registry) (views.Handle[Continuation], error) {
	return views.Register(r, ContinuationView())
}
