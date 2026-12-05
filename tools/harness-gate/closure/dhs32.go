package closure

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The DH-S-32 ClosureRecord (harness:DSH-M4 implementation-plan Stage 5.4; tech-spec
// M4-DOD-3; architecture.md ClosureRecord: stage, step, scenario, os, credential,
// result). The record docs/stories/harness-DSH-M4/evidence/DH-S-32.md holds it as
//
//	## ClosureRecord
//	| Scenario | Step | OS | Credential | Run id | Commit | Result |
//
// one row per acceptance.S32Rows row on its required OS (Linux for the WSL lane,
// Windows for DH-E-UTIL-4), plus DH-E-UTIL-4's macOS half, which reads only
// ResultMacOSReturnStage (D-2, M4-C-3). DH-S-32 is closed only when every one of the
// 17 required rows reads pass from a real run: a failed, preflight-failed or unrun
// row keeps it open (M4-DOD-3), and a replay run never passes a real-model row
// (M4-C-20); the keyless DH-E-UICONV-5 row is indexed evidence: replay and passes on
// its replayed turn.

// S32ClosureHeading is the heading of the DH-S-32 ClosureRecord table.
const S32ClosureHeading = "## ClosureRecord"

// s32Stage is the acceptance stage the ClosureRecord closes.
const s32Stage = "DH-S-32"

// S32ClosureColumns are the columns the DH-S-32 ClosureRecord table needs.
var S32ClosureColumns = []string{"scenario", "step", "os", "credential", "run id", "commit", "result"}

// replayRun matches a run id that names a keyless replay run: the llm/replay
// provider, or a "replay" segment of the id (M4-C-20).
var replayRun = regexp.MustCompile(`(?i)(^|[^a-z0-9])(llm/)?replay([^a-z0-9]|$)`)

// ReplayRunID reports whether run names an llm/replay run, which never passes a
// real-model DH-S-32 row (M4-C-20).
func ReplayRunID(run string) bool { return replayRun.MatchString(run) }

// s32OS is the OS a DH-S-32 row is required on: Windows for the native Windows lane
// (DH-E-UTIL-4), Linux for the WSL lane.
func s32OS(r acceptance.AcceptanceRow) string {
	if r.Lane == "win" {
		return "windows"
	}
	return "linux"
}

// s32Credentials are the credential kinds a passed row of r may record: the owner's
// run-time key for an owner-runtime-key row (D-3), either signed-in route for a
// session row, and none only for a keyless row. A real-model row recording none ran
// keyless, that is on replay (M4-C-20).
func s32Credentials(r acceptance.AcceptanceRow) []acceptance.Credential {
	switch r.Credential {
	case acceptance.CredentialOwnerKey:
		return []acceptance.Credential{acceptance.CredentialOwnerKey}
	case acceptance.CredentialClaude, acceptance.CredentialCopilot:
		return []acceptance.Credential{acceptance.CredentialClaude, acceptance.CredentialCopilot}
	}
	return []acceptance.Credential{acceptance.CredentialNone}
}

// normalOS folds an OS cell ("Linux (WSL)", "Windows 11", "macOS 15") to linux,
// windows or macos; any other value is returned lower-cased.
func normalOS(cell string) string {
	lower := strings.ToLower(strings.TrimSpace(cell))
	for _, os := range []string{"linux", "windows", "macos"} {
		if strings.HasPrefix(lower, os) {
			return os
		}
	}
	return lower
}

// S32Ready returns every blocker of the DH-S-32 ClosureRecord in rec: none exactly
// when each of the 17 required rows (acceptance.S32Rows on its required OS) has one
// row that passed on a real run, with its run id and commit, and DH-E-UTIL-4's macOS
// half reads ResultMacOSReturnStage. It never reads the status line.
func S32Ready(rec *Record) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	t := rec.Extra[S32ClosureHeading]
	if t == nil || !t.Present {
		return []string{fmt.Sprintf("no %q section: %s closes only on its ClosureRecord of the %d rows (M4-DOD-3)", S32ClosureHeading, s32Stage, len(acceptance.S32Rows))}
	}
	for _, c := range S32ClosureColumns {
		if !t.Has(c) {
			add("%s has no %q column", S32ClosureHeading, c)
		}
	}
	type key struct{ id, os string }
	seen := map[key]int{}
	for _, r := range t.Rows {
		id, os, result := r.Get("scenario"), normalOS(r.Get("os")), r.Get("result")
		name := fmt.Sprintf("%s [%s] (line %d)", id, r.Get("os"), r.Line)
		row, known := acceptance.S32Row(id)
		if !known {
			add("%s: not a %s row (acceptance.S32Rows)", name, s32Stage)
			continue
		}
		k := key{id, os}
		if seen[k]++; seen[k] == 2 {
			add("%s: %s on %s has a second row; each required row has one result", name, id, os)
		}
		if step := r.Get("step"); step != row.Step {
			add("%s: step %q, but %s runs at step %s", name, step, id, row.Step)
		}
		if os == "macos" {
			if !row.MacOSHalf {
				add("%s: %s has no macOS row in %s", name, id, s32Stage)
			} else if !strings.EqualFold(result, ResultMacOSReturnStage) {
				add("%s: a macOS row reads %q; it is recorded %q, never pass or skip (D-2, INV-15)", name, result, ResultMacOSReturnStage)
			}
			continue
		}
		if os != s32OS(row) {
			add("%s: %s is required on %s, not %q", name, id, s32OS(row), r.Get("os"))
			continue
		}
		out = append(out, closureRowBlockers(s32Stage, name, row, r)...)
	}
	for _, row := range acceptance.S32Rows {
		if seen[key{row.ID, s32OS(row)}] == 0 {
			add("%s [%s]: no ClosureRecord row; a required row with no run keeps %s open (M4-DOD-3)", row.ID, s32OS(row), s32Stage)
		}
		if row.MacOSHalf && seen[key{row.ID, "macos"}] == 0 {
			add("%s [macos]: no ClosureRecord row; its macOS half is recorded %q (D-2)", row.ID, ResultMacOSReturnStage)
		}
	}
	return out
}

