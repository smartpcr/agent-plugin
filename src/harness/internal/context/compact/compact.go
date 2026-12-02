// Package compact is the compaction contract of DH-D-CONTEXT-5 (component
// C103, context-compaction-skill.md §6.2): the threshold policy, the pure span
// plan and the log-only events of one compaction transaction. Providers
// (compact/basic) implement request.Considerer over it.
//
// Nothing is deleted (INV-10). A compaction appends events: the span it
// summarises is shadowed on the surface by one checkpoint user/message whose
// replace operation cites every replaced node, and the full log keeps every
// replaced event. compaction/summary lists the replaced sequence numbers and
// the checkpoint ends with a code-written footer (DH-ADR-CONTEXT-10); together
// they are what recall reads.
package compact

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// CheckpointKind is the source kind of the message that replaces a span.
const CheckpointKind = "compaction-checkpoint"

// Purpose is the auxiliary request purpose of a summariser call.
const Purpose = "compaction"

// The outcomes of compaction/attempt and compaction/end.
const (
	OutcomeSucceeded  = "succeeded"
	OutcomeSummarized = "summarized"
	// OutcomeReduced closes a compaction whose model-free reductions alone
	// brought the request under the threshold: no summary was asked for.
	OutcomeReduced   = "reduced"
	OutcomeFailed    = "failed"
	OutcomeCancelled = "cancelled"
	OutcomeChanged   = "changed"
	// OutcomeInterrupted closes a bracket a dead host left open, on resume.
	OutcomeInterrupted = "interrupted"
)

// The reasons a compaction fails with.
const (
	CodeSummaryFailed herr.Reason = "compact/summary-failed"
	CodeChanged       herr.Reason = "compact/changed"
	// CodePersistence is a compaction stored in the session whose closing
	// flush failed: the result holds in memory but is not yet durable.
	CodePersistence herr.Reason = "compact/persistence"
)

// Config is basic.Config (UP-CFG-dsh-compaction-basic), the fields this build
// reads.
type Config struct {
	// Auto runs a pressure compaction when the threshold is crossed. A
	// model-switch trigger compacts regardless.
	Auto bool `json:"auto"`
	// ThresholdRatio is the fraction of the window that triggers.
	ThresholdRatio float64 `json:"thresholdRatio,omitempty"`
	// HeadroomTokens is B; 0 is min(65536, floor(W × 0.2)).
	HeadroomTokens int `json:"headroomTokens,omitempty"`
	// RetainRatio is the fraction of W − O kept verbatim as the tail.
	RetainRatio float64 `json:"retainRatio,omitempty"`
	// SummaryMaxTokens caps the summariser's reply; 0 is no cap.
	SummaryMaxTokens int `json:"summaryMaxTokens,omitempty"`
	// SummaryEffort overrides the reasoning effort of the summariser call. ""
	// is the lowest level the route's model accepts (DH-ADR-CONTEXT-5), or the
	// route's default for a model whose catalogue entry names no levels.
	SummaryEffort string `json:"summaryEffort,omitempty"`
	// MaxConsecutiveFailures stops pressure compaction on a route after that
	// many failures in a row, until one succeeds.
	MaxConsecutiveFailures int `json:"maxConsecutiveFailures,omitempty"`
	// PruneChars is the pruner's threshold in characters (DH-ADR-CONTEXT-6):
	// once a trigger qualifies, every tool result longer is cut to its head, a
	// marker and its tail before any summary is asked for. 0 turns pruning off.
	PruneChars int `json:"pruneChars,omitempty"`
}

// Default is the configuration with its documented defaults.
func Default() Config {
	return Config{Auto: true, ThresholdRatio: 0.8, RetainRatio: 0.16, MaxConsecutiveFailures: 3, PruneChars: 8192}
}

// Validate refuses a configuration that cannot work.
func (c Config) Validate() error {
	switch {
	case c.ThresholdRatio <= 0 || c.ThresholdRatio > 1:
		return fmt.Errorf("compact: thresholdRatio %v is not in (0, 1]", c.ThresholdRatio)
	case c.RetainRatio < 0 || c.RetainRatio >= 1:
		return fmt.Errorf("compact: retainRatio %v is not in [0, 1)", c.RetainRatio)
	case c.HeadroomTokens < 0 || c.SummaryMaxTokens < 0 || c.MaxConsecutiveFailures < 0 || c.PruneChars < 0:
		return errors.New("compact: token counts and failure limits are never negative")
	}
	return nil
}

