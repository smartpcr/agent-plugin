// Package trajectory is the trajectory view (DH-D-UIWORK-1, ui-work.md §6.1):
// a session's log folded into records (input, assistant, tool, compaction),
// grouped by turn and step, read one bounded step-aligned window at a time,
// searched, and linked by record into the step that holds it.
package trajectory

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// The record kinds.
const (
	KindSystem     = "system"
	KindUser       = "user"
	KindContext    = "context"
	KindCompaction = "compaction"
	KindAssistant  = "assistant"
	KindTool       = "tool"
)

// Kinds are the record kinds in the order the filter lists them.
var Kinds = []string{KindUser, KindAssistant, KindTool, KindSystem, KindContext, KindCompaction}

// The record states.
const (
	StateRunning     = "running"
	StateDone        = "done"
	StateFailed      = "failed"
	StateInterrupted = "interrupted"
)

// Record is one row of the trajectory: ID is "<kind>:<seq>" of its first
// event, Last its last event; Call is a tool record's call id. Text is the
// whole body, masked, which the row shows an excerpt of and the inspector
// pages through.
type Record struct {
	ID         string
	Kind       string
	Seq, Last  event.Seq
	Turn, Step int
	State      string
	Title      string
	Call       string
	Text       string
	Start      int64
	Dur        int64
	HasDur     bool
	Usage      *vocab.Usage
	Failed     int
}

// Anchor is the record's element id on the page.
func (r Record) Anchor() string { return "rec-" + strconv.FormatInt(int64(r.Seq), 10) }

