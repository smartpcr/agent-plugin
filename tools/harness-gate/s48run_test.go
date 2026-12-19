package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The acceptance command runs DH-S-48 one impl.md step at a time: --step keeps
// that step's rows, and a step with no row on the lane, or a --scenario of
// another step or lane, is refused before anything starts.
func TestS48AcceptanceCommandSelectsStep(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--stage", "DH-S-48", "--step", "48.15", "--lane", "wsl", "--run", "r1"}, "--step 48.15: no DH-S-48 row runs on lane wsl"},
		{[]string{"--stage", "DH-S-48", "--step", "48.11", "--lane", "win", "--scenario", "DH-E-UISIDE-2,DH-E-UIWORK-1", "--run", "r1"}, "DH-E-UIWORK-1 is step 48.14, not 48.11"},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--scenario", "DH-E-UICONV-7", "--run", "r1"}, "DH-E-UICONV-7 has no wsl half"},
		{[]string{"--stage", "DH-S-48", "--lane", "win", "--scenario", "DH-E-ELECTRONBUILDER-1", "--run", "r1"}, "DH-E-ELECTRONBUILDER-1 is macOS-only: " + acceptance.NotRunMacOS},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--scenario", "DH-E-JOBS-6", "--run", "r1"}, "DH-E-JOBS-6 has no wsl half"},
		{[]string{"--stage", "DH-S-48", "--step", "48.2", "--lane", "wsl", "--scenario", "DH-E-UIKIT-3", "--run", "r1"}, "DH-E-UIKIT-3 is step 48.5, not 48.2"},
	} {
		var stderr bytes.Buffer
		if code := runAcceptance(context.Background(), append([]string{"--root", t.TempDir()}, tc.args...), io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("acceptance %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
	rows, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := selectStep(rows, acceptance.S48Stage, "win", "48.13", false)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if err != nil || !slices.Equal(ids, []string{"DH-E-UISET-6", "DH-E-HOST-6"}) {
		t.Errorf("step 48.13 on win = %q, %v; want UISET-6 and HOST-6", ids, err)
	}
	got, err = selectStep(rows, acceptance.S48Stage, "win", "48.1", false)
	ids = nil
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if err != nil || !slices.Equal(ids, []string{"DH-E-BUNDLE-4", "DH-E-UTIL-3", "DH-E-JOBS-6"}) {
		t.Errorf("step 48.1 on win = %q, %v; want BUNDLE-4, UTIL-3 and JOBS-6", ids, err)
	}
	if h := acceptanceRunners[acceptance.S48Stage].host; h.stageName() != acceptance.S48Stage || h.probe == nil || h.identify == nil || h.run == nil {
		t.Errorf("the DH-S-48 runner is not wired to its stage, probe, identity and scenarios: %+v", h)
	}
}

// The preflight gate of a DH-S-48 run records, once each, what identify keeps of
// the services its ready rows passed (the candidate's version line, the reference
// runner's CPU and governor); a row that failed its preflight is not identified
// and does not run, and the entry gate refuses over a tree without DH-S-48's entry
// evidence before anything is probed.
func TestS48RunnerRecordsCandidateAndReferenceRunner(t *testing.T) {
	rows, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = selectStep(rows, acceptance.S48Stage, "win", "48.15", false)
	if err != nil {
		t.Fatal(err)
	}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S48Stage
	d.probe = func(_ context.Context, s acceptance.Service) error {
		if s == acceptance.RouteClaudeCode.Service() {
			return errors.New("not signed in")
		}
		return nil
	}
	var identified []acceptance.Service
	d.identify = func(ctx context.Context, s acceptance.Service) (string, error) {
		identified = append(identified, s)
		if err := d.probe(ctx, s); err != nil {
			return "", err
		}
		return map[acceptance.Service]string{
			acceptance.ServiceReleaseCandidate: "DSH_BIN=C:/dsh/dsh.exe: dsh 0.9.0-rc.1 (abc1234)",
			acceptance.ServiceReferenceRunner:  `lab-ref-win: cpu "Intel(R) Core(TM) i9-13900K", governor "power scheme High performance"`,
		}[s], nil
	}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)[1:])
	if ExitCode(res) != 1 || len(res) != 2 || res[0].Err != nil {
		t.Fatalf("results %+v, want the preflight gate passed and the scenarios gate failed:\n%s", res, out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-UICONV-7"}) {
		t.Errorf("ran %q, want only DH-E-UICONV-7", f.ran)
	}
	want := []acceptance.Service{acceptance.ServiceWindowsHost, acceptance.RouteClaudeCode.Service(), acceptance.ServiceChromium, acceptance.ServiceReleaseCandidate, acceptance.ServiceReferenceRunner}
	if !slices.Equal(identified, want) {
		t.Errorf("checked %v, want each service once, through identify alone: %v", identified, want)
	}
	for _, w := range []string{
		"preflight: release-candidate: DSH_BIN=C:/dsh/dsh.exe: dsh 0.9.0-rc.1 (abc1234)\n",
		`preflight: reference-runner: lab-ref-win: cpu "Intel(R) Core(TM) i9-13900K", governor "power scheme High performance"` + "\n",
		"row: DH-E-WEBAPP-6: fail (preflight: model-route-claude-code)",
		"DH-S-48 stays open",
	} {
		if strings.Count(out.String(), w) != 1 {
			t.Errorf("record holds %q %d times, want once:\n%s", w, strings.Count(out.String(), w), out.String())
		}
	}

	root := t.TempDir()
	index, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), string(index))
	g := &s32Fake{}
	gd := g.deps()
	gd.stage = acceptance.S48Stage
	res = Run(context.Background(), io.Discard, (&Config{Root: root}).S32Gates("win", acceptance.RouteClaudeCode, rows, gd))
	if ExitCode(res) != 1 || len(res) != 1 || res[0].Name != "entry" {
		t.Errorf("results %+v, want the entry gate alone, failed", res)
	}
	if len(g.probed) != 0 || len(g.ran) != 0 {
		t.Errorf("probed %q, ran %q before the entry admitted the run", g.probed, g.ran)
	}
}

