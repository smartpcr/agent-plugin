package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// gateBinary is harness-gate built once for the end-to-end tests (TC-01b): the vet
// gate runs the binary itself as "go vet -vettool", so the tests run a real build.
var (
	gateOnce sync.Once
	gateBin  string
	gateErr  error
	gateDir  string
)

// TestMain runs the tests, or is harness-gate lanerun when the binary's first
// argument says so: lanediag starts its own executable that way for a diagnosis,
// and in a test that executable is this binary.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "lanerun" {
		laneBuildInfo = laneTestBuild(laneTestRevision, "false")
		os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
	}
	code := m.Run()
	if gateDir != "" {
		os.RemoveAll(gateDir)
	}
	if diagPoolRoot != "" {
		os.RemoveAll(diagPoolRoot)
	}
	os.Exit(code)
}

func buildGate(t *testing.T) string {
	t.Helper()
	gateOnce.Do(func() {
		gateDir, gateErr = os.MkdirTemp("", "harness-gate-bin-")
		if gateErr != nil {
			return
		}
		gateBin = filepath.Join(gateDir, "harness-gate")
		if runtime.GOOS == "windows" {
			gateBin += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", gateBin, ".")
		cmd.Env = setEnv(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			gateErr = errors.New(string(out))
		}
	})
	if gateErr != nil {
		t.Fatalf("build harness-gate: %v", gateErr)
	}
	return gateBin
}

// scratch copies testdata/<name> into a fresh t.TempDir() and returns its path.
func scratch(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", name)
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", name, err)
	}
	return dst
}

// runGate runs the built harness-gate against root and returns its stdout and exit
// code.
func runGate(t *testing.T, root string) (string, int) {
	t.Helper()
	cmd := exec.Command(buildGate(t), "--root", root)
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), 0
	case errors.As(err, &exit):
		return stdout.String(), exit.ExitCode()
	default:
		t.Fatalf("run harness-gate: %v\n%s", err, stderr.String())
		return "", 0
	}
}

// assertStoppedAt checks that the run named gate as the failure, exited non-zero and
// started no later gate.
func assertStoppedAt(t *testing.T, out string, code int, gate string) {
	t.Helper()
	if code == 0 {
		t.Errorf("exit code = 0, want non-zero\n%s", out)
	}
	if !strings.Contains(out, "harness-gate: FAILED at gate "+gate+"\n") {
		t.Errorf("output does not name gate %q as failed:\n%s", gate, out)
	}
	var names []string
	for _, g := range Gates(&Config{}) {
		names = append(names, g.Name)
	}
	for _, later := range names[slices.Index(names, gate)+1:] {
		if strings.Contains(out, " "+later+" -- ") {
			t.Errorf("gate %q started after %q failed:\n%s", later, gate, out)
		}
	}
}

// TestSeededViolationFailsNamedGate seeds one violation per gate and checks the run
// stops non-zero at the gate that names it: a data race fails the race-enabled unit
// command, and a package at 40% fails the coverage floor.
//
//dsh:test DH-T-TOOLCHAIN-2, DH-T-TOOLCHAIN-7
func TestSeededViolationFailsNamedGate(t *testing.T) {
	requireSelfGate(t)
	tests := []struct {
		module, gate, detail string
	}{
		{"race-seeded", "test", "data race detected"},
		{"budget-race", "test", "failing tests: TestBudgetRacy; data race detected"},
		{"unformatted-file", "gofmt", "add.go"},
		{"coverage-40pct", "coverage", "example.com/cov40/p: 40% < 85%"},
		{"untidy-module", "modules", "-require golang.org/x/mod v0.43.0"},
	}
	for _, tt := range tests {
		t.Run(tt.module, func(t *testing.T) {
			out, code := runGate(t, scratch(t, tt.module))
			assertStoppedAt(t, out, code, tt.gate)
			if !strings.Contains(out, tt.detail) {
				t.Errorf("output lacks %q:\n%s", tt.detail, out)
			}
		})
	}
}

// TestCoverageMergesChildProcesses runs the coverage gate on a package whose
// statements are split between the test process, a re-executed test binary and a
// separately built -cover helper binary. Only with both children's GOCOVERDIR
// profiles merged by go tool covdata does p reach the floor; dropping either child
// leaves p at 70%.
//
//dsh:test DH-T-TOOLCHAIN-7
func TestCoverageMergesChildProcesses(t *testing.T) {
	requireSelfGate(t)
	tests := []struct {
		name, env, fail string
	}{
		{"both children", "", ""},
		{"no re-executed child", "COVCHILD_NO_REEXEC=1", "example.com/covchild/p: 70% < 85%"},
		{"no helper binary", "COVCHILD_NO_HELPER=1", "example.com/covchild/p: 70% < 85%"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newTestConfig(t, scratch(t, "coverage-child"))
			if tt.env != "" {
				cfg.Environ = setEnv(cfg.Environ, tt.env)
			}
			var out bytes.Buffer
			err := cfg.coverageGate(context.Background(), &out)
			switch {
			case tt.fail == "" && err != nil:
				t.Fatalf("coverage gate: %v\n%s", err, out.String())
			case tt.fail == "" && !strings.Contains(out.String(), "coverage: example.com/covchild/p 100%"):
				t.Errorf("p is not at 100%%:\n%s", out.String())
			case tt.fail != "" && (err == nil || !strings.Contains(err.Error(), tt.fail)):
				t.Errorf("coverage gate = %v, want %q\n%s", err, tt.fail, out.String())
			}
			if !strings.Contains(out.String(), "go tool covdata textfmt") {
				t.Errorf("profiles were not merged with go tool covdata:\n%s", out.String())
			}
		})
	}
}

