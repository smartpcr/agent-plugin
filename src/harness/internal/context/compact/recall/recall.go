// Package recall is DH-D-CONTEXT-10 (C164): the two read-only tools that let
// the model read back what a compaction replaced (DH-ADR-CONTEXT-10).
//
// Nothing a compaction replaces is deleted: compaction/summary lists the
// replaced surface events and the log keeps them. history_read renders those
// events, every compaction's in log order, a page at a time; history_search
// pages through the ones whose rendering contains a phrase. Both read only the
// caller's own session, through the session reader the host hands over: an
// event reference that names another session is recall/not-in-session, and no
// other session is ever opened. Results are ordinary tool results.
package recall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The tools' model-facing names.
const (
	ReadName   = "history_read"
	SearchName = "history_search"
)

// The reasons the tools refuse with.
const (
	// CodeNotInSession is an event reference that names another session.
	CodeNotInSession herr.Reason = "recall/not-in-session"
	// CodeNotFound is a compaction id, an event or a page this session's
	// compactions did not replace.
	CodeNotFound herr.Reason = "recall/not-found"
	// CodeInvalidRef is an event reference that is not "<session>:<seq>", or a
	// negative page.
	CodeInvalidRef herr.Reason = "recall/invalid-ref"
)

// readBatch is how many log events one read asks for.
const readBatch = 256

// Config bounds the tools' results.
type Config struct {
	// PageSize is how many replaced events one page renders.
	PageSize int `json:"pageSize,omitempty"`
	// MaxEventChars caps one event's rendering, in runes.
	MaxEventChars int `json:"maxEventChars,omitempty"`
}

// Default is the documented configuration.
func Default() Config { return Config{PageSize: 20, MaxEventChars: 4000} }

// Validate refuses a negative bound; zero is the default.
func (c Config) Validate() error {
	if c.PageSize < 0 || c.MaxEventChars < 0 {
		return errors.New("recall: pageSize and maxEventChars are never negative")
	}
	return nil
}