// The identity a DH-S-48 record keeps is the one its preflight check passed on:
// identify is that check, called once per service, so a probe that would fail
// when asked again cannot leave a ready row unidentified. An identify that fails
// fails the rows of that service, named, and none of them runs.
func TestS48IdentityComesFromThePassingCheck(t *testing.T) {
	rows, err := acceptance.SelectS48("win", []string{"DH-E-WEBAPP-6"})
	if err != nil {
		t.Fatal(err)
	}
	asked := map[acceptance.Service]int{}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S48Stage
	d.identify = func(_ context.Context, s acceptance.Service) (string, error) {
		if asked[s]++; asked[s] > 1 {
			return "", errors.New("timed out")
		}
		if s == acceptance.ServiceReferenceRunner {
			return `lab-ref-win: cpu "x", governor "power scheme High performance"`, nil
		}
		return "", nil
	}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)[1:])
	if ExitCode(res) != 0 || len(f.ran) != 1 {
		t.Fatalf("results %+v, ran %q; want the row identified and run:\n%s", res, f.ran, out.String())
	}
	for s, n := range asked {
		if n != 1 {
			t.Errorf("%s checked %d times, want once", s, n)
		}
	}
	if !strings.Contains(out.String(), `preflight: reference-runner: lab-ref-win: cpu "x"`) {
		t.Errorf("record lacks the reference runner's identity:\n%s", out.String())
	}

	g := &s32Fake{}
	gd := g.deps()
	gd.stage = acceptance.S48Stage
	gd.identify = func(_ context.Context, s acceptance.Service) (string, error) {
		if s == acceptance.ServiceReferenceRunner {
			return "", errors.New("`powercfg /getactivescheme`: exited 1")
		}
		return "", nil
	}
	out.Reset()
	res = Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, gd)[1:])
	if ExitCode(res) != 1 || len(res) != 1 || len(g.ran) != 0 || !strings.Contains(out.String(), "reference-runner") || !strings.Contains(out.String(), "powercfg") {
		t.Errorf("results %+v, ran %q; want the preflight gate failed naming the reference runner and nothing run:\n%s", res, g.ran, out.String())
	}
}

