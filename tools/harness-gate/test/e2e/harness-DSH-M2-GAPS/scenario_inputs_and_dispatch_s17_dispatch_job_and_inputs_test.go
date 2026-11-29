//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
	"github.com/rhysd/actionlint"
	"mvdan.cc/sh/v3/syntax"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/variants"
)

const (
	s17diInputsRel = "tools/harness-gate/inputs/s17.env"
	s17diPreset    = "DSH_SCENARIO_CLAUDE_CODE_MODEL"
)

// s17diUnitTests are the harness-gate unit tests named by the acceptance
// scenarios; they run once per suite in one go test process.
var s17diUnitTests = []string{
	"TestS17JobIsKeylessAndSelfHosted",
	"TestS17JobIsDispatchOnly",
	"TestWorkflowsLint",
	"TestS17InputsLoadBeforeFirstReader",
	"TestS17InputsValueShapes",
	"TestInputsGitHubEnvKeepsRunnerOverrides",
}

var (
	s17diUnitOnce sync.Once
	s17diUnitOut  string
	s17diUnitErr  error

	s17diBuildOnce sync.Once
	s17diGateBin   string
	s17diBuildErr  error

	s17diPlaceholder = regexp.MustCompile(`\{[a-z][a-z0-9]*\}`)
	s17diExpression  = regexp.MustCompile(`\$\{\{.*?\}\}`)
)

type s17diState struct {
	module, repo string

	workflow, golden string
	job              string
	cond             string

	scripts  []s17diScript
	findings []string
	lintErrs map[string][]*actionlint.Error

	env    inputs.File
	needs  []string
	steps  []string
	decode map[string]s17diDecode

	envFile        string
	stdout, stderr string
	code           int
}

type s17diScript struct {
	workflow, job, step, shell, script string
	line                               int
}

func (r s17diScript) String() string {
	return fmt.Sprintf("%s: job %s, step %s (line %d)", r.workflow, r.job, r.step, r.line)
}

type s17diDecode struct {
	Name  string `json:"name"`
	Ops   int    `json:"ops"`
	Error string `json:"error"`
}

func s17diModuleRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	if !bytes.Contains(data, []byte("module github.com/smartpcr/agent-plugin/tools/harness-gate")) {
		return "", fmt.Errorf("%s is not the harness-gate module", root)
	}
	return root, nil
}

// s17diGoEnv is the process environment with GOWORK off and no inherited
// DSH_SCENARIO_* input, so a runner's own inputs cannot change the result.
func s17diGoEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		u := strings.ToUpper(kv)
		return strings.HasPrefix(u, "GOWORK=") || strings.HasPrefix(u, "GOFLAGS=") ||
			strings.HasPrefix(u, "GITHUB_ENV=") || strings.HasPrefix(u, inputs.Prefix)
	}), "GOWORK=off")
}

func s17diReadLF(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), nil
}

// s17diJob is the body of the top-level job name: the lines after "  name:" up
// to the next top-level job.
func s17diJob(workflow, name string) (string, error) {
	_, body, ok := strings.Cut(workflow, "\n  "+name+":\n")
	if !ok {
		return "", fmt.Errorf("workflow has no %s job", name)
	}
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		if len(l) > 2 && strings.HasPrefix(l, "  ") && l[2] != ' ' && l[2] != '#' {
			return strings.Join(lines[:i], "\n"), nil
		}
	}
	return body, nil
}

func s17diField(job, key string) string {
	for _, l := range strings.Split(job, "\n") {
		if v, ok := strings.CutPrefix(l, "    "+key+": "); ok {
			return v
		}
	}
	return ""
}

