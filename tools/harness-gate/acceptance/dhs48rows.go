package acceptance

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// The DH-S-48 shell and page-policy rows (implementation-plan Stage 10.2; impl.md
// steps 48.1..48.5; e2e-scenarios.md Phase 16). Every row runs against the
// release candidate rc-preflight installed (ServiceReleaseCandidate), Chromium
// rows in the Chrome for Testing BrowserEnv pins; the zone-rule rows run on the
// clean Windows VM. Firefox is walked as a manual checklist beside them
// (S48Checklist), and every macOS or Safari row reads NotRunMacOS (D-2, M4-C-3).

// ServiceReleaseCandidate is the candidate a DH-S-48 row runs: CandidateBinEnv
// names the dsh rc-preflight installed from the release ReleaseTagEnv names, and
// its --version must print that version from an unmodified checkout.
const (
	ServiceReleaseCandidate Service = "release-candidate"
	CandidateBinEnv                 = "DSH_BIN"
	ReleaseTagEnv                   = "DSH_RELEASE_TAG"
)

// S48Scenario is one DH-S-48 scenario: its step, E-machines, halves (Linux on lane
// wsl, Windows on lane win), whether it has a macOS half or is macOS-only, its
// credential, whether it runs in Chromium (and so has a Firefox checklist row and a
// Safari row) and the services it uses beyond the host, credential and candidate.
type S48Scenario struct {
	ID             string
	Step           string
	Env            string
	Linux, Windows bool
	MacOS          bool
	Credential     Credential
	Browser        bool
	Extra          []Service
}

// MacOSOnly reports whether s has no Linux or Windows half: it is never run.
func (s S48Scenario) MacOSOnly() bool { return !s.Linux && !s.Windows }

