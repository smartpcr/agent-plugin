package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
	g.rows(&w, reportResults(report), nil)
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

// TestGuardedM3RowsCarryIndexEvidence: a harness:DSH-M3 run prints each row in
// the M3 Scenarios shape, its Evidence cell the evidence of the ID's entry in the
// live acceptance index and its Artifacts cell the --evidence record as a stage
// record cites it, and the M3 record reader reads those cells back by column
// name. Without an index or a record those cells stay empty: never inferred.
func TestGuardedM3RowsCarryIndexEvidence(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	record := citeRecord(root, filepath.Join(root, "artifacts", "harness", "DH-S-21-guarded-wsl.txt"))
	if record != "artifacts/harness/DH-S-21-guarded-wsl.txt" {
		t.Fatalf("a record under the root is cited %q, want the slash path relative to the root", record)
	}
	outside := filepath.Join(t.TempDir(), "guarded.txt")
	if got := citeRecord(root, outside); got != filepath.ToSlash(outside) {
		t.Errorf("a record outside the root is cited %q, want its absolute slash path %q", got, filepath.ToSlash(outside))
	}
	plan := acceptance.Plan{Scenarios: []acceptance.Scenario{{ID: "DH-E-HUMAN-2"}, {ID: "DH-E-BOOT-2"}}}
	got := map[string]string{"DH-E-HUMAN-2": "passed", "DH-E-BOOT-2": "passed"}
	g := &guardedRun{story: m3Story, stage: "DH-S-21", lane: guarded.WSL, commit: "0123abcdef", index: x, record: record, plan: plan}
	var w bytes.Buffer
	g.rows(&w, got, nil)
	want := strings.Join([]string{
		"row: | DH-E-HUMAN-2 | Linux (WSL) | guarded | required | real-model | scratch home | 0123abc | passed | artifacts/harness/DH-S-21-guarded-wsl.txt |",
		"row: | DH-E-BOOT-2 | Linux (WSL) | guarded | required | no-model | scratch home | 0123abc | passed | artifacts/harness/DH-S-21-guarded-wsl.txt |",
	}, "\n") + "\n"
	if w.String() != want {
		t.Fatalf("rows:\n%s\nwant:\n%s", w.String(), want)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(w.String()), "\n") {
		lines = append(lines, strings.TrimPrefix(l, "row: "))
	}
	src := "# evidence\n\nClosure status: open\n\n## Scenarios\n\n" +
		"| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |\n" +
		"| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n" + strings.Join(lines, "\n") + "\n"
	rec, err := closure.ParseRecord("DH-S-21.md", strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Scenarios.Rows) != len(plan.Scenarios) {
		t.Fatalf("the M3 reader read %d rows, want %d", len(rec.Scenarios.Rows), len(plan.Scenarios))
	}
	for _, r := range rec.Scenarios.Rows {
		e, ok := x.Entry(r.Get("scenario"))
		if !ok || e.Evidence == acceptance.EvidenceUnstated {
			t.Fatalf("the index states no evidence for %s", r.Get("scenario"))
		}
		if r.Get("evidence") != string(e.Evidence) || r.Get("venue") != "guarded" || r.Get("leg") != "required" ||
			r.Get("result") != "passed" || r.Get("artifacts") != record {
			t.Errorf("%s reads evidence %q, venue %q, leg %q, result %q, artifacts %q; want %q, guarded, required, passed, %q",
				r.Get("scenario"), r.Get("evidence"), r.Get("venue"), r.Get("leg"), r.Get("result"), r.Get("artifacts"), e.Evidence, record)
		}
	}
	// No index read and no record written: Evidence and Artifacts stay empty.
	w.Reset()
	(&guardedRun{story: m3Story, lane: guarded.WSL, commit: "0123abcdef", plan: plan}).rows(&w, got, nil)
	if !strings.Contains(w.String(), "row: | DH-E-HUMAN-2 | Linux (WSL) | guarded | required |  | scratch home | 0123abc | passed |  |\n") {
		t.Errorf("rows without an index or a record:\n%s", w.String())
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
	requireSelfGate(t)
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

// A harness:DSH-M4 guarded run is one batch of the story's build stage, on a lane
// the batch runs on; anything else is a usage error before any gate.
func TestGuardedBatchUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--lane", "wsl", "--story", "harness:DSH-M4", "--stage", "DH-S-27"}, "is one batch"},
		{[]string{"--lane", "wsl", "--story", "harness:DSH-M5", "--stage", "DH-S-52"}, "is one batch"},
		{[]string{"--lane", "windows", "--batch", "52.14"}, "does not run on the windows lane"},
		{[]string{"--lane", "wsl", "--batch", "27.9"}, "does not run on the wsl lane"},
		{[]string{"--lane", "wsl", "--batch", "27.8", "--stage", "DH-S-28"}, "not of harness:DSH-M4 DH-S-28"},
		{[]string{"--lane", "wsl", "--batch", "27.8", "--story", "harness:DSH-M2"}, "not a build stage of harness:DSH-M2"},
		{[]string{"--lane", "windows", "--batch", "99.1"}, "--batch"},
		{[]string{"--lane", "wsl", "--story", "harness:DSH-M4", "--stage", "DH-S-32", "--batch", "27.8"}, "not a build stage"},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"guarded", "--evidence", "x.txt"}, tc.args...)
		if code := run(context.Background(), args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q; want 2 naming %q", tc.args, code, stderr.String(), tc.want)
		}
	}
}

// Batch 27.8's rows carry its environment, and each of its four scenarios also
// gets a macOS row reading "not run (macos-return-stage)" (D-2): excluded, never a
// skip; batch 27.9, which impl.md runs on Windows only, gets none.
func TestGuardedBatchRowsExcludeMacOS(t *testing.T) {
	b := guarded.Batches["27.8"]
	g := &guardedRun{lane: guarded.WSL, commit: "0123456789abcdef", batch: &b}
	for _, id := range b.IDs {
		g.plan.Scenarios = append(g.plan.Scenarios, acceptance.Scenario{ID: id})
	}
	var w bytes.Buffer
	g.rows(&w, map[string]string{"DH-E-FS-4": "passed", "DH-E-CLI-1": "passed", "DH-E-CLI-2": "failed"}, nil)
	want := strings.Join([]string{
		"row: | DH-E-FS-4 | Linux (WSL) | guarded | required | scratch home and repository | 0123456 | passed | |",
		"row: | DH-E-CLI-1 | Linux (WSL) | guarded | required | scratch home and repository | 0123456 | passed | |",
		"row: | DH-E-CLI-2 | Linux (WSL) | guarded | required | scratch home and repository | 0123456 | failed | |",
		"row: | DH-E-VIEW-2 | Linux (WSL) | guarded | required | scratch home and repository | 0123456 | not run (no report row) | |",
		"row: | DH-E-FS-4 | macOS | guarded | required |  |  | not run (macos-return-stage) | |",
		"row: | DH-E-CLI-1 | macOS | guarded | required |  |  | not run (macos-return-stage) | |",
		"row: | DH-E-CLI-2 | macOS | guarded | required |  |  | not run (macos-return-stage) | |",
		"row: | DH-E-VIEW-2 | macOS | guarded | required |  |  | not run (macos-return-stage) | |",
	}, "\n") + "\n"
	if w.String() != want {
		t.Errorf("rows:\n%s\nwant:\n%s", w.String(), want)
	}
	b9 := guarded.Batches["27.9"]
	w.Reset()
	(&guardedRun{lane: guarded.Windows, commit: "0123456", batch: &b9, plan: acceptance.Plan{Scenarios: []acceptance.Scenario{{ID: "DH-E-SANDBOX-4"}}}}).rows(&w, nil, nil)
	if strings.Contains(w.String(), "macOS") || !strings.Contains(w.String(), "| DH-E-SANDBOX-4 | Windows | guarded | required | scratch Windows account |") {
		t.Errorf("27.9 rows:\n%s", w.String())
	}
}