// closureRowBlockers judges one required ClosureRecord row of stage (DH-S-32 or
// DH-S-39): passed on a real run, never replay (M4-C-20), with the credential kind
// its column allows, a run id and a commit.
func closureRowBlockers(stage, name string, row acceptance.AcceptanceRow, r Row) []string {
	result, run, cred := r.Get("result"), r.Get("run id"), acceptance.Credential(strings.ToLower(r.Get("credential")))
	if !passedResult(result) {
		why, _ := judge(result, r, false)
		if why == "" {
			why = fmt.Sprintf("result %q is not pass", result)
		}
		return []string{fmt.Sprintf("%s: %s; a required row that is not pass keeps %s open (M4-DOD-3)", name, why, stage)}
	}
	var out []string
	// Only a real-model row is held to a real run: a keyless row (DH-E-UICONV-5 of
	// DH-S-32, the no-model rows of DH-S-39) may run a replayed turn by design
	// (M4-C-20 forbids replay standing in for a real model, not a prescribed fixture).
	realModel := row.Credential != acceptance.CredentialNone
	if realModel && (ReplayRunID(run) || cred == acceptance.CredentialNone) {
		out = append(out, fmt.Sprintf("%s: replay pass rejected: run %q is an llm/replay run (credential %q); replay never passes a real-model row (M4-C-20)", name, run, r.Get("credential")))
	} else if !slices.Contains(s32Credentials(row), cred) {
		out = append(out, fmt.Sprintf("%s: credential %q; its credential column allows %s", name, r.Get("credential"), credList(s32Credentials(row))))
	}
	if run == "" || strings.EqualFold(run, "none") {
		out = append(out, fmt.Sprintf("%s: pass with no run id; a pass names the run that proves it", name))
	}
	if c := r.Get("commit"); !shaPattern.MatchString(c) {
		out = append(out, fmt.Sprintf("%s: commit %q is not a commit SHA (7 to 40 lower-case hex digits)", name, c))
	}
	return out
}

func credList(cs []acceptance.Credential) string {
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = string(c)
	}
	return strings.Join(names, " or ")
}

// S32Close is Close over the DH-S-32 ClosureRecord: "" when the record reads closed
// and S32Ready has no blocker, otherwise the refusal and its blockers.
func S32Close(rec *Record) (string, []string) {
	return closeOn(rec, S32Ready(rec))
}

// S32State is "closed" when S32Close admits rec, otherwise "open".
func S32State(rec *Record) string {
	if refusal, _ := S32Close(rec); refusal == "" {
		return "closed"
	}
	return "open"
}