// S48Scenarios are the scenarios of steps 48.1..48.5 in step order. JOBS-6 is in
// 48.1 as impl.md lists it (zone rules on the machine with no zone database).
var S48Scenarios = []S48Scenario{
	{ID: "DH-E-ELECTRONBUILDER-1", Step: "48.1", Env: "-", MacOS: true},
	{ID: "DH-E-BUNDLE-4", Step: "48.1", Env: "E1, E2", Linux: true, Windows: true, Credential: CredentialNone},
	{ID: "DH-E-UTIL-3", Step: "48.1", Env: "E7", Windows: true, Credential: CredentialNone, Extra: []Service{ServiceCleanVM}},
	{ID: "DH-E-JOBS-6", Step: "48.1", Env: "E7", Windows: true, Credential: CredentialNone, Extra: []Service{ServiceCleanVM}},
	{ID: "DH-E-WEBAPP-1", Step: "48.2", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-WEBAPP-2", Step: "48.2", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialClaude, Browser: true},
	{ID: "DH-E-WEBAPP-4", Step: "48.3", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-GOUISTACK-4", Step: "48.3", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-UICONV-2", Step: "48.4", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-GOUISTACK-3", Step: "48.4", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-UICORE-4", Step: "48.5", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
	{ID: "DH-E-UIKIT-3", Step: "48.5", Env: "E1, E2, E5", Linux: true, Windows: true, Credential: CredentialNone, Browser: true},
}

// S48ScenarioOf returns the DH-S-48 scenario id.
func S48ScenarioOf(id string) (S48Scenario, bool) {
	i := slices.IndexFunc(S48Scenarios, func(s S48Scenario) bool { return s.ID == id })
	if i < 0 {
		return S48Scenario{}, false
	}
	return S48Scenarios[i], true
}

// s48Extra are the services of the DH-S-48 rows read by AcceptanceRow.Services:
// the release candidate first, then the scenario's own. No DH-S-32 or DH-S-39 row
// shares an ID with a DH-S-48 row (TestS48RowsMatchIndex).
var s48Extra = func() map[string][]Service {
	out := map[string][]Service{}
	for _, s := range S48Scenarios {
		out[s.ID] = append([]Service{ServiceReleaseCandidate}, s.Extra...)
	}
	return out
}()

// Rows are the rows of s that run: its Linux half on lane wsl, its Windows half on
// lane win. A macOS-only scenario has none.
func (s S48Scenario) Rows() []AcceptanceRow {
	var out []AcceptanceRow
	for _, half := range []struct {
		on   bool
		lane string
	}{{s.Linux, laneWSL}, {s.Windows, laneWindows}} {
		if half.on {
			out = append(out, AcceptanceRow{ID: s.ID, Step: s.Step, Lane: half.lane, Credential: s.Credential, Browser: s.Browser, MacOSHalf: s.MacOS})
		}
	}
	return out
}

// S48Rows are the rows of steps 48.1..48.5 that run, in step order.
func S48Rows() []AcceptanceRow {
	var out []AcceptanceRow
	for _, s := range S48Scenarios {
		out = append(out, s.Rows()...)
	}
	return out
}

// SelectS48 returns the DH-S-48 rows of ids on lane in S48Scenarios order, failing
// for an id that is not a DH-S-48 scenario of 48.1..48.5, is macOS-only (recorded
// NotRunMacOS, never run) or has no half on lane. An empty ids selects every row
// of lane.
func SelectS48(lane string, ids []string) ([]AcceptanceRow, error) {
	var bad []string
	for _, id := range ids {
		switch s, ok := S48ScenarioOf(id); {
		case !ok:
			bad = append(bad, id+" is not a DH-S-48 scenario of steps 48.1..48.5")
		case s.MacOSOnly():
			bad = append(bad, id+" is macOS-only: "+NotRunMacOS)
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

// RowsOfStep narrows rows to impl.md step (all of rows when step is empty). It
// fails when a row named by ids is of another step, so --step and --scenario never
// silently disagree, and when the step leaves no row on lane.
func RowsOfStep(rows []AcceptanceRow, lane, step string, ids []string) ([]AcceptanceRow, error) {
	if step = strings.TrimSpace(step); step == "" {
		return rows, nil
	}
	var out []AcceptanceRow
	var bad []string
	for _, r := range rows {
		switch {
		case r.Step == step:
			out = append(out, r)
		case slices.Contains(ids, r.ID):
			bad = append(bad, fmt.Sprintf("%s is a row of step %s, not %s", r.ID, r.Step, step))
		}
	}
	switch {
	case len(bad) > 0:
		return nil, fmt.Errorf("--step %s: %s", step, strings.Join(bad, "; "))
	case len(out) == 0:
		return nil, fmt.Errorf("--step %s has no row on lane %s", step, lane)
	}
	return out, nil
}

// The browsers and platforms of a DH-S-48 checklist row.
const (
	BrowserFirefox  = "Firefox"
	BrowserSafari   = "Safari"
	PlatformLinux   = "linux"
	PlatformWindows = "windows"
	PlatformMacOS   = "macos"
)

// S48ChecklistRow is one row of the DH-S-48 browser checklist: the Chromium rows'
// scenario walked by hand in Firefox on a platform it runs on, or its Safari row,
// which reads only NotRunMacOS until the macOS return stage (D-2).
type S48ChecklistRow struct {
	Step, ID, Browser, Platform string
}

// S48Checklist are the checklist rows of the browser scenarios of 48.2..48.5 in
// S48Scenarios order: a Firefox row per Linux and Windows half, then a Safari row.
func S48Checklist() []S48ChecklistRow {
	var out []S48ChecklistRow
	for _, s := range S48Scenarios {
		if !s.Browser {
			continue
		}
		if s.Linux {
			out = append(out, S48ChecklistRow{s.Step, s.ID, BrowserFirefox, PlatformLinux})
		}
		if s.Windows {
			out = append(out, S48ChecklistRow{s.Step, s.ID, BrowserFirefox, PlatformWindows})
		}
		out = append(out, S48ChecklistRow{s.Step, s.ID, BrowserSafari, PlatformMacOS})
	}
	return out
}

// releaseCandidate checks the candidate a DH-S-48 row runs: CandidateBinEnv and
// ReleaseTagEnv set, and "$DSH_BIN --version" printing "dsh <version> (" for the
// tag without its "v", from a revision that is not "-modified". A dsh built from a
// working tree, or another release, never stands in for the candidate.
func (p S48Probe) releaseCandidate(ctx context.Context) error {
	bin, tag := strings.TrimSpace(p.Getenv(CandidateBinEnv)), strings.TrimSpace(p.Getenv(ReleaseTagEnv))
	switch {
	case bin == "":
		return fmt.Errorf("%s is not set: it names the dsh rc-preflight installed from the release candidate", CandidateBinEnv)
	case tag == "":
		return fmt.Errorf("%s is not set: it names the 46.4 release whose candidate the rows run", ReleaseTagEnv)
	}
	want := "dsh " + strings.TrimPrefix(tag, "v") + " ("
	return p.program(ctx, bin, nil, "dsh --version", func(out string) bool {
		return strings.HasPrefix(out, want) && !strings.Contains(out, "-modified;")
	}, "--version")
}