// Batch 43.9 runs on both lanes; the Windows lane neither starts nor requires
// DH-E-UISET-4, which OnlyOn binds to the WSL lane, and names it in its log.
func TestGuardedBatch439RequiresUISET4OnWSLOnly(t *testing.T) {
	b := guarded.Batches["43.9"]
	for _, tc := range []struct {
		lane guarded.Lane
		want []string
	}{
		{guarded.WSL, []string{"DH-E-UISET-1", "DH-E-STORAGE-5", "DH-E-UISET-4", "DH-E-UISET-3"}},
		{guarded.Windows, []string{"DH-E-UISET-1", "DH-E-STORAGE-5", "DH-E-UISET-3"}},
	} {
		g := &guardedRun{story: m4Story, stage: "DH-S-43", lane: tc.lane, batch: &b}
		var w bytes.Buffer
		run, err := g.batchRun(b.IDs, func(string) ([]string, error) { return nil, nil }, &w)
		if err != nil || !slices.Equal(run, tc.want) {
			t.Errorf("%s lane runs %v (%v), want %v", tc.lane, run, err, tc.want)
		}
		named := strings.Contains(w.String(), "require: DH-E-UISET-4 runs on the wsl lane only, not on the windows lane\n")
		if named != (tc.lane == guarded.Windows) {
			t.Errorf("%s lane names UISET-4 as the WSL lane's: %v\n%s", tc.lane, named, w.String())
		}
	}
}

// Batch 27.9 starts no scenario from an elevated token or without the scratch
// account's two user directories (fail (preflight: windows-host)), and its
// scenarios gate fails when the after-ACL listing of a directory differs from the
// before-ACL listing, passing only when every listing is unchanged.
func TestGuardedBatch279PreflightAndACL(t *testing.T) {
	b := guarded.Batches["27.9"]
	dirs := []string{t.TempDir(), t.TempDir()}
	roots := strings.Join(dirs, string(os.PathListSeparator))
	medium := func(context.Context) (string, error) {
		return "Mandatory Label\\Medium Mandatory Level Label S-1-16-8192\n", nil
	}
	high := func(context.Context) (string, error) {
		return "Mandatory Label\\High Mandatory Level Label S-1-16-12288\n", nil
	}
	for _, tc := range []struct {
		name   string
		whoami func(context.Context) (string, error)
		roots  string
		want   string
	}{
		{"elevated", high, roots, "S-1-16-12288, an elevated token"},
		{"one directory", medium, dirs[0], "names 1 directories"},
		{"three directories", medium, roots + string(os.PathListSeparator) + t.TempDir(), "names 3 directories"},
		{"missing directory", medium, dirs[0] + string(os.PathListSeparator) + filepath.Join(dirs[0], "none"), "is not a directory"},
		{"ready", medium, roots, ""},
	} {
		g := &guardedRun{batch: &b, whoami: tc.whoami}
		lookup := func(n string) (string, bool) { return tc.roots, n == b.ACLInput }
		errs := g.batchPreflight(context.Background(), lookup, io.Discard)
		err := errors.Join(errs...)
		if tc.want == "" {
			if err != nil || len(g.aclDirs) != 2 {
				t.Errorf("%s: %v, dirs %q; want both directories read", tc.name, err, g.aclDirs)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "fail (preflight: windows-host)") {
			t.Errorf("%s: %v; want a windows-host preflight failure naming %q", tc.name, err, tc.want)
		}
	}

	root := t.TempDir()
	mod := filepath.Join(root, "src", "harness")
	c := &Config{Root: root, Modules: []string{mod}, Go: "go"}
	sandbox4 := acceptance.Scenario{ID: "DH-E-SANDBOX-4", Test: "TestSandboxPrepareAndCleanup", File: "src/harness/internal/testkit/scenarios/sandbox_acl_scenario_test.go"}
	for _, leak := range []bool{true, false} {
		calls := map[string]int{}
		g := &guardedRun{stage: "DH-S-27", lane: guarded.Windows, batch: &b, commit: "abcdef0", scratch: t.TempDir(), aclDirs: dirs,
			plan: acceptance.Plan{Scenarios: []acceptance.Scenario{sandbox4}},
			acl: func(_ context.Context, dir string) (string, error) {
				calls[dir]++
				l := dir + " BUILTIN\\Users:(RX)\r\n"
				if leak && dir == dirs[1] && calls[dir] == 2 {
					l += "     S-1-15-3-1024:(OI)(CI)(M)\r\n"
				}
				return l, nil
			},
			goTest: func(context.Context, *Config, string, []string, []string, io.Writer) (string, error) {
				return "--- PASS: TestSandboxPrepareAndCleanup (1.00s)\nPASS\n", nil
			}}
		var w bytes.Buffer
		err := g.scenarios(context.Background(), c, &w)
		if calls[dirs[0]] != 2 || calls[dirs[1]] != 2 {
			t.Errorf("leak %v: ACL listed %v; want each directory before and after", leak, calls)
		}
		if leak && (err == nil || !strings.Contains(err.Error(), "S-1-15-3-1024:(OI)(CI)(M)") || !strings.Contains(w.String(), "acl after: "+dirs[1])) {
			t.Errorf("a grant left behind: %v\n%s", err, w.String())
		}
		if !leak && (err != nil || !strings.Contains(w.String(), "equals the listing before on all 2 directories")) {
			t.Errorf("unchanged listings: %v\n%s", err, w.String())
		}
	}
}

// Batch 46.7 starts no scenario for an administrator, an elevated token, or a
// machine with dsh on PATH or installed (fail (preflight: windows-host |
// clean-vm)); a standard user on a clean machine passes.
func TestGuardedBatch467StandardUserCleanMachine(t *testing.T) {
	b := guarded.Batches["46.7"]
	user := "BUILTIN\\Users Alias S-1-5-32-545\r\nMandatory Label\\Medium Mandatory Level Label S-1-16-8192\r\n"
	clean, local := t.TempDir(), t.TempDir()
	dirty := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirty, "dsh.exe"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, groups, path string
		want               []string
	}{
		{"standard user, clean", user, clean, nil},
		{"filtered administrator", user + "BUILTIN\\Administrators Alias S-1-5-32-544 Group used for deny only\r\n", clean, []string{"fail (preflight: windows-host)", "standard user"}},
		{"elevated", user + "Mandatory Label\\High Mandatory Level Label S-1-16-12288\r\n", clean, []string{"fail (preflight: windows-host)", "elevated token"}},
		{"dsh on PATH", user, clean + string(os.PathListSeparator) + dirty, []string{"fail (preflight: clean-vm)", filepath.Join(dirty, "dsh.exe")}},
	} {
		g := &guardedRun{batch: &b, whoami: func(context.Context) (string, error) { return tc.groups, nil }}
		env := map[string]string{"PATH": tc.path, "LOCALAPPDATA": local}
		var w bytes.Buffer
		err := errors.Join(g.batchPreflight(context.Background(), func(n string) (string, bool) { v, ok := env[n]; return v, ok }, &w)...)
		if tc.want == nil {
			if err != nil || !strings.Contains(w.String(), "a standard user") || !strings.Contains(w.String(), "a clean machine") {
				t.Errorf("%s: %v\n%s", tc.name, err, w.String())
			}
			continue
		}
		for _, want := range tc.want {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v; want %q", tc.name, err, want)
			}
		}
	}
}