// TestCoverageBinaryIsBounded runs the coverage gate on a test that never returns:
// the binary's -test.timeout fails the gate and names the test instead of hanging.
func TestCoverageBinaryIsBounded(t *testing.T) {
	requireSelfGate(t)
	cfg := newTestConfig(t, scratch(t, "coverage-blocked"))
	cfg.TestTimeout = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var out bytes.Buffer
	err := cfg.coverageGate(ctx, &out)
	if err == nil {
		t.Fatalf("coverage gate passed a blocked test:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "test timed out: TestBlocked") {
		t.Errorf("error = %v, want it to name the timed-out TestBlocked\n%s", err, out.String())
	}
	if ctx.Err() != nil {
		t.Errorf("gate returned only after the outer deadline: %v", ctx.Err())
	}
}

// TestNoExemptionFileIsHonoured writes every plausible baseline, suppression and
// exemption file listing p next to the under-floor module; the gate still fails p
// (QG-2; DH-T-TOOLCHAIN-8).
func TestNoExemptionFileIsHonoured(t *testing.T) {
	requireSelfGate(t)
	root := scratch(t, "coverage-40pct")
	exempt := "example.com/cov40/p\np\n"
	for _, name := range []string{
		".coverignore", "coverage-exempt.txt", "coverage.exemptions", ".harness-gate-baseline",
		"harness-gate.baseline", "baseline.json", ".nocover", "p/.coverignore", "p/.nocover",
	} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(exempt), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, code := runGate(t, root)
	assertStoppedAt(t, out, code, "coverage")
	if !strings.Contains(out, "example.com/cov40/p:") {
		t.Errorf("output does not name p:\n%s", out)
	}
}

func TestOwnAnalyzersRunInVetGate(t *testing.T) {
	requireSelfGate(t)
	root := t.TempDir()
	files := map[string]string{
		"go.mod":    "module example.com/vetseeded\n\ngo 1.27.5\n",
		"x.go":      "// Package x is seeded for the vet gate.\npackage x\n",
		"x_test.go": "package x\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestX(t *testing.T) {\n\ttime.Sleep(1)\n}\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, code := runGate(t, root)
	assertStoppedAt(t, out, code, "vet")
	if !strings.Contains(out, "time.Sleep in a test file") {
		t.Errorf("output lacks the nosleep diagnostic:\n%s", out)
	}
}

// gateNamed is the gate called name of cfg's gate list.
func gateNamed(t *testing.T, cfg *Config, name string) Gate {
	t.Helper()
	for _, g := range Gates(cfg) {
		if g.Name == name {
			return g
		}
	}
	t.Fatalf("no gate %q", name)
	return Gate{}
}

func newTestConfig(t *testing.T, root string) *Config {
	t.Helper()
	cfg, err := NewConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestLayerTaggedTestsAreExcludedFromDefaultGate: replay- and scenario-tagged tests
// that always fail leave the test and coverage gates passing, even when GOFLAGS asks
// for the tags; built with -tags scenario (or replay) they fail (DH-ADR-TOOLCHAIN-4;
// DH-T-TOOLCHAIN-4).
func TestLayerTaggedTestsAreExcludedFromDefaultGate(t *testing.T) {
	requireSelfGate(t)
	root := scratch(t, "layer-tagged")
	for _, goflags := range []string{"", "-tags=" + strings.Join(LayerTags, ",")} {
		t.Run("GOFLAGS="+goflags, func(t *testing.T) {
			cfg := newTestConfig(t, root)
			cfg.Environ = setEnv(cfg.Environ, "GOFLAGS="+goflags)
			for _, gate := range []Gate{gateNamed(t, cfg, "test"), gateNamed(t, cfg, "coverage")} {
				var out bytes.Buffer
				if err := gate.Run(context.Background(), &out); err != nil {
					t.Errorf("%s gate: %v\n%s", gate.Name, err, out.String())
				}
				if strings.Contains(out.String(), "AlwaysFails") {
					t.Errorf("%s gate ran a layer test:\n%s", gate.Name, out.String())
				}
			}
		})
	}
	for tag, test := range map[string]string{"scenario": "TestScenarioAlwaysFails", "replay": "TestReplayAlwaysFails"} {
		cfg := newTestConfig(t, root)
		err := cfg.goStep(context.Background(), &bytes.Buffer{}, root, cfg.env(), "test", "-tags", tag, "-count=1", "./...")
		if err == nil || !strings.Contains(err.Error(), "failing tests: "+test) {
			t.Errorf("go test -tags %s = %v, want %s to fail", tag, err, test)
		}
	}
}

// TestFuzzCheckRunsInVetGate runs the vet gate, through the built vet tool, on a
// marked package whose test files go vet analyzes with it: seeded, it passes;
// without seeds_test.go, the fuzzcheck finding fails the gate.
func TestFuzzCheckRunsInVetGate(t *testing.T) {
	requireSelfGate(t)
	root := t.TempDir()
	files := map[string]string{
		"go.mod":        "module example.com/fuzzseeded\n\ngo 1.27.5\n",
		"p.go":          "// Package p decodes untrusted frames.\npackage p\n\n//dsh:untrusted-parser\n\n// Decode returns the frame length.\nfunc Decode(b []byte) int { return len(b) }\n",
		"p_test.go":     "package p\n\nimport \"testing\"\n\nfunc TestDecode(t *testing.T) {\n\tif Decode(nil) != 0 {\n\t\tt.Fatal(\"Decode\")\n\t}\n}\n",
		"seeds_test.go": "package p\n\nimport \"testing\"\n\nvar seeds = [][]byte{[]byte(\"{}\")}\n\nfunc FuzzDecode(f *testing.F) {\n\tfor _, s := range seeds {\n\t\tf.Add(s)\n\t}\n\tf.Fuzz(func(t *testing.T, b []byte) { Decode(b) })\n}\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := newTestConfig(t, root)
	cfg.VetTool = buildGate(t)
	var out bytes.Buffer
	if err := cfg.vetGate(context.Background(), &out); err != nil {
		t.Fatalf("seeded package: vet gate = %v\n%s", err, out.String())
	}

	if err := os.Rename(filepath.Join(root, "seeds_test.go"), filepath.Join(root, "fuzz_test.go")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err := cfg.vetGate(context.Background(), &out)
	if err == nil || !strings.Contains(out.String(), "has no seeds_test.go") {
		t.Errorf("without seeds_test.go: vet gate = %v, want the fuzzcheck finding\n%s", err, out.String())
	}

	// p_test.go remains: go vet judges the package with its tests, and still reports.
	if err := os.Remove(filepath.Join(root, "fuzz_test.go")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = cfg.vetGate(context.Background(), &out)
	if err == nil || !strings.Contains(out.String(), "p.go:4:1: package is marked //dsh:untrusted-parser but has no fuzz target") {
		t.Errorf("without a fuzz target: vet gate = %v, want the fuzzcheck finding at the marker\n%s", err, out.String())
	}
}

// TestBudgetGateClearsOverrides runs the budget gate with DSH_* and GO* overrides in
// the parent environment; the budget test would relax itself if one reached it.
//
//dsh:test DH-T-TOOLCHAIN-12
func TestBudgetGateClearsOverrides(t *testing.T) {
	cfg := newTestConfig(t, scratch(t, "budget-exceeded"))
	cfg.Environ = append(slices.Clone(cfg.Environ),
		"DSH_BUDGET_RELAX=1", "GOGC=off", "GOMAXPROCS=1", "GODEBUG=gctrace=0", "GOFLAGS=-count=2")
	var out bytes.Buffer
	err := cfg.budgetGate(context.Background(), &out)
	if err == nil {
		t.Fatalf("budget gate passed, want TestBudgetX over its budget:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "TestBudgetX") {
		t.Errorf("error does not name TestBudgetX: %v", err)
	}
	if strings.Contains(out.String(), "override leaked") {
		t.Errorf("an override reached the budget child:\n%s", out.String())
	}
}

// TestBudgetGateRunsBudgetsAlone: the budget gate builds only the packages whose
// test files declare a test -run ^TestBudget selects (an external test package
// counts, and so does TestBudgeting, as for go test) and runs them with -p=1, so
// no other package's build, link or test shares the host with a timed budget; a
// module without one runs no go test at all.
func TestBudgetGateRunsBudgetsAlone(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"a/a_test.go":     "package a\n\nfunc TestBudgetA(t *testing.T) {}\n",
		"b/b_test.go":     "package b\n\nfunc TestOther(t *testing.T) {}\n\n// func TestBudgetInComment(t *testing.T) {}\n",
		"c/c_x_test.go":   "package c_test\n\nfunc TestBudgetC(t *testing.T) {}\n",
		"d/d_test.go":     "package d\n\nfunc TestBudgeting(t *testing.T) {}\n",
		"e/e_test.go":     "package e\n",
		"none/none.go":    "package none\n",
		"other/x_test.go": "package x\n\nfunc TestX(t *testing.T) {}\n",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mod, other := filepath.Join(root, "mod"), filepath.Join(root, "othermod")
	lists := map[string]string{
		mod: strings.Join([]string{
			"m/a\t" + filepath.Join(root, "a") + "\ta_test.go",
			"m/b\t" + filepath.Join(root, "b") + "\tb_test.go",
			"m/c\t" + filepath.Join(root, "c") + "\tc_x_test.go",
			"m/d\t" + filepath.Join(root, "d") + "\td_test.go",
			"m/e\t" + filepath.Join(root, "e") + "\te_test.go",
			"m/none\t" + filepath.Join(root, "none"),
		}, "\n") + "\n",
		other: "o/x\t" + filepath.Join(root, "other") + "\tx_test.go\n",
	}
	var tests [][]string
	cfg := &Config{
		Root:    root,
		Modules: []string{mod, other},
		Go:      "go",
		Environ: []string{"PATH=" + os.Getenv("PATH")},
		Runner: func(_ context.Context, dir string, _ []string, name string, args ...string) (string, error) {
			switch args[0] {
			case "list":
				return lists[dir], nil
			case "test":
				tests = append(tests, append([]string{dir}, args...))
			}
			return "", nil
		},
	}
	var out bytes.Buffer
	if err := cfg.budgetGate(context.Background(), &out); err != nil {
		t.Fatalf("budget gate: %v\n%s", err, out.String())
	}
	want := [][]string{{mod, "test", "-count=1", "-p=1", "-run", budgetPattern, "m/a", "m/c", "m/d"}}
	if !slices.EqualFunc(tests, want, slices.Equal) {
		t.Errorf("go test calls = %q, want %q", tests, want)
	}
	if !strings.Contains(out.String(), "no "+budgetPattern+" tests") {
		t.Errorf("the module without budget tests is not reported:\n%s", out.String())
	}
}

// TestBudgetEnv: the budget child's environment drops every DSH_* and tuning GO*
// variable of the parent, so no override can change a compiled-in budget.
//
//dsh:test DH-T-TOOLCHAIN-12
func TestBudgetEnv(t *testing.T) {
	parent := []string{"PATH=/bin", "DSH_X=1", "GOGC=off", "GOMAXPROCS=1", "GOFLAGS=-v", "GOWORK=/w", "GOTOOLCHAIN=go1.99",
		"GOCACHE=/c", "GOMODCACHE=/m", "GOPATH=/p", "GOROOT=/r", "CGO_ENABLED=1"}
	got := BudgetEnv(parent)
	want := []string{"PATH=/bin", "GOCACHE=/c", "GOMODCACHE=/m", "GOPATH=/p", "GOROOT=/r", "CGO_ENABLED=1", "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local"}
	if !slices.Equal(got, want) {
		t.Errorf("BudgetEnv = %v\nwant        %v", got, want)
	}
}

// TestBudgetEnvMeasuresOnTheRunnerTemp: on a GitHub runner the budget child's
// temporary directory is RUNNER_TEMP, the workspace disk, in place of the
// parent's TMP, TEMP and TMPDIR; without RUNNER_TEMP they pass through.
func TestBudgetEnvMeasuresOnTheRunnerTemp(t *testing.T) {
	parent := []string{"PATH=/bin", `TMP=C:\t`, `TEMP=C:\t`, `RUNNER_TEMP=D:\a\_temp`, "DSH_X=1"}
	got := BudgetEnv(parent)
	want := []string{"PATH=/bin", `RUNNER_TEMP=D:\a\_temp`, `TMP=D:\a\_temp`, `TEMP=D:\a\_temp`, `TMPDIR=D:\a\_temp`, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local"}
	if !slices.Equal(got, want) {
		t.Errorf("BudgetEnv = %v\nwant        %v", got, want)
	}
	local := BudgetEnv([]string{"PATH=/bin", "TMPDIR=/tmp/x"})
	if !slices.Contains(local, "TMPDIR=/tmp/x") || slices.ContainsFunc(local, func(kv string) bool { return strings.HasPrefix(kv, "TMP=") }) {
		t.Errorf("without RUNNER_TEMP the temporary directory changed: %v", local)
	}
}

// TestTempDirOfBudgetEnvIn: BudgetEnvIn names dir once for each of TMP, TEMP and
// TMPDIR in place of the parent's, is BudgetEnv for an empty dir, and still
// yields to RUNNER_TEMP.
func TestTempDirOfBudgetEnvIn(t *testing.T) {
	const d = `E:\root\.budget-tmp-1`
	parent := []string{"PATH=/bin", `TMP=C:\t`, `TEMP=C:\u`, "TMPDIR=/tmp/x", "DSH_X=1"}
	got := BudgetEnvIn(parent, d)
	for _, key := range tempVars {
		if vals := envValues(got, key); !slices.Equal(vals, []string{d}) {
			t.Errorf("BudgetEnvIn %s = %q, want [%q]\nenv: %v", key, vals, d, got)
		}
	}
	if empty, plain := BudgetEnvIn(parent, ""), BudgetEnv(parent); !slices.Equal(empty, plain) {
		t.Errorf("BudgetEnvIn(parent, \"\") = %v\nBudgetEnv(parent)       = %v", empty, plain)
	}
	runner := BudgetEnvIn(append(slices.Clone(parent), `RUNNER_TEMP=D:\a\_temp`), d)
	for _, key := range tempVars {
		if vals := envValues(runner, key); !slices.Equal(vals, []string{`D:\a\_temp`}) {
			t.Errorf("with RUNNER_TEMP, BudgetEnvIn %s = %q, want RUNNER_TEMP's\nenv: %v", key, vals, runner)
		}
	}
}

// TestTempDirOfBudgetGateUnderTheRoot: on Windows without RUNNER_TEMP,
// budgetTempDir makes one .budget-tmp-* directory directly under the root and
// its cleanup removes that one only; another run's directory and every other
// entry stay. Elsewhere, or with RUNNER_TEMP, it makes nothing.
func TestTempDirOfBudgetGateUnderTheRoot(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, ".budget-tmp-other/f")
	if err := os.Mkdir(filepath.Join(root, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := treeListing(t, root)

	dir, cleanup, err := budgetTempDir(root, "windows", []string{"PATH=/bin"})
	if err != nil {
		t.Fatalf("budgetTempDir: %v", err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("returned directory %q: %v", dir, err)
	}
	if !filepath.IsAbs(dir) || filepath.Dir(dir) != root || !strings.HasPrefix(filepath.Base(dir), ".budget-tmp-") {
		t.Errorf("returned directory %q, want an absolute .budget-tmp-* directly under %q", dir, root)
	}
	for _, p := range []string{".budget-tmp-other/f", "keep"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	cleanup()
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after cleanup %q: %v, want it gone", dir, err)
	}
	if after := treeListing(t, root); !slices.Equal(after, before) {
		t.Errorf("root after cleanup = %q, want %q", after, before)
	}

	for _, c := range []struct {
		goos    string
		environ []string
	}{
		{"linux", []string{"PATH=/bin"}},
		{"windows", []string{"PATH=/bin", "RUNNER_TEMP=" + t.TempDir()}},
	} {
		dir, cleanup, err := budgetTempDir(root, c.goos, c.environ)
		if err != nil || dir != "" {
			t.Errorf("%s %v: budgetTempDir = %q, %v, want \"\", nil", c.goos, c.environ, dir, err)
		}
		cleanup()
		if after := treeListing(t, root); !slices.Equal(after, before) {
			t.Errorf("%s %v: root = %q, want %q", c.goos, c.environ, after, before)
		}
	}
}

// TestTempDirOfBudgetGateReachesTheChild: through the real budgetGate wiring, the
// Windows budget child gets one .budget-tmp-* directory under the root as TMP,
// TEMP and TMPDIR, which exists while it runs and is gone after the gate
// returns, with every other entry of the root in place; with RUNNER_TEMP the
// child gets RUNNER_TEMP and the root is untouched.
func TestTempDirOfBudgetGateReachesTheChild(t *testing.T) {
	saved := budgetGOOS
	budgetGOOS = "windows"
	t.Cleanup(func() { budgetGOOS = saved })

	run := func(t *testing.T, extra []string, check func(t *testing.T, root, d string)) {
		root := t.TempDir()
		writeTree(t, root, ".budget-tmp-other/f", "keep/f")
		if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "a", "a_test.go"), []byte("package a\n\nfunc TestBudgetA(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := treeListing(t, root)
		mod := filepath.Join(root, "mod")
		other := t.TempDir()
		var (
			tests int
			d     string
		)
		cfg := &Config{
			Root:    root,
			Modules: []string{mod},
			Go:      "go",
			Environ: append([]string{"PATH=" + os.Getenv("PATH"), "TMP=" + other, "TEMP=" + other}, extra...),
			Runner: func(_ context.Context, dir string, env []string, name string, args ...string) (string, error) {
				switch args[0] {
				case "list":
					return "m/a\t" + filepath.Join(root, "a") + "\ta_test.go\n", nil
				case "test":
					tests++
					for i, key := range tempVars {
						vals := envValues(env, key)
						if len(vals) != 1 {
							t.Errorf("child %s = %q, want one value\nenv: %v", key, vals, env)
							continue
						}
						if i == 0 {
							d = vals[0]
						} else if vals[0] != d {
							t.Errorf("child %s = %q, want %q (TMP's)", key, vals[0], d)
						}
					}
					check(t, root, d)
				}
				return "", nil
			},
		}
		var out bytes.Buffer
		if err := cfg.budgetGate(context.Background(), &out); err != nil {
			t.Fatalf("budget gate: %v\n%s", err, out.String())
		}
		if tests != 1 {
			t.Errorf("go test calls = %d, want 1", tests)
		}
		if d != "" && filepath.Dir(d) == root {
			if _, err := os.Stat(d); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("after the gate %q: %v, want it gone", d, err)
			}
		}
		for _, p := range []string{".budget-tmp-other/f", "keep/f"} {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
				t.Errorf("%s: %v", p, err)
			}
		}
		if after := treeListing(t, root); !slices.Equal(after, before) {
			t.Errorf("root after the gate = %q, want %q", after, before)
		}
	}

	t.Run("under the root", func(t *testing.T) {
		run(t, nil, func(t *testing.T, root, d string) {
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				t.Errorf("child temporary directory %q: %v, want a directory", d, err)
			}
			if filepath.Dir(d) != root || !strings.HasPrefix(filepath.Base(d), ".budget-tmp-") {
				t.Errorf("child temporary directory %q, want a .budget-tmp-* directly under %q", d, root)
			}
		})
	})
	t.Run("runner temp", func(t *testing.T) {
		r := t.TempDir()
		run(t, []string{"RUNNER_TEMP=" + r}, func(t *testing.T, _, d string) {
			if d != r {
				t.Errorf("child temporary directory %q, want RUNNER_TEMP %q", d, r)
			}
		})
	})
}

// envValues returns the values env gives key, in order.
func envValues(env []string, key string) []string {
	var vals []string
	for _, kv := range env {
		if envKey(kv) == key {
			vals = append(vals, strings.TrimPrefix(kv, key+"="))
		}
	}
	return vals
}

// writeTree makes each slash-separated file under root, empty, with its parents.
func writeTree(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, name := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// treeListing returns every path under root, slash-separated and relative, in
// walk order.
func treeListing(t *testing.T, root string) []string {
	t.Helper()
	var list []string
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		list = append(list, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// TestRaceUnavailableFailsTheTestGate: a lane where -race cannot run fails the gate,
// named, and is never reported as skipped (QG-4).
func TestRaceUnavailableFailsTheTestGate(t *testing.T) {
	cfg := &Config{RacePreflight: func(context.Context, *Config) error {
		return errors.New("race: -race is not supported on this lane")
	}}
	var out bytes.Buffer
	results := Run(context.Background(), &out, []Gate{gateNamed(t, cfg, "test")})
	if len(results) != 1 || results[0].Passed() || results[0].Name != "test" {
		t.Fatalf("results = %+v, want the test gate failed", results)
	}
	if !strings.Contains(out.String(), "FAILED at gate test") || strings.Contains(strings.ToLower(out.String()), "skip") {
		t.Errorf("output:\n%s", out.String())
	}
}

// recordedCall is one child command an injected Config.Runner saw.
type recordedCall struct {
	dir  string
	args []string
}

// recordingConfig is a Config over modules whose Runner records every command and
// answers it with reply, and whose race preflight passes.
func recordingConfig(root string, modules []string, reply func(dir string) (string, error)) (*Config, func() []recordedCall) {
	var (
		mu    sync.Mutex
		calls []recordedCall
	)
	cfg := &Config{
		Root:          root,
		Modules:       modules,
		Go:            "go",
		Environ:       []string{"PATH=" + os.Getenv("PATH")},
		RacePreflight: func(context.Context, *Config) error { return nil },
		Runner: func(_ context.Context, dir string, _ []string, name string, args ...string) (string, error) {
			mu.Lock()
			calls = append(calls, recordedCall{dir: dir, args: append([]string{name}, args...)})
			mu.Unlock()
			return reply(dir)
		},
	}
	return cfg, func() []recordedCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

// timeoutArg returns the value of the -timeout flag in args, if any.
func timeoutArg(args []string) (string, bool) {
	for i, a := range args {
		if a == "-timeout" && i+1 < len(args) {
			return args[i+1], true
		}
		if v, ok := strings.CutPrefix(a, "-timeout="); ok {
			return v, true
		}
	}
	return "", false
}

// TestTestGateGivesEachPackage30Minutes: with the race preflight stubbed and every
// command recorded, the test gate runs go test once per module with -race,
// -shuffle=on, -count=1 and a -timeout of exactly 30 minutes, and no other gate's
// command carries that timeout (P-40 (7) (c)).
func TestTestGateGivesEachPackage30Minutes(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.mod":                  "module example.com/seed\n\ngo 1.27.5\n",
		"p.go":                    "// Package p is seeded for the gate list.\npackage p\n",
		"b/go.mod":                "module example.com/seedb\n\ngo 1.27.5\n",
		"b/b.go":                  "// Package b is a second seeded module.\npackage b\n",
		SelfModule + "/go.mod":    "module example.com/selfseed\n\ngo 1.27.5\n",
		SelfModule + "/s.go":      "// Package s is seeded for the self gate.\npackage s\n",
		SelfModule + "/s_test.go": "package s\n",
	})
	modules := []string{root, filepath.Join(root, "b")}
	cfg, calls := recordingConfig(root, modules, func(string) (string, error) { return "", nil })

	if err := gateNamed(t, cfg, "test").Run(context.Background(), &bytes.Buffer{}); err != nil {
		t.Fatalf("test gate: %v", err)
	}
	testCalls := calls()
	if len(testCalls) != len(modules) {
		t.Fatalf("test gate ran %d commands, want one per module (%d): %v", len(testCalls), len(modules), testCalls)
	}
	for i, c := range testCalls {
		if c.dir != modules[i] || len(c.args) < 2 || c.args[1] != "test" {
			t.Errorf("command %d = %v in %s, want go test in %s", i, c.args, c.dir, modules[i])
			continue
		}
		for _, flag := range []string{"-race", "-shuffle=on", "-count=1"} {
			if !slices.Contains(c.args, flag) {
				t.Errorf("go test in %s has no %s: %v", c.dir, flag, c.args)
			}
		}
		v, ok := timeoutArg(c.args)
		if d, err := time.ParseDuration(v); !ok || err != nil || d != 30*time.Minute {
			t.Errorf("go test in %s: -timeout %q, want exactly 30 minutes: %v", c.dir, v, c.args)
		}
	}

	for _, g := range Gates(cfg) {
		if g.Name != "test" {
			_ = g.Run(context.Background(), &bytes.Buffer{})
		}
	}
	others := calls()[len(testCalls):]
	if len(others) == 0 {
		t.Fatal("the other gates ran no command")
	}
	for _, c := range others {
		if v, ok := timeoutArg(c.args); ok {
			if d, err := time.ParseDuration(v); err == nil && d == 30*time.Minute {
				t.Errorf("a command outside the test gate carries -timeout %s: %v in %s", v, c.args, c.dir)
			}
		}
	}
}

// TestTestGatePrintsPassingPackageDurations: a passing module's go test ok lines
// follow its own ok line unchanged and in order, a package with no test files
// prints nothing, and a failing module's output is still printed whole, once
// (P-40 (7) (d)).
func TestTestGatePrintsPassingPackageDurations(t *testing.T) {
	root := t.TempDir()
	pass, fail := filepath.Join(root, "m"), filepath.Join(root, "n")
	passOut := "ok  \texample.com/m/a\t12.345s\n?   \texample.com/m/b\t[no test files]\r\nok\texample.com/m/c\t0.5s\n"
	failOut := "ok  \texample.com/n/ok\t1.000s\n--- FAIL: TestBroken (0.00s)\nFAIL\nFAIL\texample.com/n/x\t0.100s\nFAIL\n"
	cfg, _ := recordingConfig(root, []string{pass, fail}, func(dir string) (string, error) {
		if dir == fail {
			return failOut, errors.New("exit status 1")
		}
		return passOut, nil
	})
	var out bytes.Buffer
	if err := gateNamed(t, cfg, "test").Run(context.Background(), &out); err == nil {
		t.Fatal("the test gate passed with a failing module")
	}
	got := out.String()
	step := "go test -tags= -race -shuffle=on -count=1 -timeout 30m ./..."
	want := "ok   " + cfg.rel(pass) + ": " + step + "\nok  \texample.com/m/a\t12.345s\nok\texample.com/m/c\t0.5s\n"
	if !strings.Contains(got, want) {
		t.Errorf("output does not hold the passing module's ok lines in order:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "[no test files]") {
		t.Errorf("output holds a [no test files] line:\n%s", got)
	}
	if wantFail := "FAIL " + cfg.rel(fail) + ": " + step + "\n" + failOut; !strings.Contains(got, wantFail) {
		t.Errorf("output does not hold the failing module's output whole:\n%s", got)
	}
	if n := strings.Count(got, "example.com/n/ok"); n != 1 {
		t.Errorf("the failing module's ok line is printed %d times, want once:\n%s", n, got)
	}
}

func TestCCompilerPreflightNamesMissingCompiler(t *testing.T) {
	cfg := newTestConfig(t, scratch(t, "race-seeded"))
	cfg.Environ = setEnv(cfg.Environ, "CC=no-such-c-compiler-for-harness-gate")
	err := cCompilerPreflight(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "race: no C compiler") {
		t.Errorf("preflight = %v, want race: no C compiler", err)
	}
}

// TestRepositoryPassesEveryGate runs the built harness-gate binary on the repository
// root, exactly as the documented command does: every gate, in order, must pass on
// the product modules (an analyzer or floor joins the required set only while the
// tree is clean under it).
func TestRepositoryPassesEveryGate(t *testing.T) {
	out, code := runGate(t, filepath.Join("..", ".."))
	if code != 0 || !strings.Contains(out, fmt.Sprintf("PASSED all %d gates", len(Gates(&Config{})))) {
		t.Fatalf("repository gate exited %d:\n%s", code, out)
	}
	for _, gate := range Gates(&Config{}) {
		if !strings.Contains(out, "PASS "+gate.Name+" (") {
			t.Errorf("gate %s did not report PASS:\n%s", gate.Name, out)
		}
	}
}

// TestCrossCompileBuildsSixTargets runs the cross-compile gate on the repository:
// the six untagged release binaries build, the untagged cmd/dsh graph holds no cloud
// vendor package, and the dsh_bedrock, dsh_vertex and dsh_azure builds (alone and
// together) compile (D-M5-3).
//
//dsh:test DH-T-AWSSDK-1, DH-T-GOOGLEADC-1, DH-T-AZIDENTITY-1
func TestCrossCompileBuildsSixTargets(t *testing.T) {
	requireSelfGate(t)
	cfg := newTestConfig(t, filepath.Join("..", ".."))
	cfg.CrossOut = t.TempDir()
	var out bytes.Buffer
	if err := cfg.crossCompileGate(context.Background(), &out); err != nil {
		t.Fatalf("cross-compile gate: %v\n%s", err, out.String())
	}
	entries, err := os.ReadDir(cfg.CrossOut)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{"dsh-darwin-amd64", "dsh-darwin-arm64", "dsh-linux-amd64", "dsh-linux-arm64", "dsh-windows-amd64.exe", "dsh-windows-arm64.exe"}
	if !slices.Equal(got, want) {
		t.Errorf("binaries = %v, want %v", got, want)
	}
	for _, tgt := range Targets {
		line := fmt.Sprintf("no unreviewed cgo file in cmd/dsh's graph (%s/%s, listed with CGO_ENABLED=1)", tgt.GOOS, tgt.GOARCH)
		if !strings.Contains(out.String(), line) {
			t.Errorf("output does not report %q:\n%s", line, out.String())
		}
		line = fmt.Sprintf("no cloud vendor package in the untagged cmd/dsh's graph (%s/%s, listed with CGO_ENABLED=0 and 1)", tgt.GOOS, tgt.GOARCH)
		if !strings.Contains(out.String(), line) {
			t.Errorf("output does not report %q:\n%s", line, out.String())
		}
	}
	for _, line := range []string{
		"ok   .goreleaser.dsh.yaml: untagged release build",
		"go build -tags=dsh_bedrock -o ",
		"go build -tags=dsh_vertex -o ",
		"go build -tags=dsh_azure -o ",
		"go build -tags=dsh_bedrock,dsh_vertex,dsh_azure -o ",
	} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("output does not report %q:\n%s", line, out.String())
		}
	}
}

// TestCloudPackagesNamesVendorPaths: the untagged graph check names each package of
// a cloud vendor in a cgoListFormat listing and nothing else (D-M5-3).
func TestCloudPackagesNamesVendorPaths(t *testing.T) {
	listing := "go: downloading example.com/x v1.0.0\n" +
		"github.com/aws/aws-sdk-go-v2/aws/signer/v4 []\r\n" +
		"github.com/awslabs/other []\n" +
		"golang.org/x/oauth2/google []\n" +
		"github.com/smartpcr/agent-plugin/src/harness/cmd/dsh []\n"
	want := []string{"github.com/aws/aws-sdk-go-v2/aws/signer/v4", "golang.org/x/oauth2/google"}
	if got := cloudPackages(listing); !slices.Equal(got, want) {
		t.Errorf("cloudPackages = %q, want %q", got, want)
	}
}

// TestCrossCompileRejectsAHiddenCgoDependency runs the gate on testdata/cross-cgo,
// whose cmd/dsh links a package with a cgo file beside a pure-Go fallback: all six
// CGO_ENABLED=0 builds succeed, and the gate still fails on every target, naming
// the package and the cgo file its CGO_ENABLED=1 listing reports (INV-13,
// M4-C-2). The parent environment disables cgo, so the listing must enable it
// itself.
func TestCrossCompileRejectsAHiddenCgoDependency(t *testing.T) {
	requireSelfGate(t)
	cfg := newTestConfig(t, scratch(t, "cross-cgo"))
	cfg.Environ = setEnv(cfg.Environ, "CGO_ENABLED=0")
	cfg.CrossOut = t.TempDir()
	var out bytes.Buffer
	err := cfg.crossCompileGate(context.Background(), &out)
	if err == nil {
		t.Fatalf("cross-compile gate passed, want example.com/crosscgo/internal/fast rejected:\n%s", out.String())
	}
	if entries, rerr := os.ReadDir(cfg.CrossOut); rerr != nil || len(entries) != len(Targets) {
		t.Errorf("built %d binaries (%v), want %d: the builds themselves must pass", len(entries), rerr, len(Targets))
	}
	for _, tgt := range Targets {
		want := fmt.Sprintf("%s/%s: cmd/dsh must build without cgo: example.com/crosscgo/internal/fast has cgo files fast_cgo.go", tgt.GOOS, tgt.GOARCH)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
		line := fmt.Sprintf(": cgo files in cmd/dsh's graph (%s/%s, listed with CGO_ENABLED=1)", tgt.GOOS, tgt.GOARCH)
		if !strings.Contains(out.String(), line) {
			t.Errorf("output does not report %q:\n%s", line, out.String())
		}
	}
}

// TestCrossCompileRejectsACloudImportBehindNotCgo runs the gate on
// testdata/cross-cloud, whose cmd/dsh imports a package under the AWS module prefix
// only from a !cgo file: the cgo listing is clean, but the CGO_ENABLED=0 graph the
// release binary links holds the vendor package, and the gate fails on every target
// naming it (D-M5-3).
//
//dsh:test DH-T-AWSSDK-1
func TestCrossCompileRejectsACloudImportBehindNotCgo(t *testing.T) {
	requireSelfGate(t)
	cfg := newTestConfig(t, scratch(t, "cross-cloud"))
	cfg.CrossOut = t.TempDir()
	var out bytes.Buffer
	err := cfg.crossCompileGate(context.Background(), &out)
	if err == nil {
		t.Fatalf("cross-compile gate passed, want github.com/aws/fake rejected:\n%s", out.String())
	}
	for _, tgt := range Targets {
		want := fmt.Sprintf("%s/%s: the untagged cmd/dsh links cloud vendor packages, allowed only under dsh_bedrock, dsh_vertex, dsh_azure (D-M5-3): github.com/aws/fake (CGO_ENABLED=0)", tgt.GOOS, tgt.GOARCH)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
		line := fmt.Sprintf("no unreviewed cgo file in cmd/dsh's graph (%s/%s, listed with CGO_ENABLED=1)", tgt.GOOS, tgt.GOARCH)
		if !strings.Contains(out.String(), line) {
			t.Errorf("output does not report %q:\n%s", line, out.String())
		}
	}
	if strings.Contains(err.Error(), "(CGO_ENABLED=1)") {
		t.Errorf("the cgo listing has no cloud package, but the error names one:\n%v", err)
	}
}

// TestCgoPackagesNamesThePackage is the cgo-file listing of the cross-compile gate
// (INV-13, M4-C-2): a package reporting a cgo file is named with its files, while
// a reviewed fallback, empty records and go tool notices are not.
func TestCgoPackagesNamesThePackage(t *testing.T) {
	listing := "go: downloading example.com/x v1.0.0\n" +
		"\n" +
		"example.com/pty [pty_cgo.go helper_cgo.go]\r\n" +
		"example.com/reviewed [r_cgo.go]\n" +
		"github.com/smartpcr/agent-plugin/src/harness/cmd/dsh []\n"
	got := cgoPackages(listing, map[string]string{"example.com/reviewed": "r.go"})
	want := []string{"example.com/pty has cgo files pty_cgo.go, helper_cgo.go"}
	if !slices.Equal(got, want) {
		t.Errorf("cgoPackages = %q, want %q", got, want)
	}
	if got := cgoPackages("example.com/a []\nexample.com/b []\n", nil); len(got) != 0 {
		t.Errorf("cgoPackages over an empty listing = %q, want none", got)
	}
}

// TestCrossCompileEnvironments: every target's release build runs with
// CGO_ENABLED=0 and its cgo-file listing with CGO_ENABLED=1, whatever the parent
// sets (QG-8, INV-13; operator decision cgo-listing-env-vs-psx).
func TestCrossCompileEnvironments(t *testing.T) {
	for _, parent := range []string{"CGO_ENABLED=0", "CGO_ENABLED=1"} {
		cfg := &Config{Environ: []string{parent}}
		for _, tgt := range Targets {
			if got := lookupEnv(cfg.env(crossBuildEnv(tgt)...), "CGO_ENABLED"); got != "0" {
				t.Errorf("parent %s, %s/%s build: CGO_ENABLED = %q, want 0", parent, tgt.GOOS, tgt.GOARCH, got)
			}
			if got := lookupEnv(cfg.env(cgoListEnv(tgt)...), "CGO_ENABLED"); got != "1" {
				t.Errorf("parent %s, %s/%s listing: CGO_ENABLED = %q, want 1", parent, tgt.GOOS, tgt.GOARCH, got)
			}
		}
	}
}

func TestCrossCompileNamesFailingTarget(t *testing.T) {
	requireSelfGate(t)
	cfg := newTestConfig(t, scratch(t, "cross-broken"))
	err := cfg.crossCompileGate(context.Background(), &bytes.Buffer{})
	if err == nil {
		t.Fatal("cross-compile gate passed, want windows/arm64 to fail")
	}
	msg := err.Error()
	if !strings.Contains(msg, "windows/arm64:") {
		t.Errorf("error does not name windows/arm64: %v", err)
	}
	for _, ok := range []string{"linux/amd64:", "darwin/arm64:", "windows/amd64:"} {
		if strings.Contains(msg, ok) {
			t.Errorf("error names %s, which builds: %v", ok, err)
		}
	}
}

func TestTraceGateFailsWithoutTool(t *testing.T) {
	cfg := newTestConfig(t, scratch(t, "race-seeded"))
	err := cfg.traceGate(context.Background(), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "tools/harness-trace not found") {
		t.Errorf("trace gate = %v, want a failure naming the missing tool", err)
	}
}

func TestGofmtSkipsTestdataAndNestedModules(t *testing.T) {
	files, err := goFiles(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.Contains(filepath.ToSlash(f), "testdata/") {
			t.Errorf("goFiles lists %s", f)
		}
	}
	if !slices.Contains(files, "main.go") {
		t.Errorf("goFiles misses main.go: %v", files)
	}
}
