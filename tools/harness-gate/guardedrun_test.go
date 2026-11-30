package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

// TestGuardedRows: the record's Scenarios-table rows come from the scenario
// helper's report, not the exit status; a planned ID with no row is not run, and
// the Windows lane's excluded STORE-2 row carries its decision.
func TestGuardedRows(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.jsonl")
	lines := `{"kind":"scenario","id":"DH-E-STORE-1","result":"passed","os":"windows"}
not a row
{"kind":"scenario","id":"DH-E-STORE-6","result":"passed"}
{"kind":"scenario","id":"DH-E-STORE-6","result":"failed"}
{"kind":"other","id":"DH-E-FS-3","result":"passed"}
`
	if err := os.WriteFile(report, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	run, out := guarded.Select(guarded.Windows, []string{"DH-E-STORE-1", "DH-E-STORE-2", "DH-E-STORE-6", "DH-E-FS-3"})
	g := &guardedRun{lane: guarded.Windows, commit: "0123456789abcdef", out: out}
	for _, id := range run {
		g.plan.Scenarios = append(g.plan.Scenarios, acceptance.Scenario{ID: id})
	}
	var w bytes.Buffer
	g.rows(&w, reportResults(report))
	want := strings.Join([]string{
		"row: | DH-E-STORE-1 | Windows | guarded | required | scratch home | 0123456 | passed | |",
		"row: | DH-E-STORE-6 | Windows | guarded | required | scratch home | 0123456 | failed | |",
		"row: | DH-E-FS-3 | Windows | guarded | required | scratch home | 0123456 | not run (no report row) | |",
		"row: | DH-E-STORE-2 | Windows | guarded | required | scratch home | 0123456 | out of scope (impl.md 16.8 Linux only; TC-19s2) | |",
	}, "\n") + "\n"
	if w.String() != want {
		t.Errorf("rows:\n%s\nwant:\n%s", w.String(), want)
	}
}

// TestGuardedRowNamesLegsNotRun: a scenario of legs that stopped at a failed leg
// records "not run" naming the legs, never passed or a bare failed.
func TestGuardedRowNamesLegsNotRun(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.jsonl")
	lines := `{"kind":"scenario","id":"DH-E-HUMAN-2","result":"failed","reason":"not run (leg 3 unavailable, leg 4 cli deny: leg 3 unavailable failed)"}
{"kind":"scenario","id":"DH-E-BOOT-2","result":"failed","reason":"the test failed"}
{"kind":"scenario","id":"DH-E-X-1","result":"passed","reason":"not run (ignored on a passed row)"}
`
	if err := os.WriteFile(report, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got := reportResults(report)
	want := map[string]string{
		"DH-E-HUMAN-2": "not run (leg 3 unavailable, leg 4 cli deny: leg 3 unavailable failed)",
		"DH-E-BOOT-2":  "failed",
		"DH-E-X-1":     "passed",
	}
	for id, r := range want {
		if got[id] != r {
			t.Errorf("%s = %q, want %q", id, got[id], r)
		}
	}
}

// TestGuardedEvidenceLines: the record keeps each scenario's "evidence:" lines,
// named by the test that logged them, and nothing else of the test output.
func TestGuardedEvidenceLines(t *testing.T) {
	out := "=== RUN   TestDeletedSessionLeavesNothingBehind\r\n" +
		"    store_deletion_scenario_test.go:90: evidence: home /tmp/h, before the deletions: 2 files: a (1), b (2)\r\n" +
		"    store_deletion_scenario_test.go:91: kept the home at /tmp/h\n" +
		"=== RUN   TestTwoProcessesEditOneFile\n" +
		"    fs_two_process_scenario_test.go:214: evidence: file f.txt before x, after y, last acknowledged edit a0999\n" +
		"--- PASS: TestTwoProcessesEditOneFile (1.00s)\n"
	got := evidenceLines(out)
	want := []string{
		"TestDeletedSessionLeavesNothingBehind: home /tmp/h, before the deletions: 2 files: a (1), b (2)",
		"TestTwoProcessesEditOneFile: file f.txt before x, after y, last acknowledged edit a0999",
	}
	if !slices.Equal(got, want) {
		t.Errorf("evidence lines:\n%q\nwant:\n%q", got, want)
	}
}

// TestGuardedBuildLoadsReplay: the guarded build of dsh carries the testhook tag
// and loads a layer inserting the keyless replay provider (llm.replay): the
// committed authored recording unregistered-tool plays to a run result with no
// key.
func TestGuardedBuildLoadsReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds dsh")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "dsh")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", guardedBuildArgs(bin)...)
	build.Dir = filepath.Join(root, "src", "harness")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go %v: %v\n%s", guardedBuildArgs(bin), err, out)
	}
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	tagged := false
	for _, s := range info.Settings {
		tagged = tagged || (s.Key == "-tags" && slices.Contains(strings.Split(s.Value, ","), "testhook"))
	}
	if !tagged {
		t.Fatalf("the guarded build lacks -tags=testhook: %v", info.Settings)
	}

	scenario := filepath.ToSlash(filepath.Join(root, "src", "harness", "test", "replay", "testdata", "unregistered-tool"))
	home, ws := filepath.Join(dir, "home"), filepath.Join(dir, "workspace")
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	headless := func() (string, string, error) {
		cmd := exec.CommandContext(ctx, bin, "--home", home, "headless", "--json", "write a note")
		cmd.Dir = ws
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	// With no route the run is refused, but boot has created the home private to
	// its owner, which this module cannot do itself.
	if _, stderr, err := headless(); err == nil || !strings.Contains(stderr, "no model route") {
		t.Fatalf("with no layer: %v, want no model route:\n%s", err, stderr)
	}
	layerDir := filepath.Join(home, "config", "profiles", "headless")
	if err := os.MkdirAll(layerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	layer := "- insert:\n    - id: replay\n      name: llm.replay\n      config:\n" +
		"        scenario: \"" + scenario + "\"\n        mode: replay\n        route: \"replay\"\n        model: \"replay\"\n"
	if err := os.WriteFile(filepath.Join(layerDir, "layer.yml"), []byte(layer), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := headless()
	if err != nil {
		t.Fatalf("the replayed run failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, `"type":"run/result"`) || !strings.Contains(last, `"reason":"completed"`) {
		t.Fatalf("the last line is not a completed run result: %s\nstderr:\n%s", last, stderr)
	}
}

func TestGuardedUsage(t *testing.T) {
	for _, args := range [][]string{
		{"guarded", "--lane", "macos", "--evidence", "x.txt"},
		{"guarded", "--lane", "wsl"},
		{"guarded", "--lane", "wsl", "--stage", "S16", "--evidence", "x.txt"},
		{"guarded", "--lane", "wsl", "--story", "harness:DSH-M9", "--evidence", "x.txt"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != 2 || stderr.Len() == 0 {
			t.Errorf("%q: exit %d, stderr %q; want 2 with a reason", args, code, stderr.String())
		}
	}
}

// TestGuardedEntryGateReadsStory: the first gate checks the entry condition of the
// run's --story, needing only Config.Root; the default story refuses an empty tree
// naming its prior story, harness:DSH-M3 refuses it naming M2 (M3-DEC-1), and a story
// with no entry condition is refused.
func TestGuardedEntryGateReadsStory(t *testing.T) {
	tree := t.TempDir()
	for _, tc := range []struct{ story, want, out string }{
		{closure.DefaultStory, "harness:DSH-M2: harness:DSH-M1 is not closed (M2-DEC-1)", "entry: blocker: "},
		{"harness:DSH-M3", "harness:DSH-M3: harness:DSH-M2 is not closed (M3-DEC-1)", "entry: blocker: harness:DSH-M2 entry: "},
		{"harness:DSH-M9", "story harness:DSH-M9 has no entry condition", ""},
	} {
		gate := (&guardedRun{story: tc.story}).gates(&Config{Root: tree})[0]
		var w bytes.Buffer
		err := gate.Run(context.Background(), &w)
		if gate.Name != "entry" || err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(w.String(), tc.out) {
			t.Errorf("%s: gate %q: %v\n%s\nwant an entry refusal naming %q", tc.story, gate.Name, err, w.String(), tc.want)
		}
	}
}

// TestGuardedM3RefusesBeforeEntry: the guarded DH-S-19 batch of harness:DSH-M3 on
// the WSL lane starts with the entry gate, so over the records-only tree whose M2
// is open its first gate refuses naming DH-S-17 and "M2 reached", with the output
// of testdata/guarded/m3_refused.golden, before require, inputs, build or
// scenarios run (RunEvidence stops at the first failing gate); over the tree whose
// M2 is closed the same gate passes, so the refusal is the entry check and not a
// configuration failure (NewConfig is never called). The DH-S-21 batch (the
// HUMAN-2 and BOOT-2 guarded run, impl.md 21.13) refuses identically, against
// the same golden.
func TestGuardedM3RefusesBeforeEntry(t *testing.T) {
	for _, stage := range []string{"DH-S-19", "DH-S-21"} {
		t.Run(stage, func(t *testing.T) { guardedM3Refuses(t, stage) })
	}
}

func guardedM3Refuses(t *testing.T, stage string) {
	run := &guardedRun{story: "harness:DSH-M3", stage: stage, lane: guarded.WSL}
	gs := run.gates(&Config{Root: m3EntryTree(t, "m2_open")})
	var names []string
	for _, g := range gs {
		names = append(names, g.Name)
	}
	if !slices.Equal(names, []string{"entry", "require", "inputs", "build", "preflight", "scenarios"}) {
		t.Fatalf("gates %q, want entry first", names)
	}
	var buf bytes.Buffer
	err := gs[0].Run(context.Background(), &buf)
	if err == nil || !strings.Contains(err.Error(), "DH-S-17") || !strings.Contains(err.Error()+buf.String(), "M2 reached") {
		t.Errorf("entry over m2_open: %v, want a refusal naming DH-S-17 and M2 reached", err)
	}
	golden := filepath.Join("testdata", "guarded", "m3_refused.golden")
	if *updateGolden {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI: regenerate the golden locally and review the diff")
		}
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update locally to create it): %v", err)
	}
	if norm := strings.ReplaceAll(string(want), "\r\n", "\n"); norm != buf.String() {
		t.Errorf("entry output differs from %s\n--- got\n%s--- want\n%s", golden, buf.String(), norm)
	}

	ok := run.gates(&Config{Root: m3EntryTree(t, "m2_closed")})[0]
	if err := ok.Run(context.Background(), io.Discard); err != nil {
		t.Errorf("entry over m2_closed: %v, want nil", err)
	}
}

// TestGuardedPreflightGatesStorage1: a guarded batch planning DH-E-STORAGE-1
// runs the M2 signed-in route preflight (TestSignedInRoutePreflight) on
// claude-code against the built dsh after the build and before the scenarios,
// and the inputs gate names the preflight's inputs; a preflight that fails or
// skips fails its gate, so Run never starts the scenarios gate and
// STORAGE-1's test is never run, while a passing one lets it run. A plan
// without such a scenario runs no preflight.
func TestGuardedPreflightGatesStorage1(t *testing.T) {
	root := t.TempDir()
	mod := filepath.Join(root, "src", "harness")
	c := &Config{Root: root, Modules: []string{mod}, Go: "go"}
	storage1 := acceptance.Scenario{ID: "DH-E-STORAGE-1", Test: "TestWorkspaceSharedAndArchiveStopsWork", File: "src/harness/internal/testkit/scenarios/storage_workspace_scenario_test.go"}
	for _, tc := range []struct {
		name, out string
		err       error
		wantFail  bool
	}{
		{"fails", "--- FAIL: TestSignedInRoutePreflight (1.00s)\nFAIL\n", errors.New("exit status 1"), true},
		{"skips", "--- SKIP: TestSignedInRoutePreflight (0.00s)\nPASS\n", nil, true},
		{"passes", "--- PASS: TestSignedInRoutePreflight (3.00s)\nPASS\n", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs []string
			var preflightEnv []string
			g := &guardedRun{stage: "DH-S-19", lane: guarded.WSL, commit: "abcdef0123", scratch: t.TempDir(), bin: "/scratch/dsh",
				plan: acceptance.Plan{Scenarios: []acceptance.Scenario{storage1}},
				goTest: func(_ context.Context, _ *Config, dir string, env, args []string, _ io.Writer) (string, error) {
					pattern := args[slices.Index(args, "-run")+1]
					runs = append(runs, pattern)
					if dir != mod || args[len(args)-1] != "./internal/testkit/scenarios" {
						t.Errorf("go %q in %s, want the scenario package of %s", args, dir, mod)
					}
					if pattern == "^TestSignedInRoutePreflight$" {
						preflightEnv = env
						return tc.out, tc.err
					}
					return "--- PASS: TestWorkspaceSharedAndArchiveStopsWork (1.00s)\n", nil
				}}
			var gs []Gate
			for _, gate := range g.gates(c) {
				if gate.Name == "preflight" || gate.Name == "scenarios" {
					gs = append(gs, gate)
				}
			}
			var buf bytes.Buffer
			results := Run(context.Background(), &buf, gs)
			if len(runs) == 0 || runs[0] != "^TestSignedInRoutePreflight$" {
				t.Fatalf("runs %q, want the route preflight first", runs)
			}
			if !slices.Contains(preflightEnv, "DSH_SCENARIO_ROUTES=claude-code") || !slices.Contains(preflightEnv, "DSH_BIN=/scratch/dsh") {
				t.Errorf("the preflight ran without its route or the built dsh: %q", preflightEnv)
			}
			if tc.wantFail {
				if len(results) != 1 || results[0].Passed() || len(runs) != 1 || !strings.Contains(results[0].Err.Error(), "no scenario is started") {
					t.Errorf("results %+v, runs %q: want the preflight gate to fail and STORAGE-1 never run\n%s", results, runs, buf.String())
				}
				return
			}
			if ExitCode(results) != 0 || !slices.Equal(runs, []string{"^TestSignedInRoutePreflight$", "^(TestWorkspaceSharedAndArchiveStopsWork)$"}) {
				t.Errorf("results %+v, runs %q: want the preflight, then STORAGE-1\n%s", results, runs, buf.String())
			}
		})
	}

	src, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(guarded.PreflightFile)))
	if err != nil {
		t.Fatal(err)
	}
	names, err := guarded.PreflightInputs(src, "claude-code")
	if want := []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_PREFLIGHT_PROMPT"}; err != nil || !slices.Equal(names, want) {
		t.Errorf("PreflightInputs = %q, %v; want %q", names, err, want)
	}

	none := &guardedRun{plan: acceptance.Plan{Scenarios: []acceptance.Scenario{{ID: "DH-E-STORE-2"}}},
		goTest: func(context.Context, *Config, string, []string, []string, io.Writer) (string, error) {
			t.Error("a plan without a route-preflighted scenario ran go")
			return "", nil
		}}
	if err := none.preflight(context.Background(), c, io.Discard); err != nil {
		t.Errorf("preflight of a STORE-2 plan: %v", err)
	}
}

