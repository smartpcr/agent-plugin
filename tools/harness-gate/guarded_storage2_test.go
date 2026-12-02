package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
)

// The guarded inputs gate fails closed for DH-E-STORAGE-2 on the replay
// diagnostic's inputs, before any scenario starts, naming the contract; on the
// committed guarded inputs (the signed-in route) it raises no replay refusal.
func TestGuardedStorage2RefusesReplayInputs(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	storage2 := acceptance.Scenario{ID: "DH-E-STORAGE-2", Test: "TestImageSurvivesCrashRestartAndCollection", File: "src/harness/internal/testkit/scenarios/storage_image_scenario_test.go"}
	for _, tc := range []struct {
		file    string
		refused bool
	}{{"diagnostic-dh-e-storage-2.env", true}, {"guarded-dh-s-23.env", false}} {
		t.Run(tc.file, func(t *testing.T) {
			f, err := inputs.Load(filepath.Join(root, "tools", "harness-gate", "inputs", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			env := []string{"PATH=" + t.TempDir()}
			for _, e := range f.Entries {
				env = append(env, e.Name+"="+e.Value)
			}
			g := &guardedRun{scratch: t.TempDir(), plan: acceptance.Plan{Scenarios: []acceptance.Scenario{storage2}},
				probe: func(context.Context, acceptance.Credential) (acceptance.SignInStatus, error) {
					return acceptance.SignInStatus{SignedIn: true, Command: "claude auth status", Detail: "signed in"}, nil
				}}
			err = g.inputs(context.Background(), &Config{Root: root, Environ: env}, &bytes.Buffer{})
			refused := err != nil && strings.Contains(err.Error(), "no replay row counts")
			if refused != tc.refused {
				t.Fatalf("%s: replay refusal %v, want %v: %v", tc.file, refused, tc.refused, err)
			}
			if !tc.refused && err != nil {
				t.Fatalf("the committed guarded inputs fail the inputs gate: %v", err)
			}
		})
	}
}
