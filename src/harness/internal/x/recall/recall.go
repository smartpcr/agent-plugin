// Package recall is x.recall.tools (X3, DH-D-XINSPECT-6, C226): five read-only
// tools with which a model finds and reads earlier sessions of its own
// workspace. It is a thin consumer of the session query (DH-ADR-XINSPECT-6):
// each tool turns its arguments into calls of query.Service, reading as the
// calling agent under the visibility policy of session.tools, so a session
// outside the workspace is answered exactly as one that does not exist. The
// package holds no index and no authorisation of its own.
package recall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The tools' model-facing names.
const (
	SearchName      = "session_search"
	EventSearchName = "session_event_search"
	TraceName       = "session_trace"
	EventTraceName  = "session_event_trace"
	EventReadName   = "session_event_read"
)

// The defaults of Config.
const (
	DefaultMaxSearchResults = 100
	DefaultSearchTimeout    = 30 * time.Second
)

const (
	// defaultNeighbours is how many events session_event_read summarises on
	// each side when the call does not say.
	defaultNeighbours = 3
	// maxCited bounds the events session_event_trace lists.
	maxCited = 100
	// snippetRunes and summaryRunes cap a hit's snippet and a neighbour's text.
	snippetRunes = 240
	summaryRunes = 200
)

// Config is x.recall.tools' configuration.
type Config struct {
	// MaxSearchResults is the page of the two search tools; zero is
	// DefaultMaxSearchResults.
	MaxSearchResults int `json:"maxSearchResults,omitempty" dsh:"min=0,max=200"`
	// SearchTimeout is the deadline of the two search tools; zero is
	// DefaultSearchTimeout.
	SearchTimeout time.Duration `json:"searchTimeout,omitempty"`
}

// Validate refuses a page over the index's own bound and a negative deadline.
func (c Config) Validate() error {
	if c.MaxSearchResults < 0 || c.MaxSearchResults > search.MaxLimit {
		return fmt.Errorf("maxSearchResults: %d is not in 0 to %d", c.MaxSearchResults, search.MaxLimit)
	}
	if c.SearchTimeout < 0 {
		return errors.New("searchTimeout: never negative")
	}
	return nil
}

func (c Config) withDefaults() Config {
	if c.MaxSearchResults == 0 {
		c.MaxSearchResults = DefaultMaxSearchResults
	}
	if c.SearchTimeout == 0 {
		c.SearchTimeout = DefaultSearchTimeout
	}
	return c
}

// Reader is the session query reading as the agent a call is attributed to.
type Reader func(ctx context.Context, run htools.Run) (*query.Service, error)

// Recall is the five tools over one reader.
type Recall struct {
	open Reader
	cfg  Config
}

// New is the tools over open.
func New(open Reader, cfg Config) (*Recall, error) {
	if open == nil {
		return nil, errors.New("recall: a session reader is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("recall: %w", err)
	}
	return &Recall{open: open, cfg: cfg.withDefaults()}, nil
}

// SearchIn is session_search's arguments: upstream's, plus mode and cursor.
type SearchIn struct {
	Query               string   `json:"query" dsh:"required,min=1,max=1000" jsonschema:"the words or phrase to find"`
	Mode                string   `json:"mode,omitempty" dsh:"enum=ranked|literal" jsonschema:"ranked (default) matches the whole words of the phrase; literal matches the text anywhere, ignoring case"`
	SessionIDs          []string `json:"session_ids,omitempty" dsh:"max=100" jsonschema:"search only these sessions"`
	CreatedAtFrom       string   `json:"created_at_from,omitempty" jsonschema:"only sessions created at or after this RFC 3339 time"`
	CreatedAtTo         string   `json:"created_at_to,omitempty" jsonschema:"only sessions created at or before this RFC 3339 time"`
	ParentSessionIDs    []string `json:"parent_session_ids,omitempty" dsh:"max=100" jsonschema:"only sessions created by or forked from one of these"`
	IncludeRootSessions bool     `json:"include_root_sessions,omitempty" jsonschema:"also sessions without a parent; without parent_session_ids, only those"`
	EventSeqFrom        uint64   `json:"event_seq_from,omitempty" jsonschema:"only matches at or after this event seq"`
	EventSeqTo          *uint64  `json:"event_seq_to,omitempty" jsonschema:"only matches at or before this event seq"`
	EventTimeFrom       string   `json:"event_time_from,omitempty" jsonschema:"only matches at or after this RFC 3339 time"`
	EventTimeTo         string   `json:"event_time_to,omitempty" jsonschema:"only matches at or before this RFC 3339 time"`
	EventTypes          []string `json:"event_types,omitempty" dsh:"max=100" jsonschema:"only events of these types, such as user/message, assistant/message, tool/call or tool/result"`
	EventSurfaces       []string `json:"event_surfaces,omitempty" dsh:"max=3" jsonschema:"only events of these classes: current (in the model history), shadowed (replaced in it) or log-only"`
	Cursor              string   `json:"cursor,omitempty" jsonschema:"next_cursor of the previous page, with the same other arguments"`
}

// SessionHit is one session session_search found, by its strongest match.
type SessionHit struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Seq       uint64 `json:"seq"`
	Role      string `json:"role"`
	Snippet   string `json:"snippet"`
}

