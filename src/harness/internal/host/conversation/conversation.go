// Package conversation is host.conversation (C61, DH-D-API-5): the commands a
// carrier needs that no single spine service offers. Create reuses a blank
// session of the workspace under its lease, Prompt sends with the request id as
// the message id and answers a repeat with its first receipt, Continue admits an
// empty retry after one of the six continuable failure codes, and Fork cuts a
// session at a seq under a host-assigned title.
package conversation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Receipt proves a prompt's admission (architecture.md sec. 4): Message is the
// request id; Duplicate is true when the id was admitted before and Seq is the
// first admission's.
type Receipt struct {
	Session   session.ID
	Message   string
	Seq       event.Seq
	Duplicate bool
}

// CreateRequest is session.create's input.
type CreateRequest struct {
	// Workspace is the absolute directory the session starts in.
	Workspace string
	// Preset is the agent preset; "" is the registry's default.
	Preset string
	// Model is the initial model; a blank Route is the default.
	Model agent.ModelSelection
}

// Created is Create's answer; Reused is true for a blank session taken up again.
type Created struct {
	Session session.ID
	Reused  bool
}

// PromptRequest is session.prompt's input.
type PromptRequest struct {
	Session   session.ID
	RequestID string
	Text      string
	// Images are stored attachments the message carries before its text.
	Images []vocab.Image
	// Steer queues on next-step; false is a follow-up on next-turn.
	Steer bool
	By    string
}

// ContinueRequest is session.prompt with continue=1.
type ContinueRequest struct {
	Session   session.ID
	RequestID string
	By        string
}

// ForkRequest is session.fork's input; At is the last inherited seq, 0 for the
// end of the last completed turn.
type ForkRequest struct {
	Session session.ID
	At      event.Seq
}

// Forked is Fork's answer.
type Forked struct {
	Session session.ID
	Through event.Seq
	Title   string
}

// Commands is the service behind Key.
type Commands interface {
	Create(ctx context.Context, r CreateRequest) (Created, error)
	Prompt(ctx context.Context, r PromptRequest) (Receipt, error)
	Continue(ctx context.Context, r ContinueRequest) (Receipt, error)
	Fork(ctx context.Context, r ForkRequest) (Forked, error)
	// Resume gives id a live agent, resuming it once however many callers ask
	// together: the MayResume activation of the session routes.
	Resume(ctx context.Context, id session.ID) error
	// Continuation is id's fold with its lease, read at one cut.
	Continuation(ctx context.Context, id session.ID) (Continuation, error)
	// ResolveModel is the runtime selection a session's model request names. With
	// the model catalogue (C87) provided, the request names a catalogue id
	// exactly (sel.Route, else sel.Model; a model given beside a route must be
	// the entry's) and an id the catalogue does not hold is an
	// *llm.UnknownRouteError (H-5). Without one, a model outside Config's one
	// provider is refused model-unavailable. The zero selection is the agent's
	// default and resolves to itself.
	ResolveModel(sel agent.ModelSelection) (agent.ModelSelection, error)
	// Catalogue is the model catalogue the host offers, nil when no
	// llm.catalogue is provided.
	Catalogue() *llm.Catalogue
}

// Name is the catalogue name of Component.
const Name = "host.conversation"

// Key is the conversation commands service.
var Key = cordis.NewServiceKey[Commands]("host.conversation")

// Code is a closed conversation error code.
type Code string

// The conversation error codes; ProblemOf maps each.
const (
	CodeInvalid          Code = "conversation/invalid"
	CodeNotContinuable   Code = "conversation/not-continuable"
	CodeModelUnavailable Code = "conversation/model-unavailable"
	CodeSubagent         Code = "conversation/subagent-session"
)

// Error is a conversation error with a closed code.
type Error struct {
	Code Code
	Msg  string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Msg }

// Is matches a sentinel *Error (one with only a code) by code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code && t.Msg == ""
}

