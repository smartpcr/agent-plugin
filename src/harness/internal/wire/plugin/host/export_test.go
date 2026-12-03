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
