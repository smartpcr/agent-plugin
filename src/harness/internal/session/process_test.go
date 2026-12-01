package session_test

import (
	"os"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logonlyrole"
)

// TestMain lets this test binary, re-executed with logonlyrole.Mode, play one
// process of the TC-02 scenario.
func TestMain(m *testing.M) {
	if code, ok := logonlyrole.ServeIfAsked(os.Args[1:], os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// Scenario: Log-only change applied exactly once across processes (TC-02), at
// the session-service level. Processes of this test binary share one temp
// home: A holds S, B records three queueable changes, each queued under its
// request id. A applies the first and is killed in the middle of applying the
// second; a restarted A reopens S once the dead holder's lease is found free
// and applies what is left. S's log holds each change once, in submission
// order, and the table three applied rows. The dsh-host form of this scenario
// is logonlyrole's TestDshLogOnlyChangesSurviveHolderKilledMidApply.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyChangesSurviveHolderKilledMidApply(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	logonlyrole.Run(t, func(role string) launcher.Program {
		return launcher.Program{Argv: []string{exe, logonlyrole.Mode, role}}
	})
}