// SearchOut is session_search's result. The paging fields come first, so a
// result the pipeline cuts still shows them.
type SearchOut struct {
	// Truncated says more matched than this page holds.
	Truncated  bool         `json:"truncated"`
	NextCursor string       `json:"next_cursor"`
	Sessions   []SessionHit `json:"sessions"`
}

// EventSearchIn is session_event_search's arguments.
type EventSearchIn struct {
	Query      string   `json:"query" dsh:"required,min=1,max=1000" jsonschema:"the words or phrase to find"`
	Mode       string   `json:"mode,omitempty" dsh:"enum=ranked|literal" jsonschema:"ranked (default) matches the whole words of the phrase; literal matches the text anywhere, ignoring case"`
	SessionID  string   `json:"session_id,omitempty" jsonschema:"the session to search; this one by default"`
	SeqFrom    uint64   `json:"seq_from,omitempty" jsonschema:"only events at or after this seq"`
	SeqTo      *uint64  `json:"seq_to,omitempty" jsonschema:"only events at or before this seq"`
	TimeFrom   string   `json:"time_from,omitempty" jsonschema:"only events at or after this RFC 3339 time"`
	TimeTo     string   `json:"time_to,omitempty" jsonschema:"only events at or before this RFC 3339 time"`
	EventTypes []string `json:"event_types,omitempty" dsh:"max=100" jsonschema:"only events of these types, such as user/message, assistant/message, tool/call or tool/result"`
	Surfaces   []string `json:"surfaces,omitempty" dsh:"max=3" jsonschema:"only events of these classes: current (in the model history), shadowed (replaced in it) or log-only"`
	Cursor     string   `json:"cursor,omitempty" jsonschema:"next_cursor of the previous page, with the same other arguments"`
}

// EventHit is one matching event.
type EventHit struct {
	Seq     uint64 `json:"seq"`
	Role    string `json:"role"`
	Snippet string `json:"snippet"`
}

// EventSearchOut is session_event_search's result.
type EventSearchOut struct {
	SessionID  string     `json:"session_id"`
	Truncated  bool       `json:"truncated"`
	NextCursor string     `json:"next_cursor"`
	Events     []EventHit `json:"events"`
}