// Threshold is floor(min(W × thresholdRatio, W − O − B)) for a window of w
// tokens with o reserved for output.
func (c Config) Threshold(w, o int) int {
	b := c.HeadroomTokens
	if b == 0 {
		b = min(65536, w/5)
	}
	return max(0, min(int(math.Floor(float64(w)*c.ThresholdRatio)), w-o-b))
}

// Retain is the token budget of the retained tail: retainRatio of W − O.
func (c Config) Retain(w, o int) int {
	return int(math.Floor(float64(max(0, w-o)) * c.RetainRatio))
}

// Node is one surface node as the planner sees it.
type Node struct {
	Seq     event.Seq
	Message vocab.Message
	Tokens  int
}

// Plan is the span to summarise: nodes [Start, End) of the surface.
type Plan struct{ Start, End int }

// Empty reports whether there is nothing to summarise.
func (p Plan) Empty() bool { return p.End <= p.Start }

// PlanSpan chooses the span, purely: from the first node that is not a system
// or developer message up to the retained tail, the longest suffix whose
// tokens fit retain. Both cuts are balanced edges: neither the span nor the
// tail begins with a tool result, so no tool call is cut from its result. A
// span that is only one checkpoint is empty: summarising it frees nothing.
func PlanSpan(nodes []Node, retain int) Plan {
	start := 0
	for start < len(nodes) && isSystem(nodes[start].Message) {
		start++
	}
	end, kept := len(nodes), 0
	for end > start && kept+nodes[end-1].Tokens <= retain {
		kept += nodes[end-1].Tokens
		end--
	}
	for end > start && end < len(nodes) && nodes[end].Message.Role() == vocab.RoleTool {
		end--
	}
	for start < end && nodes[start].Message.Role() == vocab.RoleTool {
		start++
	}
	if end-start == 1 && IsCheckpoint(nodes[start].Message) {
		return Plan{}
	}
	return Plan{Start: start, End: end}
}

func isSystem(m vocab.Message) bool {
	return m.Role() == vocab.RoleSystem || m.Role() == vocab.RoleDeveloper
}

// IsCheckpoint reports whether m is a compaction checkpoint.
func IsCheckpoint(m vocab.Message) bool {
	src, ok := m.Source()
	return ok && src.Kind == CheckpointKind
}

// Footer is the code-written end of a checkpoint (DH-ADR-CONTEXT-10).
func Footer(id string, replaced int) string {
	return fmt.Sprintf("\n\n[compaction %s replaced %d messages; the full history stays in the session log]", id, replaced)
}

// Start is compaction/start: a compaction opened.
type Start struct {
	ID        string        `json:"id"`
	Trigger   string        `json:"trigger"`
	Turn      int           `json:"turn"`
	Step      int           `json:"step"`
	Route     vocab.RouteID `json:"route"`
	Pressure  int           `json:"pressure"`
	Threshold int           `json:"threshold"`
}

// Request is compaction/request: everything the summariser is sent beyond the
// session's own prefix. The request is rebuilt from it and the folds as of it
// (session.RequestFrom) after it is flushed (DH-ADR-CONTEXT-5): the tools of
// the request header in force and every surface node up to the span's last,
// replayed byte for byte, then the one instruction. Model is the selected model
// of Route whose window the compaction was measured against, which serves the
// call; "" is the route's default model.
type Request struct {
	ID              string        `json:"id"`
	Route           vocab.RouteID `json:"route"`
	Model           string        `json:"model,omitempty"`
	Instruction     string        `json:"instruction"`
	Span            []event.Seq   `json:"span"`
	Effort          string        `json:"effort,omitempty"`
	MaxOutputTokens int           `json:"maxOutputTokens,omitempty"`
}