// TestGuardedScenariosFindTheDriverOnPath (E2E-G2-10): the build step's driver
// command builds dsh-scenario-driver with the testhook,e2e tags, and the
// scenario child's PATH starts with the driver's bin directory, then the
// host's PATH, so a STORE template names the driver without a path.
func TestGuardedScenariosFindTheDriverOnPath(t *testing.T) {
	want := []string{"build", "-tags", "testhook,e2e", "-o", "/scratch/bin/dsh-scenario-driver", "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"}
	if got := guardedDriverBuildArgs("/scratch/bin/dsh-scenario-driver"); !slices.Equal(got, want) {
		t.Errorf("driver build go %q, want go %q", got, want)
	}
	root := t.TempDir()
	mod := filepath.Join(root, "src", "harness")
	scratch := t.TempDir()
	driver := filepath.Join(scratch, "bin", "dsh-scenario-driver")
	host := filepath.Join(root, "hostbin")
	c := &Config{Root: root, Modules: []string{mod}, Go: "go", Environ: []string{"PATH=" + host, "HOME=/h"}}
	store1 := acceptance.Scenario{ID: "DH-E-STORE-1", Test: "TestTwoProcessesShareOneHomeWithOneWriter", File: "src/harness/internal/testkit/scenarios/store_two_process_scenario_test.go"}
	var env []string
	g := &guardedRun{stage: "DH-S-16", lane: guarded.WSL, commit: "abcdef0123", scratch: scratch, bin: "/scratch/dsh", driver: driver,
		plan: acceptance.Plan{Scenarios: []acceptance.Scenario{store1}},
		goTest: func(_ context.Context, _ *Config, _ string, e, _ []string, _ io.Writer) (string, error) {
			env = e
			return "--- PASS: TestTwoProcessesShareOneHomeWithOneWriter (1.00s)\n", nil
		}}
	if err := g.scenarios(context.Background(), c, io.Discard); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range env {
		if envKey(e) == envKey("PATH=") {
			paths = append(paths, e)
		}
	}
	wantPath := "PATH=" + filepath.Join(scratch, "bin") + string(os.PathListSeparator) + host
	if len(paths) != 1 || paths[0] != wantPath {
		t.Errorf("the scenario child's PATH is %q, want exactly %q", paths, wantPath)
	}
	if !slices.Contains(env, "DSH_BIN=/scratch/dsh") || !slices.Contains(env, "HOME=/h") {
		t.Errorf("the scenario child lost DSH_BIN or the host environment: %q", env)
	}
}

