package acceptance

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The 48.1..48.5 catalogue is impl.md's: each step names exactly its scenarios,
// every ID is in the index's DH-S-48 entry with the same credential, and no
// DH-S-32 or DH-S-39 row shares an ID (AcceptanceRow.Services keys extras on it).
func TestS48RowsMatchIndex(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	x, err := ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	required, err := x.Required(S48Stage)
	if err != nil {
		t.Fatal(err)
	}
	impl, err := os.ReadFile(filepath.Join(root, "docs", "harness", "impl.md"))
	if err != nil {
		t.Fatal(err)
	}
	step := regexp.MustCompile(`(?m)^- \[[ x]\] \*\*(48\.[1-5])\*\* (.*)$`)
	id := regexp.MustCompile(`DH-E-[A-Z]+-\d+`)
	want := map[string][]string{}
	for _, m := range step.FindAllStringSubmatch(string(impl), -1) {
		want[m[1]] = id.FindAllString(m[2], -1)
	}
	got := map[string][]string{}
	for _, s := range S48Scenarios {
		got[s.Step] = append(got[s.Step], s.ID)
		if !slices.Contains(required, s.ID) {
			t.Errorf("%s is not in the index's %s entry", s.ID, S48Stage)
		}
		if _, ok := S32Row(s.ID); ok {
			t.Errorf("%s is both a DH-S-32 and a DH-S-48 row", s.ID)
		}
		if _, ok := S39ScenarioOf(s.ID); ok {
			t.Errorf("%s is both a DH-S-39 and a DH-S-48 row", s.ID)
		}
		if e, _ := x.Entry(s.ID); !s.MacOSOnly() && e.Credential != s.Credential {
			t.Errorf("%s: index credential %s, row %s", s.ID, e.Credential, s.Credential)
		}
	}
	if len(want) != 5 {
		t.Fatalf("impl.md steps 48.1..48.5: found %d", len(want))
	}
	for st, ids := range want {
		if !slices.Equal(got[st], ids) {
			t.Errorf("step %s: S48Scenarios %v, impl.md %v", st, got[st], ids)
		}
	}
}