func (s *s17diState) unitPassed(name string) error {
	s17diUnitOnce.Do(func() {
		cmd := exec.Command("go", "test", "-v", "-run", "^("+strings.Join(s17diUnitTests, "|")+")$", ".")
		cmd.Dir = s.module
		cmd.Env = s17diGoEnv()
		out, err := cmd.CombinedOutput()
		s17diUnitOut = string(out)
		if err != nil {
			s17diUnitErr = fmt.Errorf("go test of the harness-gate unit tests: %v\n%s", err, out)
		}
	})
	if s17diUnitErr != nil {
		return s17diUnitErr
	}
	if !strings.Contains(s17diUnitOut, "--- PASS: "+name+" (") {
		return fmt.Errorf("unit test %s did not pass:\n%s", name, s17diUnitOut)
	}
	return nil
}

func s17diBuildGate(module string) (string, error) {
	s17diBuildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "harness-gate-s17di-e2e-")
		if err != nil {
			s17diBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		s17diGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", s17diGateBin, ".")
		cmd.Dir = module
		cmd.Env = s17diGoEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			s17diBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return s17diGateBin, s17diBuildErr
}

func s17diModelKeyRefs(text string) []string {
	var refs []string
	for i, l := range strings.Split(text, "\n") {
		if j := strings.Index(l, "#"); j >= 0 && (j == 0 || l[j-1] == ' ') {
			l = l[:j]
		}
		if strings.Contains(l, "secrets.") || strings.Contains(l, "secrets[") {
			refs = append(refs, fmt.Sprintf("line %d: secret reference: %s", i+1, strings.TrimSpace(l)))
			continue
		}
		if m := inputs.ModelKeyName.FindString(l); m != "" {
			refs = append(refs, fmt.Sprintf("line %d: names a model key (%s): %s", i+1, m, strings.TrimSpace(l)))
		}
	}
	return refs
}

// s17diEvalIf evaluates "a == 'x' && b == 'y'" against ctx and refuses any other
// form, so an unexpected operator is never read as true.
func s17diEvalIf(cond string, ctx map[string]string) (bool, error) {
	result := true
	for _, term := range strings.Split(cond, "&&") {
		lhs, rhs, ok := strings.Cut(strings.TrimSpace(term), " == ")
		lit, quoted := strings.CutPrefix(rhs, "'")
		lit, closed := strings.CutSuffix(lit, "'")
		val, known := ctx[lhs]
		if !ok || !quoted || !closed || strings.ContainsAny(lit, "'|!()") || !known {
			return false, fmt.Errorf("if term %q is not <known context> == '<literal>'", term)
		}
		result = result && val == lit
	}
	return result, nil
}

func s17diWorkflowFiles(repo string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(repo, ".github", "workflows", "*.yml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no workflow under .github/workflows")
	}
	slices.Sort(files)
	return files, nil
}

// s17diRunScripts returns every run: script of the workflow at path with its
// effective shell (step, job default, workflow default, else pwsh on a windows
// label and bash otherwise).
func s17diRunScripts(path string) ([]s17diScript, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	w, errs := actionlint.Parse(data)
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s does not parse: %v", path, errs[0])
	}
	def := func(d *actionlint.Defaults) string {
		if d != nil && d.Run != nil && d.Run.Shell != nil {
			return d.Run.Shell.Value
		}
		return ""
	}
	ids := make([]string, 0, len(w.Jobs))
	for id := range w.Jobs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []s17diScript
	for _, id := range ids {
		job := w.Jobs[id]
		for i, st := range job.Steps {
			run, ok := st.Exec.(*actionlint.ExecRun)
			if !ok || run.Run == nil {
				continue
			}
			shell := ""
			if run.Shell != nil {
				shell = run.Shell.Value
			}
			if shell == "" {
				shell = def(job.Defaults)
			}
			if shell == "" {
				shell = def(w.Defaults)
			}
			if shell == "" {
				shell = "bash"
				if job.RunsOn != nil && slices.ContainsFunc(job.RunsOn.Labels, func(l *actionlint.String) bool {
					return strings.Contains(l.Value, "windows")
				}) {
					shell = "pwsh"
				}
			}
			name := fmt.Sprintf("#%d", i+1)
			if st.Name != nil {
				name = st.Name.Value
			}
			out = append(out, s17diScript{
				workflow: filepath.Base(path), job: id, step: name, shell: strings.Fields(shell)[0],
				script: s17diExpression.ReplaceAllString(run.Run.Value, "x"), line: st.Pos.Line,
			})
		}
	}
	return out, nil
}

