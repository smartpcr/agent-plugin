//go:build e2e

package e2e

// The Stage 5.9 suite (implementation-plan Stage 5.9, impl.md steps 22.9 and
// 22.10; TC-24s): DH-E-HUMAN-1, DH-E-HUMAN-6 and DH-E-HUMAN-7 on the operator's
// signed-in Claude Code route in a real Chromium, and M3-C-6 over the committed
// real_model_replay fixture tree.
//
// service:model-route-claude-code is a provided dependency: the operator's
// signed-in claude CLI. The suite provides its run-time inputs itself
// (s59Defaults, each only when the operator has not set it), then decides the
// route by its own preflight, TestSignedInRoutePreflight on route claude-code,
// bridged into a scratch tree. Each real-model row's scenario is then bridged
// on the route and must read passed and log
// "evidence: real-model route claude-code model <id>". A row never passes
// without the route: when the preflight fails the row is recorded
// "not run (model-route-claude-code preflight failed)" (e2e-scenarios.md) and
// its scenario fails, so acceptance stays open and the gate is red.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

const (
	s59Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_approvals_grants_and_late_answers_with_a_real_model.feature"
	// s59Route is the route the real-model rows must run on; s59RouteID is its
	// pseudo-row in the preflight's scratch index (a pre-check, not a scenario).
	s59Route     = "claude-code"
	s59RouteID   = "model-route-claude-code"
	s59RouteTest = "TestSignedInRoutePreflight"
	s59ModelEnv  = "DSH_SCENARIO_CLAUDE_CODE_MODEL"
	s59RoutesEnv = "DSH_SCENARIO_ROUTES"
	s59Human6    = "DH-E-HUMAN-6"
	s59Human6Run = "TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce"
	s59Absent    = "not run (model-route-claude-code preflight failed)"
	s59Replay    = "real_model_replay"
	s59Driver    = "dsh-scenario-driver"
)

// s59Rows are the real-model rows of this stage and the scenario test each bridges.
var s59Rows = map[string]string{
	"DH-E-HUMAN-1": "TestRealModelApprovalsAndSessionGrants",
	s59Human6:      s59Human6Run,
	"DH-E-HUMAN-7": "TestDirectoryGrantLifecycle",
}

// s59Defaults are the route's run-time inputs (e2e-scenarios.md;
// tools/harness-gate/inputs/s17.env), applied only where the operator has not
// set one. The layer routes a page-created session to {route}/{model}, offers
// it the fs tools and the workspace-write sandbox the approvals act on.
func s59Defaults() map[string]string {
	return map[string]string{
		s59ModelEnv: "sonnet",
		// llm.claude-code stays pending without human.secrets (s17.env's layer omits it).
		"DSH_SCENARIO_PREFLIGHT_LAYER":  `[{insert: [{id: route, name: "llm.{route}"}, {id: human.secrets, name: human.secrets}]}]`,
		"DSH_SCENARIO_PREFLIGHT_PROMPT": "Reply with the word ready and use no tool.",
		"DSH_SCENARIO_HUMAN6_LAYER": `[{insert: [{id: claude, name: llm.claude-code, config: {models: ["{model}"]}}, {id: human.secrets, name: human.secrets}]}, ` +
			`{id: host.conversation, name: host.conversation, merge: {route: "{route}", models: ["{model}"]}}, ` +
			`{id: preset.standard, name: agent.preset, merge: {children: {fs.tools: {}}}}, ` +
			`{id: sandbox.policy, name: sandbox.policy, merge: {defaultMode: workspace-write}}]`,
		"DSH_SCENARIO_HUMAN6_BOUND":  "2m",
		"DSH_SCENARIO_HUMAN1_PROMPT": "Use your file write tool to write the single word hello to the file {path}. Do nothing else.",
		"DSH_SCENARIO_HUMAN7_PROMPT": "Use your file write tool to write the single word hello to the file {path}. Do nothing else.",
		"DSH_SCENARIO_HUMAN6_PROMPT": "Call the ask_user_question tool once to ask me which colour I prefer, with a timeout of 10 seconds. " +
			"When it returns, reply with the answer in one sentence and stop.",
		"DSH_SCENARIO_HUMAN2_LOG": s59Driver + ` human2-log --home "{home}" --session {session}`,
		// The driver has no human6-log verb (impl.md step 22.9 names it): the
		// default fails naming the gap rather than inventing the log facts.
		"DSH_SCENARIO_HUMAN6_LOG": s59Missing("DSH_SCENARIO_HUMAN6_LOG: " + s59Driver + " has no human6-log verb"),
	}
}