// Search is session_search's body: the caller's own session never matches.
func (r *Recall) Search(ctx context.Context, in SearchIn, run htools.Run) (SearchOut, error) {
	q, err := r.query(SearchName, in.Query, in.Mode, in.Cursor, in.EventSeqFrom, in.EventSeqTo, in.EventTypes, in.EventSurfaces)
	if err != nil {
		return SearchOut{}, err
	}
	q.Group, q.Sessions = true, in.SessionIDs
	q.Filter.Except, q.Filter.Parents, q.Filter.Roots = string(run.Agent.Session), in.ParentSessionIDs, in.IncludeRootSessions
	if err := times(SearchName, stamp{"created_at_from", in.CreatedAtFrom, &q.Filter.CreatedFrom}, stamp{"created_at_to", in.CreatedAtTo, &q.Filter.CreatedTo},
		stamp{"event_time_from", in.EventTimeFrom, &q.Filter.TimeFrom}, stamp{"event_time_to", in.EventTimeTo, &q.Filter.TimeTo}); err != nil {
		return SearchOut{}, err
	}
	svc, err := r.open(ctx, run)
	if err != nil {
		return SearchOut{}, err
	}
	p, err := svc.Search(ctx, q)
	if err != nil {
		return SearchOut{}, refused(SearchName, err)
	}
	out := SearchOut{Truncated: p.Truncated || p.Next != "", NextCursor: p.Next, Sessions: []SessionHit{}}
	for _, h := range p.Hits {
		name, err := titleOf(ctx, svc, session.ID(h.Session))
		if errors.Is(err, store.ErrNotFound) {
			continue // deleted or hidden since the search
		}
		if err != nil {
			return SearchOut{}, err
		}
		out.Sessions = append(out.Sessions, SessionHit{SessionID: h.Session, Title: name, Seq: uint64(h.Seq), Role: h.Role, Snippet: clip(h.Snippet, snippetRunes)})
	}
	return out, nil
}

// EventSearch is session_event_search's body. In the caller's own session it
// ends before the step that made the call, so a call never finds itself.
func (r *Recall) EventSearch(ctx context.Context, in EventSearchIn, run htools.Run) (EventSearchOut, error) {
	q, err := r.query(EventSearchName, in.Query, in.Mode, in.Cursor, in.SeqFrom, in.SeqTo, in.EventTypes, in.Surfaces)
	if err != nil {
		return EventSearchOut{}, err
	}
	if err := times(EventSearchName, stamp{"time_from", in.TimeFrom, &q.Filter.TimeFrom}, stamp{"time_to", in.TimeTo, &q.Filter.TimeTo}); err != nil {
		return EventSearchOut{}, err
	}
	id := session.ID(in.SessionID)
	if id == "" {
		id = run.Agent.Session
	}
	svc, err := r.open(ctx, run)
	if err != nil {
		return EventSearchOut{}, err
	}
	// Head answers for a session the caller may not see as for a missing one.
	if _, err := svc.Head(ctx, id); err != nil {
		return EventSearchOut{}, err
	}
	out := EventSearchOut{SessionID: string(id), Events: []EventHit{}}
	if id == run.Agent.Session {
		step, ok, err := svc.Last(ctx, id, event.StepStartType.Name())
		if err != nil {
			return EventSearchOut{}, err
		}
		if ok && step == 0 {
			return out, nil
		}
		if ok && (q.Filter.SeqTo == nil || *q.Filter.SeqTo >= step) {
			last := step - 1
			q.Filter.SeqTo = &last
		}
	}
	q.Sessions = []string{string(id)}
	p, err := svc.Search(ctx, q)
	if err != nil {
		return EventSearchOut{}, refused(EventSearchName, err)
	}
	out.Truncated, out.NextCursor = p.Truncated || p.Next != "", p.Next
	for _, h := range p.Hits {
		out.Events = append(out.Events, EventHit{Seq: uint64(h.Seq), Role: h.Role, Snippet: clip(h.Snippet, snippetRunes)})
	}
	return out, nil
}

// query is the part of a search both tools share.
func (r *Recall) query(tool, text, mode, cursor string, from uint64, to *uint64, types, surfaces []string) (search.Query, error) {
	q := search.Query{Text: text, Limit: r.cfg.MaxSearchResults, Cursor: cursor,
		Filter: search.Filter{SeqFrom: event.Seq(from), Types: types, Surfaces: surfaces}}
	if to != nil {
		seq := event.Seq(*to)
		q.Filter.SeqTo = &seq
	}
	if mode == search.Literal.String() {
		q.Mode = search.Literal
	}
	classes := []string{views.ClassCurrent, views.ClassShadowed, views.ClassLogOnly}
	for _, s := range surfaces {
		if !slices.Contains(classes, s) {
			return search.Query{}, invalid(tool, "surface %q is not one of %s", s, strings.Join(classes, ", "))
		}
	}
	return q, nil
}

