package timeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Origin says who wrote a tree.
type Origin string

// The origins.
const (
	OriginModel  Origin = "model"
	OriginImport Origin = "import"
	OriginCopy   Origin = "copy"
)

// TreePayload is timeline/tree: the whole tree after one write, which also
// selects it.
type TreePayload struct {
	Tree   Tree   `json:"tree"`
	Origin Origin `json:"origin"`
	CallID string `json:"call_id,omitempty"`
}

// TreeRef is timeline/remove and timeline/select.
type TreeRef struct {
	Tree TreeID `json:"tree"`
}

// NoteKind is what a person's note on a task asks.
type NoteKind string

// The note kinds.
const (
	NoteDiscuss  NoteKind = "discuss"
	NotePause    NoteKind = "pause"
	NoteContinue NoteKind = "continue"
)

// AnnotationPayload is timeline/annotation: a person's comment on a task, or
// their request to pause or continue it.
type AnnotationPayload struct {
	ID   string   `json:"id"`
	Tree TreeID   `json:"tree"`
	Task string   `json:"task,omitempty"`
	Kind NoteKind `json:"kind"`
	Text string   `json:"text,omitempty"`
	By   string   `json:"by"`
}

// ReplyPayload is timeline/reply: the model's answer to an annotation.
type ReplyPayload struct {
	Annotation string `json:"annotation"`
	Text       string `json:"text"`
	CallID     string `json:"call_id,omitempty"`
}

// DeliveryPayload is timeline/delivery: the annotations the model was given.
type DeliveryPayload struct {
	Annotations []string `json:"annotations"`
}

// PriorityPayload is timeline/priority: the priority a person gave a task.
type PriorityPayload struct {
	Tree     TreeID   `json:"tree"`
	Task     string   `json:"task"`
	Priority Priority `json:"priority,omitempty"`
	By       string   `json:"by"`
}

// ReportRequest is timeline/report-request: the exact model request of one
// report, as data. The request sent is built from this event alone. Start and
// End are the window it covers, in Unix milliseconds. From is the first event
// the last report of its level does not cover, and To the first one this request
// does not: an event logged between the read and the request is at To or after.
// To is left out above level 0, whose material is Sources.
type ReportRequest struct {
	Level  int           `json:"level"`
	Start  int64         `json:"start"`
	End    int64         `json:"end"`
	From   event.Seq     `json:"from"`
	To     event.Seq     `json:"to,omitempty"`
	Route  vocab.RouteID `json:"route"`
	Effort string        `json:"effort,omitempty"`
	// MaxOutputTokens is 0 on a route that takes no output cap.
	MaxOutputTokens int    `json:"max_output_tokens"`
	System          string `json:"system"`
	Prompt          string `json:"prompt"`
	// Sources are the timeline/report events a higher level summarises.
	Sources []event.Seq `json:"sources,omitempty"`
}

// Outcome is how a report request ended.
type Outcome string

// The outcomes. Rejected is an answer that is no usable report; interrupted is a
// host that ended between the request and its attempt.
const (
	OutcomeOK          Outcome = "ok"
	OutcomeFailed      Outcome = "failed"
	OutcomeRejected    Outcome = "rejected"
	OutcomeTimeout     Outcome = "timeout"
	OutcomeCancelled   Outcome = "cancelled"
	OutcomeInterrupted Outcome = "interrupted"
)

// ReportAttempt is timeline/report-attempt: the one settlement of one request.
type ReportAttempt struct {
	RequestSeq event.Seq    `json:"request_seq"`
	Outcome    Outcome      `json:"outcome"`
	ErrorClass string       `json:"error_class,omitempty"`
	Usage      *vocab.Usage `json:"usage,omitempty"`
	ServedBy   string       `json:"served_by,omitempty"`
	DurationMs int64        `json:"duration_ms"`
}

// Report is timeline/report: a saved report, appended with its ok attempt.
type Report struct {
	RequestSeq event.Seq   `json:"request_seq"`
	Level      int         `json:"level"`
	Start      int64       `json:"start"`
	End        int64       `json:"end"`
	Body       string      `json:"body"`
	Sources    []event.Seq `json:"sources,omitempty"`
}

// ReportPurpose is the purpose a report's model call is attributed to.
const ReportPurpose = "timeline-report"

func define[T any](s event.Spec[T]) *event.Type[T] {
	validate := s.Validate
	s.Ignorable, s.Detached, s.NoSources = true, true, true
	s.Validate = func(p T) error {
		if err := validate(p); err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		return nil
	}
	return event.MustDefine(event.Default(), s)
}
func validRef(p TreeRef) error { return validID("tree", string(p.Tree)) }

func validWindow(level int, start, end int64) error {
	if level < 0 || start > end {
		return fmt.Errorf("level %d from %d to %d is no report window", level, start, end)
	}
	return nil
}

