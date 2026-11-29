//go:build !race

package search

// raceEnabled: this binary is not instrumented by the race detector.
const raceEnabled = false