// TraceIn is session_trace's arguments.
type TraceIn struct {
	SessionID string `json:"session_id" dsh:"required,min=1" jsonschema:"the session to trace"`
}

// Ancestor is a session another was forked from, or, with Unavailable, the end
// of what can be told: a session that is gone or that the caller may not see,
// without its id.
type Ancestor struct {
	SessionID   string `json:"session_id,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
	// ThroughSeq is the last event the next session down inherited.
	ThroughSeq uint64 `json:"through_seq"`
}

// Descendant is a session forked from ParentSessionID.
type Descendant struct {
	SessionID       string `json:"session_id"`
	ParentSessionID string `json:"parent_session_id"`
	ThroughSeq      uint64 `json:"through_seq"`
}

// TraceOut is session_trace's result, ancestors from the oldest.
type TraceOut struct {
	SessionID string `json:"session_id"`
	// Truncated says a bound cut Ancestors or Descendants.
	Truncated   bool         `json:"truncated"`
	Ancestors   []Ancestor   `json:"ancestors"`
	Descendants []Descendant `json:"descendants"`
}

// Trace is session_trace's body.
func (r *Recall) Trace(ctx context.Context, in TraceIn, run htools.Run) (TraceOut, error) {
	svc, err := r.open(ctx, run)
	if err != nil {
		return TraceOut{}, err
	}
	id := session.ID(in.SessionID)
	l, err := svc.Lineage(ctx, id)
	if err != nil {
		return TraceOut{}, err
	}
	forks, cut, err := svc.Descendants(ctx, id)
	if err != nil {
		return TraceOut{}, err
	}
	out := TraceOut{SessionID: in.SessionID, Truncated: l.ChainTruncated || cut, Ancestors: []Ancestor{}, Descendants: []Descendant{}}
	for _, k := range l.Chain[:len(l.Chain)-1] {
		a := Ancestor{SessionID: string(k.ID), ThroughSeq: uint64(k.Through)}
		if k.Gone {
			a.SessionID, a.Unavailable = "", true
		}
		out.Ancestors = append(out.Ancestors, a)
	}
	for _, f := range forks {
		out.Descendants = append(out.Descendants, Descendant{SessionID: string(f.ID), ParentSessionID: string(f.Parent), ThroughSeq: uint64(f.Through)})
	}
	return out, nil
}

// EventTraceIn is session_event_trace's arguments.
type EventTraceIn struct {
	SessionID string `json:"session_id" dsh:"required,min=1" jsonschema:"the session that holds the event"`
	Seq       uint64 `json:"seq" dsh:"required" jsonschema:"the event's seq"`
}

// EventTraceOut is session_event_trace's result.
type EventTraceOut struct {
	SessionID string `json:"session_id"`
	Seq       uint64 `json:"seq"`
	Type      string `json:"type"`
	// Surface is current, shadowed or log-only.
	Surface string `json:"surface"`
	// ReplacedBy is the event that replaced it in the model history.
	ReplacedBy *uint64 `json:"replaced_by,omitempty"`
	// Cites are the events it cites and CitedBy those that cite it, each at
	// most maxCited, which Truncated reports.
	Cites     []uint64 `json:"cites"`
	CitedBy   []uint64 `json:"cited_by"`
	Truncated bool     `json:"truncated"`
}

// EventTrace is session_event_trace's body.
func (r *Recall) EventTrace(ctx context.Context, in EventTraceIn, run htools.Run) (EventTraceOut, error) {
	svc, err := r.open(ctx, run)
	if err != nil {
		return EventTraceOut{}, err
	}
	x, err := svc.Index(ctx, session.ID(in.SessionID))
	if err != nil {
		return EventTraceOut{}, err
	}
	seq := event.Seq(in.Seq)
	e, ok := x.Entry(seq)
	if !ok {
		return EventTraceOut{}, store.Errorf(store.CodeNotFound, "session %s has no event %d", in.SessionID, in.Seq)
	}
	out := EventTraceOut{SessionID: in.SessionID, Seq: in.Seq, Type: e.Type, Surface: e.Class, Cites: []uint64{}, CitedBy: []uint64{}}
	if e.Replaced {
		by := uint64(e.ReplacedBy)
		out.ReplacedBy = &by
	}
	add := func(to *[]uint64, s event.Seq) {
		if len(*to) == maxCited {
			out.Truncated = true
			return
		}
		*to = append(*to, uint64(s))
	}
	for _, s := range e.Cites {
		add(&out.Cites, s)
	}
	for _, o := range x.Events {
		if slices.Contains(o.Cites, seq) {
			add(&out.CitedBy, o.Seq)
		}
	}
	return out, nil
}

// EventReadIn is session_event_read's arguments.
type EventReadIn struct {
	SessionID string `json:"session_id" dsh:"required,min=1" jsonschema:"the session that holds the event"`
	Seq       uint64 `json:"seq" dsh:"required" jsonschema:"the event's seq"`
	Before    *int   `json:"before,omitempty" dsh:"min=0,max=50" jsonschema:"how many events before it to summarise; 3 by default"`
	After     *int   `json:"after,omitempty" dsh:"min=0,max=50" jsonschema:"how many events after it to summarise; 3 by default"`
}

// Neighbour is one event next to the one read, shortened.
type Neighbour struct {
	Seq  uint64 `json:"seq"`
	Type string `json:"type"`
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`
}

