package main

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// The acceptance command takes --stage DH-S-48 and --step: a row of another step
// or lane, and a --step of another stage, are refused before anything starts.
func TestS48AcceptanceCommandSelectsRows(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--stage", "DH-S-48", "--lane", "win", "--step", "48.6", "--scenario", "DH-E-VIEW-6", "--run", "r1"}, "DH-E-VIEW-6 is a row of step 48.10"},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--scenario", "DH-E-JOBS-6", "--run", "r1"}, "DH-E-JOBS-6 has no wsl half"},
		{[]string{"--stage", "DH-S-48", "--lane", "wsl", "--step", "48.1", "--run", "r1"}, "step 48.1 has no selected row on this lane"},
		{[]string{"--stage", "DH-S-39", "--lane", "wsl", "--step", "48.6", "--run", "r1"}, "only a DH-S-48 run is run by step"},
	} {
		var stderr bytes.Buffer
		if code := runAcceptance(context.Background(), append([]string{"--root", t.TempDir()}, tc.args...), io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("acceptance %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
	if h := acceptanceRunners[acceptance.S48Stage].host; h.stageName() != acceptance.S48Stage || h.probe == nil || h.run == nil {
		t.Errorf("the DH-S-48 runner is not wired to its stage, probe and scenarios: %+v", h)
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
	rows, err := acceptance.SelectStep(all, "48.6", nil)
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
		"DH-E-UICHAT-1 (step 48.6, lane win, credential none): preflight windows-host, chromium: fail (preflight: chromium)",
		"DH-E-LEXICAL-1 (step 48.6, lane win, credential none): preflight windows-host, chromium: fail (preflight: chromium)",
		"row: DH-E-LEXICAL-1 [macOS]: " + acceptance.NotRunMacOS,
		"DH-S-48 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}

	// With the browser pinned the same step runs both rows, and only them.
	g := &s32Fake{}
	gd := g.deps()
	gd.stage = acceptance.S48Stage
	gd.probe = acceptance.S48Probe{S39Probe: acceptance.S39Probe{
		Getenv: func(k string) string {
			if k == acceptance.BrowserEnv {
				return `C:\cft\chrome.exe`
			}
			return ""
		},
		Base: func(context.Context, acceptance.Service) error { return nil },
	}}.Check
	out.Reset()
	res = Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, gd)[1:])
	if len(g.ran) != 1 || !slices.Equal(g.ran[0], []string{"DH-E-UICHAT-1", "DH-E-LEXICAL-1"}) {
		t.Errorf("ran %q, want the 48.6 rows; results %+v:\n%s", g.ran, res, out.String())
	}
}

// The DH-S-48 record keeps the EV-7 shape and has a Scenarios row for every half
// of every row the runner knows: a Linux (WSL) and a Windows row per gate half,
// and a Safari row, pre-filled with the excluded label, per Safari half. Rows of
// other stages may sit beside them; while the entry is refused none reads passed.
func TestS48RecordHasRunnerRows(t *testing.T) {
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
	for _, s := range acceptance.S48Scenarios() {
		var halves []string
		for _, r := range s.Rows() {
			halves = append(halves, map[string]string{"wsl": "Linux (WSL)", "win": "Windows"}[r.Lane])
		}
		if s.Safari {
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
