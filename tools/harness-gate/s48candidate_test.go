package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// A Stage 10.3 row runs only the installed release candidate, checked by its
// release-candidate preflight as a Stage 10.4 row is: with Chromium pinned but no
// DSH_BIN, step 48.6 on lane win records both rows "fail (preflight:
// release-candidate)", runs nothing, and DH-S-48 stays open.
func TestS48ChatRowsPreflightTheReleaseCandidate(t *testing.T) {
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
		Getenv: func(k string) string {
			if k == acceptance.BrowserEnv {
				return "chrome-for-testing"
			}
			return ""
		},
		Base: func(context.Context, acceptance.Service) error { return nil },
	}}.Check
	gates := (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)
	var out bytes.Buffer
	res := Run(context.Background(), &out, gates[1:])
	if ExitCode(res) != 1 {
		t.Fatalf("results %+v, want the run failed:\n%s", res, out.String())
	}
	if len(f.ran) != 0 {
		t.Errorf("ran %q with no release candidate", f.ran)
	}
	for _, want := range []string{
		"DH-E-UICHAT-1 (step 48.6, lane win, credential none): preflight windows-host, chromium, release-candidate: fail (preflight: release-candidate)",
		"DH-E-LEXICAL-1 (step 48.6, lane win, credential none): preflight windows-host, chromium, release-candidate: fail (preflight: release-candidate)",
		acceptance.BinEnv + " is not set",
		"DH-S-48 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}
}
