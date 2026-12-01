//go:build testhook

package logonlyrole_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logonlyrole"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// Scenario: Log-only change applied exactly once across processes (TC-02).
// Two dsh processes, a testhook build from testkit/dshbin, run on one temp
// home: A holds S, B records three log-only changes, A is killed mid-apply and
// restarted. S's log holds each change exactly once in submission order and
// the request table three applied rows.
//
//dsh:test DH-T-SESSION-20
func TestDshLogOnlyChangesSurviveHolderKilledMidApply(t *testing.T) {
	dsh := dshbin.Path(t, "testhook")
	logonlyrole.Run(t, func(role string) launcher.Program {
		return launcher.Program{Argv: []string{dsh, logonlyrole.Mode, role}}
	})
}
