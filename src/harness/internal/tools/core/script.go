package core

import (
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// AllowScriptCalls lets the named hosting tools mint a token in ctx's layer
// (DH-D-TOOLS-4); it is how a preset's script-calling mode turns it on.
func (r *registry) AllowScriptCalls(ctx *cordis.Context, names ...string) (*cordis.EffectHandle, error) {
	if len(names) == 0 || slices.Contains(names, "") {
		return nil, &tools.Error{Code: tools.CodeInvalidDeclaration, Msg: "AllowScriptCalls needs the names of its hosting tools"}
	}
	return addListener(r, ctx, "tools script calls", func(l *layer) map[uint64]named[[]string] { return l.scripts },
		named[[]string]{"script-calls", slices.Clone(names)})
}

// SetScriptHost files the endpoint seat h, named id, in ctx's layer: one per
// layer, the nearest on the agent's scope chain mints.
func (r *registry) SetScriptHost(ctx *cordis.Context, id string, h tools.ScriptHost) (*cordis.EffectHandle, error) {
	if h == nil || id == "" {
		return nil, &tools.Error{Code: tools.CodeInvalidDeclaration, Msg: "an endpoint seat needs its id and host"}
	}
	k := scope.Of(ctx)
	seat := &named[tools.ScriptHost]{id, h}
	var refused error
	eh, err := r.layers.Add(ctx, "tools script host "+id, func(l *layer) func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.host != nil {
			refused = &tools.Error{Code: tools.CodeDuplicate, Msg: "the endpoint seat of " + k.String() + " is taken by " + l.host.id}
			return nil
		}
		l.host = seat
		return func() {
			l.mu.Lock()
			if l.host == seat {
				l.host = nil
			}
			l.mu.Unlock()
		}
	})
	if err != nil {
		return nil, err
	}
	if refused != nil {
		eh.Dispose()
		return nil, refused
	}
	return eh, nil
}

// globalHost is the global layer's endpoint seat, nil when none is filed.
func (r *registry) globalHost() tools.ScriptHost {
	for _, l := range r.layers.Chain(scope.Key{}) {
		l.mu.RLock()
		seat := l.host
		l.mu.RUnlock()
		if seat != nil {
			return seat.f
		}
	}
	return nil
}

func (r *registry) ScriptLimits() tools.ScriptLimits {
	if h := r.globalHost(); h != nil {
		return h.Limits()
	}
	return tools.ScriptLimits{}
}

func (r *registry) EndpointDir() string {
	if h := r.globalHost(); h != nil {
		return h.Dir()
	}
	return ""
}
