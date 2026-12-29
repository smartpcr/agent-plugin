// Package transcript is C79, ui.transcript (ui-conversation.md §6.1,
// DH-D-UICONV-1): the node registry, the transcript projection folded from a
// session's log, the session page's transcript (Page, History) and the event
// fragments the stream hub sends (Events, the stream.Renderer).
//
// A node definition names the event types it is offered, finds a node key in
// one event, folds the node's state from its evidence and draws the state. The
// projection keeps one row per node, (session, node key) -> kind, start seq,
// turn, newest evidence seq and folded state, on storage.db (architecture.md
// §4.6), so the page and the stream draw the same rows: applying the fragments
// of seqs after a page's cut to that page gives the page at the later cut.
//
// H-8 closed at M4 (step 41.10): sent user text is drawn through
// internal/ui/usertext, mentions as chips and credentials masked; model text
// goes through internal/ui/render.
package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript/live"
)

// Role is what a matched event does to its node.
type Role int

const (
	// Start creates the node; its seq is the node's start.
	Start Role = iota
	// Update adds the event to the node's evidence.
	Update
)

// Place is where a node is drawn.
type Place int

const (
	// InFlow is the transcript, in start order.
	InFlow Place = iota
	// TurnTail is the end of the node's turn (plan cards and the like).
	TurnTail
)

// State is a node's folded state: JSON, so the projection stores it as is.
type State = json.RawMessage

// Node is a drawn state: the shell the transcript wraps in the node's element.
type Node struct {
	Shell ui.SafeHTML
}

// NodeKey is a node's key within its session: "<kind>:<id>".
type NodeKey string

// NodeDef is one kind of node (ui-conversation.md §6.1).
type NodeDef struct {
	// Kind is unique; the namespace of the definition's ids.
	Kind string
	// Version names the definition's behaviour: a change of any registered
	// kind or version folds the projection again from the session's start.
	Version int
	// Types are the event types offered to Match; required, no catch-all.
	Types []string
	Place Place
	// Match reads this event only: the node's id, the event's role, whether
	// the definition claims the event exclusively, and whether it matched.
	Match func(ev event.Event) (id string, role Role, claim, ok bool)
	// Fold is pure: evidence in seq order, the start first (prev nil). An
	// Update before its node's Start, or a second Start, is not folded and is
	// reported to Options.Warn.
	Fold func(prev State, ev event.Event) State
	// View draws a state; no I/O.
	View func(s State, env ui.Req) Node
	// Closed, when set and it reports true, draws s closed instead of View: a
	// summary whose bodies the page fetches from ref through conversation.body
	// when it is opened (DH-D-UICONV-8), so closed work stays off the page.
	Closed func(s State, ref BodyRef, env ui.Req) (Node, bool)
	// Body is an optional lazy body of one part of the node, from q.From on.
	Body func(s State, q BodyQuery, env ui.Req) (ui.SafeHTML, error)
	// Preparing, when set, draws a tool call the in-flight attempt is still
	// streaming in the live tail (the preparing row, ui-conversation.md sec.
	// 6.2): its name and the argument fields complete so far. The tail uses
	// the definition of the least kind name that has one.
	Preparing func(c live.Call, env ui.Req) (ui.SafeHTML, error)
	// Files, when set, are the files the node carries (fileactions.Carried),
	// Session unset; the transcript draws them after the node with ui.chat's
	// gallery (DH-D-UICHAT-9), each on the session's own byte route.
	Files func(s State) []fileactions.File
}

// BodyRef addresses a node's lazy bodies: the node Key of Session as of At.
// The transcript sets At just past the node's newest evidence, so a body
// fetched later agrees with the summary drawn, on the page and the stream.
type BodyRef struct {
	Session string
	Key     NodeKey
	At      event.Seq
}

// URL is the conversation.body address of part from from on.
func (b BodyRef) URL(part string, from int) string {
	q := url.Values{"part": {part}, "at": {strconv.FormatUint(uint64(b.At), 10)}}
	if from > 0 {
		q.Set("from", strconv.Itoa(from))
	}
	return "/sessions/" + url.PathEscape(b.Session) + "/nodes/" + url.PathEscape(string(b.Key)) + "/body?" + q.Encode()
}

// BodyQuery is one lazy body asked for: its part, where it continues from
// (a line, for paged output) and the address of the rest.
type BodyQuery struct {
	Part string
	From int
	Ref  BodyRef
}

// ErrNoBody is a body asked of a node that has none of that part at the cut.
var ErrNoBody = errors.New("transcript: no such body")

// Errors of Register.
var (
	ErrInvalidDef = errors.New("transcript: invalid node definition")
	ErrDuplicate  = errors.New("transcript: node kind already registered")
)

// registry holds the definitions by kind and by event type.
type registry struct {
	mu     sync.RWMutex
	kinds  map[string]NodeDef
	byType map[string][]string // event type -> kinds, in registration order
}

func newRegistry() *registry {
	return &registry{kinds: map[string]NodeDef{}, byType: map[string][]string{}}
}