// s59Missing is a command line of the platform shell that prints msg to stderr
// and exits 2.
func s59Missing(msg string) string {
	if runtime.GOOS == "windows" {
		return "echo " + msg + " 1>&2 & exit /b 2"
	}
	return `echo "` + msg + `" >&2; exit 2`
}

// s59PreflightIndex is the scratch index the route preflight is bridged under.
const s59PreflightIndex = `built-through: DH-S-11
stages:
  DH-S-22:
    - id: ` + s59RouteID + `
      authored: DH-S-21
      credential: claude-session
      evidence: real-model
`

var s59T testing.TB

// s59Env sets k to v and returns the function restoring it.
func s59Env(k, v string) func() {
	old, had := os.LookupEnv(k)
	os.Setenv(k, v)
	return func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	}
}

// s59Scratch is a scratch tree holding index at brgIndex.
func s59Scratch(prefix string, index []byte) (string, error) {
	root, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", err
	}
	s59T.Cleanup(func() { _ = os.RemoveAll(root) })
	dst := filepath.Join(root, filepath.FromSlash(brgIndex))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	return root, os.WriteFile(dst, index, 0o644)
}

// s59Bridge runs tests of the scenario package for id into root and returns
// the run and its run file; a run that did not pass is returned with its error.
func s59Bridge(root, id string, tests ...string) (*brgRun, string, error) {
	repo, err := brgRepoRoot()
	if err != nil {
		return nil, "", err
	}
	b := &brgBridge{harness: filepath.Join(repo, "src", "harness"), pkg: brgScenarios, root: root, out: os.Stdout}
	r, runErr := b.run(s59T, id, tests...)
	if r == nil {
		return nil, "", fmt.Errorf("the bridge did not run %s %v: %v", id, tests, runErr)
	}
	data, err := os.ReadFile(r.File)
	if err != nil {
		return r, "", fmt.Errorf("%s's run file %s: %w", id, r.File, err)
	}
	if !strings.Contains(string(data), "result: "+r.Result+"\n") || !strings.Contains(string(data), "row: "+r.Row+"\n") {
		return r, "", fmt.Errorf("%s's run file %s does not record its result %q and row", id, r.File, r.Result)
	}
	return r, string(data), runErr
}

// s59Shared is what the scenarios share in one run: the entry's verdict and
// the provisioned route, each taken once.
var s59Shared struct {
	entryOnce sync.Once
	root      string
	entryErr  error

	routeOnce sync.Once
	route     *brgRun
	routeOut  string
	routeErr  error
}

type s59Scenario struct {
	pre    s22Preflight
	root   string
	id     string
	run    *brgRun
	runOut string

	tree   string
	code   int
	stdout string
	stderr string
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over this
// checkout once. When it holds the rows are the story's evidence; when it is
// refused (M3-DEC-1) the refusal must be the gate's own, naming its cause, and
// the rows go to a scratch tree holding a copy of the acceptance index.
func (s *s59Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s59Shared.entryOnce.Do(func() {
		repo, err := brgRepoRoot()
		if err != nil {
			s59Shared.entryErr = err
			return
		}
		err = s22Entry(s59T, repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s59Shared.root = repo
			return
		case !errors.As(err, &refused):
			s59Shared.entryErr = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s59Shared.entryErr = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s59T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); rows go to a scratch tree:\n%v", err)
		index, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(brgIndex)))
		if err != nil {
			s59Shared.entryErr = err
			return
		}
		s59Shared.root, s59Shared.entryErr = s59Scratch("s59-root-", index)
	})
	s.root = s59Shared.root
	return s59Shared.entryErr
}