// Log is what the tools read of a session; session.ReadSession has it.
type Log interface {
	ID() session.ID
	Read(ctx context.Context, from session.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
}

// Sessions is the session reader: the log of the calling agent's session.
type Sessions func(ctx context.Context, caller agent.Ref) (Log, error)

// Recall is the two tools over one session reader.
type Recall struct {
	open Sessions
	cfg  Config
}

// New is the tools over open; a zero bound of cfg is its default.
func New(open Sessions, cfg Config) (*Recall, error) {
	if open == nil {
		return nil, errors.New("recall: a session reader is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	d := Default()
	if cfg.PageSize == 0 {
		cfg.PageSize = d.PageSize
	}
	if cfg.MaxEventChars == 0 {
		cfg.MaxEventChars = d.MaxEventChars
	}
	return &Recall{open: open, cfg: cfg}, nil
}

// ReadIn is history_read's arguments.
type ReadIn struct {
	// Compaction narrows the result to the events one compaction replaced.
	Compaction string `json:"compaction,omitempty"`
	// Event is "<session>:<seq>" as a rendering names it; the result is the
	// page that holds it.
	Event string `json:"event,omitempty"`
	// Page is 1-based; 0 is the first page.
	Page int `json:"page,omitempty"`
}

// SearchIn is history_search's arguments.
type SearchIn struct {
	// Query is matched, ignoring case, against each replaced event's rendering.
	Query      string `json:"query" dsh:"required,min=1"`
	Compaction string `json:"compaction,omitempty"`
	Page       int    `json:"page,omitempty"`
}

// Declarations are history_read and history_search: no side effects, and they
// overlap freely.
func (r *Recall) Declarations() []*tools.Declaration {
	return []*tools.Declaration{
		tools.Define(tools.Spec[ReadIn, string]{
			Name: ReadName,
			Description: "Read back the messages a compaction of this conversation replaced, oldest first, one page at a time. " +
				"Each entry is named <session>:<seq>; pass one as event to get the page that holds it, or a compaction id to read only that compaction's span.",
			Effects:         []tools.Effect{tools.EffectNone},
			Overlap:         func(ReadIn) tools.Overlap { return tools.Free },
			BoundsOwnOutput: true,
			Run:             r.Read,
		}),
		tools.Define(tools.Spec[SearchIn, string]{
			Name:            SearchName,
			Description:     "Search the messages compactions of this conversation replaced for a phrase, ignoring case; matches are listed oldest first, one page at a time.",
			Effects:         []tools.Effect{tools.EffectNone},
			Overlap:         func(SearchIn) tools.Overlap { return tools.Free },
			BoundsOwnOutput: true,
			Run:             r.Search,
		}),
	}
}

// entry is one replaced event: the compaction that replaced it and its seq.
type entry struct {
	compaction string
	seq        event.Seq
}

// Read renders a page of the caller's replaced events.
func (r *Recall) Read(ctx context.Context, in ReadIn, run tools.Run) (string, error) {
	log, all, err := r.replaced(ctx, run, in.Compaction, in.Page)
	if err != nil {
		return "", err
	}
	page := max(in.Page, 1)
	if in.Event != "" {
		sid, seq, err := parseRef(in.Event)
		if err != nil {
			return "", err
		}
		if sid != log.ID() {
			return "", herr.Newf(CodeNotInSession, "event %s is not in this session (%s); recall reads only the calling session", in.Event, log.ID())
		}
		i := slices.IndexFunc(all, func(e entry) bool { return e.seq == seq })
		if i < 0 {
			return "", herr.Newf(CodeNotFound, "event %s was not replaced by a compaction", in.Event)
		}
		page = i/r.cfg.PageSize + 1
	}
	cut, err := r.page(all, page)
	if err != nil {
		return "", err
	}
	evs, err := load(ctx, log, cut)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, e := range cut {
		b.WriteString(r.render(log.ID(), e, evs[e.seq]))
	}
	return b.String() + footer(page, len(all), r.cfg.PageSize, "replaced events"), nil
}

// Search pages through the caller's replaced events whose rendering contains
// in.Query.
func (r *Recall) Search(ctx context.Context, in SearchIn, run tools.Run) (string, error) {
	log, all, err := r.replaced(ctx, run, in.Compaction, in.Page)
	if err != nil {
		return "", err
	}
	evs, err := load(ctx, log, all)
	if err != nil {
		return "", err
	}
	q := strings.ToLower(in.Query)
	var hits []entry
	for _, e := range all {
		if strings.Contains(strings.ToLower(r.format(log.ID(), e, evs[e.seq], -1)), q) {
			hits = append(hits, e)
		}
	}
	page := max(in.Page, 1)
	cut, err := r.page(hits, page)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, e := range cut {
		b.WriteString(r.render(log.ID(), e, evs[e.seq]))
	}
	return b.String() + footer(page, len(hits), r.cfg.PageSize, "matches"), nil
}

func (r *Recall) page(all []entry, page int) ([]entry, error) {
	// Compared before multiplying, so no page number overflows.
	if last := pages(len(all), r.cfg.PageSize); page > last {
		return nil, herr.Newf(CodeNotFound, "page %d is past the last page (%d)", page, last)
	}
	from := (page - 1) * r.cfg.PageSize
	return all[from:min(from+r.cfg.PageSize, len(all))], nil
}

// replaced opens the caller's session and lists the events its compactions
// replaced, in log order, narrowed to one compaction when id is not "".
func (r *Recall) replaced(ctx context.Context, run tools.Run, id string, page int) (Log, []entry, error) {
	if page < 0 {
		return nil, nil, herr.Newf(CodeInvalidRef, "page %d is negative", page)
	}
	if run.Agent.IsZero() {
		return nil, nil, errors.New("recall: the call names no session")
	}
	log, err := r.open(ctx, run.Agent)
	if err != nil {
		return nil, nil, err
	}
	var all []entry
	found := false
	for from := event.Seq(0); ; {
		evs, err := log.Read(ctx, from, readBatch)
		if err != nil {
			return nil, nil, err
		}
		for _, ev := range evs {
			if ev.Type() != compact.SummaryType.Name() {
				continue
			}
			var s compact.Summary
			if err := json.Unmarshal([]byte(ev.Raw()), &s); err != nil {
				return nil, nil, fmt.Errorf("recall: compaction/summary at %d: %w", ev.Seq(), err)
			}
			if id != "" && s.ID != id {
				continue
			}
			found = true
			for _, seq := range s.Shadowed {
				all = append(all, entry{compaction: s.ID, seq: seq})
			}
		}
		if len(evs) < readBatch {
			break
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	if id != "" && !found {
		return nil, nil, herr.Newf(CodeNotFound, "no compaction %q in this session", id)
	}
	return log, all, nil
}

// load reads the events at the entries' seqs, one ranged read per run of
// nearby seqs rather than one read per event.
func load(ctx context.Context, log Log, es []entry) (map[event.Seq]event.Event, error) {
	want := map[event.Seq]bool{}
	seqs := make([]event.Seq, 0, len(es))
	for _, e := range es {
		if !want[e.seq] {
			want[e.seq] = true
			seqs = append(seqs, e.seq)
		}
	}
	slices.Sort(seqs)
	out := make(map[event.Seq]event.Event, len(seqs))
	for i := 0; i < len(seqs); {
		evs, err := log.Read(ctx, seqs[i], int(min(seqs[len(seqs)-1]-seqs[i]+1, readBatch)))
		if err != nil {
			return nil, err
		}
		if len(evs) == 0 {
			return nil, fmt.Errorf("recall: replaced event %d is not in the log", seqs[i])
		}
		for _, ev := range evs {
			if want[ev.Seq()] {
				out[ev.Seq()] = ev
			}
		}
		last := evs[len(evs)-1].Seq()
		for i < len(seqs) && seqs[i] <= last {
			i++
		}
	}
	return out, nil
}

// render is one replaced event: its reference, the compaction, the role and
// the message's text, tool calls and image references, capped.
func (r *Recall) render(sid session.ID, e entry, ev event.Event) string {
	return r.format(sid, e, ev, r.cfg.MaxEventChars)
}

// format is render with the body cut at limit runes; a negative limit is no
// cut, which search matches against.
func (r *Recall) format(sid session.ID, e entry, ev event.Event, limit int) string {
	var p struct {
		Message vocab.Message `json:"message"`
	}
	head := fmt.Sprintf("[%s:%d] (%s) ", sid, e.seq, e.compaction)
	if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil || p.Message.IsZero() {
		return head + ev.Type() + "\n"
	}
	var parts []string
	for _, b := range p.Message.Blocks() {
		switch {
		case b.Text != nil:
			parts = append(parts, b.Text.Text)
		case b.ToolUse != nil:
			parts = append(parts, fmt.Sprintf("call %s %s", b.ToolUse.Name, b.ToolUse.Args))
		case b.ToolResult != nil:
			for _, pt := range b.ToolResult.Parts {
				if pt.Text != nil {
					parts = append(parts, pt.Text.Text)
				} else if pt.Image != nil {
					parts = append(parts, "[image "+pt.Image.Ref+"]")
				}
			}
		case b.Image != nil:
			parts = append(parts, "[image "+b.Image.Ref+"]")
		}
	}
	body := strings.Join(parts, "\n")
	if limit >= 0 && utf8.RuneCountInString(body) > limit {
		body = string([]rune(body)[:limit]) + " [cut]"
	}
	return head + string(p.Message.Role()) + ": " + body + "\n"
}

// parseRef splits "<session>:<seq>".
func parseRef(ref string) (session.ID, event.Seq, error) {
	i := strings.LastIndexByte(ref, ':')
	if i <= 0 {
		return "", 0, herr.Newf(CodeInvalidRef, "event %q is not <session>:<seq>", ref)
	}
	n, err := strconv.ParseUint(ref[i+1:], 10, 63)
	if err != nil {
		return "", 0, herr.Newf(CodeInvalidRef, "event %q is not <session>:<seq>", ref)
	}
	return session.ID(ref[:i]), event.Seq(n), nil
}

func pages(n, size int) int { return max(1, (n+size-1)/size) }

func footer(page, n, size int, what string) string {
	if n == 0 {
		return "(no " + what + ")\n"
	}
	s := fmt.Sprintf("[page %d of %d; %d %s]", page, pages(n, size), n, what)
	if page < pages(n, size) {
		s += fmt.Sprintf(" ask for page %d for more", page+1)
	}
	return s + "\n"
}
