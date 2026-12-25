package hooks

import (
	"context"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// policies resolves the sandbox policy of confined hooks. SessionEnd fires after
// the session's working directory is detached, so a workspace-write policy, which
// names that directory, can no longer be resolved then: policies keeps the one of
// the session's last event for it.
type policies struct {
	resolver sandbox.Resolver

	mu    sync.Mutex
	last  map[session.ID]sandbox.Policy
	ended map[session.ID]bool
}

func newPolicies(r sandbox.Resolver) *policies {
	return &policies{resolver: r, last: map[session.ID]sandbox.Policy{}, ended: map[session.ID]bool{}}
}

// note keeps the policy ev's session would end with, whatever its hooks: SessionEnd
// may be the only one. The mode asked for is workspace-write, not the session's own:
// only that mode needs the kept policy, and the session may change to it, from a
// wider one too, after its last event. Under a ceiling that refuses the mode, the
// session's own policy is kept, which is narrower.
func (p *policies) note(ctx context.Context, ev Event) {
	if ev.Point == SessionEnd {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.ended[ev.Session] = true
		return
	}
	got, err := p.resolver.Resolve(ctx, sandbox.Request{Session: ev.Session, Mode: sandbox.WorkspaceWrite})
	if herr.Has(err, sandbox.CodeCeiling) {
		got, err = p.resolver.Resolve(ctx, sandbox.Request{Session: ev.Session})
	}
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last[ev.Session] = got
}

// resolve is session id's policy now. A session at its SessionEnd whose mode needs
// the detached directory has the kept one.
func (p *policies) resolve(ctx context.Context, id session.ID) (sandbox.Policy, error) {
	got, err := p.resolver.Resolve(ctx, sandbox.Request{Session: id})
	if !herr.Has(err, workdir.CodeUnavailable) {
		return got, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if last, ok := p.last[id]; ok && p.ended[id] {
		return last, nil
	}
	return got, err
}

// forget drops what is kept of session id.
func (p *policies) forget(id session.ID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.last, id)
	delete(p.ended, id)
}
