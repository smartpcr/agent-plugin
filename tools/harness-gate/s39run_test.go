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

// The acceptance command takes --stage DH-S-39: a macOS-only row is refused before
// anything starts, and a stage it has no runner for is a usage error.
func TestS39AcceptanceCommandSelectsRows(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--stage", "DH-S-39", "--lane", "wsl", "--scenario", "DH-E-EXEC-5", "--run", "r1"}, "DH-E-EXEC-5 is macOS-only: " + acceptance.NotRunMacOS},
		{[]string{"--stage", "DH-S-39", "--lane", "wsl", "--scenario", "DH-E-LLM-4", "--run", "r1"}, "DH-E-LLM-4 is not a DH-S-39 scenario"},
		{[]string{"--stage", "DH-S-40", "--lane", "wsl", "--run", "r1"}, "runs harness:DSH-M4 DH-S-32 or DH-S-39 only"},
	} {
		var stderr bytes.Buffer
		if code := runAcceptance(context.Background(), append([]string{"--root", t.TempDir()}, tc.args...), io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("acceptance %q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
	if h := acceptanceRunners[acceptance.S39Stage].host; h.stageName() != acceptance.S39Stage || h.probe == nil || h.run == nil {
		t.Errorf("the DH-S-39 runner is not wired to its stage, probe and scenarios: %+v", h)
	}
}

// Missing program fails, never skips, through the runner: on a lane without
// soffice the DH-S-39 preflight gate records DH-E-MEDIA-1 as
// "fail (preflight: libreoffice)" through acceptance.S39Probe, only the row that
// passed runs, and the run fails so DH-S-39 stays open.
func TestS39RunnerRecordsPreflightFailure(t *testing.T) {
	rows, err := acceptance.SelectS39("wsl", []string{"DH-E-SANDBOX-2", "DH-E-MEDIA-1"})
	if err != nil {
		t.Fatal(err)
	}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S39Stage
	d.probe = acceptance.S39Probe{
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Base:     func(context.Context, acceptance.Service) error { return nil },
	}.Check
	gates := (&Config{Root: t.TempDir()}).S32Gates("wsl", acceptance.RouteClaudeCode, rows, d)
	var out bytes.Buffer
	res := Run(context.Background(), &out, gates[1:])
	if ExitCode(res) != 1 || len(res) != 2 || res[0].Err != nil {
		t.Fatalf("results %+v, want the preflight gate passed and the scenarios gate failed:\n%s", res, out.String())
	}
	if len(f.ran) != 1 || !slices.Equal(f.ran[0], []string{"DH-E-SANDBOX-2"}) {
		t.Errorf("ran %q, want only DH-E-SANDBOX-2", f.ran)
	}
	for _, want := range []string{"DH-E-MEDIA-1 (step 39.18", "row: DH-E-MEDIA-1: fail (preflight: libreoffice)", "DH-S-39 stays open"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}

	// The entry gate comes first: over a tree that holds no DH-S-39 entry
	// evidence it refuses, and nothing is probed or run.
	root := t.TempDir()
	index, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, filepath.FromSlash(acceptance.IndexPath)), string(index))
	g := &s32Fake{}
	gd := g.deps()
	gd.stage = acceptance.S39Stage
	res = Run(context.Background(), io.Discard, (&Config{Root: root}).S32Gates("wsl", acceptance.RouteClaudeCode, rows, gd))
	if ExitCode(res) != 1 || len(res) != 1 || res[0].Name != "entry" {
		t.Errorf("results %+v, want the entry gate alone, failed", res)
	}
	if len(g.probed) != 0 || len(g.ran) != 0 {
		t.Errorf("probed %q, ran %q before the entry admitted the run", g.probed, g.ran)
	}
}

// The DH-S-39 record has the EV-7 shape and one Scenarios row per Linux and
// Windows half of acceptance.S39Scenarios plus one per macOS row, each macOS row
// pre-filled with the excluded label; while the stage is open no row reads passed.
func TestS39RecordShapeAndRows(t *testing.T) {
	rec, err := closure.ReadRecord(filepath.Join("..", ".."), m4Story, acceptance.S39Stage)
	if err != nil {
		t.Fatal(err)
	}
	if p := closure.ShapeProblems(rec); len(p) > 0 {
		t.Errorf("record shape:\n%s", strings.Join(p, "\n"))
	}
	var want []string
	for _, s := range acceptance.S39Scenarios {
		for _, r := range s.Rows() {
			want = append(want, s.ID+" | "+map[string]string{"wsl": "Linux (WSL)", "win": "Windows"}[r.Lane])
		}
		if s.MacOS {
			want = append(want, s.ID+" | macOS")
		}
	}
	var got []string
	for _, r := range rec.Scenarios.Rows {
		got = append(got, r.Get("scenario")+" | "+r.Get("variant"))
		macOS := r.Get("variant") == "macOS"
		if res := r.Get("result"); macOS != (res == acceptance.NotRunMacOS) || res == "passed" {
			t.Errorf("%s [%s]: result %q", r.Get("scenario"), r.Get("variant"), res)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("Scenarios rows\n%q\nwant\n%q", got, want)
	}
}
