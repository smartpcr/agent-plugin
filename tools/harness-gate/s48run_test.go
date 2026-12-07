package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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
		{[]string{"--stage", "DH-S-48", "--step", "48.3", "--lane", "win", "--run", "r1"}, "--step 48.3: no DH-S-48 row runs on lane win"},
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
// lane, and a step with no row on the lane, are refused before anything starts.
func TestS48AcceptanceCommandSelectsChatRows(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--stage", "DH-S-48", "--lane", "win", "--step", "48.6", "--scenario", "DH-E-VIEW-6", "--run", "r1"}, "DH-E-VIEW-6 is step 48.10, not 48.6"},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--scenario", "DH-E-JOBS-6", "--run", "r1"}, "DH-E-JOBS-6 has no wsl half"},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--step", "48.1", "--run", "r1"}, "--step 48.1: no DH-S-48 row runs on lane wsl"},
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
		if !slices.Contains(chat, s.Step) {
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