func s17diShellFindings(scripts []s17diScript) []string {
	var out []string
	for _, r := range scripts {
		lang := syntax.LangBash
		switch r.shell {
		case "bash":
		case "sh":
			lang = syntax.LangPOSIX
		default:
			continue
		}
		if _, err := syntax.NewParser(syntax.Variant(lang)).Parse(strings.NewReader(r.script), r.String()); err != nil {
			out = append(out, fmt.Sprintf("%s: %v", r, err))
		}
	}
	return out
}

func (s *s17diState) lint(path string) ([]*actionlint.Error, error) {
	shellcheck, _ := exec.LookPath("shellcheck")
	var sink bytes.Buffer
	l, err := actionlint.NewLinter(&sink, &actionlint.LinterOptions{
		ConfigFile: filepath.Join(s.repo, ".github", "actionlint.yaml"), Shellcheck: shellcheck,
	})
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return l.Lint(path, data, nil)
}

func (s *s17diState) layercheck(texts map[string]string) (map[string]s17diDecode, error) {
	type layer struct {
		Name string `json:"name"`
		Text string `json:"text"`
	}
	var in []layer
	for k, v := range texts {
		in = append(in, layer{Name: k, Text: v})
	}
	data, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("go", "-C", filepath.Join(s.repo, "src", "harness"), "run", "./internal/testkit/layercheck")
	cmd.Env = s17diGoEnv()
	cmd.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("layercheck: %v\n%s", err, stderr.String())
	}
	var got []s17diDecode
	if err := json.Unmarshal(out, &got); err != nil {
		return nil, fmt.Errorf("layercheck output: %v\n%s", err, out)
	}
	res := map[string]s17diDecode{}
	for _, r := range got {
		res[r.Name] = r
	}
	return res, nil
}

// ---- scenario: golden, keyless, self-hosted ----

func (s *s17diState) committedWorkflowAndGolden(workflow, golden string) error {
	var err error
	if s.workflow, err = s17diReadLF(filepath.Join(s.repo, ".github", "workflows", workflow)); err != nil {
		return err
	}
	s.golden, err = s17diReadLF(filepath.Join(s.module, filepath.FromSlash(golden)))
	return err
}

func (s *s17diState) extractJobAndRun(name string) error {
	job, err := s17diJob(s.workflow, "s17")
	if err != nil {
		return err
	}
	s.job = strings.TrimRight(job, "\n") + "\n"
	return s.unitPassed(name)
}

func (s *s17diState) jobEqualsGolden() error {
	if s.job != s.golden {
		return fmt.Errorf("s17 job differs from the golden\n--- got\n%s--- want\n%s", s.job, s.golden)
	}
	return nil
}

func (s *s17diState) jobRunsOn(want string) error {
	if got := s17diField(s.job, "runs-on"); got != want {
		return fmt.Errorf("s17 runs-on = %q, want %q", got, want)
	}
	if strings.Contains(s.job, "ubuntu-latest") || strings.Contains(s.job, "windows-latest") {
		return fmt.Errorf("s17 job names a GitHub-hosted runner")
	}
	return nil
}

func (s *s17diState) jobKeyless() error {
	if refs := s17diModelKeyRefs(s.job); len(refs) > 0 {
		return fmt.Errorf("s17 job names a model key or secret: %q", refs)
	}
	// The detector itself must see a seeded key, or a clean result proves nothing.
	if refs := s17diModelKeyRefs(s.job + "      env:\n        ANTHROPIC_API_KEY: x\n"); len(refs) != 1 {
		return fmt.Errorf("model key detector missed a seeded key: %q", refs)
	}
	return nil
}

func (s *s17diState) unitTestPassed(name string) error { return s.unitPassed(name) }

// ---- scenario: dispatch-only ----

