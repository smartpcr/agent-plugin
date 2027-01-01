// Package trajectory is the trajectory view (DH-D-UIWORK-1, ui-work.md §6.1):
// a session's log folded into records (input, assistant, tool, compaction),
// grouped by turn and step, read one bounded step-aligned window at a time,
// searched, and linked by record into the step that holds it.
package trajectory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory/values"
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
// pages through. Attached are the files its attachment chips name and the
// images its tool result carries, each once, the names masked and Session unset; a kind that draws no gallery has none.
type Record struct {
	ID         string
	Kind       string
	Seq, Last  event.Seq
	Turn, Step int
	State      string
	Title      string
	Call       string
	Text       string
	Attached   []fileactions.File
	Start      int64
	// First is when an assistant record's first token came, or 0.
	First  int64
	Dur    int64
	HasDur bool
	Usage  *vocab.Usage
	Failed int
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

// Fold is recs as trajectory records in log order; known hides released
// secrets in every text (nil: none). A window that starts inside a step folds
// what it holds: a result whose call it did not read is a tool record alone.
func Fold(recs []store.Record, known func(string) string) []Record {
	out, _ := fold(recs, known)
	return out
}

// timed is r over the time t of its model request.
func (r *Record) timed(t *event.Timing) {
	if t == nil || t.End < t.Start {
		return
	}
	r.Start, r.Dur, r.HasDur = t.Start, t.End-t.Start, true
	if t.FirstToken > t.Start && t.FirstToken <= t.End {
		r.First = t.FirstToken
	}
}

// fold is Fold and the model requests that gave no message, which are rows of no
// window: the answer of their step counts the failed ones, the overview their time.
func fold(recs []store.Record, known func(string) string) (out, attempts []Record) {
	masker := mask.New(known)
	var (
		turn, step, failed int
		calls              = map[string]int{}
	)
	// attach reads images and the chips of an unmasked body: a masked name can hold a
	// "]", and then no longer reads as a chip. The name is masked after, as
	// the transcript's gallery masks it.
	attach := func(r *Record, body string, images []vocab.Image) {
		if !galleried[r.Kind] {
			return
		}
		for _, f := range fileactions.Carried(body, images) {
			if slices.ContainsFunc(r.Attached, func(g fileactions.File) bool { return g.Ref == f.Ref }) {
				continue
			}
			f.Name = masker.Text(f.Name)
			r.Attached = append(r.Attached, f)
		}
	}
	add := func(rec store.Record, kind, title, body string) *Record {
		out = append(out, Record{ID: kind + ":" + strconv.FormatInt(int64(rec.Seq), 10), Kind: kind, Seq: rec.Seq, Last: rec.Seq,
			Turn: turn, Step: step, State: StateDone, Title: title, Text: masker.Known(body), Start: rec.Time})
		r := &out[len(out)-1]
		attach(r, body, nil)
		return r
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
		case event.SystemMessage.Name():
			if p, err := event.SystemMessage.Decode(rec); err == nil {
				add(rec, KindSystem, rec.Type, text(p.Message))
			}
		case event.DeveloperMessage.Name():
			if p, err := event.DeveloperMessage.Decode(rec); err == nil {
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
			p, err := event.AssistantAttempt.Decode(rec)
			if err != nil {
				continue
			}
			r := Record{ID: attemptID + strconv.FormatInt(int64(rec.Seq), 10), Kind: KindAssistant, Seq: rec.Seq, Last: rec.Seq,
				Turn: turn, Step: step, State: StateInterrupted, Start: rec.Time}
			if p.Failure != nil {
				failed++
				r.State = StateFailed
			}
			r.timed(p.Timing)
			attempts = append(attempts, r)
		case event.AssistantMessage.Name():
			p, err := event.AssistantMessage.Decode(rec)
			if err != nil {
				continue
			}
			r := add(rec, KindAssistant, "", text(p.Message))
			r.Usage, r.Failed = p.Usage, failed
			r.timed(p.Timing)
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
			body := text(p.Message)
			attach(r, body, fileactions.ResultImages(p.Message))
			if body = masker.Known(body); body != "" {
				r.Text = strings.TrimPrefix(r.Text+"\n\n"+body, "\n\n")
			}
			r.Last, r.State = rec.Seq, StateDone
			if p.IsError {
				r.State = StateFailed
			}
			if called && rec.Time >= r.Start {
				r.Dur, r.HasDur = rec.Time-r.Start, true
			}
		case agent.SplicedType.Name():
			// A message another agent of the tree sent arrives in the inbox
			// before a step claims it: the record the timeline links to.
			sp, err := agent.SplicedType.Decode(rec)
			if err != nil {
				continue
			}
			var from, body []string
			for _, in := range sp.Inserted {
				if in.Source == subagent.SourceAgentMessage {
					from = append(from, in.By)
					body = append(body, in.Text)
				}
			}
			if len(body) > 0 {
				add(rec, KindUser, strings.Join(slices.Compact(from), ", "), strings.Join(body, "\n\n"))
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
	return out, attempts
}

// attemptID begins the ID of a model request that gave no message.
const attemptID = "attempt:"

// compact is p laid out for reading, or p when it is not JSON. It is never decoded: a
// decoded integer above 2^53 would be rounded.
func compact(p string) string {
	var b bytes.Buffer
	if json.Indent(&b, []byte(p), "", "  ") != nil {
		return p
	}
	return b.String()
}

// Window is one read of the trajectory: its records, the first event read
// (the cursor of the earlier window; Earlier false at the log's start) and
// the next event to read (the cursor of the newer window; More false at the
// head). Turns is how many turns the session has.
//
// At the head the newest step may still be open: Records[Open:] are its
// records and Next is its first event, so the next read folds that step again
// whole and a call drawn running is replaced by itself settled, never joined
// by its result as a record of its own. Open is len(Records) otherwise.
//
// Cut is set when the window holds part of a step longer than MaxStepEvents:
// its calls and results may then be read apart, and the page says so.
type Window struct {
	Records []Record
	Open    int
	From    event.Seq
	Next    event.Seq
	Earlier bool
	More    bool
	Turns   int
	Cut     bool

	attempts []Record
}

// Closed are the window's records of steps that will not change.
func (w Window) Closed() []Record { return w.Records[:w.Open] }

// Live are the records of the open step at the head.
func (w Window) Live() []Record { return w.Records[w.Open:] }

// boundary is whether rec opens a turn or a step: a window starts and ends on
// one, so a step's call and its result are read together.
func boundary(rec store.Record) bool {
	return rec.Type == event.TurnStartType.Name() || rec.Type == event.StepStartType.Name()
}

// PageRecords is the default window, in events.
const PageRecords = 200

// MaxStepEvents bounds how far past its limit a window reads to keep one step
// whole; a step longer than this is cut, and its windows are marked Cut.
var MaxStepEvents = 20 * query.MaxWindow

// ErrUnavailable is the error while no session store is composed.
var ErrUnavailable = errors.New("trajectory: the session store is not running")

// Reader reads a session's trajectory in windows of at most Limit events
// (0: PageRecords; never above query.MaxWindow), masking with Mask.
type Reader struct {
	Query func() (*query.Service, bool)
	Mask  func(string) string
	Limit int
	// Values is the live store of typed tool values, or false; without one no
	// record offers its value.
	Values func() (*values.Store, bool)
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

// span is the events [from, to), read query.MaxWindow at a time, and the last
// observation.
func (r Reader) span(ctx context.Context, sid session.ID, from, to event.Seq) ([]store.Record, query.Observation, error) {
	var (
		out []store.Record
		o   query.Observation
	)
	for from < to {
		var err error
		if o, err = r.observe(ctx, sid, from, int(min(int64(to-from), query.MaxWindow))); err != nil {
			return nil, o, err
		}
		if len(o.Events) == 0 {
			break
		}
		out = append(out, o.Events...)
		from = o.Events[len(o.Events)-1].Seq + 1
	}
	return out, o, nil
}

// stepStart is the last turn or step opening at or before at, read back a
// bounded part at a time; false past MaxStepEvents. The log's start opens one.
func (r Reader) stepStart(ctx context.Context, sid session.ID, at event.Seq) (event.Seq, bool, error) {
	end := at + 1
	for end > 0 {
		left := MaxStepEvents - int(at+1-end)
		if left <= 0 {
			break
		}
		from := event.Seq(max(0, int64(end)-int64(min(query.MaxWindow, left))))
		evs, _, err := r.span(ctx, sid, from, end)
		if err != nil {
			return 0, false, err
		}
		for i := len(evs) - 1; i >= 0; i-- {
			if boundary(evs[i]) {
				return evs[i].Seq, true, nil
			}
		}
		end = from
	}
	return 0, end == 0, nil
}

// Before is the window that ends just before event end and starts on a step:
// the first step that opens within the limit, or, when one step is longer
// than the limit, that step's opening, read back further (DH-D-UIWORK-1: a
// call and its result never straddle a page).
func (r Reader) Before(ctx context.Context, sid session.ID, end event.Seq) (Window, error) {
	from := event.Seq(max(0, int64(end)-int64(r.limit())))
	if end <= from {
		o, err := r.head(ctx, sid)
		return r.window(nil, from, from, o), err
	}
	evs, o, err := r.span(ctx, sid, from, end)
	if err != nil {
		return Window{}, err
	}
	cut := false
	if from > 0 {
		if i := slices.IndexFunc(evs, boundary); i >= 0 {
			evs = evs[i:]
		} else if s, ok, err := r.stepStart(ctx, sid, from-1); err != nil {
			return Window{}, err
		} else if ok {
			if evs, o, err = r.span(ctx, sid, s, end); err != nil {
				return Window{}, err
			}
		} else {
			cut = true
		}
	}
	w := r.window(evs, from, end, o)
	w.Cut = cut
	return w, nil
}

// After is the window from event start, which ends before a step opens unless
// it reaches the head; a step longer than the limit is read on to its end.
func (r Reader) After(ctx context.Context, sid session.ID, start event.Seq) (Window, error) {
	o, err := r.observe(ctx, sid, start, r.limit())
	if err != nil {
		return Window{}, err
	}
	evs, next := o.Events, o.Next
	bounded := false
	if o.More {
		cut := -1
		for i := len(evs) - 1; i > 0; i-- {
			if boundary(evs[i]) {
				cut = i
				break
			}
		}
		if cut > 0 {
			evs, next = evs[:cut], evs[cut].Seq
		}
		for cut < 0 && o.More && len(evs) < MaxStepEvents {
			if o, err = r.observe(ctx, sid, next, min(query.MaxWindow, MaxStepEvents-len(evs))); err != nil {
				return Window{}, err
			}
			if i := slices.IndexFunc(o.Events, boundary); i >= 0 {
				evs, next, cut = append(evs, o.Events[:i]...), o.Events[i].Seq, i
				break
			}
			evs, next = append(evs, o.Events...), o.Next
		}
		bounded = cut < 0 && o.More
	}
	w := r.window(evs, start, next, o)
	// The window holds part of a step when it stops in one that runs past the
	// bound, or starts inside one (the rest of a cut step); before any turn
	// the log's events open none.
	w.Cut = bounded || start > 0 && len(evs) > 0 && !boundary(evs[0]) && w.Turns > 0
	return w, nil
}

// At is the window that holds event seq, read from the step that opens it:
// the target of a record or a turn link.
func (r Reader) At(ctx context.Context, sid session.ID, seq event.Seq) (Window, error) {
	from, ok, err := r.stepStart(ctx, sid, seq)
	if err != nil {
		return Window{}, err
	}
	if !ok {
		from = event.Seq(max(0, int64(seq)-int64(r.limit())/2))
	}
	w, err := r.After(ctx, sid, from)
	w.Cut = w.Cut || !ok
	return w, err
}

func (r Reader) window(evs []store.Record, from, next event.Seq, o query.Observation) Window {
	w := Window{From: from, Next: next, Turns: len(o.Views.Turns.Turns)}
	if len(evs) > 0 {
		w.From = evs[0].Seq
	}
	w.Earlier, w.More = w.From > 0, w.Next < o.Head
	open := len(evs)
	if !w.More {
		for i := len(evs) - 1; i >= 0; i-- {
			if boundary(evs[i]) {
				open, w.Next = i, evs[i].Seq
				break
			}
		}
	}
	w.Records, w.attempts = fold(evs[:open], r.Mask)
	w.Open = len(w.Records)
	live, tried := fold(evs[open:], r.Mask)
	w.Records, w.attempts = append(w.Records, live...), append(w.attempts, tried...)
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
	// Cut is set when a hit came from a window holding part of a step
	// longer than MaxStepEvents: its call or result may be shown apart.
	Cut bool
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
				f.Hits, f.Cut = append(f.Hits, w.Records[i]), f.Cut || w.Cut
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

// Find is record id, folded as the window that holds it folds it: the whole
// step, read across query windows, so the inspector and the list agree on
// every record a step's length lets them read whole; or false.
func (r Reader) Find(ctx context.Context, sid session.ID, id string) (Record, bool, error) {
	seq, ok := SeqOf(id)
	if !ok {
		return Record{}, false, nil
	}
	w, err := r.At(ctx, sid, seq)
	if err != nil {
		return Record{}, false, err
	}
	for _, rec := range w.Records {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return Record{}, false, nil
}
