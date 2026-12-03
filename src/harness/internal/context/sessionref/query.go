package sessionref

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// QuerySource is the production Source: the session query service read as
// the query.Caller the citing principal maps to. A principal Callers does not
// map, a session that caller may not see and a missing session are all
// CodeNotVisible, so a refusal never tells them apart.
type QuerySource struct {
	// Query is the session query service of the host, opened per capture; an
	// error (no store, no workspace registry) fails the capture closed.
	Query func(ctx context.Context) (*query.Service, error)
	// Callers maps the principal that sent the citing message (its source's
	// producer) to what it may see; false refuses every mention it makes.
	Callers func(principal string) (query.Caller, bool)
}

// LocalOwner is the default Callers: the person who started the host, through
// its terminal (a message with no sender, agent.SourceUser) or the headless
// CLI ("cli"), sees every session that is not hidden, as the session list
// does. Every other principal (a web peer, an SDK client, a subagent) is
// refused until a policy names what it may see.
func LocalOwner(principal string) (query.Caller, bool) {
	switch principal {
	case agent.SourceUser, "cli":
		return query.Viewer(), true
	}
	return query.Caller{}, false
}

// Capture reads id's surface through its head under principal's visibility.
func (q QuerySource) Capture(ctx context.Context, principal string, id session.ID) (Captured, error) {
	refused := herr.New(CodeNotVisible, fmt.Sprintf("sessionref: session %s is not visible to %s", id, principal))
	var c query.Caller
	ok := q.Callers != nil
	if ok {
		c, ok = q.Callers(principal)
	}
	if !ok || q.Query == nil {
		return Captured{}, refused
	}
	svc, err := q.Query(ctx)
	if err != nil {
		return Captured{}, err
	}
	svc = svc.As(c)
	first, err := svc.Observe(ctx, id, query.Window{Limit: query.MaxWindow})
	if errors.Is(err, &store.Error{Code: store.CodeNotFound}) {
		return Captured{}, refused
	}
	if err != nil {
		return Captured{}, err
	}
	cp := Captured{ID: id, Title: first.Views.Summary.Preview}
	if first.Head == 0 {
		return cp, nil
	}
	cp.Through = first.Head - 1
	// Every page is read under the same caller: a session hidden from it
	// meanwhile stops the capture as not visible.
	read := func(ctx context.Context, from event.Offset, limit int) ([]event.Record, error) {
		if from == 0 && len(first.Events) > 0 {
			return first.Events, nil
		}
		o, err := svc.Observe(ctx, id, query.Window{From: from, Limit: limit})
		if errors.Is(err, &store.Error{Code: store.CodeNotFound}) {
			return nil, refused
		}
		return o.Events, err
	}
	st, _, err := surface.ReplayPrefix(ctx, event.Default(), read, cp.Through)
	if err != nil {
		return Captured{}, err
	}
	h := st.History()
	cp.Messages = make([]vocab.Message, 0, h.Len())
	for i := range h.Len() {
		m, err := h.At(i).Message()
		if err != nil {
			return Captured{}, err
		}
		cp.Messages = append(cp.Messages, m)
	}
	return cp, nil
}
