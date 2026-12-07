package acceptance

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The DH-S-48 rows of Stage 10.4 are the scenarios impl.md lists under 48.11..48.15,
// each in the index's DH-S-48 entry with the index credential, and each matching
// its Phase 16 examples row: "Windows, Linux" runs both halves, "reference runner"
// the win half alone.
func TestS48RowsMatchIndexImplAndPhase16(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	x, err := ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	required, err := x.Required(S48Stage)
	if err != nil {
		t.Fatal(err)
	}
	read := func(parts ...string) string {
		b, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	steps := map[string][]string{}
	for _, m := range regexp.MustCompile(`(?m)^- \[[ x]\] \*\*(48\.1[1-5])\*\* (.*)$`).FindAllStringSubmatch(read("docs", "harness", "impl.md"), -1) {
		for _, id := range regexp.MustCompile("`(DH-E-[A-Z0-9]+-\\d+)`").FindAllStringSubmatch(m[2], -1) {
			steps[m[1]] = append(steps[m[1]], id[1])
		}
	}
	_, phase, _ := strings.Cut(read("docs", "stories", "harness-DSH-M4", "e2e-scenarios.md"), "# Phase 16:")
	table := map[string][]string{}
	for _, m := range regexp.MustCompile(`(?m)^\s*\|\s*(DH-E-[A-Z0-9]+-\d+)\s*\|\s*([^|]*)\|\s*([^|]*)\|`).FindAllStringSubmatch(phase, -1) {
		if f := strings.Fields(m[3]); len(f) > 0 && table[m[1]] == nil {
			table[m[1]] = []string{strings.TrimSpace(m[2]), f[0]}
		}
	}
	stage104 := []string{"48.11", "48.12", "48.13", "48.14", "48.15"}
	got := map[string][]string{}
	for _, s := range s48WorkViewScenarios {
		got[s.Step] = append(got[s.Step], s.ID)
		if !slices.Contains(required, s.ID) {
			t.Errorf("%s is not in the index's DH-S-48 entry", s.ID)
		}
		if e, _ := x.Entry(s.ID); e.Credential != s.Credential {
			t.Errorf("%s: credential %s, index %s", s.ID, s.Credential, e.Credential)
		}
		row, ok := table[s.ID]
		if !ok {
			t.Errorf("%s has no Phase 16 examples row", s.ID)
			continue
		}
		reference := row[0] == "reference runner"
		if wantLinux := !reference && strings.Contains(row[0], "Linux"); s.Linux != wantLinux || !s.Windows || s.MacOS {
			t.Errorf("%s: Linux %v, Windows %v, macOS %v; Phase 16 platforms %q", s.ID, s.Linux, s.Windows, s.MacOS, row[0])
		}
		if reference != slices.Contains(s.Extra, ServiceReferenceRunner) || !s.Browser || !slices.Contains(s.Extra, ServiceReleaseCandidate) {
			t.Errorf("%s: extras %v, browser %v; want chromium, release-candidate and reference-runner only on a %q row", s.ID, s.Extra, s.Browser, "reference runner")
		}
		if (s.ID == "DH-E-UISIDE-2") != slices.Contains(s.Extra, ServiceLibreOffice) {
			t.Errorf("%s: extras %v; libreoffice is UISIDE-2's alone", s.ID, s.Extra)
		}
		if row[1] != string(s.Credential) {
			t.Errorf("%s: credential %s, Phase 16 %s", s.ID, s.Credential, row[1])
		}
	}
	for _, step := range stage104 {
		if !slices.Equal(got[step], steps[step]) {
			t.Errorf("step %s rows %q, impl.md lists %q", step, got[step], steps[step])
		}
	}
	stages := slices.Concat(s48ShellScenarios, s48ChatScenarios, s48WorkViewScenarios)
	if len(S48Scenarios) != len(stages) {
		t.Errorf("S48Scenarios has %d rows, the Stage 10.2, 10.3 and 10.4 rows are %d", len(S48Scenarios), len(stages))
	}
	for _, s := range stages {
		if !slices.ContainsFunc(S48Scenarios, func(r S48Scenario) bool { return r.ID == s.ID }) {
			t.Errorf("%s (step %s) is not in S48Scenarios", s.ID, s.Step)
		}
	}
	if !slices.IsSortedFunc(S48Scenarios, func(a, b S48Scenario) int { return cmp.Compare(s48StepNumber(a.Step), s48StepNumber(b.Step)) }) {
		t.Errorf("S48Scenarios is not in impl.md step order")
	}
}

// Every DH-S-48 scenario (Stages 10.2, 10.3 and 10.4) is listed once, belongs to
// no DH-S-32 or DH-S-39 row (AcceptanceRow.Services keys its extras on the ID), is
// in the index's DH-S-48 entry with the index credential and has a gate half,
// except the macOS-only DH-E-ELECTRONBUILDER-1 (recorded NotRunMacOS); a Safari
// half (MacOS) beside a gate half is only on a browser row.
func TestS48ScenariosAreUniqueAndIndexed(t *testing.T) {
	x, err := ReadIndex(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	required, err := x.Required(S48Stage)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range S48Scenarios {
		if seen[s.ID] {
			t.Errorf("%s listed twice", s.ID)
		}
		seen[s.ID] = true
		if _, ok := S32Row(s.ID); ok {
			t.Errorf("%s is both a DH-S-32 and a DH-S-48 row; AcceptanceRow.Services keys its extras on the ID", s.ID)
		}
		if _, ok := S39ScenarioOf(s.ID); ok {
			t.Errorf("%s is both a DH-S-39 and a DH-S-48 row", s.ID)
		}
		if !slices.Contains(required, s.ID) {
			t.Errorf("%s is not in the index's %s entry", s.ID, S48Stage)
			continue
		}
		if s.MacOSOnly() {
			if s.ID != "DH-E-ELECTRONBUILDER-1" {
				t.Errorf("%s has no gate half", s.ID)
			}
			continue
		}
		if e, _ := x.Entry(s.ID); e.Credential != s.Credential {
			t.Errorf("%s: index credential %s, row %s", s.ID, e.Credential, s.Credential)
		}
		if s.MacOS && !s.Browser {
			t.Errorf("%s has a Safari half but drives no browser", s.ID)
		}
	}
}

// The Stage 10.3 rows are impl.md's 48.6..48.10 and DH-E-JOBS-6 (48.1); the
// rows that name every engine have a Safari half and a Firefox checklist item.
func TestS48ChatRowsCoverStage(t *testing.T) {
	steps := map[string][]string{
		"48.1":  {"DH-E-JOBS-6"},
		"48.6":  {"DH-E-UICHAT-1", "DH-E-LEXICAL-1"},
		"48.7":  {"DH-E-UICHAT-2", "DH-E-UICHAT-3", "DH-E-UICHAT-4"},
		"48.8":  {"DH-E-UICONV-3", "DH-E-UICONV-6", "DH-E-JOBS-5"},
		"48.9":  {"DH-E-BUNDLE-1", "DH-E-BUNDLE-2"},
		"48.10": {"DH-E-VIEW-6", "DH-E-LLM-5"},
	}
	got := map[string][]string{}
	for _, s := range s48ChatScenarios {
		got[s.Step] = append(got[s.Step], s.ID)
	}
	if len(got) != len(steps) {
		t.Errorf("Stage 10.3 steps %v, want %v", got, steps)
	}
	for step, want := range steps {
		if !slices.Equal(got[step], want) {
			t.Errorf("step %s rows %v, want %v", step, got[step], want)
		}
	}
	for _, s := range S48Scenarios {
		if s.MacOSOnly() {
			continue
		}
		if every := slices.Contains([]string{"DH-E-UICHAT-1", "DH-E-LEXICAL-1", "DH-E-UICHAT-2"}, s.ID); s.MacOS != every || (S48Firefox(s.ID) != "") != every {
			t.Errorf("%s: Safari half %v, Firefox item %q; want both only on the rows that name every engine", s.ID, s.MacOS, S48Firefox(s.ID))
		}
	}
	if f := S48Firefox("DH-E-LEXICAL-1"); !strings.Contains(f, "input method") {
		t.Errorf("LEXICAL-1 Firefox item %q does not name the input method", f)
	}
}

// A Stage 10.3 row's preflight is its host, its credential's route, Chromium for a
// browser row, the release candidate (every row, as in Stage 10.4) and its own
// services; DH-E-JOBS-6 has only a Windows half.
func TestS48ChatRowServicesAndRefusals(t *testing.T) {
	for _, s := range s48ChatScenarios {
		if !slices.Contains(s.Extra, ServiceReleaseCandidate) {
			t.Errorf("%s: extras %v; every DH-S-48 row runs the release candidate", s.ID, s.Extra)
		}
	}
	for _, c := range []struct {
		id, lane string
		want     []Service
	}{
		{"DH-E-UICHAT-1", laneWSL, []Service{ServiceLinuxWSL, ServiceChromium, ServiceReleaseCandidate}},
		{"DH-E-JOBS-6", laneWindows, []Service{ServiceWindowsHost, ServiceReleaseCandidate, ServiceCleanVM}},
		{"DH-E-JOBS-5", laneWindows, []Service{ServiceWindowsHost, RouteClaudeCode.Service(), ServiceChromium, ServiceReleaseCandidate}},
		{"DH-E-LLM-5", laneWSL, []Service{ServiceLinuxWSL, RouteClaudeCode.Service(), ServiceChromium, ServiceReleaseCandidate, ServiceLoggingProxy}},
	} {
		rows, err := SelectS48(c.lane, []string{c.id})
		if err != nil || len(rows) != 1 {
			t.Fatalf("SelectS48(%s, %s) = %v, %v", c.lane, c.id, rows, err)
		}
		if got := rows[0].Services(RouteClaudeCode); !slices.Equal(got, c.want) {
			t.Errorf("%s on %s: services %v, want %v", c.id, c.lane, got, c.want)
		}
	}
	for _, c := range []struct{ id, want string }{
		{"DH-E-NOPE-1", "DH-E-NOPE-1 is not a DH-S-48 scenario"},
		{"DH-E-JOBS-6", "DH-E-JOBS-6 has no wsl half"},
	} {
		if rows, err := SelectS48(laneWSL, []string{c.id}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("SelectS48(wsl, %s) = %v, %v; want an error naming %q", c.id, rows, err, c.want)
		}
	}
	if rows, err := SelectS48(laneWindows, []string{"DH-E-UICHAT-1"}); err != nil || len(rows) != 1 || !rows[0].MacOSHalf {
		t.Errorf("SelectS48(win, UICHAT-1) = %+v, %v; want one row with its Safari half recorded", rows, err)
	}
}

// The 48.1..48.5 rows of Stage 10.2 are impl.md's: each step names exactly its
// scenarios, every ID is in the index's DH-S-48 entry with the same credential,
// and no DH-S-32 or DH-S-39 row shares an ID (AcceptanceRow.Services keys extras
// on it).
func TestS48ShellRowsMatchIndex(t *testing.T) {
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
		if _, ok := want[s.Step]; !ok {
			continue
		}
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
		if !s.MacOSOnly() && !slices.Contains(s.Extra, ServiceReleaseCandidate) {
			t.Errorf("%s: extras %v lack %s", s.ID, s.Extra, ServiceReleaseCandidate)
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

// Each lane runs its own Stage 10.2 halves: the zone-rule rows only on win (the
// clean VM), ELECTRONBUILDER-1 never; every row's preflight checks the candidate,
// browser rows Chromium, and UTIL-3 and JOBS-6 the clean VM.
func TestSelectS48ShellRows(t *testing.T) {
	stage102 := []string{"48.1", "48.2", "48.3", "48.4", "48.5"}
	ids := func(rows []AcceptanceRow) []string {
		var out []string
		for _, r := range rows {
			if slices.Contains(stage102, r.Step) {
				out = append(out, r.ID)
			}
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
	if got := ids(wsl); len(got) != 9 || slices.Contains(got, "DH-E-UTIL-3") || slices.Contains(got, "DH-E-JOBS-6") {
		t.Errorf("wsl rows %v, want the 9 Linux halves without the clean-VM rows", got)
	}
	if got := ids(win); len(got) != 11 || slices.Contains(got, "DH-E-ELECTRONBUILDER-1") {
		t.Errorf("win rows %v, want the 11 Windows halves", got)
	}
	for _, r := range win {
		if !slices.Contains(stage102, r.Step) {
			continue
		}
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
	} {
		if _, err := SelectS48(tc.lane, []string{tc.id}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("SelectS48(%s, %s) = %v, want %q", tc.lane, tc.id, err, tc.want)
		}
	}
}

// The checklist has a Firefox row per Linux and Windows half of each browser
// scenario of 48.2..48.5 and one Safari row each; 48.1 and the Stage 10.4 steps
// have none.
func TestS48Checklist(t *testing.T) {
	var firefox, safari int
	for _, r := range S48Checklist() {
		if !slices.Contains([]string{"48.2", "48.3", "48.4", "48.5"}, r.Step) {
			t.Errorf("%s: step %s has no checklist row", r.ID, r.Step)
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

// A DH-S-48 row's preflight is its host, credential route, the pinned Chromium,
// the candidate, and its own services; a selection off its lane is refused.
func TestSelectS48AndServices(t *testing.T) {
	win, err := SelectS48(laneWindows, []string{"DH-E-UISIDE-2", "DH-E-WEBAPP-6"})
	if err != nil || len(win) != 2 {
		t.Fatalf("SelectS48(win, UISIDE-2 + WEBAPP-6) = %v, %v", win, err)
	}
	for i, want := range [][]Service{
		{ServiceWindowsHost, ServiceChromium, ServiceReleaseCandidate, ServiceLibreOffice},
		{ServiceWindowsHost, RouteClaudeCode.Service(), ServiceChromium, ServiceReleaseCandidate, ServiceReferenceRunner},
	} {
		if got := win[i].Services(RouteClaudeCode); !slices.Equal(got, want) {
			t.Errorf("%s services %v, want %v", win[i].ID, got, want)
		}
	}
	for _, tc := range []struct{ id, want string }{
		{"DH-E-WEBAPP-6", "DH-E-WEBAPP-6 has no wsl half"},
		{"DH-E-UICONV-4", "DH-E-UICONV-4 is not a DH-S-48 scenario"},
	} {
		if _, err := SelectS48(laneWSL, []string{tc.id}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("SelectS48(wsl, %s) = %v, want %q", tc.id, err, tc.want)
		}
	}
	all := map[string]int{}
	for _, lane := range []string{laneWSL, laneWindows} {
		rows, err := SelectS48(lane, nil)
		if err != nil {
			t.Fatal(err)
		}
		all[lane] = len(rows)
	}
	if all[laneWSL] != 9+12+14 || all[laneWindows] != 10+13+16 {
		t.Errorf("rows per lane %v, want 35 on wsl and 39 on win (Stage 10.2's 9 and 10, Stage 10.3's 12 and 13, Stage 10.4's 14 and 16)", all)
	}
}

// The candidate preflight runs DSH_BIN, never a dsh found otherwise, and only
// when its SHA-256 is the exe-sha256 rc-preflight recorded beside it for the
// version of DSH_RELEASE_TAG: a build of the tree that prints the same version
// fails. CheckIdentify records the SHA-256, the archive and the version line
// from the same check.
func TestS48ReleaseCandidateProbe(t *testing.T) {
	const candidate, treeBuild = "candidate bytes", "tree build bytes"
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	archiveSHA := strings.Repeat("a", 64)
	record := func(version, exe string) string {
		return CandidateRecord{Archive: "dsh_0.9.0-rc.1_linux_amd64.tar.gz", ArchiveSHA256: archiveSHA, Version: version, ExeSHA256: exe}.String()
	}
	const versionLine = "dsh 0.9.0-rc.1 (abc1234, 2026-05-01)\n"
	for _, tc := range []struct {
		name, tag, exe, manifest, out, want string
		unset                               bool
	}{
		{name: "candidate", tag: "v0.9.0-rc.1", exe: candidate, manifest: record("0.9.0-rc.1", sum(candidate)), out: versionLine},
		{name: "no DSH_BIN", unset: true, tag: "v0.9.0-rc.1", exe: candidate, manifest: record("0.9.0-rc.1", sum(candidate)), out: versionLine, want: BinEnv + " is not set"},
		{name: "no tag", exe: candidate, manifest: record("0.9.0-rc.1", sum(candidate)), out: versionLine, want: ReleaseTagEnv + " is not set"},
		{name: "another build", tag: "v0.9.0-rc.1", exe: candidate, manifest: record("0.9.0-rc.1", sum(candidate)), out: "dsh 0.0.0-dev (dirty)\n", want: `want a line starting "dsh 0.9.0-rc.1 ("`},
		{name: "same version, another hash", tag: "v0.9.0-rc.1", exe: treeBuild, manifest: record("0.9.0-rc.1", sum(candidate)), out: versionLine,
			want: "has sha256=" + sum(treeBuild) + ", not the exe-sha256=" + sum(candidate)},
		{name: "no manifest", tag: "v0.9.0-rc.1", exe: treeBuild, out: versionLine, want: "has no install manifest of rc-preflight"},
		{name: "manifest of another version", tag: "v0.9.0-rc.1", exe: candidate, manifest: record("0.8.0", sum(candidate)), out: versionLine, want: "records version 0.8.0, not 0.9.0-rc.1"},
		{name: "unreadable manifest", tag: "v0.9.0-rc.1", exe: candidate, manifest: "exe-sha256=" + sum(candidate) + "\n", out: versionLine, want: "names 1 of the 4 fields"},
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "dsh")
		if err := os.WriteFile(bin, []byte(tc.exe), 0o755); err != nil {
			t.Fatal(err)
		}
		if tc.manifest != "" {
			if err := os.WriteFile(filepath.Join(dir, CandidateManifest), []byte(tc.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		env := bin
		if tc.unset {
			env = ""
		}
		h := fakeHost{
			path: map[string]string{bin: bin},
			out:  map[string]string{"dsh": tc.out},
			env:  map[string]string{BinEnv: env, ReleaseTagEnv: tc.tag},
		}
		p := S48Probe{h.probe(func(context.Context, Service) error { return errors.New("base asked") })}
		err := p.Check(context.Background(), ServiceReleaseCandidate)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
		id, ierr := p.CheckIdentify(context.Background(), ServiceReleaseCandidate)
		if fmt.Sprint(ierr) != fmt.Sprint(err) {
			t.Errorf("%s: CheckIdentify err = %v, want Check's %v", tc.name, ierr, err)
		}
		wantID := BinEnv + "=" + bin + " sha256=" + sum(candidate) + " archive=dsh_0.9.0-rc.1_linux_amd64.tar.gz archive-sha256=" + archiveSHA + ": dsh 0.9.0-rc.1 (abc1234, 2026-05-01)"
		if tc.want == "" && id != wantID || tc.want != "" && id != "" {
			t.Errorf("%s: CheckIdentify = %q, want %q", tc.name, id, wantID)
		}
	}
}

// A CandidateManifest round-trips, and one with a field missing, repeated,
// unknown or a digest that is not lowercase SHA-256 is refused.
func TestParseCandidateRecord(t *testing.T) {
	r := CandidateRecord{Archive: "dsh_1.2.3_linux_amd64.tar.gz", ArchiveSHA256: strings.Repeat("a", 64), Version: "1.2.3", ExeSHA256: strings.Repeat("b", 64)}
	if got, err := ParseCandidateRecord([]byte(strings.ReplaceAll(r.String(), "\n", "\r\n"))); err != nil || got != r {
		t.Fatalf("ParseCandidateRecord(String()) = %+v, %v; want %+v", got, err, r)
	}
	for name, bad := range map[string]string{
		"missing field":  "archive=a\narchive-sha256=" + r.ArchiveSHA256 + "\nversion=1.2.3\n",
		"repeated field": r.String() + "version=1.2.4\n",
		"unknown field":  r.String() + "signer=x\n",
		"upper-case hex": strings.Replace(r.String(), r.ExeSHA256, strings.ToUpper(r.ExeSHA256), 1),
	} {
		if _, err := ParseCandidateRecord([]byte(bad)); err == nil {
			t.Errorf("%s: ParseCandidateRecord accepted %q", name, bad)
		}
	}
}

// The reference runner is the labelled machine whose CPU model and governor (the
// active power scheme on Windows) are read and recorded; one it cannot read fails.
func TestS48ReferenceRunnerProbe(t *testing.T) {
	cpuinfo := "processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD Ryzen 9 7950X 16-Core Processor\n"
	reg := "\r\nHKEY_LOCAL_MACHINE\\HARDWARE\\DESCRIPTION\\System\\CentralProcessor\\0\r\n    ProcessorNameString    REG_SZ    Intel(R) Core(TM) i9-13900K\r\n"
	scheme := "Power Scheme GUID: 8c5e7fda-e8bf-4a96-9a85-a6e23a8c635c  (High performance)\r\n"
	for _, tc := range []struct {
		name, goos, label string
		out               map[string]string
		want, wantID      string
	}{
		{name: "linux", goos: "linux", label: "lab-ref-1", out: map[string]string{"/proc/cpuinfo": cpuinfo, "/sys/devices/system/cpu/cpu0/cpufreq/scaling_governor": "performance\n"},
			wantID: `lab-ref-1: cpu "AMD Ryzen 9 7950X 16-Core Processor", governor "performance"`},
		{name: "windows", goos: "windows", label: "lab-ref-win", out: map[string]string{"reg": reg, "powercfg": scheme},
			wantID: `lab-ref-win: cpu "Intel(R) Core(TM) i9-13900K", governor "power scheme High performance"`},
		{name: "WSL2 guest without cpufreq", goos: "linux", label: "lab-ref-1", out: map[string]string{"/proc/cpuinfo": cpuinfo}, want: "governor"},
		{name: "unlabelled", goos: "windows", out: map[string]string{"reg": reg, "powercfg": scheme}, want: ReferenceRunnerEnv + " is not a one-line label"},
		{name: "label with a pipe", goos: "windows", label: "a|b", out: map[string]string{"reg": reg, "powercfg": scheme}, want: ReferenceRunnerEnv},
	} {
		p := S48Probe{S39Probe{
			GOOS:   tc.goos,
			Getenv: func(n string) string { return map[string]string{ReferenceRunnerEnv: tc.label}[n] },
			Run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
				key := name
				if name == "cat" {
					key = args[0]
				}
				out, ok := tc.out[key]
				if !ok {
					return []byte("cat: " + key + ": No such file or directory"), 1, nil
				}
				return []byte(out), 0, nil
			},
		}}
		err := p.Check(context.Background(), ServiceReferenceRunner)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Check = %v, want %q", tc.name, err, tc.want)
		}
		got, ierr := p.CheckIdentify(context.Background(), ServiceReferenceRunner)
		if got != tc.wantID || fmt.Sprint(ierr) != fmt.Sprint(err) {
			t.Errorf("%s: CheckIdentify = %q, %v; want %q, %v", tc.name, got, ierr, tc.wantID, err)
		}
	}
	base := S48Probe{S39Probe{Base: func(context.Context, Service) error { return nil }}}
	if got, err := base.CheckIdentify(context.Background(), ServiceWindowsHost); got != "" || err != nil {
		t.Errorf("CheckIdentify(windows-host) = %q, %v; want its check alone, passed, nothing to record", got, err)
	}
	base.Base = func(context.Context, Service) error { return errors.New("no host") }
	if got, err := base.CheckIdentify(context.Background(), ServiceWindowsHost); got != "" || err == nil || err.Error() != "no host" {
		t.Errorf("CheckIdentify(windows-host) = %q, %v; want its check's failure", got, err)
	}
}

// A scored DH-S-48 run starts before built-through reaches DH-S-48 (Stage 10.5
// raises it on these rows): a row indexed under DH-S-48 that requires DH-S-48 is
// admitted, and named, only by PreflightAt for that executing stage. Every other
// requirement is checked as before: an earlier unbuilt stage, a requirement of
// DH-S-48 by a row of another stage, and any run of another stage.
func TestPreflightAtAdmitsOnlyTheExecutingStage(t *testing.T) {
	const index = "built-through: DH-S-47\nstages:\n  DH-S-48:\n" +
		"    - id: DH-E-API-5\n      authored: DH-S-16\n      credential: none\n      evidence: no-model\n      requires: [DH-S-21, DH-S-26, DH-S-48]\n" +
		"  DH-S-49:\n" +
		"    - id: DH-E-LATER-1\n      authored: DH-S-16\n      credential: none\n      requires: [DH-S-48, DH-S-49]\n"
	authored := []Scenario{
		{ID: "DH-E-API-5", File: "s/a_scenario_test.go", Test: "TestAPI5"},
		{ID: "DH-E-LATER-1", File: "s/l_scenario_test.go", Test: "TestLater"},
	}
	need := func(id string) map[string]string { return map[string]string{RequireEnv: id} }
	x := mustParse(t, index)
	ctx := context.Background()

	plan, err := PreflightAt(ctx, need("DH-E-API-5"), x, authored, nil, S48Stage)
	if err != nil || !slices.Equal(plan.Tests(), []string{"TestAPI5"}) ||
		!slices.Equal(plan.Admitted, []string{"DH-E-API-5 requires DH-S-48, the stage this run accepts: admitted (built through DH-S-47)"}) {
		t.Errorf("PreflightAt(DH-S-48) of API-5 = %v, admitted %q, %v; want it planned and its admission named", plan.Tests(), plan.Admitted, err)
	}
	for _, tc := range []struct {
		name, id, executing, want string
	}{
		{"no executing stage", "DH-E-API-5", "", "DH-E-API-5 requires DH-S-48, not built (built through DH-S-47)"},
		{"another stage's run", "DH-E-API-5", S39Stage, "DH-E-API-5 requires DH-S-48, not built"},
		{"a row of another stage", "DH-E-LATER-1", S48Stage, "DH-E-LATER-1 requires DH-S-48, DH-S-49, not built"},
		{"its own stage admitted, an earlier one not", "DH-E-LATER-1", "DH-S-49", "DH-E-LATER-1 requires DH-S-48, not built (built through DH-S-47)"},
	} {
		plan, err := PreflightAt(ctx, need(tc.id), x, authored, nil, tc.executing)
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(plan.Scenarios) != 0 || len(plan.Admitted) != 0 {
			t.Errorf("%s: PreflightAt = %v, admitted %q, %v; want refused naming %q", tc.name, plan.Tests(), plan.Admitted, err, tc.want)
		}
	}
	early := mustParse(t, strings.Replace(index, "built-through: DH-S-47", "built-through: DH-S-11", 1))
	if plan, err := PreflightAt(ctx, need("DH-E-API-5"), early, authored, nil, S48Stage); err == nil ||
		!strings.Contains(err.Error(), "DH-E-API-5 requires DH-S-21, DH-S-26, not built (built through DH-S-11)") || len(plan.Scenarios) != 0 {
		t.Errorf("PreflightAt(DH-S-48) built through DH-S-11 = %v, %v; want API-5 refused for DH-S-21 and DH-S-26 alone", plan.Tests(), err)
	}
}
