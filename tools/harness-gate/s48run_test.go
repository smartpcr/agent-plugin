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

// The acceptance command takes --stage DH-S-48 --step 48.<n>: a macOS-only row, a
// row with no half on the lane and a --scenario of another step are refused before
// anything starts.
func TestS48AcceptanceCommandSelectsRows(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--lane", "win", "--scenario", "DH-E-ELECTRONBUILDER-1"}, "DH-E-ELECTRONBUILDER-1 is macOS-only: " + acceptance.NotRunMacOS},
		{[]string{"--lane", "wsl", "--scenario", "DH-E-JOBS-6"}, "DH-E-JOBS-6 has no wsl half"},
		{[]string{"--lane", "wsl", "--step", "48.2", "--scenario", "DH-E-UIKIT-3"}, "DH-E-UIKIT-3 is a row of step 48.5, not 48.2"},
		{[]string{"--lane", "wsl", "--step", "48.6"}, "--step 48.6 has no row on lane wsl"},
	} {
		args := append([]string{"--root", t.TempDir(), "--stage", "DH-S-48", "--run", "r1"}, tc.args...)
		var stderr bytes.Buffer
		if code := runAcceptance(context.Background(), args, io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("acceptance %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
	if h := acceptanceRunners[acceptance.S48Stage].host; h.stageName() != acceptance.S48Stage || h.probe == nil || h.run == nil {
		t.Errorf("the DH-S-48 runner is not wired to its stage, probe and scenarios: %+v", h)
	}
}

// Step 48.1 on the win lane with the candidate installed but no clean Windows VM:
// BUNDLE-4 runs, UTIL-3 and JOBS-6 record "fail (preflight: clean-vm)" and the run
// fails, so DH-S-48 stays open. Without the candidate no row runs at all. The entry
// gate comes before either.
func TestS48RunnerRecordsPreflightFailure(t *testing.T) {
	rows, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err = acceptance.RowsOfStep(rows, "win", "48.1", nil); err != nil {
		t.Fatal(err)
	}
	probe := func(env map[string]string) acceptance.ServiceProbe {
		return acceptance.S48Probe{S39Probe: acceptance.S39Probe{
			Getenv: func(n string) string { return env[n] },
			LookPath: func(n string) (string, error) {
				if n == "/rc/dsh" {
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
	d.probe = probe(map[string]string{acceptance.CandidateBinEnv: "/rc/dsh", acceptance.ReleaseTagEnv: "v0.2.0"})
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
		for _, r := range s.Rows() {
			want = append(want, s.ID+" | "+map[string]string{"wsl": "Linux (WSL)", "win": "Windows"}[r.Lane])
		}
		if s.MacOS {
			want = append(want, s.ID+" | macOS")
		}
	}
	var got []string
	for _, r := range rec.Scenarios.Rows {
		if _, ok := acceptance.S48ScenarioOf(r.Get("scenario")); !ok {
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

// The DH-S-48 runner admits BUNDLE-4, whose entry requires DH-S-48 itself, and
// runs it before the stage closes; the same scenario through DH-S-39's runner is
// refused with nothing started.
func TestS48RunsItsOwnStageScenarios(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test on a scratch module")
	}
	index := "built-through: DH-S-47\nstages:\n  DH-S-48:\n    - id: DH-E-BUNDLE-4\n      authored: DH-S-16\n      credential: none\n      requires: [DH-S-16, DH-S-48]\n"
	c := scenarioRoot(t, index, map[string]string{"bundle_scenario_test.go": scenarioSrc("DH-E-BUNDLE-4", "TestBundle", "")})
	run := func(stage string) (string, error) {
		var out bytes.Buffer
		err := s32ScenariosFor(stage, nil)(context.Background(), c, &out, acceptance.RouteClaudeCode, []string{"DH-E-BUNDLE-4"})
		return out.String(), err
	}
	if out, err := run(acceptance.S48Stage); err != nil || !strings.Contains(out, "--- PASS: TestBundle ") {
		t.Errorf("the DH-S-48 run: %v\n%s", err, out)
	}
	if out, err := run(acceptance.S39Stage); err == nil || !strings.Contains(err.Error(), "requires DH-S-48, not built (built through DH-S-47)") || strings.Contains(out, "--- PASS") {
		t.Errorf("the DH-S-39 run: %v\n%s", err, out)
	}
}