// Each lane runs its own halves: the zone-rule rows only on win (the clean VM),
// ELECTRONBUILDER-1 never; every row's preflight checks the candidate, browser
// rows Chromium, and UTIL-3 and JOBS-6 the clean VM.
func TestSelectS48(t *testing.T) {
	ids := func(rows []AcceptanceRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	wsl, err := SelectS48(laneWSL, nil)
	if err != nil {
		t.Fatal(err)
	}
	win, err := SelectS48(laneWindows, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(wsl) != 9 || slices.Contains(ids(wsl), "DH-E-UTIL-3") || slices.Contains(ids(wsl), "DH-E-JOBS-6") {
		t.Errorf("wsl rows %v, want the 9 Linux halves without the clean-VM rows", ids(wsl))
	}
	if len(win) != 11 || slices.Contains(ids(win), "DH-E-ELECTRONBUILDER-1") {
		t.Errorf("win rows %v, want the 11 Windows halves", ids(win))
	}
	for _, r := range win {
		svc := r.Services(RouteClaudeCode)
		if !slices.Contains(svc, ServiceReleaseCandidate) || slices.Contains(svc, ServiceChromium) != r.Browser {
			t.Errorf("%s: services %v", r.ID, svc)
		}
		if vm := slices.Contains(svc, ServiceCleanVM); vm != (r.ID == "DH-E-UTIL-3" || r.ID == "DH-E-JOBS-6") {
			t.Errorf("%s: clean-vm in services %v", r.ID, svc)
		}
	}
	for _, tc := range []struct{ lane, id, want string }{
		{laneWindows, "DH-E-ELECTRONBUILDER-1", "macOS-only: " + NotRunMacOS},
		{laneWSL, "DH-E-UTIL-3", "has no wsl half"},
		{laneWSL, "DH-E-UICHAT-1", "not a DH-S-48 scenario of steps 48.1..48.5"},
	} {
		if _, err := SelectS48(tc.lane, []string{tc.id}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("SelectS48(%s, %s) = %v, want %q", tc.lane, tc.id, err, tc.want)
		}
	}
}

// --step keeps one step's rows, and refuses a scenario of another step or a step
// with no row on the lane rather than running something else.
func TestRowsOfStep(t *testing.T) {
	wsl, _ := SelectS48(laneWSL, nil)
	got, err := RowsOfStep(wsl, laneWSL, "48.2", nil)
	if err != nil || len(got) != 2 || got[0].ID != "DH-E-WEBAPP-1" || got[1].ID != "DH-E-WEBAPP-2" {
		t.Errorf("48.2 on wsl = %v, %v", got, err)
	}
	if got, _ := RowsOfStep(wsl, laneWSL, "", nil); len(got) != len(wsl) {
		t.Errorf("no step kept %d of %d rows", len(got), len(wsl))
	}
	one, _ := SelectS48(laneWSL, []string{"DH-E-UIKIT-3"})
	for _, tc := range []struct {
		rows      []AcceptanceRow
		step      string
		ids       []string
		wantError string
	}{
		{one, "48.2", []string{"DH-E-UIKIT-3"}, "DH-E-UIKIT-3 is a row of step 48.5, not 48.2"},
		{wsl, "48.9", nil, "--step 48.9 has no row on lane wsl"},
	} {
		if _, err := RowsOfStep(tc.rows, laneWSL, tc.step, tc.ids); err == nil || !strings.Contains(err.Error(), tc.wantError) {
			t.Errorf("RowsOfStep(%s, %v) = %v, want %q", tc.step, tc.ids, err, tc.wantError)
		}
	}
}

// The candidate is the dsh DSH_BIN names printing the DSH_RELEASE_TAG version
// from an unmodified revision; a working-tree build or another version fails.
func TestS48ReleaseCandidateProbe(t *testing.T) {
	const bin = "/opt/dsh-rc/dsh"
	for _, tc := range []struct{ name, bin, tag, out, want string }{
		{name: "candidate", bin: bin, tag: "v0.2.0", out: "dsh 0.2.0 (abc1234; go1.27.4; linux/amd64)\n"},
		{name: "no DSH_BIN", tag: "v0.2.0", want: CandidateBinEnv + " is not set"},
		{name: "no tag", bin: bin, want: ReleaseTagEnv + " is not set"},
		{name: "other version", bin: bin, tag: "v0.2.0", out: "dsh 0.1.9 (abc1234; go1.27.4; linux/amd64)\n", want: "printed no expected output"},
		{name: "modified tree", bin: bin, tag: "v0.2.0", out: "dsh 0.2.0 (abc1234-modified; go1.27.4; linux/amd64)\n", want: "printed no expected output"},
	} {
		p := S48Probe{fakeHost{
			path: map[string]string{bin: bin},
			out:  map[string]string{"dsh": tc.out},
			env:  map[string]string{CandidateBinEnv: tc.bin, ReleaseTagEnv: tc.tag},
		}.probe(nil)}
		err := p.Check(context.Background(), ServiceReleaseCandidate)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// s48Admission is an index built through DH-S-46 whose DH-S-48 entries require
// DH-S-48 itself, as BUNDLE-4 and UICONV-2 do; FS-9 under DH-S-50 requires
// DH-S-48 too, and CLI-9 under DH-S-48 also requires the unbuilt DH-S-47.
const s48Admission = `built-through: DH-S-46
stages:
  DH-S-50:
    - id: DH-E-FS-9
      authored: DH-S-16
      credential: none
      requires: [DH-S-48]
  DH-S-48:
    - id: DH-E-BUNDLE-4
      authored: DH-S-16
      credential: none
      requires: [DH-S-16, DH-S-48]
    - id: DH-E-UICONV-2
      authored: DH-S-21
      credential: none
      requires: [DH-S-21, DH-S-48]
    - id: DH-E-CLI-9
      authored: DH-S-16
      credential: none
      requires: [DH-S-47, DH-S-48]
`

// A scenario indexed under DH-S-48 that requires DH-S-48 is admitted by the
// DH-S-48 run (PreflightFor) before the stage closes, and refused by any other
// stage's run; a requirement on another unbuilt stage, or of a scenario indexed
// elsewhere, is still refused.
func TestPreflightForAdmitsItsOwnStage(t *testing.T) {
	x := mustParse(t, s48Admission)
	sc := []Scenario{
		{ID: "DH-E-BUNDLE-4", File: "b_scenario_test.go", Test: "TestB"},
		{ID: "DH-E-UICONV-2", File: "u_scenario_test.go", Test: "TestU"},
		{ID: "DH-E-FS-9", File: "f_scenario_test.go", Test: "TestF"},
		{ID: "DH-E-CLI-9", File: "c_scenario_test.go", Test: "TestC"},
	}
	own := map[string]string{RequireEnv: "DH-E-BUNDLE-4,DH-E-UICONV-2"}
	plan, err := PreflightFor(context.Background(), S48Stage, own, x, sc, nil)
	if err != nil || !slices.Equal(plan.Tests(), []string{"TestB", "TestU"}) {
		t.Fatalf("the DH-S-48 run: %v, %v; want both planned", plan.Tests(), err)
	}
	if want := []string{
		"DH-E-BUNDLE-4 requires DH-S-48, the stage this run accepts: admitted (built through DH-S-46)",
		"DH-E-UICONV-2 requires DH-S-48, the stage this run accepts: admitted (built through DH-S-46)",
	}; !slices.Equal(plan.Admitted, want) {
		t.Errorf("the DH-S-48 run admitted %q, want %q", plan.Admitted, want)
	}
	for _, stage := range []string{"", S39Stage} {
		if _, err := PreflightFor(context.Background(), stage, own, x, sc, nil); err == nil || !strings.Contains(err.Error(), "requires DH-S-48, not built (built through DH-S-46)") {
			t.Errorf("stage %q: %v, want the DH-S-48 requirement refused", stage, err)
		}
	}
	if _, err := PreflightWith(context.Background(), own, x, sc, nil); err == nil {
		t.Error("PreflightWith exempted a stage")
	}
	for id, want := range map[string]string{"DH-E-FS-9": "requires DH-S-48, not built", "DH-E-CLI-9": "requires DH-S-47, not built"} {
		_, err := PreflightFor(context.Background(), S48Stage, map[string]string{RequireEnv: id}, x, sc, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s in the DH-S-48 run: %v, want %q", id, err, want)
		}
	}
}

// The checklist has a Firefox row per Linux and Windows half of each browser
// scenario of 48.2..48.5 and one Safari row each; 48.1 has none.
func TestS48Checklist(t *testing.T) {
	var firefox, safari int
	for _, r := range S48Checklist() {
		if r.Step == "48.1" {
			t.Errorf("%s: 48.1 has no browser row", r.ID)
		}
		switch r.Browser {
		case BrowserFirefox:
			firefox++
		case BrowserSafari:
			safari++
			if r.Platform != PlatformMacOS {
				t.Errorf("%s: Safari on %s", r.ID, r.Platform)
			}
		}
	}
	if firefox != 16 || safari != 8 {
		t.Errorf("checklist: %d Firefox, %d Safari rows; want 16 and 8", firefox, safari)
	}
}
