package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/variants"
)

// s17InputsFile is the committed S17 inputs file the s17 job loads (K21).
const s17InputsFile = "tools/harness-gate/inputs/s17.env"

// s17Workflow returns the committed harness-scenarios.yml, CRLF read as LF.
func s17Workflow(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "harness-scenarios.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// jobSteps splits a job body into its steps' texts, in order.
func jobSteps(job string) []string {
	return strings.Split(job, "\n      - ")[1:]
}

// workflowTriggers returns the event names under the workflow's top-level on:.
func workflowTriggers(t *testing.T, workflow string) []string {
	t.Helper()
	_, on, ok := strings.Cut(workflow, "\non:\n")
	if !ok {
		t.Fatal("workflow has no top-level on: block")
	}
	var events []string
	for _, l := range strings.Split(on, "\n") {
		if l != "" && l[0] != ' ' && l[0] != '#' {
			break
		}
		if name, ok := strings.CutPrefix(l, "  "); ok && name != "" && name[0] != ' ' && name[0] != '#' {
			events = append(events, strings.TrimSuffix(strings.TrimSpace(name), ":"))
		}
	}
	return events
}

// evalJobIf evaluates a job condition of the form "a == 'x' && b == 'y' ..."
// against ctx, failing on any other form, so a new operator cannot be read as
// true by accident.
func evalJobIf(t *testing.T, cond string, ctx map[string]string) bool {
	t.Helper()
	result := true
	for _, term := range strings.Split(cond, "&&") {
		lhs, rhs, ok := strings.Cut(strings.TrimSpace(term), " == ")
		lit, quoted := strings.CutPrefix(rhs, "'")
		lit, closed := strings.CutSuffix(lit, "'")
		val, known := ctx[lhs]
		if !ok || !quoted || !closed || strings.ContainsAny(lit, "'|!()") || !known {
			t.Fatalf("s17 if: term %q is not <known context> == '<literal>'", term)
		}
		result = result && val == lit
	}
	return result
}

// TestS17JobIsDispatchOnly is scenario "job is dispatch-only" (harness:DSH-M2-GAPS
// G10, K20): the workflow is triggered by workflow_dispatch and schedule only, and
// the s17 job's if: lets exactly workflow_dispatch of DH-S-17 reach it -- no
// push, pull_request or schedule event, and no other stage.
func TestS17JobIsDispatchOnly(t *testing.T) {
	scen := s17Workflow(t)
	if got := workflowTriggers(t, scen); !slices.Equal(got, []string{"workflow_dispatch", "schedule"}) {
		t.Errorf("harness-scenarios.yml on: = %v, want [workflow_dispatch schedule] (K20)", got)
	}
	var cond string
	for _, l := range strings.Split(workflowJob(t, scen, "s17"), "\n") {
		if v, ok := strings.CutPrefix(l, "    if: "); ok {
			cond = v
		}
	}
	if cond == "" {
		t.Fatal("s17 job has no if:")
	}
	for _, event := range []string{"push", "pull_request", "pull_request_target", "schedule", "workflow_dispatch"} {
		for _, stage := range []string{"", "DH-S-16", "DH-S-17", "DH-S-18"} {
			want := event == "workflow_dispatch" && stage == "DH-S-17"
			if got := evalJobIf(t, cond, map[string]string{"github.event_name": event, "inputs.stage": stage}); got != want {
				t.Errorf("s17 if %q on %s with stage %q = %v, want %v", cond, event, stage, got, want)
			}
		}
	}
}

// s17Needs returns the inputs the s17 job's tests read: those of
// TestSignedInRoutePreflight on both routes (guarded.PreflightInputs over
// signedin_routes_test.go, its DSH_SCENARIO_PREFLIGHT_* and model inputs) and
// those of the DH-S-17 scenarios (variants.InputsFor over the IDs of
// testdata/s17_require.golden) on the job's Linux runner, sorted.
func s17Needs(t *testing.T) []string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(guarded.PreflightFile)))
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, route := range []string{"claude-code", "copilot-cli"} {
		names, err := guarded.PreflightInputs(src, route)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			set[n] = true
		}
	}
	golden, err := os.ReadFile(filepath.Join("testdata", "s17_require.golden"))
	if err != nil {
		t.Fatal(err)
	}
	ids := strings.Split(strings.TrimSpace(string(golden)), ",")
	// A scan error in a file that authors no s17 ID (another stage's file) does
	// not bear on s17's inputs; it only fails here when an s17 ID goes unresolved,
	// since a malformed s17 file then yields no scenario for that ID.
	scenarios, err := acceptance.ScanScenarios(root, []string{filepath.Join(root, "src", "harness", "internal", "testkit", "scenarios")})
	if err != nil {
		found := map[string]bool{}
		for _, s := range scenarios {
			found[s.ID] = true
		}
		for _, id := range ids {
			if !found[id] {
				t.Fatalf("s17 scenario %s unresolved: %v", id, err)
			}
		}
	}
	names, err := variants.InputsFor(root, scenarios, ids, "linux")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		set[n] = true
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// TestS17InputsLoadBeforeFirstReader is scenario "inputs load before the first
// reader" (G10, K21): the s17 job's inputs step comes before every step that runs
// go test or harness-gate scenarios, and s17.env holds exactly the inputs those
// tests read.
func TestS17InputsLoadBeforeFirstReader(t *testing.T) {
	t.Parallel()
	steps := jobSteps(workflowJob(t, s17Workflow(t), "s17"))
	load, readers := -1, 0
	for i, s := range steps {
		if strings.Contains(s, "run . inputs --root ../.. --file "+s17InputsFile+" --github-env") {
			if load >= 0 {
				t.Errorf("s17 loads the inputs twice (steps %d and %d)", load, i)
			}
			load = i
		}
	}
	if load < 0 {
		t.Fatalf("s17 has no step loading %s", s17InputsFile)
	}
	for i, s := range steps {
		if strings.Contains(s, " test ") && strings.Contains(s, "go -C ") || strings.Contains(s, "run . scenarios ") {
			readers++
			if i < load {
				t.Errorf("s17 step %d reads inputs before the inputs step %d: %q", i, load, s)
			}
		}
	}
	if readers < 3 {
		t.Errorf("s17 has %d steps running go test or harness-gate scenarios, want both preflights and the scenarios", readers)
	}
	f, err := inputs.Load(filepath.Join("..", "..", filepath.FromSlash(s17InputsFile)))
	if err != nil {
		t.Fatal(err)
	}
	got, want := f.Names(), s17Needs(t)
	for _, n := range want {
		if _, ok := slices.BinarySearch(got, n); !ok {
			t.Errorf("%s lacks %s, which an s17 test reads", s17InputsFile, n)
		}
	}
	for _, n := range got {
		if _, ok := slices.BinarySearch(want, n); !ok {
			t.Errorf("%s holds %s, which no s17 test reads (K21: nothing else)", s17InputsFile, n)
		}
	}
}