// Batch 35.7 starts no scenario when the OS keychain does not store, return and
// delete a probe item (fail (preflight: os-keychain)), and its record fails the
// secret scan when a known key value is written into it (M4-C-4, SP-11).
func TestGuardedBatch357KeychainPreflightAndSecretScan(t *testing.T) {
	b := guarded.Batches["35.7"]
	for _, tc := range []struct {
		name  string
		probe func(context.Context) error
		want  string
	}{
		{"no keychain", func(context.Context) error { return errors.New("secret-tool store: exit status 1: no Secret Service") }, "no Secret Service"},
		{"ready", func(context.Context) error { return nil }, ""},
	} {
		g := &guardedRun{batch: &b, keychain: tc.probe}
		var w bytes.Buffer
		err := errors.Join(g.batchPreflight(context.Background(), func(string) (string, bool) { return "", false }, &w)...)
		if tc.want == "" {
			if err != nil || !strings.Contains(w.String(), "stored, read back, deleted and verified gone a probe item") {
				t.Errorf("%s: %v\n%s", tc.name, err, w.String())
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "fail (preflight: os-keychain)") {
			t.Errorf("%s: %v; want an os-keychain preflight failure naming %q", tc.name, err, tc.want)
		}
	}
	if b9 := guarded.Batches["27.9"]; errors.Join((&guardedRun{batch: &b9, whoami: func(context.Context) (string, error) { return "S-1-16-8192", nil },
		keychain: func(context.Context) error { t.Error("batch 27.9 probed the keychain"); return nil }}).batchPreflight(context.Background(),
		func(string) (string, bool) { return t.TempDir() + string(os.PathListSeparator) + t.TempDir(), true }, io.Discard)...) != nil {
		t.Error("batch 27.9's preflight failed")
	}

	// With no probe set, the preflight is the product's keychain test, run with
	// its env switch: only its PASS passes; a skip, a mismatched or unreadable
	// read-back, a failed cleanup or a failed run fails the preflight.
	root := t.TempDir()
	c := &Config{Root: root, Modules: []string{filepath.Join(root, "src", "harness")}, Go: "go"}
	for _, tc := range []struct {
		name, out string
		runErr    error
		want      string
	}{
		{"pass", "--- PASS: TestSystemKeychainPreflight (0.01s)\nok\n", nil, ""},
		{"skip", "--- SKIP: TestSystemKeychainPreflight (0.00s)\n", nil, "skipped"},
		{"other value", "os-keychain: read back: the keychain returns a different value than was stored\n--- FAIL: TestSystemKeychainPreflight (0.01s)\n", errors.New("exit status 1"), "did not pass"},
		{"cleanup", "os-keychain: verify gone: dsh/probe-guarded-1: dbus: no reply\n--- FAIL: TestSystemKeychainPreflight (0.01s)\n", errors.New("exit status 1"), "exit status 1"},
	} {
		var env, args []string
		g := &guardedRun{batch: &b, goTest: func(_ context.Context, _ *Config, dir string, e, a []string, _ io.Writer) (string, error) {
			env, args = e, a
			return tc.out, tc.runErr
		}}
		err := g.keychainPreflight(context.Background(), c, io.Discard)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if !slices.Contains(env, KeychainPreflightEnv+"=1") || !slices.Contains(args, "^"+KeychainPreflightTest+"$") || args[len(args)-1] != "./internal/human/secret/keychain" {
			t.Errorf("%s: env %v args %v", tc.name, env, args)
		}
	}

	// DH-E-STORE-1 runs in its feedback form only: the takeover form DH-S-16
	// runs does not stand in for it.
	takeover := acceptance.Scenario{ID: "DH-E-STORE-1", Test: "TestTwoProcessesShareOneHomeWithOneWriter"}
	feedbackForm := acceptance.Scenario{ID: "DH-E-STORE-1", Test: guarded.FeedbackFormTest}
	form := b.Forms["DH-E-STORE-1"]
	all := []acceptance.Scenario{takeover}
	if _, err := pickScenario(all, nil, "DH-E-STORE-1", form); err == nil || !strings.Contains(err.Error(), "the form the batch runs") {
		t.Errorf("the takeover form alone: %v; want no scenario test of the feedback form", err)
	}
	// A form is looked up only among the variants, so a plain test of that
	// name does not stand in for it either.
	if _, err := pickScenario([]acceptance.Scenario{takeover, feedbackForm}, nil, "DH-E-STORE-1", form); err == nil {
		t.Errorf("the form as a plain test: picked; want refused")
	}
	if sc, err := pickScenario(all, []acceptance.Scenario{feedbackForm}, "DH-E-STORE-1", form); err != nil || sc != feedbackForm {
		t.Errorf("both forms: %+v, %v; want the feedback form", sc, err)
	}
	if sc, err := pickScenario(all, []acceptance.Scenario{feedbackForm}, "DH-E-STORE-1", ""); err != nil || sc != takeover {
		t.Errorf("no form: %+v, %v; want the scenario test", sc, err)
	}

	const key = "vendor-test-account-key-0123456789"
	lookup := func(n string) (string, bool) { return key, n == "OPENAI_API_KEY" }
	for _, leak := range []bool{true, false} {
		rec := filepath.Join(t.TempDir(), "DH-S-35.txt")
		body := "row: | DH-E-LLM-6 | Windows | guarded | required | scratch homes | 0123456 | passed | |\n"
		if leak {
			body += "scenario log: Authorization: Bearer " + key + "\n"
		}
		if err := os.WriteFile(rec, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var w bytes.Buffer
		err := guardedSecretScan(rec, lookup)(&w)
		if leak && (err == nil || !strings.Contains(w.String(), "secrets: FAILED") || strings.Contains(w.String(), key)) {
			t.Errorf("a leaked key: %v\n%s", err, w.String())
		}
		if !leak && (err != nil || !strings.Contains(w.String(), "secrets: passed")) {
			t.Errorf("a clean record: %v\n%s", err, w.String())
		}
	}
}

// Batch 28.3 starts no scenario when the ssh alias is unset or the account does
// not answer (fail (preflight: ssh-scratch-account)), and its scenarios gate fails
// when the scratch account's home after the run differs from before.
func TestGuardedBatch283PreflightAndRemoteListing(t *testing.T) {
	b := guarded.Batches["28.3"]
	refuse := func(context.Context, string, string) (string, error) {
		return "", errors.New("Host key verification failed.")
	}
	answer := func(_ context.Context, alias, remote string) (string, error) {
		if alias != "e3" || remote != "true" {
			t.Errorf("preflight ran %q on %q", remote, alias)
		}
		return "", nil
	}
	for _, tc := range []struct {
		name, alias string
		ssh         func(context.Context, string, string) (string, error)
		want        string
	}{
		{"unset", "", answer, "DSH_SSH_HOST_ALIAS is unset"},
		{"option", "-oProxyCommand=x", answer, "starts with"},
		{"unreachable", "e3", refuse, "Host key verification failed"},
		{"ready", "e3", answer, ""},
	} {
		g := &guardedRun{batch: &b, ssh: tc.ssh}
		lookup := func(n string) (string, bool) { return tc.alias, n == b.SSHHostInput }
		err := errors.Join(g.batchPreflight(context.Background(), lookup, io.Discard)...)
		if tc.want == "" {
			if err != nil || g.sshHost != "e3" {
				t.Errorf("%s: %v, host %q", tc.name, err, g.sshHost)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "fail (preflight: ssh-scratch-account)") || g.sshHost != "" {
			t.Errorf("%s: %v; want an ssh-scratch-account preflight failure naming %q", tc.name, err, tc.want)
		}
	}

	root := t.TempDir()
	c := &Config{Root: root, Modules: []string{filepath.Join(root, "src", "harness")}, Go: "go"}
	fs5 := acceptance.Scenario{ID: "DH-E-FS-5", Test: "TestRemoteFileTools", File: "src/harness/internal/testkit/scenarios/ssh_scenario_test.go"}
	for _, leak := range []bool{true, false} {
		calls := 0
		g := &guardedRun{stage: "DH-S-28", lane: guarded.WSL, batch: &b, commit: "abcdef0", scratch: t.TempDir(), sshHost: "e3",
			plan: acceptance.Plan{Scenarios: []acceptance.Scenario{fs5}},
			ssh: func(_ context.Context, _, remote string) (string, error) {
				if remote != guarded.ScratchListing {
					t.Errorf("listing ran %q", remote)
				}
				calls++
				l := "./.dsh\n./.dsh/bin\n"
				if leak && calls == 2 {
					l += "./.dsh/run/lost-1\n"
				}
				return l, nil
			},
			goTest: func(context.Context, *Config, string, []string, []string, io.Writer) (string, error) {
				return "--- PASS: TestRemoteFileTools (1.00s)\nPASS\n", nil
			}}
		var w bytes.Buffer
		err := g.scenarios(context.Background(), c, &w)
		if calls != 2 {
			t.Errorf("leak %v: listed %d times; want before and after", leak, calls)
		}
		if leak && (err == nil || !strings.Contains(err.Error(), "./.dsh/run/lost-1") || !strings.Contains(w.String(), "remote after: ssh e3:~: ./.dsh/run/lost-1")) {
			t.Errorf("a file left behind: %v\n%s", err, w.String())
		}
		if !leak && (err != nil || !strings.Contains(w.String(), "equals the listing before")) {
			t.Errorf("unchanged listings: %v\n%s", err, w.String())
		}
	}
}

// The entry gate of a harness:DSH-M4 batch is the stage's impl.md entry line with
// the step: 27.8 refuses naming DH-S-21 and DH-S-24 besides DH-S-26 and DH-S-13
// over a tree where none is built, 27.9 names only the stage's own, and both are
// admitted once built-through reaches them.
func TestGuardedM4EntryReadsTheStep(t *testing.T) {
	tree := func(through string) string {
		root := t.TempDir()
		dir := filepath.Join(root, "test", "harness")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		index := "built-through: " + through + "\nstages:\n  DH-S-27: []\n"
		if err := os.WriteFile(filepath.Join(dir, "acceptance-index.yaml"), []byte(index), 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}
	open := tree("DH-S-11")
	for step, want := range map[string][]string{"27.8": {"DH-S-26", "DH-S-13", "DH-S-21", "DH-S-24"}, "27.9": {"DH-S-26", "DH-S-13"}} {
		b := guarded.Batches[step]
		gate := (&guardedRun{story: m4Story, stage: "DH-S-27", batch: &b}).gates(&Config{Root: open})[0]
		var w bytes.Buffer
		err := gate.Run(context.Background(), &w)
		if err == nil || !strings.Contains(err.Error(), "DH-S-27 step "+step+" refused") || strings.Count(w.String(), "entry: blocker: ") != len(want) {
			t.Errorf("%s: %v\n%s\nwant a refusal with %d blockers", step, err, w.String(), len(want))
		}
		for _, s := range want {
			if !strings.Contains(w.String(), "entry needs "+s+" built") {
				t.Errorf("%s: blockers do not name %s:\n%s", step, s, w.String())
			}
		}
		ok := (&guardedRun{story: m4Story, stage: "DH-S-27", batch: &b}).gates(&Config{Root: tree("DH-S-26")})[0]
		if err := ok.Run(context.Background(), io.Discard); err != nil {
			t.Errorf("%s with built-through DH-S-26: %v; want admitted", step, err)
		}
	}
}

// Batch 52.14's hosted IDs are recorded dropped when nobody named their service,
// start once its discovery document loads, and stop the whole batch when it does
// not; no line prints the service's address.
func TestGuardedBatch5214Provided(t *testing.T) {
	b := guarded.Batches["52.14"]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-protected-resource" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"authorization_servers": ["https://issuer.example"]}`)
	}))
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	defer srv.Close()
	// It resets the connection in the middle of its answer.
	reset := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{")
		time.Sleep(100 * time.Millisecond) // the client has the header by then
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		conn.Close()
	}))
	defer reset.Close()
	for _, tc := range []struct {
		name, url string
		run       []string
		log, err  string
	}{
		{"unset", "", []string{"DH-E-BOOT-5", "DH-E-EXT-3"}, "is unset: nobody provided it; DH-E-CONNECT-3, DH-E-UISET-5 start nothing\n", ""},
		{"served", srv.URL, b.IDs, "the discovery document of " + guarded.HostedMCPInput + " loads\n", ""},
		{"unreachable", gone.URL, nil, "preflight: service:hosted-oauth-mcp: fail (preflight: hosted-oauth-mcp): the discovery document of " + guarded.HostedMCPInput + " did not load\n", "no scenario is started: batch 52.14: fail (preflight: hosted-oauth-mcp)"},
		{"reset in its answer", reset.URL, nil, "preflight: service:hosted-oauth-mcp: fail (preflight: hosted-oauth-mcp): the discovery document of " + guarded.HostedMCPInput + " did not load\n", "no scenario is started: batch 52.14: fail (preflight: hosted-oauth-mcp)"},
	} {
		g := &guardedRun{story: closure.M5Story, stage: "DH-S-52", lane: guarded.WSL, batch: &b, record: "r.txt", kind: closure.RunKindRehearsal}
		var w bytes.Buffer
		run, err := g.provided(t.Context(), b.IDs, func(string) (string, bool) { return tc.url, tc.url != "" }, &w)
		if !slices.Equal(run, tc.run) || !strings.Contains(w.String(), tc.log) || (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: runs %v (%v)\n%s", tc.name, run, err, w.String())
		}
		if all := w.String() + fmt.Sprint(err); tc.url != "" && strings.Contains(all, strings.TrimPrefix(tc.url, "http://")) {
			t.Errorf("%s: the service's address is printed: %s", tc.name, all)
		}
		// The rows: what ran names its programs and account class, what did not
		// names neither.
		var want []string
		got, ev := map[string]string{}, []string{"TestOther: versions: Other 9"}
		row := func(id, cells string) {
			want = append(want, "row: | "+id+" | 52.14 | "+guarded.WSL.Variant()+" | guarded | "+b.Environment+" | 0123456 | "+cells+" | wsl | rehearsal | r.txt |\n")
		}
		switch tc.name {
		case "unset":
			got["DH-E-BOOT-5"] = "passed"
			ev = append(ev, "Test0: versions: Claude Code 2.1; Chromium 150.0.7000.9; Python 3.12.3")
			row("DH-E-BOOT-5", "passed | r.txt | Claude Code 2.1; Chromium 150.0.7000.9; Python 3.12.3 | signed-in-route")
			row("DH-E-EXT-3", "not run (no report row) | r.txt |  | none")
			row("DH-E-CONNECT-3", "dropped (environment unavailable: hosted-oauth-mcp) | [preflight record](r.txt#preflight) |  | none")
			row("DH-E-UISET-5", "dropped (environment unavailable: hosted-oauth-mcp) | [preflight record](r.txt#preflight) |  | none")
		case "served":
			got["DH-E-EXT-3"], got["DH-E-CONNECT-3"], got["DH-E-UISET-5"] = "skipped", "passed", "failed"
			ev = append(ev, "Test2: versions: Chromium 150.0.7000.9", "Test2: versions: Chromium 150.0.7000.9")
			row("DH-E-EXT-3", "skipped | r.txt |  | none")
			row("DH-E-CONNECT-3", "passed | r.txt | Chromium 150.0.7000.9 | hosted test account")
			row("DH-E-UISET-5", "fail | r.txt |  | hosted test account")
		}
		g.commit = "0123456789abcdef"
		for i, id := range run {
			g.plan.Scenarios = append(g.plan.Scenarios, acceptance.Scenario{ID: id, Test: fmt.Sprintf("Test%d", i)})
		}
		w.Reset()
		g.rows(&w, got, ev)
		for _, want := range want {
			if !strings.Contains(w.String(), want) {
				t.Errorf("rows:\n%s\nwant %s", w.String(), want)
			}
		}
	}
}