// provision provides service:model-route-claude-code for the whole run: the
// route's inputs (s59Defaults where unset), the preflight's browser as
// DSH_BROWSER, the run on route claude-code alone (M1-D-LOOP-6 A; M2-DEC-4),
// a short temp dir on Windows (the host's AF_UNIX control socket path must fit)
// and the scenario driver on PATH for the log hooks. The inputs stay set for
// the run (restored at its end), so every row's bridge reads the same.
func (s *s59Scenario) provision() {
	set := func(k, v string) { s59T.Cleanup(s59Env(k, v)) }
	for k, v := range s59Defaults() {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			set(k, v)
		}
	}
	if os.Getenv("DSH_BROWSER") == "" && s.pre.info.Path != "" {
		set("DSH_BROWSER", s.pre.info.Path)
	}
	set(s59RoutesEnv, s59Route)
	repo, err := brgRepoRoot()
	if err != nil {
		s59T.Logf("provision: %v", err)
		return
	}
	if runtime.GOOS == "windows" {
		if tmp, err := os.MkdirTemp(filepath.VolumeName(repo)+`\`, "s59-"); err == nil {
			s59T.Cleanup(func() { _ = os.RemoveAll(tmp) })
			set("TMP", tmp)
			set("TEMP", tmp)
		}
	}
	bin, err := os.MkdirTemp("", "s59-bin-")
	if err != nil {
		s59T.Logf("provision: %v", err)
		return
	}
	s59T.Cleanup(func() { _ = os.RemoveAll(bin) })
	build := exec.Command("go", "build", "-tags", "testhook,e2e", "-o", bin, "./internal/testkit/scenariodriver/cmd/"+s59Driver)
	build.Dir = filepath.Join(repo, "src", "harness")
	if out, err := build.CombinedOutput(); err != nil {
		// The rows that read the log hook then fail naming the missing driver.
		s59T.Logf("provision: building %s failed, its log hooks will fail: %v\n%s", s59Driver, err, out)
		return
	}
	set("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// routeProvided provisions the route once and bridges TestSignedInRoutePreflight
// on route claude-code into a scratch tree. A failing preflight fails the step:
// the route is not provided, and no real-model row may pass.
func (s *s59Scenario) routeProvided() error {
	if s.root == "" {
		return errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	s59Shared.routeOnce.Do(func() {
		s.provision()
		root, err := s59Scratch("s59-route-", []byte(s59PreflightIndex))
		if err != nil {
			s59Shared.routeErr = err
			return
		}
		r, out, err := s59Bridge(root, s59RouteID, s59RouteTest)
		s59Shared.route, s59Shared.routeOut = r, out
		if r == nil || out == "" {
			s59Shared.routeErr = err
			return
		}
		s59T.Logf("%s preflight: %s on %s reads %q (%s)", s59RouteID, s59RouteTest, s59Route, r.Result, r.File)
	})
	if s59Shared.routeErr != nil {
		return s59Shared.routeErr
	}
	if !s59Shared.route.passed() {
		return fmt.Errorf("%s is not provided: %s on %s reads %q; the run's output is in %s:\n%s",
			s59RouteID, s59RouteTest, s59Route, s59Shared.route.Result, s59Shared.route.File, s59Shared.routeOut)
	}
	return nil
}

// runRow bridges the row's scenario on the route. Without the route the row is
// recorded not run and the step fails; a run that does not pass fails it too.
func (s *s59Scenario) runRow(id, test string) error {
	if want, ok := s59Rows[id]; !ok || want != test {
		return fmt.Errorf("%s is not a row of this stage bridging %s (rows: %v)", id, test, s59Rows)
	}
	s.id = id
	if s59Shared.route == nil || !s59Shared.route.passed() {
		r, out, err := s.absent(id, test)
		s.run, s.runOut = r, out
		if err != nil {
			return err
		}
		return fmt.Errorf("%s cannot pass without %s: recorded %q (%s)", id, s59RouteID, r.Result, r.File)
	}
	r, out, err := s59Bridge(s.root, id, test)
	s.run, s.runOut = r, out
	if err != nil {
		return fmt.Errorf("%s on route %s: %w\n%s", id, s59Route, err, s59Failures(out))
	}
	return nil
}

// s59Failures is the failure lines of a run file's output, each with the
// indented lines that continue it (the host's stderr), the cause a failed row
// is read by.
func s59Failures(out string) string {
	var keep []string
	cont := 0
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "--- FAIL") || strings.HasPrefix(t, "result:") || strings.HasPrefix(t, "panic:"):
			keep, cont = append(keep, l), 0
		case strings.Contains(t, "_test.go:"):
			keep, cont = append(keep, l), 20
		case cont > 0 && strings.HasPrefix(l, "        ") && t != "":
			keep, cont = append(keep, l), cont-1
		default:
			cont = 0
		}
	}
	return strings.Join(keep, "\n")
}

// absent records the row's acceptance as not run, as the bridge records a run
// that never reached its test: a run file under evidence/runs holding the
// verdict, the preflight's result and the row. An existing run file for the
// same commit that records another result is acceptance and is kept.
func (s *s59Scenario) absent(id, test string) (*brgRun, string, error) {
	repo, err := brgRepoRoot()
	if err != nil {
		return nil, "", err
	}
	r := &brgRun{ID: id, Test: test, Tests: []string{test}, Passes: map[string]int{},
		Variant: brgVariant(id), Env: "-", Result: s59Absent}
	if r.Evidence, err = brgEvidenceKind(filepath.Join(s.root, filepath.FromSlash(brgIndex)), id); err != nil {
		return nil, "", err
	}
	if r.Commit, _, err = brgCommit(filepath.Join(repo, "src", "harness")); err != nil {
		return nil, "", err
	}
	name := brgRunName(id, r.Variant, r.Commit)
	r.File = filepath.Join(s.root, filepath.FromSlash(brgRuns), name)
	r.Row = fmt.Sprintf("| %s | %s | acceptance | required | %s | %s | %s | %s | evidence/runs/%s |",
		r.ID, r.Variant, r.Evidence, r.Env, r.Commit, r.Result, name)
	pre := "did not run"
	if p := s59Shared.route; p != nil {
		pre = fmt.Sprintf("reads %s (%s)", p.Result, p.File)
	}
	text := fmt.Sprintf("%s %s %s\ncommit: %s\ncommand: none (%s absent)\nenvironment: none\nexit: not run\nresult: %s\nrow: %s\n"+
		"\nroute preflight: %s on %s %s\n", brgStage, r.ID, r.Test, r.Commit, s59RouteID, r.Result, r.Row,
		s59RouteTest, s59Route, pre)
	kept, err := s53WriteAbsent(r.File, text)
	if err != nil {
		return r, "", err
	}
	if kept != "" {
		s59T.Logf("%s already records %s's acceptance at %s as %q; this run without the route leaves it untouched", r.File, id, r.Commit, kept)
	}
	fmt.Println("row: " + r.Row)
	return r, text, nil
}

// rowReads: the row is recorded as a required chromium acceptance row and
// reads passed.
func (s *s59Scenario) rowReads(id string) error {
	if s.run == nil || s.id != id {
		return fmt.Errorf("%s has not been recorded", id)
	}
	if !strings.Contains(s.run.Row, "| "+id+" | chromium | acceptance | required |") || !strings.Contains(s.runOut, "row: "+s.run.Row+"\n") {
		return fmt.Errorf("%s's row %q is not recorded as a required chromium acceptance row in its run file:\n%s", id, s.run.Row, s.runOut)
	}
	if !s.run.passed() || strings.Contains(s.runOut, "result: "+s59Absent) {
		return fmt.Errorf("the %s row reads %q, want passed; the run's output is in %s", id, s.run.Result, s.run.File)
	}
	return nil
}

// evidence: the row is a real-model row in the index and its record, and its
// run logs the route and the model it ran on (M3-C-6).
func (s *s59Scenario) evidence(id string) error {
	if s.run == nil || s.id != id {
		return fmt.Errorf("%s has not been recorded", id)
	}
	if s.run.Evidence != "real-model" || !strings.Contains(s.run.Row, " | real-model | ") {
		return fmt.Errorf("%s's row %q has evidence %q, want real-model", id, s.run.Row, s.run.Evidence)
	}
	model := strings.TrimSpace(os.Getenv(s59ModelEnv))
	want := "evidence: real-model route " + s59Route + " model " + model
	if model == "" || !slices.Contains(strings.Split(s.runOut, "\n"), want) {
		return fmt.Errorf("%s's run %s does not log %q among its evidence", id, s.run.File, want)
	}
	return nil
}

// human6Leg: the DH-E-HUMAN-6 run ran the claude-code leg, which passed once,
// and no other leg.
func (s *s59Scenario) human6Leg() error {
	if s.run == nil || s.id != s59Human6 {
		return fmt.Errorf("%s has not been recorded", s59Human6)
	}
	leg := "--- PASS: " + s59Human6Run + "/" + s59Route + " "
	if n := strings.Count(s.runOut, leg); n != 1 {
		return fmt.Errorf("%s's run %s passes its %s leg %d times, want once", s59Human6, s.run.File, s59Route, n)
	}
	if strings.Contains(s.runOut, s59Human6Run+"/copilot-cli") {
		return fmt.Errorf("%s's run %s ran the copilot-cli leg; the TC-24s row is the claude-code leg alone", s59Human6, s.run.File)
	}
	return nil
}

// Replay evidence refused (M3-C-6; golden).

var s59Gate struct {
	once sync.Once
	bin  string
	err  error
}

// s59GateBin builds tools/harness-gate of this checkout once.
func s59GateBin() (string, error) {
	s59Gate.once.Do(func() {
		repo, err := brgRepoRoot()
		if err != nil {
			s59Gate.err = err
			return
		}
		dir, err := os.MkdirTemp("", "s59-gate-")
		if err != nil {
			s59Gate.err = err
			return
		}
		s59T.Cleanup(func() { _ = os.RemoveAll(dir) })
		bin := filepath.Join(dir, "harness-gate")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		build := exec.Command("go", "build", "-o", bin, ".")
		build.Dir = filepath.Join(repo, "tools", "harness-gate")
		build.Env = brgEnv([]string{"GOWORK"}, "GOWORK=off")
		if out, err := build.CombinedOutput(); err != nil {
			s59Gate.err = fmt.Errorf("building harness-gate: %v\n%s", err, out)
			return
		}
		s59Gate.bin = bin
	})
	return s59Gate.bin, s59Gate.err
}

func s59GateDir() (string, error) {
	repo, err := brgRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(repo, "tools", "harness-gate"), nil
}

// fixtureTree lays the fixture tree over testdata/entry/m3/m2_closed, as the
// gate's own golden test does (m3EnteredTree), so the M3 entry holds and the
// tree is judged on its M3 records alone.
func (s *s59Scenario) fixtureTree(rel string) error {
	if filepath.Base(rel) != s59Replay {
		return fmt.Errorf("this binding lays %s, not %s", s59Replay, rel)
	}
	gate, err := s59GateDir()
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp("", "s59-replay-")
	if err != nil {
		return err
	}
	s59T.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.CopyFS(root, os.DirFS(filepath.Join(gate, "testdata", "entry", "m3", "m2_closed"))); err != nil {
		return err
	}
	src := filepath.Join(gate, filepath.FromSlash(rel))
	if err := os.CopyFS(filepath.Join(root, "docs"), os.DirFS(filepath.Join(src, "docs"))); err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	read := func(dir string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(brgIndex)))
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err
	}
	m2, err := read(root)
	if err != nil {
		return err
	}
	m3, err := read(src)
	if err != nil {
		return err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return fmt.Errorf("cannot merge the indexes of m2_closed and %s", rel)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(brgIndex)), []byte(head+stages), 0o644); err != nil {
		return err
	}
	s.tree = root
	return nil
}

// replayRow: the tree's DH-S-22 record has a DH-E-HUMAN-1 row whose Evidence
// cell reads replay, and its index lists DH-E-HUMAN-1 as real-model.
func (s *s59Scenario) replayRow() error {
	if s.tree == "" {
		return errors.New("the fixture tree has not been laid")
	}
	if kind, err := brgEvidenceKind(filepath.Join(s.tree, filepath.FromSlash(brgIndex)), "DH-E-HUMAN-1"); err != nil || kind != "real-model" {
		return fmt.Errorf("the tree's index lists DH-E-HUMAN-1 with evidence %q (%v), want real-model", kind, err)
	}
	data, err := os.ReadFile(filepath.Join(s.tree, filepath.FromSlash(path59Record)))
	if err != nil {
		return err
	}
	var rows []string
	for _, l := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "| DH-E-HUMAN-1 |") {
			rows = append(rows, l)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("the tree's DH-S-22 record has %d DH-E-HUMAN-1 rows, want one: %q", len(rows), rows)
	}
	cells := strings.Split(strings.Trim(rows[0], "|"), "|")
	if len(cells) < 8 || strings.TrimSpace(cells[4]) != "replay" || strings.TrimSpace(cells[7]) != "passed" {
		return fmt.Errorf("the tree's DH-E-HUMAN-1 row %q does not read evidence replay, result passed", rows[0])
	}
	return nil
}

const path59Record = "docs/stories/harness-DSH-M3/evidence/DH-S-22.md"

func (s *s59Scenario) gateRuns(cmd string) error {
	if s.tree == "" {
		return errors.New("the fixture tree has not been laid")
	}
	args := strings.Fields(cmd)
	if len(args) < 2 || args[0] != "harness-gate" || args[len(args)-1] != "<tree>" || args[len(args)-2] != "--root" {
		return fmt.Errorf("the command %q is not a harness-gate command over --root <tree>", cmd)
	}
	bin, err := s59GateBin()
	if err != nil {
		return err
	}
	gate, err := s59GateDir()
	if err != nil {
		return err
	}
	args = append(args[1:len(args)-1], s.tree)
	c := exec.Command(bin, args...)
	c.Dir = gate
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err = c.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		s.code = 0
	case errors.As(err, &exit):
		s.code = exit.ExitCode()
	default:
		return err
	}
	s.stdout, s.stderr = stdout.String(), stderr.String()
	return nil
}

func (s *s59Scenario) exitsReporting(code int, want string) error {
	if s.code != code || !strings.Contains(s.stdout, want) {
		return fmt.Errorf("harness-gate exited %d, want %d reporting %q:\n%s%s", s.code, code, want, s.stdout, s.stderr)
	}
	return nil
}

// equalsGolden: the run's exit code and output equal the section of the gate's
// committed golden that records the same command over the same tree.
func (s *s59Scenario) equalsGolden(header, rel string) error {
	gate, err := s59GateDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(gate, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	golden := strings.ReplaceAll(string(data), "\r\n", "\n")
	head := fmt.Sprintf("== %s (exit %d)\n", header, s.code)
	start := strings.Index(golden, head)
	if start < 0 {
		return fmt.Errorf("%s has no section %q", rel, strings.TrimSpace(head))
	}
	want := golden[start:]
	if end := strings.Index(want[len(head):], "\n== "); end >= 0 {
		want = want[:len(head)+end+1]
	}
	got := head + strings.ReplaceAll(s.stdout, "\r\n", "\n")
	if s.stderr != "" {
		got += "stderr: " + strings.ReplaceAll(s.stderr, "\r\n", "\n")
	}
	if got != want {
		return fmt.Errorf("the output differs from %s\n--- got\n%s--- want\n%s", rel, got, want)
	}
	return nil
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_approvals_grants_and_late_answers_with_a_real_model(ctx *godog.ScenarioContext) {
	s := &s59Scenario{}
	ctx.Step(s22PreflightRe, s.pre.step(s59T))
	ctx.Step(`^the DH-S-22 entry decides where the rows are recorded$`, s.entry)
	ctx.Step(`^the model-route-claude-code route is provided: TestSignedInRoutePreflight passes on route claude-code$`, s.routeProvided)
	ctx.Step(`^(DH-E-HUMAN-\d+) runs (Test\w+) on the route and passes$`, s.runRow)
	ctx.Step(`^the (DH-E-HUMAN-\d+) row reads passed$`, s.rowReads)
	ctx.Step(`^the (DH-E-HUMAN-\d+) row's evidence is real-model and its run logs the route claude-code with its model id$`, s.evidence)
	ctx.Step(`^the DH-E-HUMAN-6 run is the claude-code leg of TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce, passed once$`, s.human6Leg)
	ctx.Step(`^the harness-gate fixture tree "([^"]+)" laid over the closed M2 records$`, s.fixtureTree)
	ctx.Step(`^its DH-E-HUMAN-1 row reads "evidence: replay" while its index lists DH-E-HUMAN-1 with "evidence: real-model"$`, s.replayRow)
	ctx.Step(`^"([^"]+)" runs$`, s.gateRuns)
	ctx.Step(`^it exits (\d+) reporting "([^"]+)"$`, s.exitsReporting)
	ctx.Step(`^its output equals the "([^"]+)" section of (testdata/\S+)$`, s.equalsGolden)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_approvals_grants_and_late_answers_with_a_real_model(t *testing.T) {
	s59T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_approvals_grants_and_late_answers_with_a_real_model",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_approvals_grants_and_late_answers_with_a_real_model,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s59Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.9 scenarios failed")
	}
}
