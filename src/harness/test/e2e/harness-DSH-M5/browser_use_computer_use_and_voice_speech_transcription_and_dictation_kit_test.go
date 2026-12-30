//go:build e2e

package e2e

import (
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// What this suite takes from the scenario helper. A file that imports it may
// import no other internal package (DH-D-UTIL-8), and the suite's other files do.

type spdBrowser = scenario.Browser

var (
	spdTree = scenario.Tree
	spdPoll = scenario.Poll
)

func spdEval[T any](b *spdBrowser, expr string) (T, error) { return scenario.Eval[T](b, expr) }

// spdOpenBrowser is a Chrome whose microphone plays the clip.
func spdOpenBrowser(t testing.TB, profile, clip string) *spdBrowser {
	return scenario.OpenBrowserWithin(t, profile, 2*time.Minute, scenario.FakeMicrophone(clip)...)
}