func (s *s17diState) parsedWorkflow(workflow string) error {
	var err error
	if s.workflow, err = s17diReadLF(filepath.Join(s.repo, ".github", "workflows", workflow)); err != nil {
		return err
	}
	if _, errs := actionlint.Parse([]byte(s.workflow)); len(errs) > 0 {
		return fmt.Errorf("%s does not parse: %v", workflow, errs[0])
	}
	if s.job, err = s17diJob(s.workflow, "s17"); err != nil {
		return err
	}
	if s.cond = s17diField(s.job, "if"); s.cond == "" {
		return fmt.Errorf("s17 job has no if:")
	}
	return nil
}

func (s *s17diState) evaluateIf() error {
	s.findings = nil
	for _, event := range []string{"push", "pull_request", "pull_request_target", "schedule", "workflow_dispatch"} {
		for _, stage := range []string{"", "DH-S-16", "DH-S-17", "DH-S-18"} {
			got, err := s17diEvalIf(s.cond, map[string]string{"github.event_name": event, "inputs.stage": stage})
			if err != nil {
				return err
			}
			if got {
				s.findings = append(s.findings, event+"/"+stage)
			}
		}
	}
	return nil
}

func (s *s17diState) onlyDispatchOf(stage string) error {
	if want := []string{"workflow_dispatch/" + stage}; !slices.Equal(s.findings, want) {
		return fmt.Errorf("s17 if %q runs on %v, want only %v", s.cond, s.findings, want)
	}
	return nil
}