// fixture547 is a run of batch 54.7 whose outside services all answer, each through a
// fake: in holds its inputs, all of them named, asked counts the questions to the code
// hosts' clients and answers those to Codex about itself and its answer.
type fixture547 struct {
	*guardedRun
	in             map[string]string
	asked, answers int
}

const (
	gitHubOK = "preflight: service:github-test-repo: gh is signed in and sees the repository of " + guarded.GitHubRepoInput + "\n"
	gitLabOK = "preflight: service:gitlab-test-repo: glab is signed in and sees the repository of " + guarded.GitLabRepoInput + "\n"
	proxyOK  = "preflight: service:tls-proxy: the proxy recorded the probe and one request of each signed-in client\n"
	codexOK  = "preflight: service:codex: Codex 0.153.4 is signed in and answered a real prompt\n"
	unset547 = " is unset: nobody provided it; DH-E-XFORGE-3 start nothing\n"
	idle547  = " is set; not asked: no scenario that needs it starts\n"
)

// marker547 is what a fake client prints or names and no output may hold.
const marker547 = "MARKER-547"

func new547(t *testing.T) *fixture547 {
	t.Helper()
	b := guarded.Batches["54.7"]
	f := &fixture547{in: map[string]string{
		guarded.GitHubRepoInput: "o/scratch", guarded.GitLabRepoInput: "g/scratch", guarded.TLSProxyInput: "http://127.0.0.1:9",
		guarded.CodexInput: file547(t, "codex.exe", "MZ"),
	}}
	f.guardedRun = &guardedRun{story: closure.M5Story, stage: "DH-S-54", lane: guarded.WSL, batch: &b, record: "r.txt", commit: "0123456789", scratch: t.TempDir(),
		runVersion: func(context.Context, string, ...string) (string, error) { return "codex-cli 0.153.4\n", nil },
		runClient:  f.client("", ""),
		runIn: func(_ context.Context, _ []string, _ string, args ...string) error {
			f.answers++
			return write547(args, word547(args))
		},
		checkProxy: func(context.Context, func(string) (string, bool), []string) error { return nil },
	}
	return f
}