// DH-E-API-5 requires DH-S-48, which built-through reaches only once Stage 10.5
// closes it on these rows: behind the entry gate, the DH-S-48 runner admits that
// one requirement, names it in the record and runs the scenario test, while a
// DH-S-39 run of the same row is still refused before any test starts.
func TestS48RunnerAdmitsItsOwnStageRequirement(t *testing.T) {
	requireSelfGate(t)
	if testing.Short() {
		t.Skip("runs go test on a scratch module")
	}
	index := "built-through: DH-S-47\nstages:\n  DH-S-48:\n" +
		"    - id: DH-E-API-5\n      authored: DH-S-16\n      credential: none\n      evidence: no-model\n      requires: [DH-S-21, DH-S-26, DH-S-48]\n"
	c := scenarioRoot(t, index, map[string]string{"api_scenario_test.go": scenarioSrc("DH-E-API-5", "TestAPI5", "")})
	rows, err := acceptance.SelectS48("win", []string{"DH-E-API-5"})
	if err != nil {
		t.Fatal(err)
	}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S48Stage
	d.identify = func(context.Context, acceptance.Service) (string, error) { return "", nil }
	d.run = s32ScenariosFor(acceptance.S48Stage, nil)
	var out bytes.Buffer
	res := Run(context.Background(), &out, c.S32Gates("win", acceptance.RouteClaudeCode, rows, d)[1:])
	o := out.String()
	if ExitCode(res) != 0 {
		t.Fatalf("results %+v, want DH-E-API-5 run and passed:\n%s", res, o)
	}
	for _, w := range []string{
		"scenarios: DH-E-API-5 requires DH-S-48, the stage this run accepts: admitted (built through DH-S-47)",
		"--- PASS: TestAPI5",
	} {
		if !strings.Contains(o, w) {
			t.Errorf("record lacks %q:\n%s", w, o)
		}
	}
	out.Reset()
	if err := s32ScenariosFor(acceptance.S39Stage, nil)(context.Background(), c, &out, acceptance.RouteClaudeCode, []string{"DH-E-API-5"}); err == nil ||
		!strings.Contains(err.Error(), "DH-E-API-5 requires DH-S-48, not built") || strings.Contains(out.String(), "TestAPI5") {
		t.Errorf("a DH-S-39 run of DH-E-API-5 = %v, want refused before any test:\n%s", err, out.String())
	}
}

