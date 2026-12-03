package tools

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// ActiveKey is the fold office.active (document-browser-computer.md §7).
const ActiveKey = "office.active"

// maxLoaded bounds the skill names the fold keeps.
const maxLoaded = 256

// Loads is office.active's state: the skills the session's log records as
// loaded, by the skill tool or a user invocation, and the skill tool calls
// still waiting for their result. It is folded from the log, not from the
// visible history, so a compaction does not forget a load, and a resumed or
// forked session refolds the same records.
type Loads struct {
	Names   []string        `json:"names,omitempty"`
	Pending map[string]bool `json:"pending,omitempty"`
}

// ActiveFold is the office.active fold.
func ActiveFold() views.Definition[Loads] {
	return views.Definition[Loads]{
		Key: ActiveKey, Version: 1, Stored: true,
		Types: []string{event.ToolCall.Name(), event.ToolResult.Name(), event.UserMessage.Name()},
		Init:  func(session.Header) Loads { return Loads{} },
		Apply: applyLoad,
	}
}

func applyLoad(s Loads, ev event.Event) (Loads, bool) {
	var ms []vocab.Message
	switch ev.Type() {
	case event.ToolCall.Name():
		p, err := event.ToolCall.As(ev)
		if err != nil || p.Name != skilltool.ToolName {
			return s, false
		}
		s.Pending = maps.Clone(s.Pending)
		if s.Pending == nil {
			s.Pending = map[string]bool{}
		}
		s.Pending[p.CallID] = true
		return s, true
	case event.ToolResult.Name():
		p, err := event.ToolResult.As(ev)
		if err != nil || !s.Pending[p.CallID] {
			return s, false
		}
		s.Pending = maps.Clone(s.Pending)
		delete(s.Pending, p.CallID)
		if use, err := vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock(p.CallID, skilltool.ToolName, json.RawMessage(`{}`))); err == nil && !p.IsError {
			ms = []vocab.Message{use, p.Message}
		}
	case event.UserMessage.Name():
		p, err := event.UserMessage.As(ev)
		if err != nil {
			return s, false
		}
		ms = []vocab.Message{p.Message}
	}
	changed := ev.Type() == event.ToolResult.Name()
	for _, l := range skilltool.LoadedOn(ms) {
		if !slices.Contains(s.Names, l.Name) && len(s.Names) < maxLoaded {
			s.Names = append(slices.Clone(s.Names), l.Name)
			changed = true
		}
	}
	return s, changed
}

// Activation reads office.active for the sessions live in this process.
type Activation struct {
	reg      *views.Registry
	h        views.Handle[Loads]
	sessions func() (session.Service, bool)
}

// NewActivation registers the fold on reg (once, however often the component
// loads) and reads it through the session service sessions returns.
func NewActivation(reg *views.Registry, sessions func() (session.Service, bool)) (*Activation, error) {
	h, err := views.Ensure(reg, ActiveFold())
	if err != nil {
		return nil, err
	}
	return &Activation{reg: reg, h: h, sessions: sessions}, nil
}

// Loaded is the skills session id has loaded; none when it is not live here.
func (a *Activation) Loaded(ctx context.Context, id session.ID) ([]string, error) {
	svc, ok := a.sessions()
	if !ok || svc == nil {
		return nil, nil
	}
	sess, ok := svc.Get(id)
	if !ok || sess == nil {
		return nil, nil
	}
	snap, err := a.reg.Read(ctx, sess, ActiveKey)
	if err != nil {
		return nil, err
	}
	st, err := a.h.Get(snap)
	return st.Names, err
}