// client fails each question of a client, "gh", "glab" or "both", that begins with
// arg; Codex's own sign-in always succeeds.
func (f *fixture547) client(fails, arg string) func(context.Context, string, ...string) error {
	return func(_ context.Context, name string, args ...string) error {
		if name != "gh" && name != "glab" {
			f.answers++
			return nil
		}
		f.asked++
		if (fails == name || fails == "both") && args[0] == arg {
			return errors.New(marker547 + ": exit status 1")
		}
		return nil
	}
}

func (f *fixture547) ask(ctx context.Context, w io.Writer) ([]string, error) {
	return f.provided(ctx, f.batch.IDs, func(n string) (string, bool) { v, ok := f.in[n]; return v, ok }, w)
}

func file547(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// word547 is the word the prompt asks for, write547 the message that answers it.
func word547(args []string) string { return strings.Fields(args[len(args)-1])[5] }

func write547(args []string, message string) error {
	return os.WriteFile(args[slices.Index(args, "--output-last-message")+1], []byte(message), 0o600)
}

// failed547 checks a preflight that failed: nothing starts, no row is recorded, and
// the line of service is the one failure.
func failed547(t *testing.T, name string, f *fixture547, run []string, err error, out, service, reason string) {
	t.Helper()
	fail := "fail (preflight: " + service + ")"
	if err == nil || !strings.Contains(err.Error(), "no scenario is started") || !strings.Contains(err.Error(), fail) || run != nil || len(f.out) != 0 {
		t.Errorf("%s: runs %v, records %+v: %v; want %s", name, run, f.out, err, fail)
	}
	if want := "preflight: service:" + service + ": " + fail + ": " + reason + "\n"; strings.Count(out, "service:"+service+":") != 1 || !strings.Contains(out, want) {
		t.Errorf("%s: printed\n%s\nwant one line %s", name, out, want)
	}
	for _, v := range f.in {
		if strings.Contains(out+fmt.Sprint(err), v) {
			t.Errorf("%s: an input's value is printed: %s%v", name, out, err)
		}
	}
}

// finish runs the scenarios of run with a fake go test that reports each passed, with
// its listings unless skip names it, and returns what was printed, the -run pattern
// and the required IDs.
func (f *fixture547) finish(t *testing.T, run []string, skip string) (out, pattern, required string, err error) {
	t.Helper()
	root := t.TempDir()
	mod := filepath.Join(root, "src", "harness")
	for _, id := range run {
		f.plan.Scenarios = append(f.plan.Scenarios, acceptance.Scenario{ID: id, Test: "Test" + strings.ReplaceAll(id, "-", ""), File: "src/harness/internal/testkit/scenarios/a_scenario_test.go"})
	}
	f.goTest = func(_ context.Context, _ *Config, _ string, env, args []string, _ io.Writer) (string, error) {
		pattern = args[slices.Index(args, "-run")+1]
		var log, report strings.Builder
		for _, s := range f.plan.Scenarios {
			fmt.Fprintf(&log, "=== RUN   %s\n", s.Test)
			for _, l := range f.batch.Listings[s.ID] {
				what := ": a"
				if strings.HasPrefix(l, "worktrees") {
					what = `: a: "/r/a 1 [main]"`
				} else if strings.HasPrefix(l, "branches") {
					what = `: a: ["main 1"]`
				}
				if s.ID != skip {
					fmt.Fprintf(&log, "    a_test.go:1: evidence: %s%s\n", l, what)
				}
			}
			fmt.Fprintf(&log, "--- PASS: %s (0.00s)\n", s.Test)
			fmt.Fprintf(&report, `{"kind":"scenario","id":%q,"result":"passed"}`+"\n", s.ID)
		}
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, acceptance.RequireEnv+"="); ok {
				required = v
			}
			if v, ok := strings.CutPrefix(kv, "DSH_SCENARIO_REPORT="); ok {
				if err := os.WriteFile(v, []byte(report.String()), 0o600); err != nil {
					t.Error(err)
				}
			}
		}
		return log.String(), nil
	}
	var w bytes.Buffer
	err = f.scenarios(t.Context(), &Config{Root: root, Modules: []string{mod}, Go: "go"}, &w)
	return w.String(), pattern, required, err
}