// The Stage 10.3 rows run by step the same way: a --scenario of another step or
// lane is refused before anything starts, and step 48.1 on wsl keeps only the
// Stage 10.2 row BUNDLE-4 (JOBS-6 and UTIL-3 run on the clean Windows VM alone).
func TestS48AcceptanceCommandSelectsChatRows(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--stage", "DH-S-48", "--lane", "win", "--step", "48.6", "--scenario", "DH-E-VIEW-6", "--run", "r1"}, "DH-E-VIEW-6 is step 48.10, not 48.6"},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--scenario", "DH-E-JOBS-6", "--run", "r1"}, "DH-E-JOBS-6 has no wsl half"},
	} {
		var stderr bytes.Buffer
		if code := runAcceptance(context.Background(), append([]string{"--root", t.TempDir()}, tc.args...), io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("acceptance %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
	rows, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := selectStep(rows, acceptance.S48Stage, "win", "48.6", false)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if err != nil || !slices.Equal(ids, []string{"DH-E-UICHAT-1", "DH-E-LEXICAL-1"}) {
		t.Errorf("step 48.6 on win = %q, %v; want UICHAT-1 and LEXICAL-1", ids, err)
	}
	wsl, err := acceptance.SelectS48("wsl", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err = selectStep(wsl, acceptance.S48Stage, "wsl", "48.1", false)
	ids = nil
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if err != nil || !slices.Equal(ids, []string{"DH-E-BUNDLE-4"}) {
		t.Errorf("step 48.1 on wsl = %q, %v; want BUNDLE-4 alone", ids, err)
	}
}

// A Chromium that is not pinned fails, never skips: step 48.6 on lane win records
// both rows "fail (preflight: chromium)" through acceptance.S48Probe and their
// Safari halves not run, nothing runs, and DH-S-48 stays open.
func TestS48RunnerRecordsPreflightFailure(t *testing.T) {
	all, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := selectStep(all, acceptance.S48Stage, "win", "48.6", false)
	if err != nil {
		t.Fatal(err)
	}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S48Stage
	d.probe = acceptance.S48Probe{S39Probe: acceptance.S39Probe{
		Getenv: func(string) string { return "" },
		Base:   func(context.Context, acceptance.Service) error { return nil },
	}}.Check
	gates := (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)
	var out bytes.Buffer
	res := Run(context.Background(), &out, gates[1:])
	if ExitCode(res) != 1 {
		t.Fatalf("results %+v, want the run failed:\n%s", res, out.String())
	}
	if len(f.ran) != 0 {
		t.Errorf("ran %q with no pinned Chromium", f.ran)
	}
	for _, want := range []string{
		"DH-E-UICHAT-1 (step 48.6, lane win, credential none): preflight windows-host, chromium, release-candidate: fail (preflight: chromium)",
		"DH-E-LEXICAL-1 (step 48.6, lane win, credential none): preflight windows-host, chromium, release-candidate: fail (preflight: chromium)",
		"row: DH-E-LEXICAL-1 [macOS]: " + acceptance.NotRunMacOS,
		"DH-S-48 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}
}

// Step 48.1 on the win lane with the candidate installed but no clean Windows VM:
// BUNDLE-4 runs, UTIL-3 and JOBS-6 record "fail (preflight: clean-vm)" and the run
// fails, so DH-S-48 stays open. Without the candidate no row runs at all. The entry
// gate comes before either.
func TestS48RunnerRecordsCleanVMPreflightFailure(t *testing.T) {
	rows, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err = selectStep(rows, acceptance.S48Stage, "win", "48.1", false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "dsh")
	writeFile(t, bin, "candidate bytes")
	sum, err := acceptance.FileSHA256(bin)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, acceptance.CandidateManifest), acceptance.CandidateRecord{
		Archive: "dsh_0.2.0_windows_amd64.zip", ArchiveSHA256: strings.Repeat("a", 64), Version: "0.2.0", ExeSHA256: sum,
	}.String())
	probe := func(env map[string]string) acceptance.ServiceProbe {
		return acceptance.S48Probe{S39Probe: acceptance.S39Probe{
			Getenv: func(n string) string { return env[n] },
			LookPath: func(n string) (string, error) {
				if n == bin {
					return n, nil
				}
				return "", errors.New("not found")
			},
			Run: func(context.Context, string, ...string) ([]byte, int, error) {
				return []byte("dsh 0.2.0 (abc1234; go1.27.4; windows/amd64)\n"), 0, nil
			},
			Base: func(context.Context, acceptance.Service) error { return nil },
		}}.Check
	}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S48Stage
	d.probe = probe(map[string]string{acceptance.BinEnv: bin, acceptance.ReleaseTagEnv: "v0.2.0"})
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)[1:])
	if ExitCode(res) != 1 || len(res) != 2 || res[0].Err != nil {
		t.Fatalf("results %+v, want the preflight gate passed and the scenarios gate failed:\n%s", res, out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-BUNDLE-4"}) {
		t.Errorf("ran %q, want only DH-E-BUNDLE-4", f.ran)
	}
	for _, want := range []string{
		"DH-E-UTIL-3 (step 48.1, lane win, credential none): preflight windows-host, release-candidate, clean-vm: fail (preflight: clean-vm)",
		"row: DH-E-JOBS-6: fail (preflight: clean-vm)",
		"DH-S-48 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}

	g := &s32Fake{}
	gd := g.deps()
	gd.stage = acceptance.S48Stage
	gd.probe = probe(nil)
	out.Reset()
	res = Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, gd)[1:])
	if ExitCode(res) != 1 || len(res) != 1 || len(g.ran) != 0 || !strings.Contains(out.String(), "DH-E-BUNDLE-4 (step 48.1, lane win, credential none): preflight windows-host, release-candidate: fail (preflight: release-candidate)") {
		t.Errorf("without the candidate: results %+v, ran %q:\n%s", res, g.ran, out.String())
	}

	root := t.TempDir()
	index, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), string(index))
	h := &s32Fake{}
	hd := h.deps()
	hd.stage = acceptance.S48Stage
	res = Run(context.Background(), io.Discard, (&Config{Root: root}).S32Gates("win", acceptance.RouteClaudeCode, rows, hd))
	if ExitCode(res) != 1 || len(res) != 1 || res[0].Name != "entry" || len(h.probed) != 0 || len(h.ran) != 0 {
		t.Errorf("results %+v, probed %q, ran %q; want the entry gate alone, failed, before any probe", res, h.probed, h.ran)
	}
}

