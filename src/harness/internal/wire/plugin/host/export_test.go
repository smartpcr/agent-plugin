package host

import "context"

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

// Unbound reports whether plugin.host's unload has begun for m.
func Unbound(m *Manager) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.unbound
}

// RunningVersion is the version m checks requires.dsh against.
func RunningVersion(m *Manager) string { return m.dsh.String() }