// dropped547 checks that id alone was left out of a batch that completed: one row,
// and no place among the scenarios that started.
func dropped547(t *testing.T, name string, f *fixture547, run []string, id, service string) {
	t.Helper()
	row := closure.DroppedEnvironment(service)
	if n := slices.IndexFunc(f.out, func(e guarded.Excluded) bool { return e.ID == id && e.Row == row }); n < 0 || slices.Contains(run, id) ||
		slices.ContainsFunc(slices.Delete(slices.Clone(f.out), n, n+1), func(e guarded.Excluded) bool { return e.ID == id }) {
		t.Fatalf("%s: runs %v, records %+v; want one row %s of %s", name, run, f.out, row, id)
	}
	out, pattern, required, err := f.finish(t, run, "")
	if err != nil || strings.Count(out, row+" |") != 1 || strings.Contains(pattern, strings.ReplaceAll(id, "-", "")) || strings.Contains(required, id) || !strings.Contains(required, run[0]) {
		t.Errorf("%s: pattern %s, required %s: %v\n%s", name, pattern, required, err, out)
	}
}

// Each service of batch 54.7 has one line of its own, and only a missing one drops
// DH-E-XFORGE-3: a client that fails stops the batch (P-279 (2)).
func TestGuardedBatch547Provided(t *testing.T) {
	ids := guarded.Batches["54.7"].IDs
	four := ids[:4]
	const (
		gitHub   = "preflight: service:github-test-repo: "
		gitLab   = "preflight: service:gitlab-test-repo: "
		noProxy  = "preflight: service:tls-proxy: " + guarded.TLSProxyInput + unset547
		gitHubNo = gitHub + "fail (preflight: github-test-repo): gh auth status failed\n"
	)
	for _, tc := range []struct {
		name, github, gitlab, proxy string
		fails, arg                  string
		run                         []string
		asked                       int
		lines                       []string
		dropped                     string
		errs                        []string
	}{
		{"neither", "", "", "", "", "", four, 0, []string{gitHub + guarded.GitHubRepoInput + unset547, gitLab + guarded.GitLabRepoInput + unset547, noProxy}, "github-test-repo", nil},
		{"github alone", "o/scratch", "", "", "", "", four, 0, []string{gitHub + guarded.GitHubRepoInput + idle547, gitLab + guarded.GitLabRepoInput + unset547, noProxy}, "gitlab-test-repo", nil},
		{"gitlab alone", "", "g/scratch", "", "", "", four, 0, []string{gitHub + guarded.GitHubRepoInput + unset547, gitLab + guarded.GitLabRepoInput + idle547, noProxy}, "github-test-repo", nil},
		{"both", "o/scratch", "g/scratch", "http://p:1", "", "", ids, 4, []string{gitHubOK, gitLabOK, proxyOK}, "", nil},
		{"gh signed out", "o/scratch", "g/scratch", "http://p:1", "gh", "auth", nil, 3, []string{gitHubNo, gitLabOK, proxyOK}, "", []string{"github-test-repo"}},
		{"glab signed out", "o/scratch", "g/scratch", "http://p:1", "glab", "auth", nil, 3, []string{gitHubOK, gitLab + "fail (preflight: gitlab-test-repo): glab auth status failed\n", proxyOK}, "", []string{"gitlab-test-repo"}},
		{"both signed out", "o/scratch", "g/scratch", "http://p:1", "both", "auth", nil, 2, []string{gitHubNo, gitLab + "fail (preflight: gitlab-test-repo): glab auth status failed\n", proxyOK}, "", []string{"github-test-repo", "gitlab-test-repo"}},
		{"glab does not see the repository", "o/scratch", "g/scratch", "http://p:1", "glab", "repo", nil, 4, []string{gitHubOK, gitLab + "fail (preflight: gitlab-test-repo): glab repo view failed\n", proxyOK}, "", []string{"gitlab-test-repo"}},
	} {
		f := new547(t)
		f.in[guarded.GitHubRepoInput], f.in[guarded.GitLabRepoInput], f.in[guarded.TLSProxyInput] = tc.github, tc.gitlab, tc.proxy
		f.runClient = f.client(tc.fails, tc.arg)
		var w bytes.Buffer
		run, err := f.ask(t.Context(), &w)
		if want := codexOK + strings.Join(tc.lines, ""); w.String() != want {
			t.Errorf("%s: printed\n%s\nwant\n%s", tc.name, w.String(), want)
		}
		if !slices.Equal(run, tc.run) || f.asked != tc.asked || (err != nil) != (len(tc.errs) > 0) {
			t.Errorf("%s: runs %v after %d questions: %v", tc.name, run, f.asked, err)
		}
		for _, service := range tc.errs {
			if !strings.Contains(err.Error(), "no scenario is started") || !strings.Contains(err.Error(), "fail (preflight: "+service+")") {
				t.Errorf("%s: %v; want the failure of %s", tc.name, err, service)
			}
		}
		if all := w.String() + fmt.Sprint(err); strings.Contains(all, "scratch") || strings.Contains(all, marker547) {
			t.Errorf("%s: the repository or the client's error is printed: %s", tc.name, all)
		}
		var rows []guarded.Excluded
		if tc.dropped != "" {
			rows = []guarded.Excluded{{ID: "DH-E-XFORGE-3", Row: closure.DroppedEnvironment(tc.dropped)}}
		}
		if !slices.Equal(f.out, rows) {
			t.Errorf("%s: recorded %+v, want %+v", tc.name, f.out, rows)
		}
	}

	f := new547(t)
	f.in[guarded.CodexInput] = ""
	ctx, cancel := context.WithCancel(t.Context())
	f.runClient = func(context.Context, string, ...string) error { cancel(); return ctx.Err() }
	var w bytes.Buffer
	if run, err := f.ask(ctx, &w); !errors.Is(err, context.Canceled) || run != nil || len(f.out) != 0 || strings.Contains(w.String(), "fail (") {
		t.Errorf("a cancelled run: runs %v, records %+v: %v\n%s", run, f.out, err, w.String())
	}
}

// cancelAt cancels a run when it prints text.
type cancelAt struct {
	bytes.Buffer
	text   string
	cancel context.CancelFunc
}

func (c *cancelAt) Write(p []byte) (int, error) {
	if strings.Contains(string(p), c.text) {
		c.cancel()
	}
	return c.Buffer.Write(p)
}

// A run cancelled while no service is asked records nothing either, whether it was
// cancelled before the first service or at the last (P-286 (3) (4)).
func TestGuardedBatch547CancelledUnasked(t *testing.T) {
	for _, tc := range []struct {
		name, at string
		lines    int
	}{
		{"before the first service", "", 0},
		{"at the first service", "service:codex:", 1},
		{"at the last service", "service:tls-proxy:", 4},
	} {
		f := new547(t)
		clear(f.in)
		ctx, cancel := context.WithCancel(t.Context())
		w := &cancelAt{text: tc.at, cancel: cancel}
		if tc.at == "" {
			cancel()
		}
		run, err := f.ask(ctx, w)
		cancel()
		if !errors.Is(err, context.Canceled) || run != nil || len(f.out) != 0 || strings.Count(w.String(), "\n") != tc.lines {
			t.Errorf("%s: runs %v, records %+v: %v\n%s", tc.name, run, f.out, err, w.String())
		}
	}
}

