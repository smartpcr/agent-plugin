package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rhysd/actionlint"
	"mvdan.cc/sh/v3/syntax"
)

// The workflow lint of G10/K21 (architecture.md sec. 3.2.10, "The workflow lints").

// actionlintConfig is the committed configuration declaring the self-hosted labels.
var actionlintConfig = filepath.Join("..", "..", ".github", "actionlint.yaml")

// workflowFiles returns every committed .github/workflows/*.yml, sorted.
func workflowFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflow under .github/workflows: %v", err)
	}
	slices.Sort(files)
	return files
}

// actionlintErrors lints one workflow file with the pinned actionlint library and
// the committed configuration; shellcheck joins when it is on PATH.
func actionlintErrors(t *testing.T, path string) []*actionlint.Error {
	t.Helper()
	shellcheck, _ := exec.LookPath("shellcheck")
	var out bytes.Buffer
	l, err := actionlint.NewLinter(&out, &actionlint.LinterOptions{ConfigFile: actionlintConfig, Shellcheck: shellcheck})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	errs, err := l.Lint(path, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return errs
}

// runScript is one run: step of a workflow, with the shell it runs in.
type runScript struct {
	workflow, job, step, shell, script string
	line                               int
}

// String names the script as a lint finding does: workflow, job and step.
func (r runScript) String() string {
	return fmt.Sprintf("%s: job %s, step %s (line %d)", r.workflow, r.job, r.step, r.line)
}

// expression is a ${{ }} expression, replaced before a script is parsed, as the
// runner substitutes it before the shell sees the script.
var expression = regexp.MustCompile(`\$\{\{.*?\}\}`)

// runScripts returns every run: script of the workflow at path, in job and step
// order, with its effective shell: the step's, the job's default, the workflow's
// default, else pwsh on a runner labelled windows and bash otherwise.
func runScripts(t *testing.T, path string) []runScript {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	w, errs := actionlint.Parse(data)
	if len(errs) > 0 {
		t.Fatalf("%s does not parse: %v", path, errs[0])
	}
	defaultShell := func(d *actionlint.Defaults) string {
		if d != nil && d.Run != nil && d.Run.Shell != nil {
			return d.Run.Shell.Value
		}
		return ""
	}
	var out []runScript
	ids := make([]string, 0, len(w.Jobs))
	for id := range w.Jobs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		job := w.Jobs[id]
		for i, s := range job.Steps {
			run, ok := s.Exec.(*actionlint.ExecRun)
			if !ok || run.Run == nil {
				continue
			}
			shell := ""
			if run.Shell != nil {
				shell = run.Shell.Value
			}
			if shell == "" {
				shell = defaultShell(job.Defaults)
			}
			if shell == "" {
				shell = defaultShell(w.Defaults)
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
			if s.Name != nil {
				name = s.Name.Value
			}
			out = append(out, runScript{
				workflow: filepath.Base(path), job: id, step: name,
				shell:  strings.Fields(shell)[0],
				script: expression.ReplaceAllString(run.Run.Value, "x"), line: s.Pos.Line,
			})
		}
	}
	return out
}

// shellErrors parses every bash or sh script with mvdan.cc/sh/v3 and returns one
// finding per script that does not parse, naming its workflow, job and step.
func shellErrors(scripts []runScript) []string {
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

// pwshParse parses each file argument and prints "parsed|<index>" for it and
// "error|<index>|<message>" for each parse error; <index> is the file's base name.
const pwshParse = `foreach ($f in $args) {
  $i = [IO.Path]::GetFileNameWithoutExtension($f)
  $e = $null
  $null = [System.Management.Automation.Language.Parser]::ParseFile($f, [ref]$null, [ref]$e)
  "parsed|$i"
  foreach ($x in $e) { "error|$i|$($x.Message)" }
}
`

// pwshErrors parses every pwsh or powershell script with the PowerShell parser in
// one pwsh process and returns one finding per script that does not parse.
func pwshErrors(t *testing.T, pwsh string, scripts []runScript) []string {
	t.Helper()
	dir := t.TempDir()
	var files []string
	var named []runScript
	for _, r := range scripts {
		if r.shell != "pwsh" && r.shell != "powershell" {
			continue
		}
		f := filepath.Join(dir, fmt.Sprintf("%03d.ps1", len(files)))
		if err := os.WriteFile(f, []byte(r.script), 0o600); err != nil {
			t.Fatal(err)
		}
		files, named = append(files, f), append(named, r)
	}
	if len(files) == 0 {
		return nil
	}
	// -File, not -Command: pwsh passes the words after -Command to the command text,
	// so $args would be empty and nothing would be parsed.
	parse := filepath.Join(dir, "parse.ps1")
	if err := os.WriteFile(parse, []byte(pwshParse), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(pwsh, append([]string{"-NoProfile", "-NonInteractive", "-File", parse}, files...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("pwsh parser: %v\n%s", err, out)
	}
	var found []string
	parsed := map[int]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		tag, rest, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok {
			continue
		}
		idx, msg, _ := strings.Cut(rest, "|")
		n := -1
		if _, err := fmt.Sscanf(idx, "%d", &n); err != nil || n < 0 || n >= len(named) {
			continue
		}
		switch tag {
		case "parsed":
			parsed[n] = true
		case "error":
			found = append(found, fmt.Sprintf("%s: %s", named[n], msg))
		}
	}
	for i, r := range named {
		if !parsed[i] {
			t.Fatalf("pwsh parser did not report %s (%s):\n%s", r, files[i], out)
		}
	}
	return found
}

// TestWorkflowsLint lints every committed workflow (G10): the actionlint library
// for the Actions schema, expressions, needs, triggers and runner labels (against
// .github/actionlint.yaml), then each bash/sh run: script through mvdan.cc/sh/v3
// on every host, and each pwsh script through the PowerShell parser when pwsh is on
// PATH. Fixtures prove an unknown label, a bad needs and an unterminated if fail.
func TestWorkflowsLint(t *testing.T) {
	t.Parallel()
	pwsh, _ := exec.LookPath("pwsh")
	for _, path := range workflowFiles(t) {
		for _, e := range actionlintErrors(t, path) {
			t.Errorf("%s:%d:%d: %s [%s]", filepath.Base(path), e.Line, e.Column, e.Message, e.Kind)
		}
		scripts := runScripts(t, path)
		for _, f := range shellErrors(scripts) {
			t.Error(f)
		}
		if pwsh != "" {
			for _, f := range pwshErrors(t, pwsh, scripts) {
				t.Error(f)
			}
			continue
		}
		for _, r := range scripts {
			if r.shell == "pwsh" || r.shell == "powershell" {
				t.Logf("skipped, no pwsh on PATH: %s", r)
			}
		}
	}

	fixture := func(name string) string { return filepath.Join("testdata", "workflowlint", name) }
	for name, kind := range map[string]string{"unknown-label.yml": "runner-label", "bad-needs.yml": "job-needs"} {
		errs := actionlintErrors(t, fixture(name))
		if !slices.ContainsFunc(errs, func(e *actionlint.Error) bool { return e.Kind == kind }) {
			t.Errorf("fixture %s: no %s error in %v", name, kind, errs)
		}
	}
	got := shellErrors(runScripts(t, fixture("unterminated-if.yml")))
	if len(got) != 1 || !strings.Contains(got[0], "unterminated-if.yml: job check, step Broken script") {
		t.Errorf("fixture unterminated-if.yml: findings %q, want one naming the workflow, job and step", got)
	}
	if pwsh == "" {
		t.Log("skipped, no pwsh on PATH: fixture pwsh-scripts.yml")
		return
	}
	got = pwshErrors(t, pwsh, runScripts(t, fixture("pwsh-scripts.yml")))
	if len(got) != 1 || !strings.Contains(got[0], "pwsh-scripts.yml: job check, step Broken pwsh") {
		t.Errorf("fixture pwsh-scripts.yml: findings %q, want one naming the broken step only", got)
	}
}