func (s *s17diState) triggersDispatchAndSchedule() error {
	_, on, ok := strings.Cut(s.workflow, "\non:\n")
	if !ok {
		return fmt.Errorf("workflow has no top-level on:")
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
	if !slices.Equal(events, []string{"workflow_dispatch", "schedule"}) {
		return fmt.Errorf("harness-scenarios.yml on: = %v, want [workflow_dispatch schedule]", events)
	}
	return nil
}

// ---- scenario: run scripts parse ----

func (s *s17diState) everyRunScript(string) error {
	files, err := s17diWorkflowFiles(s.repo)
	if err != nil {
		return err
	}
	s.scripts = nil
	for _, f := range files {
		scripts, err := s17diRunScripts(f)
		if err != nil {
			return err
		}
		s.scripts = append(s.scripts, scripts...)
	}
	bash := slices.ContainsFunc(s.scripts, func(r s17diScript) bool { return r.shell == "bash" || r.shell == "sh" })
	if !bash {
		return fmt.Errorf("no bash or sh run script found under .github/workflows")
	}
	return nil
}

func (s *s17diState) parseScripts() error {
	s.findings = s17diShellFindings(s.scripts)
	return nil
}

func (s *s17diState) scriptsParseClean() error {
	if len(s.findings) > 0 {
		return fmt.Errorf("run scripts do not parse:\n%s", strings.Join(s.findings, "\n"))
	}
	return nil
}

func (s *s17diState) fixtureFailsNaming(fixture, want string) error {
	scripts, err := s17diRunScripts(filepath.Join(s.module, "testdata", "workflowlint", fixture))
	if err != nil {
		return err
	}
	got := s17diShellFindings(scripts)
	if len(got) != 1 || !strings.Contains(got[0], want) {
		return fmt.Errorf("fixture %s: findings %q, want one naming %q", fixture, got, want)
	}
	return nil
}

// ---- scenario: actionlint ----

func (s *s17diState) everyWorkflowAndConfig(_, cfg string) error {
	if _, err := os.Stat(filepath.Join(s.repo, filepath.FromSlash(cfg))); err != nil {
		return err
	}
	return nil
}

func (s *s17diState) lintEach() error {
	files, err := s17diWorkflowFiles(s.repo)
	if err != nil {
		return err
	}
	s.lintErrs = map[string][]*actionlint.Error{}
	for _, f := range files {
		errs, err := s.lint(f)
		if err != nil {
			return err
		}
		s.lintErrs[filepath.Base(f)] = errs
	}
	return nil
}

func (s *s17diState) lintClean() error {
	var out []string
	for name, errs := range s.lintErrs {
		for _, e := range errs {
			out = append(out, fmt.Sprintf("%s:%d:%d: %s [%s]", name, e.Line, e.Column, e.Message, e.Kind))
		}
	}
	if len(out) > 0 {
		slices.Sort(out)
		return fmt.Errorf("actionlint errors:\n%s", strings.Join(out, "\n"))
	}
	return nil
}

func (s *s17diState) fixtureLintKind(fixture, kind string) error {
	errs, err := s.lint(filepath.Join(s.module, "testdata", "workflowlint", fixture))
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(errs, func(e *actionlint.Error) bool { return e.Kind == kind }) {
		var kinds []string
		for _, e := range errs {
			kinds = append(kinds, e.Kind+": "+e.Message)
		}
		return fmt.Errorf("fixture %s: no %s error in %q", fixture, kind, kinds)
	}
	return nil
}

// ---- scenario: inputs before first reader ----

func (s *s17diState) jobAndInputs(rel string) error {
	wf, err := s17diReadLF(filepath.Join(s.repo, ".github", "workflows", "harness-scenarios.yml"))
	if err != nil {
		return err
	}
	if s.job, err = s17diJob(wf, "s17"); err != nil {
		return err
	}
	s.env, err = inputs.Load(filepath.Join(s.repo, filepath.FromSlash(rel)))
	return err
}

func (s *s17diState) deriveStepsAndNeeds() error {
	s.steps = strings.Split(s.job, "\n      - ")[1:]
	src, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(guarded.PreflightFile)))
	if err != nil {
		return err
	}
	set := map[string]bool{}
	for _, route := range []string{"claude-code", "copilot-cli"} {
		names, err := guarded.PreflightInputs(src, route)
		if err != nil {
			return err
		}
		for _, n := range names {
			set[n] = true
		}
	}
	golden, err := os.ReadFile(filepath.Join(s.module, "testdata", "s17_require.golden"))
	if err != nil {
		return err
	}
	ids := strings.Split(strings.TrimSpace(string(golden)), ",")
	scenarios, err := acceptance.ScanScenarios(s.repo, []string{filepath.Join(s.repo, "src", "harness", "internal", "testkit", "scenarios")})
	if err != nil {
		found := map[string]bool{}
		for _, sc := range scenarios {
			found[sc.ID] = true
		}
		for _, id := range ids {
			if !found[id] {
				return fmt.Errorf("s17 scenario %s unresolved: %v", id, err)
			}
		}
	}
	names, err := variants.InputsFor(s.repo, scenarios, ids, "linux")
	if err != nil {
		return err
	}
	for _, n := range names {
		set[n] = true
	}
	s.needs = s.needs[:0]
	for n := range set {
		s.needs = append(s.needs, n)
	}
	slices.Sort(s.needs)
	if len(s.needs) == 0 {
		return fmt.Errorf("no input need derived from the preflight and DH-S-17 sources")
	}
	return nil
}

func (s *s17diState) inputsStepFirst(string) error {
	load := -1
	for i, st := range s.steps {
		if strings.Contains(st, "run . inputs --root ../.. --file "+s17diInputsRel+" --github-env") {
			if load >= 0 {
				return fmt.Errorf("s17 loads the inputs twice (steps %d and %d)", load, i)
			}
			load = i
		}
	}
	if load < 0 {
		return fmt.Errorf("s17 has no step loading %s", s17diInputsRel)
	}
	var claude, copilot, scenarios = -1, -1, -1
	for i, st := range s.steps {
		switch {
		case strings.Contains(st, "TestSignedInRoutePreflight$/^claude-code$"):
			claude = i
		case strings.Contains(st, "TestSignedInRoutePreflight$/^copilot-cli$"):
			copilot = i
		case strings.Contains(st, "run . scenarios --root ../.. --stage DH-S-17"):
			scenarios = i
		}
		if (strings.Contains(st, "go -C ") && strings.Contains(st, " test ")) && i < load {
			return fmt.Errorf("s17 step %d runs go test before the inputs step %d", i, load)
		}
	}
	for what, i := range map[string]int{"claude-code preflight": claude, "copilot-cli preflight": copilot, "harness-gate scenarios": scenarios} {
		if i < 0 {
			return fmt.Errorf("s17 has no %s step", what)
		}
		if i < load {
			return fmt.Errorf("s17 %s (step %d) precedes the inputs step %d", what, i, load)
		}
	}
	return nil
}