// The ten durable timeline events, log-only and ignorable by a reader that does
// not declare them. None reaches the model's history.
var (
	TreeType = define(event.Spec[TreePayload]{Name: "timeline/tree", Version: 1, Validate: func(p TreePayload) error {
		if p.Origin != OriginModel && p.Origin != OriginImport && p.Origin != OriginCopy {
			return fmt.Errorf("origin %q is unknown", p.Origin)
		}
		return p.Tree.Validate()
	}})
	RemoveType     = define(event.Spec[TreeRef]{Name: "timeline/remove", Version: 1, Validate: validRef})
	SelectType     = define(event.Spec[TreeRef]{Name: "timeline/select", Version: 1, Validate: validRef})
	AnnotationType = define(event.Spec[AnnotationPayload]{Name: "timeline/annotation", Version: 1, Validate: func(p AnnotationPayload) error {
		if p.Kind != NoteDiscuss && p.Kind != NotePause && p.Kind != NoteContinue {
			return fmt.Errorf("kind %q is unknown", p.Kind)
		}
		if p.Kind == NoteDiscuss && p.Text == "" {
			return errors.New("a comment has a text")
		}
		return errors.Join(validID("annotation", p.ID), validID("tree", string(p.Tree)), validText("the comment", p.Text))
	}})
	ReplyType = define(event.Spec[ReplyPayload]{Name: "timeline/reply", Version: 1, Validate: func(p ReplyPayload) error {
		if p.Text == "" {
			return errors.New("a reply has a text")
		}
		return errors.Join(validID("annotation", p.Annotation), validText("the reply", p.Text))
	}})
	DeliveryType = define(event.Spec[DeliveryPayload]{Name: "timeline/delivery", Version: 1, Validate: func(p DeliveryPayload) error {
		if len(p.Annotations) == 0 {
			return errors.New("it names no annotation")
		}
		return nil
	}})
	PriorityType = define(event.Spec[PriorityPayload]{Name: "timeline/priority", Version: 1, Validate: func(p PriorityPayload) error {
		if !p.Priority.valid() {
			return fmt.Errorf("priority %q is unknown", p.Priority)
		}
		return errors.Join(validID("tree", string(p.Tree)), validID("task", p.Task))
	}})
	ReportRequestType = func() *event.Type[ReportRequest] {
		t := define(event.Spec[ReportRequest]{Name: "timeline/report-request", Version: 1, Validate: func(p ReportRequest) error {
			if p.Route == "" || p.System == "" || p.Prompt == "" || p.MaxOutputTokens < 0 {
				return errors.New("route, system and prompt are required, and max_output_tokens is not negative")
			}
			return validWindow(p.Level, p.Start, p.End)
		}})
		if err := surface.DeclareBuilder(event.Default(), t.Name(), buildReport); err != nil {
			panic(err)
		}
		return t
	}()
	ReportAttemptType = define(event.Spec[ReportAttempt]{Name: "timeline/report-attempt", Version: 1, Validate: func(p ReportAttempt) error {
		switch p.Outcome {
		case OutcomeOK, OutcomeFailed, OutcomeRejected, OutcomeTimeout, OutcomeCancelled, OutcomeInterrupted:
			return nil
		}
		return fmt.Errorf("outcome %q is unknown", p.Outcome)
	}})
	ReportType = define(event.Spec[Report]{Name: "timeline/report", Version: 1, Validate: func(p Report) error {
		if p.Body == "" {
			return errors.New("a report has a body")
		}
		return validWindow(p.Level, p.Start, p.End)
	}})
)

// buildReport is timeline/report-request's request builder: the logged system
// text and prompt on the logged route and controls, with no tools or history.
func buildReport(ev event.Event, _ surface.View, b *surface.AuxBuilder) error {
	var p ReportRequest
	if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
		return err
	}
	b.Purpose(ReportPurpose)
	b.Route(p.Route)
	b.Controls(vocab.Controls{Effort: p.Effort, MaxOutputTokens: p.MaxOutputTokens})
	for _, m := range []struct {
		id   string
		role vocab.Role
		text string
	}{{"timeline-report-system", vocab.RoleSystem, p.System}, {"timeline-report-prompt", vocab.RoleUser, p.Prompt}} {
		msg, err := vocab.RestoreMessage(m.id, m.role, nil, vocab.TextBlock(m.text))
		if err != nil {
			return err
		}
		b.Message(msg)
	}
	return nil
}

// FoldKey is the key of the timeline fold.
const FoldKey = "timeline"

// Entry is one tree of the fold with who wrote it last.
type Entry struct {
	Tree   Tree   `json:"tree"`
	Origin Origin `json:"origin"`
}

