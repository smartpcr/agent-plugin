package closure

import "github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"

// The DH-S-48 ClosureRecord (harness:DSH-M4 implementation-plan Stage 10.5; tech-spec
// M4-DOD-3, M4-SL-3). The record docs/stories/harness-DSH-M4/evidence/DH-S-48.md holds
// it under the heading and columns of DH-S-32's and DH-S-39's:
//
//	## ClosureRecord
//	| Scenario | Step | OS | Credential | Run id | Commit | Result |
//
// one row per acceptance.S48Rows row (a Linux half on the WSL lane, a Windows half on
// the Windows lane), plus one macOS row per scenario acceptance.S48Scenarios gives a
// macOS or Safari half: DH-E-ELECTRONBUILDER-1's macOS row and the Safari halves of
// the chat rows, which read only ResultMacOSReturnStage and are excluded (D-2,
// M4-C-3). A Safari half's OS cell reads "macOS (Safari)". DH-S-48 is closed only when
// every required row reads pass from a real run; a failed, preflight-failed or unrun
// required row keeps it open, and with it M4-SL-3 and the M4 milestone (M4-DOD-3).
// The Firefox checklist (S48Checklist) is walked by hand and closes no row.

// S48ClosureHeading is the heading of the DH-S-48 ClosureRecord table.
const S48ClosureHeading = S39ClosureHeading

// S48ClosureColumns are the columns the DH-S-48 ClosureRecord table needs.
var S48ClosureColumns = S39ClosureColumns

// S48Ready returns every blocker of the DH-S-48 ClosureRecord in rec: none exactly
// when each required row (acceptance.S48Rows) has one row that passed on a real run,
// with its run id and commit, and every macOS or Safari row reads
// ResultMacOSReturnStage. It never reads the status line.
func S48Ready(rec *Record) []string {
	return scenarioClosureReady(rec, acceptance.S48Stage, "acceptance.S48Scenarios", acceptance.S48Scenarios)
}

// S48Close is Close over the DH-S-48 ClosureRecord: "" when the record reads closed
// and S48Ready has no blocker, otherwise the refusal and its blockers.
func S48Close(rec *Record) (string, []string) {
	return closeOn(rec, S48Ready(rec))
}

// S48State is "closed" when S48Close admits rec, otherwise "open".
func S48State(rec *Record) string {
	if refusal, _ := S48Close(rec); refusal == "" {
		return "closed"
	}
	return "open"
}
