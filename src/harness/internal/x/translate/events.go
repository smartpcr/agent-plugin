package translate

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Outcome is how a translation request ended.
type Outcome string

// The outcomes (x-recommendations-misc.md §6.2).
const (
	OutcomeOK          Outcome = "ok"
	OutcomeFailed      Outcome = "failed"
	OutcomeCancelled   Outcome = "cancelled"
	OutcomeInterrupted Outcome = "interrupted"
)

// OutcomePayload is translation/outcome: the one settlement of one request.
// Diagnostics hold no source text.
type OutcomePayload struct {
	RequestSeq event.Seq    `json:"request_seq"`
	Outcome    Outcome      `json:"outcome"`
	Text       string       `json:"text,omitempty"`
	Usage      *vocab.Usage `json:"usage,omitempty"`
	ServedBy   string       `json:"served_by,omitempty"`
	DurationMs int64        `json:"duration_ms"`
	ErrorClass string       `json:"error_class,omitempty"`
}

func validRequest(p Request) error {
	switch {
	case p.Provider == "" || p.Recipe == "":
		return errors.New("translation/request: provider and recipe are required")
	case p.Target == "":
		return errors.New("translation/request: target is required")
	case p.Text == "":
		return errors.New("translation/request: text is required")
	}
	return nil
}

func validOutcome(p OutcomePayload) error {
	switch p.Outcome {
	case OutcomeOK:
		if p.Text == "" {
			return errors.New("translation/outcome: an ok outcome carries its text")
		}
		return nil
	case OutcomeFailed, OutcomeCancelled, OutcomeInterrupted:
		if p.Text != "" {
			return fmt.Errorf("translation/outcome: a %s outcome carries no text", p.Outcome)
		}
		return nil
	}
	return fmt.Errorf("translation/outcome: outcome %q is not one of the closed set", p.Outcome)
}

// The two durable, log-only translation events, ignorable by a reader that does
// not declare them. Neither reaches the model's history. translation/request
// declares the request builder a model translation is rebuilt with.
var (
	RequestType = func() *event.Type[Request] {
		t := event.MustDefine(event.Default(), event.Spec[Request]{Name: "translation/request", Version: 1,
			Ignorable: true, Detached: true, NoSources: true, Validate: validRequest})
		if err := surface.DeclareBuilder(event.Default(), t.Name(), buildRequest); err != nil {
			panic(err)
		}
		return t
	}()
	OutcomeType = event.MustDefine(event.Default(), event.Spec[OutcomePayload]{Name: "translation/outcome", Version: 1,
		Ignorable: true, Detached: true, NoSources: true, Validate: validOutcome})
)

// buildRequest is translation/request's request builder: the system text and
// the one paragraph as the user message, on the logged route and controls,
// attributed to Purpose, with no tools and no history. A request with no route
// is a web request and builds nothing.
func buildRequest(ev event.Event, _ surface.View, b *surface.AuxBuilder) error {
	var p Request
	if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
		return err
	}
	if p.Route == "" {
		return errors.New("translation/request: not a model request")
	}
	b.Purpose(Purpose)
	b.Route(p.Route)
	b.Controls(vocab.Controls{Effort: p.Effort, MaxOutputTokens: p.MaxOutputTokens})
	if p.System != "" {
		m, err := vocab.RestoreMessage("translation-system", vocab.RoleSystem, nil, vocab.TextBlock(p.System))
		if err != nil {
			return err
		}
		b.Message(m)
	}
	m, err := vocab.RestoreMessage("translation-text", vocab.RoleUser, nil, vocab.TextBlock(p.Text))
	if err != nil {
		return err
	}
	b.Message(m)
	return nil
}

// FoldKey is the key of the translations fold.
const FoldKey = "translations"

// Translations is the translations fold of one session: each saved result's
// identity to the seq of its ok outcome, and the requests no outcome settled.
type Translations struct {
	Done map[string]event.Seq `json:"done,omitempty"`
	// Pending maps a request with no outcome yet to its identity.
	Pending map[event.Seq]string `json:"pending,omitempty"`
}

// Fold is the translations fold. An outcome whose request is not pending (its
// request is missing or already settled) and an event that does not decode are
// skipped; the other lookups still work.
func Fold() views.Definition[Translations] {
	return views.Definition[Translations]{
		Key: FoldKey, Version: 1, Stored: true,
		Types: []string{RequestType.Name(), OutcomeType.Name()},
		Init:  func(session.Header) Translations { return Translations{} },
		Apply: func(t Translations, ev event.Event) (Translations, bool) {
			switch ev.Type() {
			case RequestType.Name():
				p, err := RequestType.As(ev)
				if err != nil {
					return t, false
				}
				t.Pending = maps.Clone(t.Pending)
				if t.Pending == nil {
					t.Pending = map[event.Seq]string{}
				}
				t.Pending[ev.Seq()] = p.identity()
				return t, true
			case OutcomeType.Name():
				p, err := OutcomeType.As(ev)
				if err != nil {
					return t, false
				}
				id, ok := t.Pending[p.RequestSeq]
				if !ok {
					return t, false
				}
				t.Pending = maps.Clone(t.Pending)
				delete(t.Pending, p.RequestSeq)
				if len(t.Pending) == 0 {
					t.Pending = nil
				}
				if p.Outcome == OutcomeOK {
					t.Done = maps.Clone(t.Done)
					if t.Done == nil {
						t.Done = map[string]event.Seq{}
					}
					t.Done[id] = ev.Seq()
				}
				return t, true
			}
			return t, false
		},
	}
}
