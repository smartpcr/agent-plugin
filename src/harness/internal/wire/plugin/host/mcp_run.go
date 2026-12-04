package host

import (
	"context"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// runMCP runs a protocol-mcp plugin as an entry of the MCP fleet in owner's
// scope (DH-D-EXT-6): no plugin.host supervisor, the fleet's own. Only the
// capabilities an mcp plugin may hold are honoured; any other grant refuses it.
func (m *Manager) runMCP(owner *cordis.Context, s Spec) (*cordis.EffectHandle, error) {
	id := s.Manifest.Name
	for _, c := range s.Entry.Grants {
		if info, ok := plugin.LookupCapability(c.Name); !ok || !info.MCP {
			return nil, plugin.Errorf(plugin.ReasonCapabilityDenied, fmt.Sprintf("plugin %s speaks mcp and cannot hold %s", id, c.Name))
		}
	}
	// A tool-only plugin exposes nothing but tools, and the host lists and
	// calls them only under tools.offer: without it nothing starts.
	if !slices.ContainsFunc(s.Entry.Grants, func(c plugin.Capability) bool { return c.Name == plugin.CapToolsOffer }) {
		return m.idle(owner, s.Manifest, s.Entry, s.Code, plugin.Status{State: plugin.StateUnavailable,
			Reason: plugin.ReasonCapabilityDenied, Message: plugin.CapToolsOffer + " is not granted; an mcp plugin offers only tools"})
	}
	// plugin.entry does not inject the fleet (a native plugin needs none), so
	// the fleet is looked up, not got: a checked Get from an entry always fails.
	svc, ok := fleet.Key.Lookup(owner)
	if !ok {
		return nil, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("plugin %s speaks mcp and no MCP fleet runs in this scope", id))
	}
	notify := Notifier(owner)
	mask := s.Mask
	if mask == nil {
		mask = func(v string) string { return v }
	}
	return owner.Effect("plugin."+string(id), func() (cordis.Disposer, error) {
		r := &running{}
		if err := m.hold(id, s.StateDir, r); err != nil {
			return nil, err
		}
		base, err := mcpEntryFor(owner, s)
		if err != nil {
			m.release(r)
			m.drop(id)
			return nil, err
		}
		life, end := context.WithCancel(context.Background())
		x := &mcpEntry{m: m, r: r, svc: svc, base: base, acquire: s.Acquire, mask: mask, notify: notify,
			life: life, end: end, kick: make(chan struct{}, 1)}
		template := plugin.Descriptor{ID: id, Title: s.Manifest.Title, Version: s.Manifest.Version, Protocol: s.Manifest.Protocol,
			Dir: s.Entry.Dir, Code: s.Code, Digest: s.Entry.Digest, Trust: s.Trust, Granted: plugin.CloneGrants(s.Entry.Grants),
			Status: plugin.Status{State: plugin.StateStarting}}
		m.mu.Lock()
		r.mcp, r.d = x, template.Clone()
		m.mu.Unlock()
		unwatch := svc.Watch(func(name string, _ fleet.Status) {
			if name == base.Name {
				x.poke()
			}
		})
		published := make(chan struct{})
		toolSvc, _ := tools.Key.Lookup(owner)
		started := markStarting(toolSvc)
		x.started = started
		var listening *cordis.EffectHandle
		if toolSvc != nil {
			x.listed = catalogued(toolSvc)
			// The bridge registers the tools after the fleet reports the entry
			// connected; a registration change publishes again (settled).
			listening, _ = tools.Changed.On(owner, func(*cordis.Context, tools.ChangedArgs) error {
				x.poke()
				return nil
			})
		}
		go func() { x.publish(template); close(published) }()
		quit := func() {
			started()
			if listening != nil {
				listening.Dispose()
			}
			unwatch()
			end()
			<-published
		}
		// A failed first start stays listed (failed, stage start) like a
		// native plugin's; only a refused registration fails the load.
		if err := x.up(context.Background()); err != nil && !x.registered() {
			quit()
			m.release(r)
			m.drop(id)
			return nil, err
		}
		return func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 4*DefaultCloseTimeout)
			defer cancel()
			quit()
			m.mu.Lock()
			d := r.d.Clone()
			m.mu.Unlock()
			d.Tools, d.Confinement = nil, ""
			err := m.finish(ctx, id, r)
			if err != nil {
				d.Status = plugin.Status{State: plugin.StateStoppingUnconfirmed, Message: mask(err.Error())}
				m.mu.Lock()
				r.d = d.Clone()
				m.mu.Unlock()
			} else {
				d.Status = plugin.Status{State: plugin.StateClosed}
			}
			notify(d)
			return err
		}, nil
	})
}
