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
	d.identify = func(_ context.Context, s acceptance.Service) string {
		identified = append(identified, s)
		return map[acceptance.Service]string{
			acceptance.ServiceReleaseCandidate: "DSH_BIN=C:/dsh/dsh.exe: dsh 0.9.0-rc.1 (abc1234)",
			acceptance.ServiceReferenceRunner:  `lab-ref-win: cpu "Intel(R) Core(TM) i9-13900K", governor "power scheme High performance"`,
		}[s]
	}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)[1:])
	if ExitCode(res) != 1 || len(res) != 2 || res[0].Err != nil {
		t.Fatalf("results %+v, want the preflight gate passed and the scenarios gate failed:\n%s", res, out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-UICONV-7"}) {
		t.Errorf("ran %q, want only DH-E-UICONV-7", f.ran)
	}
	want := []acceptance.Service{acceptance.ServiceWindowsHost, acceptance.ServiceChromium, acceptance.ServiceReleaseCandidate, acceptance.ServiceReferenceRunner}
	if !slices.Equal(identified, want) {
		t.Errorf("identified %v, want each service of the ready row once: %v", identified, want)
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
