package host

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// StartWithStop is Start with the tree stop replaced, to drive a stop that
// cannot be confirmed.
func StartWithStop(life context.Context, s Spec, stop StopTree) (*Plugin, error) {
	return start(life, s, stop)
}

// NewManagerWithStop is NewManager whose plugins stop their trees with stop.
func NewManagerWithStop(home, version string, stop StopTree) *Manager {
	m := NewManager(home, false, version)
	m.stopTree = stop
	return m
}

// SetBeforeStart makes m run f just before each attach starts its plugin.
func SetBeforeStart(m *Manager, f func()) { m.beforeStart = f }

// SetStartSettled makes m run f once an attach whose plugin did not reach
// running has settled the reason its detached event will carry.
func SetStartSettled(m *Manager, f func()) { m.startSettled = f }

// SetBeforeStopReason makes m run f in each attachment's stop once its tree is
// gone, just before the stop reads the reason it appends in detached.
func SetBeforeStopReason(m *Manager, f func()) { m.beforeStopReason = f }

// SetShareEnded makes m run f once each plugin's share has ended: its
// subscriptions, feed, tools and skills are released.
func SetShareEnded(m *Manager, f func(plugin.ID)) { m.shareEnded = f }

// Unbound reports whether plugin.host's unload has begun for m.
func Unbound(m *Manager) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.unbound
}

// RunningVersion is the version m checks requires.dsh against.
func RunningVersion(m *Manager) string { return m.dsh.String() }