// define adds d; the returned func removes it.
func (r *registry) define(d NodeDef) (func(), error) {
	if d.Kind == "" || len(d.Types) == 0 || d.Match == nil || d.Fold == nil || d.View == nil {
		return nil, fmt.Errorf("%w: %q needs a kind, types, Match, Fold and View", ErrInvalidDef, d.Kind)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.kinds[d.Kind]; ok {
		return nil, fmt.Errorf("%w: %q", ErrDuplicate, d.Kind)
	}
	r.kinds[d.Kind] = d
	for _, t := range d.Types {
		r.byType[t] = append(r.byType[t], d.Kind)
	}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.kinds, d.Kind)
		for _, t := range d.Types {
			r.byType[t] = slices.DeleteFunc(r.byType[t], func(k string) bool { return k == d.Kind })
		}
	}, nil
}

// preparing is the Preparing hook of the least kind name that has one, or nil.
func (r *registry) preparing() func(live.Call, ui.Req) (ui.SafeHTML, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var kind string
	var f func(live.Call, ui.Req) (ui.SafeHTML, error)
	for k, d := range r.kinds {
		if d.Preparing != nil && (f == nil || k < kind) {
			kind, f = k, d.Preparing
		}
	}
	return f
}

func (r *registry) def(kind string) (NodeDef, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.kinds[kind]
	return d, ok
}

// signature names the registered kinds and versions; the projection records
// the signature it was folded with and refolds when it differs.
func (r *registry) signature() string {
	r.mu.RLock()
	parts := make([]string, 0, len(r.kinds))
	for k, d := range r.kinds {
		parts = append(parts, strconv.Quote(k)+"@"+strconv.Itoa(d.Version))
	}
	r.mu.RUnlock()
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// match is one definition's match of an event.
type match struct {
	def  NodeDef
	key  NodeKey
	role Role
}

// errClaims is two definitions claiming one event.
var errClaims = errors.New("transcript: two definitions claim the event")

// matches asks every definition registered for ev's type. A claim leaves only
// the claiming definition; two claims are an error naming both.
func (r *registry) matches(ev event.Event) ([]match, error) {
	r.mu.RLock()
	kinds := r.byType[ev.Type()]
	defs := make([]NodeDef, 0, len(kinds))
	for _, k := range kinds {
		defs = append(defs, r.kinds[k])
	}
	r.mu.RUnlock()
	var ms []match
	var claimed *match
	for _, d := range defs {
		id, role, claim, ok, err := safeMatch(d, ev)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		m := match{def: d, key: NodeKey(d.Kind + ":" + id), role: role}
		if claim {
			if claimed != nil {
				return nil, fmt.Errorf("%w: %q and %q", errClaims, claimed.def.Kind, d.Kind)
			}
			claimed = &m
		}
		ms = append(ms, m)
	}
	if claimed != nil {
		return []match{*claimed}, nil
	}
	return ms, nil
}

func safeMatch(d NodeDef, ev event.Event) (id string, role Role, claim, ok bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("transcript: %s match: %v", d.Kind, p)
		}
	}()
	id, role, claim, ok = d.Match(ev)
	return
}

// failed is the state of a node whose fold failed: the node is drawn as one
// "could not render" row naming the event type and seq. Cause is kept for
// diagnosis and never drawn.
type failed struct {
	Failed string    `json:"$failed"`
	Seq    event.Seq `json:"seq"`
	Cause  string    `json:"cause,omitempty"`
}

func failedState(ev event.Event, cause error) State {
	f := failed{Failed: ev.Type(), Seq: ev.Seq()}
	if cause != nil {
		f.Cause = cause.Error()
	}
	b, _ := json.Marshal(f)
	return b
}

// isFailed reports a failed state and what failed.
func isFailed(s State) (failed, bool) {
	var f failed
	if len(s) == 0 || s[0] != '{' || json.Unmarshal(s, &f) != nil || f.Failed == "" {
		return failed{}, false
	}
	return f, true
}

// fold is d.Fold of prev and ev; a panic or a state that is not JSON is a
// failed state, which later evidence does not change, and its cause.
func fold(d NodeDef, prev State, ev event.Event) (s State, cause error) {
	if _, ok := isFailed(prev); ok {
		return prev, nil
	}
	defer func() {
		if p := recover(); p != nil {
			cause = fmt.Errorf("transcript: %s fold of %s at seq %d: %v", d.Kind, ev.Type(), ev.Seq(), p)
			s = failedState(ev, cause)
		}
	}()
	s = d.Fold(prev, ev)
	if !json.Valid(s) {
		cause = fmt.Errorf("transcript: %s fold of %s at seq %d: the state is not JSON", d.Kind, ev.Type(), ev.Seq())
		return failedState(ev, cause), cause
	}
	return s, nil
}

// lifecycle checks m against its node's lifecycle: a Start creates the node
// once, an Update needs it started.
func lifecycle(m match, started bool) error {
	switch {
	case m.role == Start && started:
		return fmt.Errorf("transcript: %s starts again; not folded", m.key)
	case m.role != Start && !started:
		return fmt.Errorf("transcript: %s is updated before its start; not folded", m.key)
	}
	return nil
}

// Register adds d as an effect of owner: unloading owner removes it.
func (s *Service) Register(owner *cordis.Context, d NodeDef) error {
	_, err := owner.Effect("transcript node "+d.Kind, func() (cordis.Disposer, error) {
		remove, err := s.reg.define(d)
		if err != nil {
			return nil, err
		}
		return func() error { remove(); return nil }, nil
	})
	return err
}

// Define adds d outside a component; the returned func removes it.
func (s *Service) Define(d NodeDef) (remove func(), err error) { return s.reg.define(d) }
