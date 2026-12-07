package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// A Stage 10.3 row runs only the release candidate, through the same
// release-candidate preflight as Stage 10.4: a DSH_BIN that rc-preflight did not
// install (no dsh-rc.manifest beside it, such as a development build) fails every
// row "fail (preflight: release-candidate)" and no scenario starts.
func TestS48ChatRowsRunOnlyTheReleaseCandidate(t *testing.T) {
	all, err := acceptance.SelectS48("win", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := selectStep(all, acceptance.S48Stage, "win", "48.6", false)
	if err != nil {
		t.Fatal(err)
	}
	devBin := filepath.Join(t.TempDir(), "dsh")
	writeFile(t, devBin, "dsh built from a working tree")
	candidate := acceptance.S48Probe{S39Probe: acceptance.S39Probe{
		Getenv: func(k string) string {
			return map[string]string{acceptance.BinEnv: devBin, acceptance.ReleaseTagEnv: "v1.2.3"}[k]
		},
		LookPath: func(p string) (string, error) { return p, nil },
	}}
	f := &s32Fake{}
	d := f.deps()
	d.stage = acceptance.S48Stage
	d.probe = func(ctx context.Context, s acceptance.Service) error {
		if s == acceptance.ServiceReleaseCandidate {
			return candidate.Check(ctx, s)
		}
		return nil
	}
	var out bytes.Buffer
	res := Run(context.Background(), &out, (&Config{Root: t.TempDir()}).S32Gates("win", acceptance.RouteClaudeCode, rows, d)[1:])
	if ExitCode(res) != 1 {
		t.Fatalf("results %+v, want the run failed:\n%s", res, out.String())
	}
	if len(f.ran) != 0 {
		t.Errorf("ran %q on a DSH_BIN that is not the release candidate", f.ran)
	}
	for _, want := range []string{
		"DH-E-UICHAT-1 (step 48.6, lane win, credential none): preflight windows-host, chromium, release-candidate: fail (preflight: release-candidate)",
		"DH-E-LEXICAL-1 (step 48.6, lane win, credential none): preflight windows-host, chromium, release-candidate: fail (preflight: release-candidate)",
		"has no install manifest of rc-preflight",
		"DH-S-48 stays open",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("record lacks %q:\n%s", want, out.String())
		}
	}
}