// TestInputsFilesNameNoModelKey extends the modelKeyRefs workflow lint to every
// committed file under tools/harness-gate/inputs (K21): no inputs file or layer
// template references a secret or names a model key.
func TestInputsFilesNameNoModelKey(t *testing.T) {
	err := filepath.WalkDir("inputs", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, ".go") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, ref := range modelKeyRefs(string(data)) {
			t.Errorf("%s: %s", filepath.ToSlash(path), ref)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestInputsGitHubEnvKeepsRunnerOverrides is scenario "GitHub env writer keeps
// runner overrides" (G10, K21): "harness-gate inputs --github-env" over s17.env
// appends every other entry to $GITHUB_ENV as NAME<<DELIM with a delimiter absent
// from the value, skips a name the runner set and logs it; a committed file value
// is written as its absolute path. Without --github-env only names are printed.
func TestInputsGitHubEnvKeepsRunnerOverrides(t *testing.T) {
	root := filepath.Join("..", "..")
	envFile := filepath.Join(t.TempDir(), "github_env")
	t.Setenv("GITHUB_ENV", envFile)
	t.Setenv("DSH_SCENARIO_CLAUDE_CODE_MODEL", "runner-model")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"inputs", "--root", root, "--file", s17InputsFile, "--github-env"}, &stdout, &stderr); code != 0 {
		t.Fatalf("inputs --github-env exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "kept from the runner: DSH_SCENARIO_CLAUDE_CODE_MODEL\n") {
		t.Errorf("stdout lacks the kept-from-the-runner line:\n%s", stdout.String())
	}
	f, err := inputs.Load(filepath.Join(root, filepath.FromSlash(s17InputsFile)))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	written := map[string]string{}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for i := 0; i < len(lines); i += 3 {
		name, delim, ok := strings.Cut(lines[i], "<<")
		if !ok || i+2 >= len(lines) || lines[i+2] != delim || strings.Contains(lines[i+1], delim) {
			t.Fatalf("GITHUB_ENV entry at line %d is not NAME<<DELIM, value, DELIM: %q", i+1, lines[i:min(i+3, len(lines))])
		}
		written[name] = lines[i+1]
	}
	if _, ok := written["DSH_SCENARIO_CLAUDE_CODE_MODEL"]; ok {
		t.Error("the runner's DSH_SCENARIO_CLAUDE_CODE_MODEL was overwritten")
	}
	if len(written) != len(f.Entries)-1 {
		t.Errorf("GITHUB_ENV holds %d entries, want %d", len(written), len(f.Entries)-1)
	}
	for _, e := range f.Entries {
		got, ok := written[e.Name]
		want := e.Value
		if st, err := os.Stat(filepath.Join(root, filepath.FromSlash(e.Value))); err == nil && st.Mode().IsRegular() {
			want = mustAbs(t, filepath.Join(root, filepath.FromSlash(e.Value)))
		}
		switch {
		case e.Name == "DSH_SCENARIO_CLAUDE_CODE_MODEL":
		case !ok:
			t.Errorf("GITHUB_ENV lacks %s", e.Name)
		case got != want:
			t.Errorf("%s written as %q, want %q", e.Name, got, want)
		}
	}
	if got := written["DSH_SCENARIO_SDK1_LAYER"]; !filepath.IsAbs(got) {
		t.Errorf("SDK1_LAYER written as %q, want the committed file's absolute path", got)
	}
	if got := written["DSH_SCENARIO_TOOLCHAIN1_DIR"]; filepath.IsAbs(got) {
		t.Errorf("TOOLCHAIN1_DIR written as %q, want it relative (its reader joins the repository root)", got)
	}

	stdout.Reset()
	if code := run(context.Background(), []string{"inputs", "--root", root, "--file", s17InputsFile}, &stdout, &stderr); code != 0 {
		t.Fatalf("inputs exited %d: %s", code, stderr.String())
	}
	if got := strings.Fields(stdout.String()); !slices.Equal(got, f.Names()) {
		t.Errorf("inputs printed %q, want the names %q", got, f.Names())
	}
	invalid := filepath.Join(t.TempDir(), "invalid.env")
	if err := os.WriteFile(invalid, []byte("export DSH_SCENARIO_X='y'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{filepath.Join(t.TempDir(), "missing.env"), invalid} {
		if code := run(context.Background(), []string{"inputs", "--root", root, "--file", bad}, &stdout, &stderr); code != 2 {
			t.Errorf("inputs --file %s exited %d, want 2", bad, code)
		}
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
