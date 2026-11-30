//go:build scenario

// Package bridgeprobe is the bridge's own probe (implementation-plan Stage
// 5.1): one test that passes, one that fails and one that skips, under the
// scenario tag the bridge runs with, so runScenario's verdicts are checked
// against the real go toolchain and its test2json stream.
package bridgeprobe

import "testing"

func TestPass(t *testing.T) {
	t.Log("evidence: probe passed")
	t.Run("leg", func(t *testing.T) { t.Log("evidence: probe leg passed") })
}

func TestFail(t *testing.T) {
	t.Log("evidence: probe failed")
	t.Error("the probe fails on purpose")
}

func TestSkip(t *testing.T) {
	t.Skip("preflight absent: the probe skips on purpose")
}
