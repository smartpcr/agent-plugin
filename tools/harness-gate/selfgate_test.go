package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// requireSelfGate skips t unless SelfGateEnv is 1, as it is under the self gate's
// go test: the module's slowest tests run on both lanes and in CI through the gate,
// and a plain go test of the module stays within Forge's 30-minute limit (P-41).
func requireSelfGate(t *testing.T) {
	t.Helper()
	if os.Getenv(SelfGateEnv) != "1" {
		t.Skipf("slow gate test: runs only under the self gate (%s=1)", SelfGateEnv)
	}
}

// TestSelfGateSetsItsVariableForItsGoTestOnly: with every child command recorded by
// an injected runner, the self gate's go test carries SelfGateEnv=1 and no other
// gate step does; a budget child's environment holds no DSH_ variable (P-41 (1)).
func TestSelfGateSetsItsVariableForItsGoTestOnly(t *testing.T) {
	type call struct {
		dir  string
		env  []string
		args []string
	}
	var (
		mu    sync.Mutex
		calls []call
	)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.mod":                  "module example.com/seed\n\ngo 1.27.4\n",
		"p.go":                    "// Package p is seeded for the gate list.\npackage p\n",
		SelfModule + "/go.mod":    "module example.com/selfseed\n\ngo 1.27.4\n",
		SelfModule + "/s.go":      "// Package s is seeded for the self gate.\npackage s\n",
		SelfModule + "/s_test.go": "package s\n",
	})
	cfg := &Config{
		Root:          root,
		Modules:       []string{root},
		Go:            "go",
		Environ:       []string{"PATH=" + os.Getenv("PATH")},
		RacePreflight: func(context.Context, *Config) error { return nil },
		Runner: func(_ context.Context, dir string, env []string, name string, args ...string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, call{dir: dir, env: slices.Clone(env), args: append([]string{name}, args...)})
			return "", nil
		},
	}
	for _, g := range Gates(cfg) {
		_ = g.Run(context.Background(), &bytes.Buffer{})
	}

	selfDir := filepath.Join(root, filepath.FromSlash(SelfModule))
	isSelfTest := func(c call) bool {
		return c.dir == selfDir && len(c.args) > 1 && c.args[1] == "test" && slices.Contains(c.args, selfSkip)
	}
	selfTests := 0
	for _, c := range calls {
		has := slices.Contains(c.env, SelfGateEnv+"=1")
		if isSelfTest(c) {
			selfTests++
			if !has {
				t.Errorf("self gate go test env has no %s=1: %v", SelfGateEnv, c.env)
			}
			continue
		}
		if slices.ContainsFunc(c.env, func(kv string) bool { return envKey(kv) == envKey(SelfGateEnv+"=") }) {
			t.Errorf("step %q in %s carries %s: %v", strings.Join(c.args, " "), c.dir, SelfGateEnv, c.env)
		}
	}
	if selfTests != 1 {
		t.Fatalf("recorded %d self gate go test steps among %d commands, want 1", selfTests, len(calls))
	}
	if len(calls) < 2 {
		t.Errorf("recorded %d commands, want the other gates' steps too", len(calls))
	}

	budget := BudgetEnv(cfg.env(SelfGateEnv + "=1"))
	if i := slices.IndexFunc(budget, func(kv string) bool { return strings.HasPrefix(envKey(kv), envKey("DSH_=")) }); i >= 0 {
		t.Errorf("BudgetEnv kept %q", budget[i])
	}
}

// TestRequireSelfGateSkipsOutsideTheSelfGate: a guarded test is skipped unless
// SelfGateEnv is 1, and runs when it is.
func TestRequireSelfGateSkipsOutsideTheSelfGate(t *testing.T) {
	for _, tc := range []struct {
		value string
		run   bool
	}{{"", false}, {"0", false}, {"1", true}} {
		t.Setenv(SelfGateEnv, tc.value)
		ran := false
		t.Run("value="+tc.value, func(t *testing.T) {
			requireSelfGate(t)
			ran = true
		})
		if ran != tc.run {
			t.Errorf("%s=%q: guarded test ran = %v, want %v", SelfGateEnv, tc.value, ran, tc.run)
		}
	}
}