// Discussion is one annotation, whether the model has it, and its replies.
type Discussion struct {
	AnnotationPayload
	Delivered bool     `json:"delivered,omitempty"`
	Replies   []string `json:"replies,omitempty"`
}

// State is the timeline fold's state: trees in creation order, the selected one
// and the discussions.
type State struct {
	Trees       []Entry      `json:"trees,omitempty"`
	Selected    TreeID       `json:"selected,omitempty"`
	Discussions []Discussion `json:"discussions,omitempty"`
}

func (s State) tree(id TreeID) int {
	return slices.IndexFunc(s.Trees, func(e Entry) bool { return e.Tree.ID == id })
}

// Undelivered are the annotations the model was not given yet, oldest first.
func (s State) Undelivered() []Discussion {
	var out []Discussion
	for _, d := range s.Discussions {
		if !d.Delivered {
			out = append(out, d)
		}
	}
	return out
}

func forked(ev event.Event) bool {
	p, err := event.EndSeed.As(ev)
	return err == nil && p.Cause == string(surface.CauseForked)
}

// Fold is the timeline fold. A fork keeps trees and discussions and drops the
// pause and continue requests the model has not taken: they were asked of the
// other session. An event that does not decode or names nothing is skipped.
func Fold() views.Definition[State] {
	return views.Definition[State]{
		Key: FoldKey, Version: 1, Stored: true,
		Types: []string{TreeType.Name(), RemoveType.Name(), SelectType.Name(), AnnotationType.Name(), ReplyType.Name(),
			DeliveryType.Name(), PriorityType.Name(), event.EndSeed.Name()},
		Init:  func(session.Header) State { return State{} },
		Apply: apply,
	}
}

// apply never writes into a slice of s: an earlier state may still be read.
func apply(s State, ev event.Event) (State, bool) {
	switch ev.Type() {
	case TreeType.Name():
		p, err := TreeType.As(ev)
		if err != nil {
			return s, false
		}
		s.Trees = slices.Clone(s.Trees)
		if i := s.tree(p.Tree.ID); i >= 0 {
			s.Trees[i] = Entry{Tree: p.Tree, Origin: p.Origin}
		} else {
			s.Trees = append(s.Trees, Entry{Tree: p.Tree, Origin: p.Origin})
		}
		s.Selected = p.Tree.ID
	case RemoveType.Name():
		p, err := RemoveType.As(ev)
		if err != nil || s.tree(p.Tree) < 0 {
			return s, false
		}
		s.Trees = slices.DeleteFunc(slices.Clone(s.Trees), func(e Entry) bool { return e.Tree.ID == p.Tree })
		s.Discussions = slices.DeleteFunc(slices.Clone(s.Discussions), func(d Discussion) bool { return d.Tree == p.Tree })
		if s.Selected == p.Tree {
			s.Selected = ""
			if n := len(s.Trees); n > 0 {
				s.Selected = s.Trees[n-1].Tree.ID
			}
		}
	case SelectType.Name():
		p, err := SelectType.As(ev)
		if err != nil || s.tree(p.Tree) < 0 {
			return s, false
		}
		s.Selected = p.Tree
	case AnnotationType.Name():
		p, err := AnnotationType.As(ev)
		if err != nil {
			return s, false
		}
		s.Discussions = append(slices.Clone(s.Discussions), Discussion{AnnotationPayload: p})
	case ReplyType.Name():
		p, err := ReplyType.As(ev)
		i := slices.IndexFunc(s.Discussions, func(d Discussion) bool { return d.ID == p.Annotation })
		if err != nil || i < 0 {
			return s, false
		}
		s.Discussions = slices.Clone(s.Discussions)
		s.Discussions[i].Replies = append(slices.Clone(s.Discussions[i].Replies), p.Text)
	case DeliveryType.Name():
		p, err := DeliveryType.As(ev)
		if err != nil {
			return s, false
		}
		s.Discussions = slices.Clone(s.Discussions)
		for i := range s.Discussions {
			s.Discussions[i].Delivered = s.Discussions[i].Delivered || slices.Contains(p.Annotations, s.Discussions[i].ID)
		}
	case PriorityType.Name():
		p, err := PriorityType.As(ev)
		i := s.tree(p.Tree)
		if err != nil || i < 0 {
			return s, false
		}
		t := s.Trees[i].Tree
		k := t.task(p.Task)
		if k < 0 {
			return s, false
		}
		t.Tasks = slices.Clone(t.Tasks)
		t.Tasks[k].Priority = p.Priority
		s.Trees = slices.Clone(s.Trees)
		s.Trees[i].Tree = t
	default:
		if !forked(ev) {
			return s, false
		}
		s.Discussions = slices.DeleteFunc(slices.Clone(s.Discussions), func(d Discussion) bool { return !d.Delivered && d.Kind != NoteDiscuss })
	}
	return s, true
}