// The inputs gate installs the committed editor and resolves
// DSH_SCENARIO_FS3_EDITOR on the scenario child's PATH, before any build and
// with no editor on the lane's PATH; an editor that does not resolve still
// fails naming service:git-and-editor.
func TestGuardedInputsResolveTheCommittedEditorWithoutAHostInstall(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fs3 := acceptance.Scenario{ID: "DH-E-FS-3", Test: "TestTwoProcessesAndAnEditorChangeOneFile", File: "src/harness/internal/testkit/scenarios/fs_two_process_scenario_test.go"}
	for _, tc := range []struct {
		editor  string
		resolve bool
	}{{"dsh-fs3-editor", true}, {"no-such-fs3-editor", false}} {
		t.Run(tc.editor, func(t *testing.T) {
			scratch := t.TempDir()
			// The lane's PATH holds no editor: only the scenario bin directory can.
			c := &Config{Root: root, Environ: []string{"PATH=" + t.TempDir(), "DSH_SCENARIO_FS3_EDITOR=" + tc.editor}}
			g := &guardedRun{scratch: scratch, plan: acceptance.Plan{Scenarios: []acceptance.Scenario{fs3}}}
			var buf bytes.Buffer
			err := g.inputs(context.Background(), c, &buf)
			if err == nil {
				t.Fatal("inputs passed with the other FS-3 inputs unset")
			}
			failed := strings.Contains(err.Error(), "service:git-and-editor")
			if failed == tc.resolve {
				t.Errorf("DSH_SCENARIO_FS3_EDITOR=%s: editor failure %v, want %v: %v", tc.editor, failed, !tc.resolve, err)
			}
			if !strings.Contains(buf.String(), filepath.Join(scratch, "bin")) {
				t.Errorf("inputs did not install the editor into the scenario bin directory:\n%s", buf.String())
			}
			if g.driver = filepath.Join(scratch, "bin", driverName); tc.resolve {
				env := g.scenarioEnv(c)
				path := env[slices.IndexFunc(env, func(e string) bool { return envKey(e) == envKey("PATH=") })]
				if _, err := lookPathIn(tc.editor, strings.TrimPrefix(path, "PATH=")); err != nil {
					t.Errorf("the scenario child's PATH does not resolve the editor inputs resolved: %v", err)
				}
			}
		})
	}
}

// The committed editor script for this OS is installed into the driver's bin
// directory, executable, byte for byte (DSH_SCENARIO_FS3_EDITOR names it).
func TestGuardedBuildInstallsTheEditorScript(t *testing.T) {
	root := filepath.Join("..", "..")
	bin := t.TempDir()
	got, err := installEditor(root, bin)
	if err != nil {
		t.Fatal(err)
	}
	name := editorName
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	if got != filepath.Join(bin, name) {
		t.Errorf("installed %s, want %s", got, filepath.Join(bin, name))
	}
	want, err := os.ReadFile(filepath.Join(root, "tools", "harness-gate", "inputs", name))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(got)
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("installed bytes differ from the committed script: %v", err)
	}
	if fi, err := os.Stat(got); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0) {
		t.Errorf("the installed editor is not executable: %v %v", fi, err)
	}
}