func (s *s17diState) needsEqualEnv() error {
	got := s.env.Names()
	var missing, extra []string
	for _, n := range s.needs {
		if _, ok := slices.BinarySearch(got, n); !ok {
			missing = append(missing, n)
		}
	}
	for _, n := range got {
		if _, ok := slices.BinarySearch(s.needs, n); !ok {
			extra = append(extra, n)
		}
	}
	if len(missing)+len(extra) > 0 {
		return fmt.Errorf("s17.env lacks %v and holds extras %v", missing, extra)
	}
	return nil
}

// ---- scenario: value shapes ----

func (s *s17diState) envAndDir(rel, dir string) error {
	var err error
	if s.env, err = inputs.Load(filepath.Join(s.repo, filepath.FromSlash(rel))); err != nil {
		return err
	}
	st, err := os.Stat(filepath.Join(s.repo, filepath.FromSlash(dir)))
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a committed directory: %v", dir, err)
	}
	return nil
}

func (s *s17diState) decodeLayers() error {
	texts := map[string]string{}
	for _, e := range s.env.Entries {
		if !strings.HasSuffix(e.Name, "_LAYER") {
			continue
		}
		if e.Name == "DSH_SCENARIO_SDK1_LAYER" {
			data, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(e.Value)))
			if err != nil {
				return fmt.Errorf("%s: %v", e.Name, err)
			}
			texts[e.Name] = s17diPlaceholder.ReplaceAllString(string(data), "x")
			continue
		}
		texts[e.Name] = s17diPlaceholder.ReplaceAllString(e.Value, "x")
	}
	sdk1, _ := s.env.Lookup("DSH_SCENARIO_SDK1_LAYER")
	texts["fixture:DSH_SCENARIO_PREFLIGHT_LAYER"] = sdk1
	if len(texts) < 3 {
		return fmt.Errorf("s17.env holds too few layer inputs: %v", texts)
	}
	var err error
	s.decode, err = s.layercheck(texts)
	return err
}

func (s *s17diState) layerTextDecodes() error {
	var bad []string
	n := 0
	for _, e := range s.env.Entries {
		if !strings.HasSuffix(e.Name, "_LAYER") || e.Name == "DSH_SCENARIO_SDK1_LAYER" {
			continue
		}
		n++
		d, ok := s.decode[e.Name]
		if !ok || d.Error != "" || d.Ops == 0 {
			bad = append(bad, fmt.Sprintf("%s: ops=%d %s", e.Name, d.Ops, d.Error))
		}
	}
	if n == 0 {
		return fmt.Errorf("no layer-text input in s17.env")
	}
	if len(bad) > 0 {
		return fmt.Errorf("layer-text values that do not decode:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *s17diState) sdk1Committed(name, dir string) error {
	v, ok := s.env.Lookup(name)
	if !ok {
		return fmt.Errorf("s17.env has no %s", name)
	}
	rel := filepath.ToSlash(filepath.Clean(v))
	if !strings.HasPrefix(rel, dir) {
		return fmt.Errorf("%s = %q is not under %s", name, v, dir)
	}
	st, err := os.Stat(filepath.Join(s.repo, filepath.FromSlash(rel)))
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s = %q is not a committed file: %v", name, v, err)
	}
	if d := s.decode[name]; d.Error != "" || d.Ops == 0 {
		return fmt.Errorf("%s file does not decode: ops=%d %s", name, d.Ops, d.Error)
	}
	return nil
}

func (s *s17diState) pathToLayerTextFails(name string) error {
	d, ok := s.decode["fixture:"+name]
	if !ok {
		return fmt.Errorf("fixture for %s was not decoded", name)
	}
	if d.Error == "" && d.Ops > 0 {
		return fmt.Errorf("a path given to the layer-text reader %s decoded to %d ops", name, d.Ops)
	}
	return nil
}

// ---- scenario: GitHub env writer ----

func (s *s17diState) decodedEnvWithPreset(rel, preset string) error {
	var err error
	if s.env, err = inputs.Load(filepath.Join(s.repo, filepath.FromSlash(rel))); err != nil {
		return err
	}
	if _, ok := s.env.Lookup(preset); !ok {
		return fmt.Errorf("%s does not hold %s, so the override proves nothing", rel, preset)
	}
	return nil
}

func (s *s17diState) runGitHubEnv() error {
	bin, err := s17diBuildGate(s.module)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "s17di-github-env-")
	if err != nil {
		return err
	}
	s.envFile = filepath.Join(dir, "github_env")
	cmd := exec.Command(bin, "inputs", "--root", s.repo, "--file", s17diInputsRel, "--github-env")
	cmd.Dir = s.module
	cmd.Env = append(s17diGoEnv(), "GITHUB_ENV="+s.envFile, s17diPreset+"=runner-model")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	s.stdout, s.stderr, s.code = stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
	if err != nil {
		return fmt.Errorf("harness-gate inputs --github-env exited %d: %v\n%s", s.code, err, s.stderr)
	}
	return nil
}

