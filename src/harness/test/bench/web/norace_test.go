//go:build !race

package web

// raceEnabled: this binary is not instrumented by the race detector.
const raceEnabled = false