// The runner asks the real glab in guarded.ClientEnv: a stand-in on PATH fails when
// it is sent to another host.
func TestGuardedBatch547ClientEnv(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"glab":     "#!/bin/sh\n[ \"$GITLAB_API_HOST\" = gitlab.com ]\n",
		"glab.cmd": "@if not \"%GITLAB_API_HOST%\"==\"gitlab.com\" exit /b 1\r\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITLAB_API_HOST", "other.example")
	if err := (&guardedRun{}).askClient(t.Context(), "glab", "auth", "status"); err != nil {
		t.Errorf("glab is asked in the inherited environment: %v", err)
	}
}

// Without the recording proxy DH-E-XFORGE-3 is dropped and the batch completes; a
// named one that fails its check stops the batch, and only a signed-in client is
// asked through it (P-279 (2a)).
func TestGuardedBatch547Proxy(t *testing.T) {
	others := []string{guarded.ProxyCAInput, guarded.ProxyLogInput, guarded.ProxyProbeInput}
	for _, tc := range []struct {
		name, github, service string
		others                bool
	}{
		{"no proxy", "o/scratch", "tls-proxy", false},
		{"no proxy, but its other inputs", "o/scratch", "tls-proxy", true},
		{"no proxy and no GitHub repository", "", "github-test-repo", false},
	} {
		f := new547(t)
		f.in[guarded.GitHubRepoInput], f.in[guarded.TLSProxyInput], f.in[guarded.CodexInput] = tc.github, "", ""
		f.runClient = f.client("both", "auth")
		if tc.others {
			for _, name := range others {
				f.in[name] = marker547
			}
		}
		var w bytes.Buffer
		run, err := f.ask(t.Context(), &w)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		first := "preflight: service:github-test-repo: " + guarded.GitHubRepoInput + idle547
		if tc.github == "" {
			first = "preflight: service:github-test-repo: " + guarded.GitHubRepoInput + unset547
		}
		for _, line := range []string{first, "preflight: service:gitlab-test-repo: " + guarded.GitLabRepoInput + idle547, "preflight: service:tls-proxy: " + guarded.TLSProxyInput + unset547} {
			if !strings.Contains(w.String(), line) {
				t.Errorf("%s: printed\n%s\nwant %s", tc.name, w.String(), line)
			}
		}
		if f.asked != 0 || strings.Contains(w.String(), "fail (preflight:") {
			t.Errorf("%s: %d questions\n%s", tc.name, f.asked, w.String())
		}
		dropped547(t, tc.name, f, run, "DH-E-XFORGE-3", tc.service)
	}

	// The real check, on inputs that end it before any client is asked.
	for _, tc := range []struct{ input, value, reason string }{
		{guarded.ProxyLogInput, "", guarded.ProxyLogInput + " is unset"},
		{guarded.TLSProxyInput, "http://" + marker547, guarded.TLSProxyInput + " is not http://host:port"},
	} {
		f := new547(t)
		f.checkProxy = nil
		for _, name := range others {
			f.in[name] = marker547
		}
		f.in[tc.input] = tc.value
		delete(f.in, guarded.CodexInput)
		var w bytes.Buffer
		run, err := f.ask(t.Context(), &w)
		for name, v := range f.in { // an empty value is in every text
			if v == "" {
				delete(f.in, name)
			}
		}
		failed547(t, tc.reason, f, run, err, w.String(), "tls-proxy", tc.reason)
	}

	var through []string
	f := new547(t)
	f.runClient = f.client("glab", "auth")
	f.checkProxy = func(_ context.Context, _ func(string) (string, bool), clients []string) error {
		through = clients
		return nil
	}
	var w bytes.Buffer
	run, err := f.ask(t.Context(), &w)
	failed547(t, "glab signed out", f, run, err, w.String(), "gitlab-test-repo", "glab auth status failed")
	if !slices.Equal(through, []string{"gh"}) || strings.Contains(fmt.Sprint(err), "tls-proxy") || !strings.Contains(w.String(), proxyOK) {
		t.Errorf("glab signed out: %q asked through the proxy: %v\n%s", through, err, w.String())
	}
}

