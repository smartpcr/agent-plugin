package closure

import (
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// The enabling-table rows of the acp and sdk-minimal profiles (harness:DSH-M4
// implementation-plan Stage 7.3, impl.md step 39.14; tech-spec sec. 4.4,
// M4-DOD-7). The profiles ship disabled behind DH-E-BUNDLE-5
// (src/harness/internal/boot/profile Gate); they are enabled on a platform only
// by that scenario's `pass` row in the DH-S-39 record, never by an
// acceptance-candidate boot. macOS stays disabled (D-2, M4-DIS-7).

// EnablingTablePath is the story's enabling table, relative to the repository root.
const EnablingTablePath = "docs/stories/harness-DSH-M4/evidence/enabling-table.md"

// ProfilesFeature is the Feature cell of the rows DH-E-BUNDLE-5 decides.
const ProfilesFeature = "Profiles `acp` and `sdk-minimal`"

// ProfilesScenario is the DH-S-39 scenario that enables the profiles.
const ProfilesScenario = "DH-E-BUNDLE-5"

// EnablingState is one platform's State and Reason cells of an enabling-table row.
type EnablingState struct {
	Platform string // Linux, Windows or macOS, as the table spells it
	State    string
	Reason   string
}

// Enabled reports whether s enables its feature.
func (s EnablingState) Enabled() bool { return strings.HasPrefix(s.State, "enabled") }

// enablingPlatforms are the table's platforms, in its row order, with normalOS's
// spelling of each.
var enablingPlatforms = []struct{ cell, os string }{{"Linux", "linux"}, {"Windows", "windows"}, {"macOS", "macos"}}

// macOSState is every macOS row of the table (D-2, M4-DIS-7).
var macOSState = EnablingState{Platform: "macOS", State: "disabled (D-2)", Reason: "M4-DIS-7: macOS rows are `not run (macos-return-stage)`"}

// S39ProfileStates reads the DH-E-BUNDLE-5 rows of rec, the DH-S-39 record, and
// returns the profiles' state on Linux, Windows and macOS. A platform is enabled
// only by one row that reads pass with the commit it ran at and the
// owner-runtime-key credential in its Environment cell (D-3; a keyless replay never
// passes, M4-C-20). A missing, failed or unrun row leaves it disabled, naming the
// result. Two rows for one platform are an error: a row has one result.
func S39ProfileStates(rec *Record) ([]EnablingState, error) {
	byOS := map[string]Row{}
	for _, r := range rec.Scenarios.Rows {
		if r.Get("scenario") != ProfilesScenario {
			continue
		}
		os := normalOS(r.Get("variant"))
		if _, dup := byOS[os]; dup {
			return nil, fmt.Errorf("%s:%d: %s has a second %s row; a row has one result", rec.Path, r.Line, ProfilesScenario, r.Get("variant"))
		}
		byOS[os] = r
	}
	var out []EnablingState
	for _, p := range enablingPlatforms[:2] {
		r, ok := byOS[p.os]
		st := EnablingState{Platform: p.cell}
		switch why := bundle5Blocker(r, ok); {
		case why == "":
			st.State = fmt.Sprintf("enabled (%s, %s record)", ProfilesScenario, acceptance.S39Stage)
			st.Reason = fmt.Sprintf("%s record: %s [%s] `pass` at %s, %s", acceptance.S39Stage, ProfilesScenario, r.Get("variant"), r.Get("commit"), r.Get("artifacts"))
		default:
			st.State = fmt.Sprintf("disabled (%s: %s)", ProfilesScenario, why)
			st.Reason = fmt.Sprintf("%s record: no `pass` of %s on %s; %s open (M4-DOD-3)", acceptance.S39Stage, ProfilesScenario, p.cell, acceptance.S39Stage)
		}
		out = append(out, st)
	}
	return append(out, macOSState), nil
}

// bundle5Blocker is "" when r is a pass that enables its platform, otherwise why it
// does not.
func bundle5Blocker(r Row, ok bool) string {
	if !ok {
		return "not run (no row)"
	}
	result := r.Get("result")
	if !passedResult(result) {
		return result
	}
	if !shaPattern.MatchString(r.Get("commit")) {
		return fmt.Sprintf("pass without a commit SHA (%q)", r.Get("commit"))
	}
	env := strings.ToLower(r.Get("environment"))
	if !strings.Contains(env, string(acceptance.CredentialOwnerKey)) {
		return fmt.Sprintf("pass without the %s credential (%q); replay never passes it (M4-C-20)", acceptance.CredentialOwnerKey, r.Get("environment"))
	}
	// The closure's own evidence rule: a pass with no environment, commit or
	// run record is not evidence, so it cannot enable a platform either.
	if b := evidenceBlockers(rowName(r), r); len(b) > 0 {
		return "pass with incomplete evidence: " + strings.Join(b, "; ")
	}
	return ""
}

// RegenerateProfiles rewrites the State and Reason cells of the three
// ProfilesFeature rows of the enabling table doc to states, leaving every other
// byte unchanged. It fails unless doc has exactly one row per platform of states.
func RegenerateProfiles(doc string, states []EnablingState) (string, error) {
	want := map[string]EnablingState{}
	for _, s := range states {
		want[s.Platform] = s
	}
	lines := strings.Split(doc, "\n")
	seen := map[string]int{}
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if !strings.HasPrefix(trimmed, "| "+ProfilesFeature+" |") {
			continue
		}
		cells := splitRow(strings.TrimSpace(trimmed))
		if len(cells) != 6 {
			return "", fmt.Errorf("enabling table line %d: %d cells, want 6 (Feature | Built in | Proving rows | Platform | State | Reason)", i+1, len(cells))
		}
		platform := strings.TrimSpace(cells[3])
		s, ok := want[platform]
		if !ok {
			return "", fmt.Errorf("enabling table line %d: platform %q has no state", i+1, platform)
		}
		seen[platform]++
		cells[4], cells[5] = s.State, s.Reason
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		lines[i] = "| " + strings.Join(cells, " | ") + " |" + strings.TrimPrefix(line, trimmed)
	}
	for _, s := range states {
		if seen[s.Platform] != 1 {
			return "", fmt.Errorf("enabling table: %d %q rows on %s, want 1", seen[s.Platform], ProfilesFeature, s.Platform)
		}
	}
	return strings.Join(lines, "\n"), nil
}
