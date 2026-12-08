package onespawn

import "internal/world/subprocess"

// Detached outlives the host outside the allow-list (C242 rule 7).
var Detached = subprocess.Spec{Argv: []string{"true"}, Launch: subprocess.Launch{Reason: "fixture"}, Detach: true} // want `subprocess.Spec.Detach set outside`

// Owned states the default.
var Owned = subprocess.Spec{Argv: []string{"true"}, Launch: subprocess.Launch{Reason: "fixture"}, Detach: false}

// Later sets Detach on a Spec after it is built.
func Later(s *subprocess.Spec, on bool) {
	s.Detach = on // want `subprocess.Spec.Detach set outside`
}

// window has a Detach field of its own.
type window struct{ Detach bool }

// Unrelated sets a field that is not the Spec's.
func Unrelated() bool {
	var w window
	w.Detach = true
	return w.Detach
}