// A file that is no supported Codex drops DH-E-SUBAGENT-7 and the batch completes;
// one that cannot be checked, is signed out or does not answer a real prompt stops
// the batch (P-279 (4)).
func TestGuardedBatch547Codex(t *testing.T) {
	const id = "DH-E-SUBAGENT-7"
	version := func(out string, err error) func(context.Context, string, ...string) (string, error) {
		return func(context.Context, string, ...string) (string, error) { return out, err }
	}
	// Both test repositories are unset, so that Codex alone decides.
	codex := func(path string) *fixture547 {
		f := new547(t)
		clear(f.in)
		f.in[guarded.CodexInput] = path
		return f
	}
	exe := file547(t, "codex.exe", "MZ")
	for _, tc := range []struct{ path, version, reason string }{
		{file547(t, "codex.cmd", "@echo off"), "", "it is a shim"},
		{file547(t, "codex", "#!/bin/sh\n"), "", "it is a script"},
		{exe, "codex-cli 0.153.0-alpha.6\n", "version 0.153.0-alpha.6 is below 0.153.4"},
	} {
		f := codex(tc.path)
		f.runVersion = version(tc.version, nil)
		var w bytes.Buffer
		run, err := f.ask(t.Context(), &w)
		want := "preflight: service:codex: " + guarded.CodexInput + " names no supported Codex: " + tc.reason + "; " + id + " start nothing\n"
		if err != nil || f.answers != 0 || strings.Count(w.String(), "service:codex:") != 1 || !strings.Contains(w.String(), want) || strings.Contains(w.String(), tc.path) {
			t.Fatalf("%s: %d questions: %v\n%s", tc.reason, f.answers, err, w.String())
		}
		dropped547(t, tc.reason, f, run, id, "codex")
		f.scratch, f.plan.Scenarios = t.TempDir(), nil
		if _, _, _, err := f.finish(t, run, run[0]); err == nil || !strings.Contains(err.Error(), run[0]+" logged no listing") {
			t.Errorf("%s: a started scenario without its listings: %v", tc.reason, err)
		}
	}

	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		version    func(context.Context, string, ...string) (string, error)
		reason     string
	}{
		{"relative", filepath.Join("bin", "codex"), nil, "the path is not absolute"},
		{"absent", filepath.Join(t.TempDir(), "codex.cmd"), nil, "the file cannot be read"},
		{"the go tool, really started", goTool, nil, "--version did not succeed within a minute"},
		{"at its limit", exe, version("", context.DeadlineExceeded), "--version did not succeed within a minute"},
		{"no version line", exe, version("codex 1\n", nil), "--version printed no codex-cli version"},
	} {
		f := codex(tc.path)
		f.runVersion = tc.version
		var w bytes.Buffer
		run, err := f.ask(t.Context(), &w)
		failed547(t, tc.name, f, run, err, w.String(), "codex", tc.reason)
		if f.answers != 0 {
			t.Errorf("%s: Codex was asked %d questions", tc.name, f.answers)
		}
	}

	// Text after the numbers is the program's own and is not printed.
	for _, tc := range []struct{ version, line string }{
		{"codex-cli 0.153.4/" + marker547, codexOK},
		{"codex-cli 0.153.4-" + marker547, codexOK},
		{"codex-cli 0.153.4-alpha.1" + marker547, codexOK},
		{"codex-cli 0.153.5-alpha.2", strings.Replace(codexOK, "0.153.4", "0.153.5-alpha.2", 1)},
		{"codex-cli 0.153.3/" + marker547, "preflight: service:codex: " + guarded.CodexInput + " names no supported Codex: version 0.153.3 is below 0.153.4; " + id + " start nothing\n"},
	} {
		f := codex(exe)
		f.runVersion = version(tc.version+"\n", nil)
		var w bytes.Buffer
		if _, err := f.ask(t.Context(), &w); err != nil || !strings.Contains(w.String(), tc.line) || strings.Contains(w.String(), marker547) {
			t.Errorf("%s: %v\n%s\nwant %s", tc.version, err, w.String(), tc.line)
		}
	}

	f := codex(exe)
	f.runClient = func(context.Context, string, ...string) error { return errors.New(marker547) }
	var w bytes.Buffer
	run, err := f.ask(t.Context(), &w)
	failed547(t, "signed out", f, run, err, w.String(), "codex", "login status of Codex 0.153.4 failed")
	if f.answers != 0 || strings.Contains(w.String()+fmt.Sprint(err), marker547) {
		t.Errorf("signed out: %d answers asked for: %v\n%s", f.answers, err, w.String())
	}

	t.Setenv("CODEX_API_KEY", marker547)
	t.Setenv("OPENAI_API_KEY", marker547)
	for _, tc := range []struct {
		name   string
		err    error
		answer func(word string) string
		reason string
	}{
		{"cannot be started", exec.ErrNotFound, nil, "could not be started"},
		{"exits 1", fmt.Errorf("%s: %w", marker547, &exec.ExitError{}), nil, "ended with an error"},
		{"ends at its limit", context.DeadlineExceeded, nil, "gave no answer within five minutes"},
		{"writes no message", nil, nil, "wrote no answer"},
		{"another message", nil, func(string) string { return marker547 }, "gave another answer"},
		{"the word", nil, func(word string) string { return word + "\n" }, ""},
	} {
		f := codex(exe)
		var asked [][]string
		f.runIn = func(_ context.Context, env []string, name string, args ...string) error {
			asked = append(asked, args)
			if name != exe || slices.ContainsFunc(env, func(kv string) bool { return strings.Contains(kv, marker547) }) {
				t.Errorf("%s: %s runs with a vendor key", tc.name, name)
			}
			if work, err := os.ReadDir(args[slices.Index(args, "--cd")+1]); err != nil || len(work) != 0 {
				t.Errorf("%s: the working directory holds %v: %v", tc.name, work, err)
			}
			if tc.answer != nil {
				if err := write547(args, tc.answer(word547(args))); err != nil {
					t.Error(err)
				}
			}
			return tc.err
		}
		var w bytes.Buffer
		run, err := f.ask(t.Context(), &w)
		if len(asked) != 1 || asked[0][0] != "exec" || !slices.Contains(asked[0], "--ephemeral") || !strings.Contains(strings.Join(asked[0], " "), "--sandbox read-only ") {
			t.Errorf("%s: asked %q", tc.name, asked)
		}
		if all := w.String() + fmt.Sprint(err); strings.Contains(all, marker547) || strings.Contains(all, exe) {
			t.Errorf("%s: prints a key, the message or the path: %s", tc.name, all)
		}
		if left, err := os.ReadDir(f.scratch); err != nil || len(left) != 0 {
			t.Errorf("%s: the answer's directory is left: %v %v", tc.name, left, err)
		}
		if tc.reason != "" {
			failed547(t, tc.name, f, run, err, w.String(), "codex", "Codex 0.153.4 is signed in but "+tc.reason)
			continue
		}
		if err != nil || !slices.Contains(run, id) || !strings.Contains(w.String(), codexOK) {
			t.Fatalf("%s: runs %v: %v\n%s", tc.name, run, err, w.String())
		}
		if _, _, _, err := f.finish(t, run, id); err == nil || !strings.Contains(err.Error(), id+" logged no listing") {
			t.Errorf("a run of %s without its listings: %v", id, err)
		}
	}
}

// A planned scenario that logged no listing its batch names fails the run.
func TestGuardedBatch5214Listings(t *testing.T) {
	b := guarded.Batches["52.14"]
	g := &guardedRun{batch: &b}
	g.plan.Scenarios = []acceptance.Scenario{{ID: "DH-E-EXT-3", Test: "TestIt"}}
	var ev []string
	for _, l := range b.Listings["DH-E-EXT-3"] {
		ev = append(ev, "TestIt: "+l+": []")
	}
	if err := g.listings(ev); err != nil {
		t.Errorf("every listing logged: %v", err)
	}
	if err := g.listings(ev[1:]); err == nil || !strings.Contains(err.Error(), "DH-E-EXT-3 logged no listing") {
		t.Errorf("a missing listing: %v", err)
	}
	// A route's subtest logs for its scenario; a test whose name only starts alike does not.
	route, other := slices.Clone(ev), slices.Clone(ev)
	for i := range ev {
		route[i] = strings.Replace(ev[i], "TestIt: ", "TestIt/claude-code: ", 1)
		other[i] = strings.Replace(ev[i], "TestIt: ", "TestItToo: ", 1)
	}
	if err := g.listings(route); err != nil {
		t.Errorf("every listing logged by the route's subtest: %v", err)
	}
	if err := g.listings(other); err == nil {
		t.Error("another test's listings count")
	}
	if v := g.versions("DH-E-EXT-3", append(other, "TestIt/claude-code: versions: git 2")); v != "git 2" {
		t.Errorf("versions %q, want the subtest's", v)
	}
}

// A 52.14 run is a rehearsal while DH-S-48 is open, and says so in the line the
// stage record copies; a stage it needs that is not built does not refuse it, and is
// named as not counted (P-213).
func TestGuardedM5EntryIsARehearsal(t *testing.T) {
	tree := func(through string) string {
		root := t.TempDir()
		dir := filepath.Join(root, "test", "harness")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		index := "built-through: " + through + "\nstages:\n  DH-S-52: []\n"
		if err := os.WriteFile(filepath.Join(dir, "acceptance-index.yaml"), []byte(index), 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}
	var w bytes.Buffer
	if kind, err := guardedM5Entry(tree("DH-S-47"), "DH-S-52", "52.14", &w); err != nil || kind != closure.RunKindRehearsal {
		t.Fatalf("%q %v\n%s", kind, err, w.String())
	}
	if !strings.HasSuffix(w.String(), "\nRun kind: rehearsal\n") || !strings.Contains(w.String(), "entry: not counted: ") {
		t.Errorf("the entry prints:\n%s", w.String())
	}
	w.Reset()
	_, err := guardedM5Entry(tree("DH-S-37"), "DH-S-52", "52.14", &w)
	if err != nil || !strings.Contains(w.String(), "entry: not counted: DH-S-52: entry needs DH-S-43 built") || !strings.HasSuffix(w.String(), "\nRun kind: rehearsal\n") {
		t.Errorf("with DH-S-43 not built: %v\n%s", err, w.String())
	}
}
