package acceptance

import (
	"fmt"
	"slices"
	"strings"
)

// The DH-S-48 scenario rows (harness:DSH-M4 e2e-scenarios.md Phase 16; impl.md
// steps 48.1 to 48.15). Each scenario runs against the installed release
// candidate (DSH_BIN) in the pinned Chromium of E5 on its Linux half (lane wsl)
// and its Windows half (lane win); its preflight checks the lane's host, its
// credential, Chromium and the services it uses beyond them, and a failure
// records "fail (preflight: <service>)", never a skip. Firefox is walked as the
// manual checklist (impl.md DH-S-48 "Manual checks": none count), and a Safari
// half is recorded NotRunMacOS and never run (D-2, M4-C-3).

// S48Scenario is one DH-S-48 scenario: its impl.md step, the halves it runs
// (Linux on lane wsl, Windows on lane win), its credential column (the index
// entry's), whether it drives the pinned Chromium (a clean-VM row does not: the VM
// has no browser), the services its preflight checks beyond host, credential and
// browser, Firefox, what the manual Firefox checklist walks ("" when it has no
// Firefox half), and Safari, whether its Safari half is recorded NotRunMacOS.
type S48Scenario struct {
	ID             string
	Step           string
	Linux, Windows bool
	Credential     Credential
	Browser        bool
	Extra          []Service
	Firefox        string
	Safari         bool
}

// S48Scenarios are the DH-S-48 scenarios the runner knows, in step order.
func S48Scenarios() []S48Scenario {
	return slices.Clone(s48ChatScenarios)
}

// S48ScenarioOf returns the DH-S-48 scenario id.
func S48ScenarioOf(id string) (S48Scenario, bool) {
	all := S48Scenarios()
	i := slices.IndexFunc(all, func(s S48Scenario) bool { return s.ID == id })
	if i < 0 {
		return S48Scenario{}, false
	}
	return all[i], true
}

// s48Extra are the services of the DH-S-48 rows beyond host, credential and
// Chromium, read by AcceptanceRow.Services. No DH-S-48 scenario shares an ID with
// a DH-S-32 or DH-S-39 row (TestS48ScenariosAreUniqueAndIndexed).
var s48Extra = func() map[string][]Service {
	out := map[string][]Service{}
	for _, s := range S48Scenarios() {
		out[s.ID] = s.Extra
	}
	return out
}()

// Rows are the rows of s that run in Chromium: its Linux half on lane wsl, its
// Windows half on lane win.
func (s S48Scenario) Rows() []AcceptanceRow {
	var out []AcceptanceRow
	for _, half := range []struct {
		on   bool
		lane string
	}{{s.Linux, laneWSL}, {s.Windows, laneWindows}} {
		if half.on {
			out = append(out, AcceptanceRow{ID: s.ID, Step: s.Step, Lane: half.lane, Credential: s.Credential, Browser: s.Browser, MacOSHalf: s.Safari})
		}
	}
	return out
}

// S48Rows are the rows of DH-S-48 that run, in step order.
func S48Rows() []AcceptanceRow {
	var out []AcceptanceRow
	for _, s := range S48Scenarios() {
		out = append(out, s.Rows()...)
	}
	return out
}

// S48StepIDs are the scenarios impl.md step runs, in S48Scenarios order.
func S48StepIDs(step string) []string {
	var out []string
	for _, s := range S48Scenarios() {
		if s.Step == step {
			out = append(out, s.ID)
		}
	}
	return out
}

// SelectS48 returns the DH-S-48 rows of ids on lane in S48Scenarios order,
// failing for an id that is not a DH-S-48 scenario the runner knows or has no
// half on lane: an explicit request is run whole or refused, never cut down. An
// empty ids selects every row of lane.
func SelectS48(lane string, ids []string) ([]AcceptanceRow, error) {
	var bad []string
	for _, id := range ids {
		switch s, ok := S48ScenarioOf(id); {
		case !ok:
			bad = append(bad, id+" is not a DH-S-48 scenario")
		case !slices.ContainsFunc(s.Rows(), func(r AcceptanceRow) bool { return r.Lane == lane }):
			bad = append(bad, fmt.Sprintf("%s has no %s half (run it with --lane of its own half)", id, lane))
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("cannot select: %s", strings.Join(bad, "; "))
	}
	var out []AcceptanceRow
	for _, r := range S48Rows() {
		if r.Lane == lane && (len(ids) == 0 || slices.Contains(ids, r.ID)) {
			out = append(out, r)
		}
	}
	return out, nil
}

// SelectStep keeps the rows of step among rows. A row of another step that ids
// names explicitly is an error, so a --scenario of another step is refused, never
// dropped; and a step left with no row is an error, so nothing runs unasked.
func SelectStep(rows []AcceptanceRow, step string, ids []string) ([]AcceptanceRow, error) {
	var out []AcceptanceRow
	var other []string
	for _, r := range rows {
		switch {
		case r.Step == step:
			out = append(out, r)
		case slices.Contains(ids, r.ID):
			other = append(other, fmt.Sprintf("%s is a row of step %s", r.ID, r.Step))
		}
	}
	switch {
	case len(other) > 0:
		return nil, fmt.Errorf("not rows of step %s: %s", step, strings.Join(other, "; "))
	case len(out) == 0:
		return nil, fmt.Errorf("step %s has no selected row on this lane", step)
	}
	return out, nil
}