// The DH-S-48 record keeps the EV-7 shape with a Scenarios row per Linux and
// Windows half of 48.1..48.5 and a macOS row for ELECTRONBUILDER-1, whatever the
// run's progress: a macOS row reads not run (macos-return-stage), any other row is
// not run with a reason or a pass or fail naming the commit it ran. Its browser
// checklist has every Firefox and Safari row and breaks no rule; the unwalked
// state (every Firefox row open) is the closure package's fixture test.
func TestS48RecordShellRowsAndChecklist(t *testing.T) {
	stage102 := []string{"48.1", "48.2", "48.3", "48.4", "48.5"}
	rel := closure.RecordPath(m4Story, acceptance.S48Stage)
	f, err := os.Open(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rec, err := closure.ParseDocument(rel, f, closure.S48ChecklistHeading)
	if err != nil {
		t.Fatal(err)
	}
	if p := closure.ShapeProblems(rec); len(p) > 0 {
		t.Errorf("record shape:\n%s", strings.Join(p, "\n"))
	}
	var want []string
	for _, s := range acceptance.S48Scenarios {
		if !slices.Contains(stage102, s.Step) {
			continue
		}
		for _, r := range s.Rows() {
			want = append(want, s.ID+" | "+map[string]string{"wsl": "Linux (WSL)", "win": "Windows"}[r.Lane])
		}
		if s.MacOS {
			want = append(want, s.ID+" | macOS")
		}
	}
	var got []string
	for _, r := range rec.Scenarios.Rows {
		if s, ok := acceptance.S48ScenarioOf(r.Get("scenario")); !ok || !slices.Contains(stage102, s.Step) {
			continue
		}
		got = append(got, r.Get("scenario")+" | "+r.Get("variant"))
		if why := s48RowResult(r.Get("variant") == "macOS", r.Get("result"), r.Get("commit")); why != "" {
			t.Errorf("%s [%s]: %s", r.Get("scenario"), r.Get("variant"), why)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("Scenarios rows\n%q\nwant\n%q", got, want)
	}
	problems, open := closure.S48Checklist(rec)
	if len(problems) > 0 {
		t.Errorf("checklist:\n%s", strings.Join(problems, "\n"))
	}
	if len(open) > 16 {
		t.Errorf("open Firefox rows %q, more than the 16 the checklist has", open)
	}
}

var s48Commit = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// s48RowResult is why a Scenarios row's result breaks the record, or "".
func s48RowResult(macOS bool, result, commit string) string {
	switch {
	case macOS != (result == acceptance.NotRunMacOS):
		return "result " + result + ": only a macOS row reads " + acceptance.NotRunMacOS
	case macOS || strings.HasPrefix(result, "not run (") && strings.HasSuffix(result, ")"):
		return ""
	case result != "pass" && result != "passed" && !strings.HasPrefix(result, "fail"):
		return "result " + result + " is not a pass, a fail or not run (<reason>)"
	case !s48Commit.MatchString(commit):
		return "result " + result + " names no commit (" + commit + ")"
	}
	return ""
}

// A recorded run counts only with its commit; the macOS label belongs to macOS.
func TestS48RowResult(t *testing.T) {
	for _, tc := range []struct {
		macOS                bool
		result, commit, want string
	}{
		{false, "not run (entry refused)", "", ""},
		{false, "pass", "a1b2c3d", ""},
		{false, "fail (preflight: clean-vm)", "a1b2c3d", ""},
		{true, acceptance.NotRunMacOS, "", ""},
		{false, "pass", "", "names no commit"},
		{false, acceptance.NotRunMacOS, "", "only a macOS row"},
		{true, "pass", "a1b2c3d", "only a macOS row"},
		{false, "manual", "a1b2c3d", "is not a pass"},
	} {
		if got := s48RowResult(tc.macOS, tc.result, tc.commit); tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%v %q %q = %q, want %q", tc.macOS, tc.result, tc.commit, got, tc.want)
		}
	}
}

// The DH-S-48 record keeps the EV-7 shape and has a Scenarios row for every half
// of every Stage 10.3 row: a Linux (WSL) and a Windows row per gate half, and a
// Safari row, pre-filled with the excluded label, per Safari half. While the
// entry is refused none reads passed.
func TestS48RecordHasChatRunnerRows(t *testing.T) {
	rec, err := closure.ReadRecord(filepath.Join("..", ".."), m4Story, acceptance.S48Stage)
	if err != nil {
		t.Fatal(err)
	}
	if p := closure.ShapeProblems(rec); len(p) > 0 {
		t.Errorf("record shape:\n%s", strings.Join(p, "\n"))
	}
	got := map[string]string{}
	for _, r := range rec.Scenarios.Rows {
		key := r.Get("scenario") + " | " + r.Get("variant")
		if _, dup := got[key]; dup {
			t.Errorf("%s is recorded twice", key)
		}
		got[key] = r.Get("result")
	}
	chat := []string{"48.1", "48.6", "48.7", "48.8", "48.9", "48.10"}
	for _, s := range acceptance.S48Scenarios {
		if !slices.Contains(chat, s.Step) || s.Step == "48.1" && s.ID != "DH-E-JOBS-6" {
			continue
		}
		var halves []string
		for _, r := range s.Rows() {
			halves = append(halves, map[string]string{"wsl": "Linux (WSL)", "win": "Windows"}[r.Lane])
		}
		if s.MacOS {
			halves = append(halves, "Safari")
		}
		for _, h := range halves {
			res, ok := got[s.ID+" | "+h]
			switch {
			case !ok:
				t.Errorf("%s | %s has no Scenarios row", s.ID, h)
			case (h == "Safari") != (res == acceptance.NotRunMacOS) || res == "passed":
				t.Errorf("%s | %s: result %q", s.ID, h, res)
			}
		}
	}
}