// Sentinels for errors.Is.
var (
	ErrInvalid          = &Error{Code: CodeInvalid}
	ErrNotContinuable   = &Error{Code: CodeNotContinuable}
	ErrModelUnavailable = &Error{Code: CodeModelUnavailable}
	ErrSubagent         = &Error{Code: CodeSubagent}
)

func errorf(c Code, format string, args ...any) error {
	return &Error{Code: c, Msg: fmt.Sprintf(format, args...)}
}

// Config is the component's configuration (architecture.md sec. 4).
type Config struct {
	// PageMinMessages, PageMinTurns and PageMaxMessages bound an opening history
	// page: at least 50 messages across 2 turns, at most 500.
	PageMinMessages int `json:"pageMinMessages,omitempty"`
	PageMinTurns    int `json:"pageMinTurns,omitempty"`
	PageMaxMessages int `json:"pageMaxMessages,omitempty"`
	// Route and Models are the one provider the M2 routes offer (H-5): a
	// session.model outside them is refused; no Models is the route's default
	// only.
	Route  vocab.RouteID `json:"route,omitempty"`
	Models []string      `json:"models,omitempty"`
}

// The paging defaults.
const (
	DefaultPageMinMessages = 50
	DefaultPageMinTurns    = 2
	DefaultPageMaxMessages = 500
)

// WithDefaults is c with each unset page bound at its default.
func (c Config) WithDefaults() Config {
	if c.PageMinMessages <= 0 {
		c.PageMinMessages = DefaultPageMinMessages
	}
	if c.PageMinTurns <= 0 {
		c.PageMinTurns = DefaultPageMinTurns
	}
	if c.PageMaxMessages <= 0 {
		c.PageMaxMessages = DefaultPageMaxMessages
	}
	return c
}

// Validate refuses page bounds that cannot hold.
func (c Config) Validate() error {
	if c = c.WithDefaults(); c.PageMinMessages > c.PageMaxMessages {
		return errorf(CodeInvalid, "pageMinMessages %d exceeds pageMaxMessages %d", c.PageMinMessages, c.PageMaxMessages)
	}
	return nil
}

// CompletionSkill is the completion kind of the skill catalogue (C107; H-6
// closed by step 25.8): host/routes/sessions answers it from skill.Key.
const CompletionSkill = "skill"

// Options are New's dependencies.
type Options struct {
	// Owner owns the agents the commands create or resume.
	Owner    *cordis.Context
	Agents   agent.Registry
	Sessions session.Service
	Store    store.Store
	// Presets is the agent preset registry each new or resumed agent is bound
	// through; required.
	Presets *agentpreset.Registry
	// Views is the process's fold registry (views.Key); New registers the
	// continuation fold in it, and the session service's Folder keeps its
	// checkpoint rows. Nil (no session.views in this build) folds the log on
	// each read.
	Views *views.Registry
	// Catalogue is the model catalogue (llm.CatalogueKey), read on each call;
	// nil, or nil returned, is no catalogue.
	Catalogue func() *llm.Catalogue
	Config    Config
	// NewID mints a session id; nil is ses_ and 32 hex digits.
	NewID func() session.ID
}

type commands struct {
	o    Options
	cfg  Config
	fold views.Handle[Continuation]
	made *ledger

	// mu serializes Create's pick of a blank and holds the handles.
	mu      sync.Mutex
	handles map[session.ID]agent.Handle
	// resume serializes MayResume: concurrent prompts resume a session once.
	resume sync.Mutex
	// contMu serializes Continue's check and send.
	contMu sync.Mutex
	// forks serializes forks per source and counts them for the title.
	forkMu sync.Mutex
	forks  map[session.ID]*forkSeat
}

// forkSeat is one source's fork lock and the number of its forks, counted
// from the store on first use.
type forkSeat struct {
	mu      sync.Mutex
	n       int
	counted bool
}

// ledger is the record of the sessions Create made in this process for one
// agent registry, each with the lease epoch its creation claimed: only those,
// still under that same claim, are blanks Create may take up again. A session
// resumed later (by another host, or by this one after a close) holds a newer
// epoch and is never reused. mu serializes Create across every Commands over
// the registry.
type ledger struct {
	mu     sync.Mutex
	epochs map[session.ID]uint64
}