func (s *s17diState) written() (map[string]string, error) {
	data, err := os.ReadFile(s.envFile)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "\n")
	for i := 0; i < len(lines); i += 3 {
		name, delim, ok := strings.Cut(lines[i], "<<")
		if !ok || delim == "" || i+2 >= len(lines) || lines[i+2] != delim || strings.Contains(lines[i+1], delim) {
			return nil, fmt.Errorf("GITHUB_ENV entry at line %d is not NAME<<DELIM, value, DELIM: %q", i+1, lines[i:min(i+3, len(lines))])
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("GITHUB_ENV writes %s twice", name)
		}
		out[name] = lines[i+1]
	}
	return out, nil
}

func (s *s17diState) everyOtherNameDelimited() error {
	w, err := s.written()
	if err != nil {
		return err
	}
	for _, e := range s.env.Entries {
		if e.Name == s17diPreset {
			continue
		}
		got, ok := w[e.Name]
		if !ok {
			return fmt.Errorf("GITHUB_ENV lacks %s", e.Name)
		}
		want := e.Value
		p := filepath.Join(s.repo, filepath.FromSlash(e.Value))
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			want = p
		}
		if got != want {
			return fmt.Errorf("%s written as %q, want %q", e.Name, got, want)
		}
	}
	if len(w) != len(s.env.Entries)-1 {
		return fmt.Errorf("GITHUB_ENV holds %d entries, want %d", len(w), len(s.env.Entries)-1)
	}
	return nil
}

func (s *s17diState) presetSkipped(name string) error {
	w, err := s.written()
	if err != nil {
		return err
	}
	if v, ok := w[name]; ok {
		return fmt.Errorf("the runner's %s was overwritten with %q", name, v)
	}
	return nil
}

func (s *s17diState) logged(line string) error {
	if !strings.Contains(s.stdout+s.stderr, line+"\n") {
		return fmt.Errorf("output lacks %q:\n%s%s", line, s.stdout, s.stderr)
	}
	return nil
}