// SeqOf is the first event of record id ("<kind>:<seq>"), or false.
func SeqOf(id string) (event.Seq, bool) {
	_, n, ok := strings.Cut(id, ":")
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseInt(n, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return event.Seq(v), true
}

func text(m vocab.Message) string {
	var b strings.Builder
	for _, bl := range m.Blocks() {
		var s string
		switch {
		case bl.Text != nil:
			s = bl.Text.Text
		case bl.Reasoning != nil && !bl.Reasoning.Redacted:
			s = bl.Reasoning.Text
		case bl.ToolUse != nil:
			s = bl.ToolUse.Name + " " + string(bl.ToolUse.Args)
		case bl.ToolResult != nil:
			for _, p := range bl.ToolResult.Parts {
				if p.Text != nil {
					s += p.Text.Text
				}
			}
		}
		if s == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(s)
	}
	return b.String()
}

// Fold is recs as trajectory records in log order; mask hides released
// secrets in every text (nil: none). A window that starts inside a step folds
// what it holds: a result whose call it did not read is a tool record alone.
func Fold(recs []store.Record, mask func(string) string) []Record {
	if mask == nil {
		mask = func(s string) string { return s }
	}
	var (
		out                []Record
		turn, step, failed int
		calls              = map[string]int{}
	)
	add := func(rec store.Record, kind, title, body string) *Record {
		out = append(out, Record{ID: kind + ":" + strconv.FormatInt(int64(rec.Seq), 10), Kind: kind, Seq: rec.Seq, Last: rec.Seq,
			Turn: turn, Step: step, State: StateDone, Title: title, Text: mask(body), Start: rec.Time})
		return &out[len(out)-1]
	}
	for _, rec := range recs {
		switch rec.Type {
		case event.TurnStartType.Name():
			if p, err := event.TurnStartType.Decode(rec); err == nil {
				turn, step = p.Turn, 0
			}
		case event.StepStartType.Name():
			if p, err := event.StepStartType.Decode(rec); err == nil {
				turn, step, failed = p.Turn, p.Step, 0
			}
		case event.TurnEndType.Name():
			p, err := event.TurnEndType.Decode(rec)
			if err != nil || p.Reason.Kind == event.ReasonCompleted {
				continue
			}
			for i := range out {
				if out[i].Turn == p.Turn && out[i].State == StateRunning {
					out[i].State = StateInterrupted
				}
			}
		case event.SystemMessage.Name(), event.DeveloperMessage.Name():
			if p, err := event.SystemMessage.Decode(rec); err == nil {
				add(rec, KindSystem, rec.Type, text(p.Message))
			}
		case event.UserMessage.Name():
			if p, err := event.UserMessage.Decode(rec); err == nil {
				body := text(p.Message)
				if p.Display != "" {
					body = p.Display
				}
				add(rec, KindUser, "", body)
			}
		case event.RequestHeader.Name():
			add(rec, KindContext, rec.Type, compact(rec.Payload))
		case event.AssistantAttempt.Name():
			if p, err := event.AssistantAttempt.Decode(rec); err == nil && p.Failure != nil {
				failed++
			}
		case event.AssistantMessage.Name():
			p, err := event.AssistantMessage.Decode(rec)
			if err != nil {
				continue
			}
			r := add(rec, KindAssistant, "", text(p.Message))
			r.Usage, r.Failed = p.Usage, failed
			if p.Timing != nil && p.Timing.End >= p.Timing.Start {
				r.Start, r.Dur, r.HasDur = p.Timing.Start, p.Timing.End-p.Timing.Start, true
			}
		case event.ToolCall.Name():
			p, err := event.ToolCall.Decode(rec)
			if err != nil {
				continue
			}
			r := add(rec, KindTool, p.Name, p.Arguments)
			r.State, r.Call = StateRunning, p.CallID
			calls[p.CallID] = len(out) - 1
		case event.ToolResult.Name():
			p, err := event.ToolResult.Decode(rec)
			if err != nil {
				continue
			}
			i, called := calls[p.CallID]
			if !called {
				add(rec, KindTool, "", "").Call = p.CallID
				i = len(out) - 1
			}
			r := &out[i]
			if body := mask(text(p.Message)); body != "" {
				r.Text = strings.TrimPrefix(r.Text+"\n\n"+body, "\n\n")
			}
			r.Last, r.State = rec.Seq, StateDone
			if p.IsError {
				r.State = StateFailed
			}
			if called && rec.Time >= r.Start {
				r.Dur, r.HasDur = rec.Time-r.Start, true
			}
		default:
			switch {
			case strings.HasPrefix(rec.Type, "compaction/"):
				add(rec, KindCompaction, rec.Type, compact(rec.Payload))
			case strings.HasPrefix(rec.Type, "request/"):
				add(rec, KindContext, rec.Type, compact(rec.Payload))
			}
		}
	}
	return out
}

func compact(p string) string {
	var v any
	if json.Unmarshal([]byte(p), &v) != nil {
		return p
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return p
	}
	return string(b)
}

// Window is one read of the trajectory: its records, the first event read
// (the cursor of the earlier window; Earlier false at the log's start) and
// the next event to read (the cursor of the newer window; More false at the
// head). Turns is how many turns the session has.
type Window struct {
	Records []Record
	From    event.Seq
	Next    event.Seq
	Earlier bool
	More    bool
	Turns   int
}

// boundary is whether rec opens a turn or a step: a window starts and ends on
// one, so a step's call and its result are read together.
func boundary(rec store.Record) bool {
	return rec.Type == event.TurnStartType.Name() || rec.Type == event.StepStartType.Name()
}

// PageRecords is the default window, in events.
const PageRecords = 200

// ErrUnavailable is the error while no session store is composed.
var ErrUnavailable = errors.New("trajectory: the session store is not running")

// Reader reads a session's trajectory in windows of at most Limit events
// (0: PageRecords; never above query.MaxWindow), masking with Mask.
type Reader struct {
	Query func() (*query.Service, bool)
	Mask  func(string) string
	Limit int
}

func (r Reader) limit() int {
	if r.Limit <= 0 {
		return PageRecords
	}
	return min(r.Limit, query.MaxWindow)
}

func (r Reader) observe(ctx context.Context, sid session.ID, from event.Seq, n int) (query.Observation, error) {
	q, ok := r.Query()
	if !ok || q == nil {
		return query.Observation{}, ErrUnavailable
	}
	return q.Observe(ctx, sid, query.Window{From: from, Limit: n})
}

// head is the session's next seq and its views.
func (r Reader) head(ctx context.Context, sid session.ID) (query.Observation, error) {
	o, err := r.observe(ctx, sid, 0, 1)
	o.Events = nil
	return o, err
}

// Tail is the last window: the newest steps.
func (r Reader) Tail(ctx context.Context, sid session.ID) (Window, error) {
	o, err := r.head(ctx, sid)
	if err != nil {
		return Window{}, err
	}
	return r.Before(ctx, sid, o.Head)
}

// Before is the window that ends just before event end and starts on a step
// (at the log's start, or anywhere when one step fills the whole window).
func (r Reader) Before(ctx context.Context, sid session.ID, end event.Seq) (Window, error) {
	from := event.Seq(max(0, int64(end)-int64(r.limit())))
	if end <= from {
		o, err := r.head(ctx, sid)
		return r.window(nil, from, from, o), err
	}
	o, err := r.observe(ctx, sid, from, int(end-from))
	if err != nil {
		return Window{}, err
	}
	evs := o.Events
	if from > 0 {
		for i := range evs {
			if boundary(evs[i]) {
				evs = evs[i:]
				break
			}
		}
	}
	return r.window(evs, from, end, o), nil
}

// After is the window from event start, which ends before a step opens unless
// it reaches the head.
func (r Reader) After(ctx context.Context, sid session.ID, start event.Seq) (Window, error) {
	o, err := r.observe(ctx, sid, start, r.limit())
	if err != nil {
		return Window{}, err
	}
	evs, next := o.Events, o.Next
	if o.More {
		for i := len(evs) - 1; i > 0; i-- {
			if boundary(evs[i]) {
				evs, next = evs[:i], evs[i].Seq
				break
			}
		}
	}
	return r.window(evs, start, next, o), nil
}

// At is the window that holds event seq, read from the step that opens it:
// the target of a record or a turn link.
func (r Reader) At(ctx context.Context, sid session.ID, seq event.Seq) (Window, error) {
	from := event.Seq(max(0, int64(seq)-int64(r.limit())/2))
	o, err := r.observe(ctx, sid, from, int(seq-from)+1)
	if err != nil {
		return Window{}, err
	}
	for i := len(o.Events) - 1; i >= 0; i-- {
		if boundary(o.Events[i]) {
			from = o.Events[i].Seq
			break
		}
	}
	return r.After(ctx, sid, from)
}

func (r Reader) window(evs []store.Record, from, next event.Seq, o query.Observation) Window {
	w := Window{Records: Fold(evs, r.Mask), From: from, Next: next, Turns: len(o.Views.Turns.Turns)}
	if len(evs) > 0 {
		w.From = evs[0].Seq
	}
	w.Earlier, w.More = w.From > 0, w.Next < o.Head
	return w
}

// TurnStart is the first event of turn n, or false.
func (r Reader) TurnStart(ctx context.Context, sid session.ID, n int) (event.Seq, bool, error) {
	o, err := r.head(ctx, sid)
	if err != nil {
		return 0, false, err
	}
	for _, t := range o.Views.Turns.Turns {
		if t.Turn == n {
			return t.Start, true, nil
		}
	}
	return 0, false, nil
}

// Match is whether rec is of kind (any when "") and holds q, case-folded, in
// its title or text (any when "").
func Match(rec Record, q, kind string) bool {
	if kind != "" && rec.Kind != kind {
		return false
	}
	if q == "" {
		return true
	}
	q = strings.ToLower(q)
	return strings.Contains(strings.ToLower(rec.Title), q) || strings.Contains(strings.ToLower(rec.Text), q)
}

// SearchMaxHits bounds one search's hits; SearchMaxWindows the windows it
// reads before it stops and offers to go on.
const (
	SearchMaxHits    = 500
	SearchMaxWindows = 20
)

// Found is one search: the hits, newest first, and, when it stopped before
// the log's start, the cursor to go on from.
type Found struct {
	Hits    []Record
	Before  event.Seq
	Stopped bool
}

// Search reads back from event end (the head when 0) one window at a time,
// keeping the records that Match q and kind, newest first.
func (r Reader) Search(ctx context.Context, sid session.ID, end event.Seq, q, kind string) (Found, error) {
	var (
		f   Found
		w   Window
		err error
	)
	if end == 0 {
		w, err = r.Tail(ctx, sid)
	} else {
		w, err = r.Before(ctx, sid, end)
	}
	for n := 1; err == nil; n++ {
		for i := len(w.Records) - 1; i >= 0 && len(f.Hits) < SearchMaxHits; i-- {
			if Match(w.Records[i], q, kind) {
				f.Hits = append(f.Hits, w.Records[i])
			}
		}
		if !w.Earlier {
			return f, nil
		}
		if len(f.Hits) >= SearchMaxHits || n >= SearchMaxWindows {
			f.Before, f.Stopped = w.From, true
			return f, nil
		}
		w, err = r.Before(ctx, sid, w.From)
	}
	return Found{}, err
}

// Find is record id, folded from its first event on, or false.
func (r Reader) Find(ctx context.Context, sid session.ID, id string) (Record, bool, error) {
	seq, ok := SeqOf(id)
	if !ok {
		return Record{}, false, nil
	}
	o, err := r.observe(ctx, sid, seq, query.MaxWindow)
	if err != nil {
		return Record{}, false, err
	}
	for _, rec := range Fold(o.Events, r.Mask) {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return Record{}, false, nil
}