// ledgers holds one ledger per agent registry, so Commands rebuilt over the
// same services share it.
var ledgers struct {
	mu sync.Mutex
	m  map[agent.Registry]*ledger
}

func ledgerOf(r agent.Registry) *ledger {
	ledgers.mu.Lock()
	defer ledgers.mu.Unlock()
	if l, ok := ledgers.m[r]; ok {
		return l
	}
	if ledgers.m == nil {
		ledgers.m = map[agent.Registry]*ledger{}
	}
	l := &ledger{epochs: map[session.ID]uint64{}}
	ledgers.m[r] = l
	return l
}

// New is the commands over o.
func New(o Options) (Commands, error) {
	if o.Owner == nil || o.Agents == nil || o.Sessions == nil || o.Store == nil || o.Presets == nil {
		return nil, errorf(CodeInvalid, "commands need an owner, the agents, the sessions, the store and the presets")
	}
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	if o.NewID == nil {
		o.NewID = newID
	}
	c := &commands{o: o, cfg: o.Config.WithDefaults(), made: ledgerOf(o.Agents), handles: map[session.ID]agent.Handle{}, forks: map[session.ID]*forkSeat{}}
	if o.Views != nil {
		fold, err := views.Ensure(o.Views, ContinuationView())
		if err != nil {
			return nil, fmt.Errorf("conversation: register the continuation fold: %w", err)
		}
		c.fold = fold
	}
	return c, nil
}

func newID() session.ID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return session.ID("ses_" + hex.EncodeToString(b[:]))
}

func (c *commands) Catalogue() *llm.Catalogue {
	if c.o.Catalogue == nil {
		return nil
	}
	return c.o.Catalogue()
}

func (c *commands) ResolveModel(sel agent.ModelSelection) (agent.ModelSelection, error) {
	if sel.Route == "" && sel.Model == "" {
		// Without a catalogue the one configured provider is the default: a
		// session asking for no model of its own runs on it.
		if c.Catalogue() == nil && c.cfg.Route != "" {
			sel.Route = c.cfg.Route
			if len(c.cfg.Models) > 0 {
				sel.Model = c.cfg.Models[0]
			}
		}
		return sel, nil
	}
	cat := c.Catalogue()
	if cat == nil {
		return sel, c.checkModel(sel)
	}
	id, model := sel.Route, sel.Model
	if id == "" {
		id, model = vocab.RouteID(sel.Model), ""
	}
	e, err := cat.Lookup(id)
	if err != nil {
		return agent.ModelSelection{}, err
	}
	if model != "" && model != e.Model {
		return agent.ModelSelection{}, &llm.UnknownRouteError{ID: id}
	}
	return agent.ModelSelection{Route: e.Route, Model: e.Model, Controls: sel.Controls}, nil
}

// checkModel refuses a model the one configured provider does not offer.
func (c *commands) checkModel(sel agent.ModelSelection) error {
	switch {
	case sel.Route != "" && sel.Route != c.cfg.Route:
		return errorf(CodeModelUnavailable, "route %q is not available yet", sel.Route)
	case sel.Model != "" && !slices.Contains(c.cfg.Models, sel.Model):
		return errorf(CodeModelUnavailable, "model %q is not available yet", sel.Model)
	}
	return nil
}

// workspaceOf is ws, refused when blank.
func workspaceOf(ws string) (string, error) {
	if strings.TrimSpace(ws) == "" {
		return "", errorf(CodeInvalid, "a session needs a workspace")
	}
	return ws, nil
}

// scopeOf is the agent's own scope, for a preset binding.
func scopeOf(a agent.Agent) (*scope.Scope, bool) {
	own, ok := a.(interface{ OwnScope() *scope.Scope })
	if !ok {
		return nil, false
	}
	return own.OwnScope(), true
}