func InitializeScenario_scenario_inputs_and_dispatch_s17_dispatch_job_and_inputs(ctx *godog.ScenarioContext) {
	s := &s17diState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		module, err := s17diModuleRoot()
		if err != nil {
			return c, err
		}
		*s = s17diState{module: module, repo: filepath.Dir(filepath.Dir(module))}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.envFile != "" {
			os.RemoveAll(filepath.Dir(s.envFile))
		}
		return c, nil
	})

	ctx.Step(`^the committed workflow "([^"]*)" and the golden "([^"]*)"$`, s.committedWorkflowAndGolden)
	ctx.Step(`^the s17 job block is extracted and "([^"]*)" runs$`, s.extractJobAndRun)
	ctx.Step(`^the s17 job block equals the golden byte for byte$`, s.jobEqualsGolden)
	ctx.Step(`^the s17 job runs-on is "([^"]*)"$`, s.jobRunsOn)
	ctx.Step(`^no model key name or secret reference appears in the s17 job$`, s.jobKeyless)
	ctx.Step(`^the unit test "([^"]*)" passed$`, s.unitTestPassed)

	ctx.Step(`^the parsed workflow "([^"]*)"$`, s.parsedWorkflow)
	ctx.Step(`^the s17 job's if is evaluated against push, pull_request, schedule and workflow_dispatch events$`, s.evaluateIf)
	ctx.Step(`^only workflow_dispatch with inputs\.stage "([^"]*)" can run the s17 job$`, s.onlyDispatchOf)
	ctx.Step(`^the workflow is triggered by workflow_dispatch and schedule only$`, s.triggersDispatchAndSchedule)

	ctx.Step(`^every bash or sh run script in "([^"]*)"$`, s.everyRunScript)
	ctx.Step(`^each script is parsed with the pinned mvdan\.cc/sh/v3 syntax parser$`, s.parseScripts)
	ctx.Step(`^every committed script parses with zero errors$`, s.scriptsParseClean)
	ctx.Step(`^the fixture "([^"]*)" fails with one finding naming "([^"]*)"$`, s.fixtureFailsNaming)

	ctx.Step(`^every file under "([^"]*)" and "([^"]*)"$`, s.everyWorkflowAndConfig)
	ctx.Step(`^the actionlint library lints each workflow$`, s.lintEach)
	ctx.Step(`^actionlint reports zero errors on the committed workflows$`, s.lintClean)
	ctx.Step(`^the fixture "([^"]*)" is reported with a "([^"]*)" error$`, s.fixtureLintKind)

	ctx.Step(`^the s17 job and "([^"]*)"$`, s.jobAndInputs)
	ctx.Step(`^the job steps and the names the preflight and DH-S-17 tests need are derived$`, s.deriveStepsAndNeeds)
	ctx.Step(`^the inputs step precedes both preflights and "([^"]*)"$`, s.inputsStepFirst)
	ctx.Step(`^every needed name is in s17\.env with no extras$`, s.needsEqualEnv)

	ctx.Step(`^"([^"]*)" and the files under "([^"]*)"$`, s.envAndDir)
	ctx.Step(`^the layer values are decoded with the real layer decoder$`, s.decodeLayers)
	ctx.Step(`^every layer-text value decodes to at least one layer item$`, s.layerTextDecodes)
	ctx.Step(`^"([^"]*)" names an existing committed file under "([^"]*)" that decodes$`, s.sdk1Committed)
	ctx.Step(`^a fixture giving the SDK1 layer path to the layer-text reader "([^"]*)" fails to decode$`, s.pathToLayerTextFails)

	ctx.Step(`^a decoded "([^"]*)" and an environment where "([^"]*)" is already set$`, s.decodedEnvWithPreset)
	ctx.Step(`^"harness-gate inputs --github-env" writes to a temp GITHUB_ENV file$`, s.runGitHubEnv)
	ctx.Step(`^every other name appears as NAME<<DELIM with a delimiter absent from its value$`, s.everyOtherNameDelimited)
	ctx.Step(`^the preset name "([^"]*)" is skipped$`, s.presetSkipped)
	ctx.Step(`^"([^"]*)" is logged$`, s.logged)
}

func TestE2E_scenario_inputs_and_dispatch_s17_dispatch_job_and_inputs(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_scenario_inputs_and_dispatch_s17_dispatch_job_and_inputs,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"scenario_inputs_and_dispatch_s17_dispatch_job_and_inputs.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
	if s17diGateBin != "" {
		os.RemoveAll(filepath.Dir(s17diGateBin))
	}
}