// Attempt is compaction/attempt: the one settled summariser call.
type Attempt struct {
	ID            string       `json:"id"`
	RequestSeq    event.Seq    `json:"requestSeq"`
	Outcome       string       `json:"outcome"`
	RequestDigest string       `json:"requestDigest,omitempty"`
	Usage         *vocab.Usage `json:"usage,omitempty"`
	Failure       string       `json:"failure,omitempty"`
}

// Summary is compaction/summary: the summary and the nodes it shadowed.
type Summary struct {
	ID       string        `json:"id"`
	Text     string        `json:"text"`
	Shadowed []event.Seq   `json:"shadowed"`
	Tokens   int           `json:"tokens"`
	Freed    int           `json:"freed"`
	Route    vocab.RouteID `json:"route"`
}

// End is compaction/end: the one close of a compaction/start.
type End struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Failure string `json:"failure,omitempty"`
}

func needID(id string) error {
	if id == "" {
		return errors.New("compaction: an event needs the compaction id")
	}
	return nil
}

// The log-only compaction events. None enters the model's history; the
// checkpoint user/message does.
var (
	StartType = event.MustDefine(event.Default(), event.Spec[Start]{Name: "compaction/start", Version: 1, Ignorable: true, NoSources: true,
		Validate: func(s Start) error { return needID(s.ID) }})
	RequestType = func() *event.Type[Request] {
		t := event.MustDefine(event.Default(), event.Spec[Request]{Name: "compaction/request", Version: 1, Ignorable: true, NoSources: true,
			Validate: func(r Request) error {
				if r.Route == "" || r.Instruction == "" || len(r.Span) == 0 {
					return errors.New("compaction/request: route, instruction and span are required")
				}
				return needID(r.ID)
			}})
		if err := surface.DeclareBuilder(event.Default(), t.Name(), buildRequest); err != nil {
			panic(err)
		}
		return t
	}()
	AttemptType = event.MustDefine(event.Default(), event.Spec[Attempt]{Name: "compaction/attempt", Version: 1, Ignorable: true, NoSources: true,
		Validate: func(a Attempt) error { return needID(a.ID) }})
	SummaryType = event.MustDefine(event.Default(), event.Spec[Summary]{Name: "compaction/summary", Version: 1, Ignorable: true, NoSources: true,
		Validate: func(s Summary) error {
			if s.Text == "" || len(s.Shadowed) == 0 {
				return errors.New("compaction/summary: text and shadowed nodes are required")
			}
			return needID(s.ID)
		}})
	EndType = event.MustDefine(event.Default(), event.Spec[End]{Name: "compaction/end", Version: 1, Ignorable: true, NoSources: true,
		Validate: func(e End) error { return needID(e.ID) }})
)

// buildRequest is compaction/request's request builder. It replays the
// session's prefix so the provider's prefix cache is reused: the tools of the
// request header in force (offered with tool choice none, so the answer is
// text) and every surface node from the system prompt to the span's last node,
// as logged. One user message with the instruction follows.
func buildRequest(ev event.Event, at surface.View, b *surface.AuxBuilder) error {
	var r Request
	if err := json.Unmarshal([]byte(ev.Raw()), &r); err != nil {
		return err
	}
	b.Purpose(Purpose)
	b.Route(r.Route)
	ctl := vocab.Controls{Effort: r.Effort, MaxOutputTokens: r.MaxOutputTokens}
	if hdr, ok := at.RequestHeader(); ok && len(hdr.Tools) > 0 {
		b.Tools(hdr.Tools...)
		ctl.ToolChoice = vocab.ToolChoice{Mode: vocab.ToolChoiceNone}
	}
	b.Controls(ctl)
	h, last := at.History(), r.Span[len(r.Span)-1]
	found := false
	for i := 0; i < h.Len() && !found; i++ {
		m, err := h.At(i).Message()
		if err != nil {
			return err
		}
		b.Message(m)
		found = h.At(i).Seq() == last
	}
	if !found {
		return fmt.Errorf("compaction/request %s: span end %d is not on the surface", r.ID, last)
	}
	ins, err := vocab.RestoreMessage(r.ID+"-instruction", vocab.RoleUser, nil, vocab.TextBlock(r.Instruction))
	if err != nil {
		return err
	}
	b.Message(ins)
	return nil
}