// EventReadOut is session_event_read's result. The event's payload comes last,
// so a result the pipeline cuts still shows the rest.
type EventReadOut struct {
	SessionID string          `json:"session_id"`
	Seq       uint64          `json:"seq"`
	Type      string          `json:"type"`
	Time      time.Time       `json:"time"`
	Before    []Neighbour     `json:"before"`
	After     []Neighbour     `json:"after"`
	Data      json.RawMessage `json:"data"`
}

// EventRead is session_event_read's body.
func (r *Recall) EventRead(ctx context.Context, in EventReadIn, run htools.Run) (EventReadOut, error) {
	svc, err := r.open(ctx, run)
	if err != nil {
		return EventReadOut{}, err
	}
	side := func(n *int) int {
		if n == nil {
			return defaultNeighbours
		}
		return *n
	}
	e, err := svc.Event(ctx, session.ID(in.SessionID), event.Seq(in.Seq), side(in.Before), side(in.After))
	if err != nil {
		return EventReadOut{}, err
	}
	return EventReadOut{SessionID: in.SessionID, Seq: in.Seq, Type: e.Event.Type, Time: time.UnixMilli(e.Event.Time).UTC(),
		Before: neighbours(e.Before), After: neighbours(e.After), Data: json.RawMessage(e.Event.Payload)}, nil
}

func neighbours(recs []store.Record) []Neighbour {
	out := make([]Neighbour, 0, len(recs))
	for _, rec := range recs {
		role, text := search.Extract(rec.Type, rec.Payload)
		out = append(out, Neighbour{Seq: uint64(rec.Seq), Type: rec.Type, Role: role, Text: clip(strings.Join(strings.Fields(text), " "), summaryRunes)})
	}
	return out
}

// titleOf is session id's title, "" when its stored row is too far behind the
// log to bring up to date here.
func titleOf(ctx context.Context, svc *query.Service, id session.ID) (string, error) {
	t, err := query.View(ctx, svc, id, title.TitleFold(title.Config{}))
	if errors.Is(err, &views.Error{Code: views.CodeBehind}) {
		return "", nil
	}
	return t.Text, err
}

type stamp struct {
	name, text string
	to         *time.Time
}

// times reads the RFC 3339 arguments that were given.
func times(tool string, stamps ...stamp) error {
	for _, s := range stamps {
		if s.text == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, s.text)
		if err != nil {
			return invalid(tool, "%s: %q is not an RFC 3339 time such as 2026-01-02T15:04:05Z", s.name, s.text)
		}
		*s.to = t
	}
	return nil
}

func invalid(tool, format string, args ...any) error {
	return &htools.Error{Code: htools.CodeInvalidArguments, Tool: tool, Msg: fmt.Sprintf(format, args...)}
}

// refused makes a cursor the search refused an argument error.
func refused(tool string, err error) error {
	if errors.Is(err, &store.Error{Code: search.CodeBadCursor}) {
		return invalid(tool, "cursor: not one this tool issued for this query and mode")
	}
	return err
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
