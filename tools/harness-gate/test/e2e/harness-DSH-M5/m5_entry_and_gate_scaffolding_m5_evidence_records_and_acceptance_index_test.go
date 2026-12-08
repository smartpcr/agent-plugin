//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// m5eiWorld is the state of one scenario of the harness:DSH-M5 Stage 1.2 suite.
type m5eiWorld struct {
	repo, module string

	index      *acceptance.Index
	unitTest   m5eiRun
	acc58Count int

	records    map[string]*closure.Record
	recordDir  string
	treeHashes map[string][32]byte

	tablePath string
	tableDoc  string
	table     *closure.M5EnablingTable

	fixture string
	require m5eiRun
}

type m5eiRun struct {
	out  string
	code int
}

// m5eiNoScenarioStages are the M5 index keys that run no scenario (implementation-plan
// Stage 1.2): every M5 stage but the guarded build stages and DH-S-58.
var m5eiNoScenarioStages = []string{"DH-S-49", "DH-S-51", "DH-S-53", "DH-S-55", "DH-S-57", "DH-S-59"}

// m5eiModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M5.
func m5eiModuleRoot() (string, error) {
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

// m5eiRepoRoot is the checkout holding tools/harness-gate.
func m5eiRepoRoot() (string, error) {
	mod, err := m5eiModuleRoot()
	if err != nil {
		return "", err
	}
	repo := filepath.Dir(filepath.Dir(mod))
	if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(acceptance.IndexPath))); err != nil {
		return "", fmt.Errorf("repository root %s has no %s: %w", repo, acceptance.IndexPath, err)
	}
	return repo, nil
}

// m5eiGoEnv is the environment of a "go" subprocess run as GOWORK=off go -C
// tools/harness-gate does: tools/harness-gate is its own module outside go.work.
func m5eiGoEnv() []string {
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(strings.ToUpper(kv), "GOWORK=")
	}), "GOWORK=off")
}

func m5eiRunCmd(cmd *exec.Cmd) (m5eiRun, error) {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return m5eiRun{}, fmt.Errorf("run %v: %w", cmd.Args, err)
		}
		code = exit.ExitCode()
	}
	return m5eiRun{out: strings.ReplaceAll(out.String(), "\r\n", "\n"), code: code}, nil
}

var (
	m5eiBuildOnce sync.Once
	m5eiGateBin   string
	m5eiBuildErr  error
)

// m5eiBuildGate builds the harness-gate binary once, as "go -C tools/harness-gate run ."
// would, so each CLI scenario runs the module's own main package.
func m5eiBuildGate() (string, error) {
	m5eiBuildOnce.Do(func() {
		mod, err := m5eiModuleRoot()
		if err != nil {
			m5eiBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-m5ei-e2e-")
		if err != nil {
			m5eiBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		m5eiGateBin = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", m5eiGateBin, ".")
		cmd.Dir = mod
		cmd.Env = m5eiGoEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			m5eiBuildErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return m5eiGateBin, m5eiBuildErr
}

func m5eiHashTree(dir string) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = sha256.Sum256(data)
		return nil
	})
	return out, err
}

func (w *m5eiWorld) treeUnchanged(what string) error {
	after, err := m5eiHashTree(w.recordDir)
	if err != nil {
		return err
	}
	if len(after) != len(w.treeHashes) {
		return fmt.Errorf("%s: %d files before the run, %d after", what, len(w.treeHashes), len(after))
	}
	for p, h := range w.treeHashes {
		if after[p] != h {
			return fmt.Errorf("%s: %s changed during the run", what, p)
		}
	}
	return nil
}

func m5eiEntryIDs(s acceptance.Stage) []string {
	var out []string
	for _, e := range s.Scenarios {
		out = append(out, e.ID)
	}
	return out
}

// --- Scenario: Index carries every M5 scenario once ---

func (w *m5eiWorld) committedIndex(rel string) error {
	if rel != acceptance.IndexPath {
		return fmt.Errorf("index path %q, want the gate's %q", rel, acceptance.IndexPath)
	}
	var err error
	if w.repo, err = m5eiRepoRoot(); err != nil {
		return err
	}
	w.module, err = m5eiModuleRoot()
	return err
}

// indexLoaded reads the committed index in process and runs the acceptance package's
// own index tests on it as a GOWORK=off "go test" subprocess.
func (w *m5eiWorld) indexLoaded(command string) error {
	if !strings.Contains(command, "./acceptance/...") {
		return fmt.Errorf("command %q does not test ./acceptance/...", command)
	}
	var err error
	if w.index, err = acceptance.ReadIndex(w.repo); err != nil {
		return err
	}
	cmd := exec.Command("go", "test", "-v", "-count=1", "-run", "^(TestLiveIndexListsM5|TestCheckM5Index)$", "./acceptance/...")
	cmd.Dir = w.module
	cmd.Env = m5eiGoEnv()
	w.unitTest, err = m5eiRunCmd(cmd)
	return err
}

func (w *m5eiWorld) stageIDs(id string) ([]string, error) {
	s, ok := w.index.Stage(id)
	if !ok {
		return nil, fmt.Errorf("index does not list %s", id)
	}
	return m5eiEntryIDs(s), nil
}

func (w *m5eiWorld) acceptanceListed(n int, table *godog.Table) error {
	got, err := w.stageIDs(acceptance.M5AcceptanceStage)
	if err != nil {
		return err
	}
	var want []string
	for _, row := range table.Rows[1:] {
		want = append(want, strings.Fields(row.Cells[1].Value)...)
	}
	if len(want) != n {
		return fmt.Errorf("golden table holds %d ids, the scenario says %d", len(want), n)
	}
	if len(got) != n {
		return fmt.Errorf("%s lists %d ids, want exactly %d: %v", acceptance.M5AcceptanceStage, len(got), n, got)
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s lists %v,\nwant in impl.md step order %v", acceptance.M5AcceptanceStage, got, want)
	}
	w.acc58Count = n
	return nil
}

func (w *m5eiWorld) guardedListed(table *godog.Table) error {
	for _, row := range table.Rows[1:] {
		stage := row.Cells[0].Value
		n, err := strconv.Atoi(row.Cells[1].Value)
		if err != nil {
			return err
		}
		want := strings.Fields(row.Cells[2].Value)
		if len(want) != n {
			return fmt.Errorf("golden row %s holds %d ids, count says %d", stage, len(want), n)
		}
		got, err := w.stageIDs(stage)
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("%s lists %d ids %v, want %d: %v", stage, len(got), got, n, want)
		}
	}
	return nil
}

func (w *m5eiWorld) emptyStagesListed() error {
	for _, id := range m5eiNoScenarioStages {
		got, err := w.stageIDs(id)
		if err != nil {
			return err
		}
		if len(got) != 0 {
			return fmt.Errorf("%s lists %v, want []", id, got)
		}
	}
	return nil
}

func (w *m5eiWorld) noIDTwice() error {
	seen := map[string]string{}
	var dup []string
	for _, s := range w.index.Stages {
		for _, e := range s.Scenarios {
			if prev, ok := seen[e.ID]; ok {
				dup = append(dup, fmt.Sprintf("%s under %s and %s", e.ID, prev, s.ID))
			}
			seen[e.ID] = s.ID
		}
	}
	if len(dup) > 0 {
		return fmt.Errorf("ids indexed twice: %s", strings.Join(dup, "; "))
	}
	if err := acceptance.CheckM5Index(w.index); err != nil {
		return fmt.Errorf("CheckM5Index on the committed index: %w", err)
	}
	return nil
}

func (w *m5eiWorld) builtThrough(want string) error {
	if w.index.BuiltThrough != want {
		return fmt.Errorf("built-through reads %q, want %q", w.index.BuiltThrough, want)
	}
	return nil
}

func (w *m5eiWorld) unitTestsPass() error {
	r := w.unitTest
	if r.code != 0 {
		return fmt.Errorf("GOWORK=off go test ./acceptance/...: exit %d\n%s", r.code, r.out)
	}
	// Each selected test must report its own PASS line; a match on only one of
	// them, or a cached result, is not evidence that both ran.
	var missing []string
	for _, name := range []string{"TestLiveIndexListsM5", "TestCheckM5Index"} {
		if !strings.Contains(r.out, "--- PASS: "+name+" (") {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("GOWORK=off go test ./acceptance/... did not pass %s:\n%s", strings.Join(missing, ", "), r.out)
	}
	return nil
}

// --- Scenario: Skeleton evidence records parse ---

func (w *m5eiWorld) committedRecords(first, last string) error {
	repo, err := m5eiRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	if len(closure.M5Stages) != 11 {
		return fmt.Errorf("closure.M5Stages has %d stages, want eleven", len(closure.M5Stages))
	}
	if p := closure.RecordPath(closure.M5Story, closure.M5Stages[0]); p != first {
		return fmt.Errorf("first M5 record at %s, want %s", p, first)
	}
	if want := filepath.Base(closure.RecordPath(closure.M5Story, closure.M5Stages[10])); want != last {
		return fmt.Errorf("last M5 record is %s, want %s", want, last)
	}
	w.recordDir = filepath.Join(repo, filepath.FromSlash(closure.EvidenceDir(closure.M5Story)))
	for n := 49; n <= 59; n++ {
		p := filepath.Join(w.recordDir, fmt.Sprintf("DH-S-%d.md", n))
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("committed skeleton DH-S-%d: %w", n, err)
		}
	}
	w.treeHashes, err = m5eiHashTree(w.recordDir)
	return err
}

func (w *m5eiWorld) recordsParsed() error {
	w.records = map[string]*closure.Record{}
	for n := 49; n <= 59; n++ {
		stage := fmt.Sprintf("DH-S-%d", n)
		rec, err := closure.ReadRecord(w.repo, closure.M5Story, stage)
		if err != nil {
			return fmt.Errorf("%s: %w", stage, err)
		}
		w.records[stage] = rec
	}
	return nil
}

func (w *m5eiWorld) eachOpen(line string) error {
	if line != "Closure status: open" {
		return fmt.Errorf("unexpected status line %q", line)
	}
	for stage, rec := range w.records {
		if rec.Status != closure.StatusOpen || rec.StatusValue != "open" {
			return fmt.Errorf("%s: status %s (%q), want open", stage, rec.Status, rec.StatusValue)
		}
	}
	return nil
}

func (w *m5eiWorld) zeroTicked() error {
	for stage, rec := range w.records {
		if !rec.Steps.Present || !rec.Steps.Has("commit") {
			return fmt.Errorf("%s has no Steps table with a Commit column", stage)
		}
		if len(rec.Steps.Rows) == 0 {
			return fmt.Errorf("%s lists no step", stage)
		}
		for _, r := range rec.Steps.Rows {
			if c := r.Get("commit"); c != "" {
				return fmt.Errorf("%s:%d: step %s is ticked with commit %q", rec.Path, r.Line, r.Get("step"), c)
			}
		}
	}
	return nil
}

func (w *m5eiWorld) everyScenarioPending(want string) error {
	total := 0
	for stage, rec := range w.records {
		if !rec.Scenarios.Present {
			return fmt.Errorf("%s has no Scenarios table", stage)
		}
		for _, r := range rec.Scenarios.Rows {
			total++
			if got := r.Get("result"); got != want {
				return fmt.Errorf("%s:%d: %s reads %q, want %q", rec.Path, r.Line, r.Get("scenario"), got, want)
			}
			if c := r.Get("commit"); c != "" {
				return fmt.Errorf("%s:%d: %s has a run commit %q", rec.Path, r.Line, r.Get("scenario"), c)
			}
		}
	}
	if total == 0 {
		return fmt.Errorf("no scenario row in any M5 skeleton")
	}
	return nil
}

func (w *m5eiWorld) acceptanceRowsMatchIndex(n int) error {
	x, err := acceptance.ReadIndex(w.repo)
	if err != nil {
		return err
	}
	s, ok := x.Stage(acceptance.M5AcceptanceStage)
	if !ok {
		return fmt.Errorf("index does not list %s", acceptance.M5AcceptanceStage)
	}
	want := m5eiEntryIDs(s)
	var got []string
	for _, r := range w.records[acceptance.M5AcceptanceStage].Scenarios.Rows {
		if r.Get("venue") == "acceptance" {
			got = append(got, r.Get("scenario"))
		}
	}
	if len(want) != n || len(got) != n {
		return fmt.Errorf("index lists %d, record holds %d acceptance rows; want %d each", len(want), len(got), n)
	}
	a, b := slices.Clone(got), slices.Clone(want)
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return fmt.Errorf("DH-S-58 rows %v, index %v", got, want)
	}
	return nil
}

func (w *m5eiWorld) recordsUnchanged() error { return w.treeUnchanged("committed evidence records") }

// --- Scenario: Enabling table prefills credential and key rows ---

func (w *m5eiWorld) committedTable(rel string) error {
	if rel != closure.M5EnablingTablePath {
		return fmt.Errorf("enabling table path %q, want the reader's %q", rel, closure.M5EnablingTablePath)
	}
	repo, err := m5eiRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	w.tablePath = filepath.Join(repo, filepath.FromSlash(rel))
	b, err := os.ReadFile(w.tablePath)
	if err != nil {
		return err
	}
	w.tableDoc = string(b)
	return nil
}

func (w *m5eiWorld) tableParsed() error {
	var err error
	w.table, err = closure.ReadM5EnablingTable(w.repo)
	return err
}

func (w *m5eiWorld) featuresRead(table *godog.Table) error {
	for _, row := range table.Rows[1:] {
		key, want := row.Cells[0].Value, row.Cells[1].Value
		for _, platform := range []string{"Windows", "Linux"} {
			got, ok := w.table.State(key, platform)
			if !ok {
				return fmt.Errorf("enabling table has no %s row on %s", key, platform)
			}
			if got.State != want {
				return fmt.Errorf("%s on %s reads %q, want %q", key, platform, got.State, want)
			}
		}
	}
	return nil
}

func (w *m5eiWorld) everyMacOS(want string) error {
	keys := map[string]bool{}
	mac := map[string]bool{}
	for _, f := range w.table.Features {
		keys[f.Key] = true
		if f.Platform != "macOS" {
			continue
		}
		mac[f.Key] = true
		if f.State != want {
			return fmt.Errorf("line %d: %s on macOS reads %q, want %q", f.Line, f.Key, f.State, want)
		}
	}
	if len(keys) == 0 {
		return fmt.Errorf("enabling table lists no feature")
	}
	for k := range keys {
		if !mac[k] {
			return fmt.Errorf("feature %s has no macOS row", k)
		}
	}
	return nil
}

// tableRefusesPendingCredential flips the committed DH-D-CONNECT-11 Windows row to
// pending in memory; the reader must name it. The committed file is not written.
func (w *m5eiWorld) tableRefusesPendingCredential(state string) error {
	lines := strings.Split(w.tableDoc, "\n")
	cell := "| Windows | " + closure.M5CredentialState + " |"
	hit := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "| `DH-D-CONNECT-11`") && strings.Contains(l, cell) {
			hit = i
			break
		}
	}
	if hit < 0 {
		return fmt.Errorf("committed table has no DH-D-CONNECT-11 Windows row reading %q", closure.M5CredentialState)
	}
	lines[hit] = strings.Replace(lines[hit], cell, "| Windows | "+state+" |", 1)
	_, err := closure.ParseM5EnablingTable(strings.Join(lines, "\n"))
	if err == nil {
		return fmt.Errorf("ParseM5EnablingTable accepted DH-D-CONNECT-11 on Windows reading %q", state)
	}
	if !strings.Contains(err.Error(), "DH-D-CONNECT-11 on Windows") || !strings.Contains(err.Error(), closure.M5CredentialState) {
		return fmt.Errorf("refusal does not name DH-D-CONNECT-11 on Windows and its fixed state: %v", err)
	}
	return nil
}

// --- Scenario: Unauthored indexed id blocks its run ---

func (w *m5eiWorld) authoredFixture(rel string) error {
	mod, err := m5eiModuleRoot()
	if err != nil {
		return err
	}
	rel = strings.TrimPrefix(strings.TrimSuffix(rel, "/"), "tools/harness-gate/")
	w.fixture = filepath.Join(mod, filepath.FromSlash(rel))
	x, err := acceptance.ReadIndex(w.fixture)
	if err != nil {
		return err
	}
	got, err := x.Required(acceptance.M5AcceptanceStage)
	if err != nil {
		return err
	}
	if want := []string{"DH-E-XCUA-1", "DH-E-XMISC-4"}; !slices.Equal(got, want) {
		return fmt.Errorf("fixture index lists %v under DH-S-58, want %v", got, want)
	}
	src, err := os.ReadFile(filepath.Join(w.fixture, filepath.FromSlash(acceptance.ScenarioTestsDir), "xcua_scenario_test.go"))
	if err != nil {
		return err
	}
	for _, part := range []string{"//go:build scenario", "//dsh:scenario DH-E-XCUA-1", "preflight(t,", "t.Cleanup("} {
		if !strings.Contains(string(src), part) {
			return fmt.Errorf("fixture xcua_scenario_test.go lacks %q", part)
		}
	}
	w.recordDir = w.fixture
	w.treeHashes, err = m5eiHashTree(w.fixture)
	return err
}

func (w *m5eiWorld) requireRuns(command string) error {
	_, rest, ok := strings.Cut(command, " run . ")
	if !ok {
		return fmt.Errorf("command %q does not run the harness-gate module", command)
	}
	var args []string
	for _, a := range strings.Fields(rest) {
		if a == "<fixture>" {
			a = w.fixture
		}
		args = append(args, a)
	}
	bin, err := m5eiBuildGate()
	if err != nil {
		return err
	}
	w.require, err = m5eiRunCmd(exec.Command(bin, args...))
	return err
}

func (w *m5eiWorld) requireNamesMissing(id string) error {
	r := w.require
	if r.code != 1 {
		return fmt.Errorf("require: exit %d, want 1\n%s", r.code, r.out)
	}
	if !strings.Contains(r.out, id+": "+acceptance.NoScenarioTest) {
		return fmt.Errorf("require does not name %s as having no scenario test:\n%s", id, r.out)
	}
	if !strings.Contains(r.out, "DH-S-58: 1 indexed scenarios are not authored") {
		return fmt.Errorf("require does not report exactly one unauthored DH-S-58 scenario:\n%s", r.out)
	}
	return nil
}

func (w *m5eiWorld) requireDoesNotName(id string) error {
	if strings.Contains(w.require.out, id) {
		return fmt.Errorf("require names %s:\n%s", id, w.require.out)
	}
	return nil
}

func (w *m5eiWorld) fixtureUnchanged() error { return w.treeUnchanged("committed fixture tree") }

func InitializeScenario_m5_entry_and_gate_scaffolding_m5_evidence_records_and_acceptance_index(ctx *godog.ScenarioContext) {
	w := &m5eiWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = m5eiWorld{}
		return c, nil
	})

	ctx.Step(`^the committed "([^"]*)"$`, func(rel string) error {
		if rel == closure.M5EnablingTablePath {
			return w.committedTable(rel)
		}
		return w.committedIndex(rel)
	})
	ctx.Step(`^"(GOWORK=off go -C tools/harness-gate test [^"]*)" loads it$`, w.indexLoaded)
	ctx.Step(`^DH-S-58 lists exactly (\d+) ids, by impl\.md step:$`, w.acceptanceListed)
	ctx.Step(`^the guarded keys list:$`, w.guardedListed)
	ctx.Step(`^DH-S-49, DH-S-51, DH-S-53, DH-S-55, DH-S-57 and DH-S-59 are listed with no scenario$`, w.emptyStagesListed)
	ctx.Step(`^no id appears twice in the index$`, w.noIDTwice)
	ctx.Step(`^built-through still reads "([^"]*)"$`, w.builtThrough)
	ctx.Step(`^the acceptance package's own index tests pass$`, w.unitTestsPass)

	ctx.Step(`^the eleven committed "([^"]*)"\.\."([^"]*)" files$`, w.committedRecords)
	ctx.Step(`^the closure package's record parser reads them$`, w.recordsParsed)
	ctx.Step(`^each parses with "([^"]*)"$`, w.eachOpen)
	ctx.Step(`^each has zero ticked steps$`, w.zeroTicked)
	ctx.Step(`^every scenario row of each reads "([^"]*)"$`, w.everyScenarioPending)
	ctx.Step(`^DH-S-58 holds a scenario row for each of the (\d+) indexed ids$`, w.acceptanceRowsMatchIndex)
	ctx.Step(`^the committed evidence records are unchanged$`, w.recordsUnchanged)

	ctx.Step(`^the C238 enabling-table reader parses it$`, w.tableParsed)
	ctx.Step(`^on Windows and Linux these features read:$`, w.featuresRead)
	ctx.Step(`^every macOS cell reads "([^"]*)"$`, w.everyMacOS)
	ctx.Step(`^the reader refuses the table once a credential row reads "([^"]*)"$`, w.tableRefusesPendingCredential)

	ctx.Step(`^a fixture index listing DH-E-XCUA-1 and DH-E-XMISC-4 under DH-S-58 and a "//dsh:scenario DH-E-XCUA-1" test with preflight and cleanup only, under "([^"]*)"$`, w.authoredFixture)
	ctx.Step(`^"(GOWORK=off go -C tools/harness-gate run \. require [^"]*)" runs$`, w.requireRuns)
	ctx.Step(`^it exits 1 naming (DH-E-[A-Z]+-\d+) as having no scenario test$`, w.requireNamesMissing)
	ctx.Step(`^it does not name (DH-E-[A-Z]+-\d+)$`, w.requireDoesNotName)
	ctx.Step(`^it does not name (DH-E-[A-Z]+-\d+), which another stage runs$`, w.requireDoesNotName)
	ctx.Step(`^the committed fixture tree is unchanged$`, w.fixtureUnchanged)
}

func TestE2E_m5_entry_and_gate_scaffolding_m5_evidence_records_and_acceptance_index(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_m5_entry_and_gate_scaffolding_m5_evidence_records_and_acceptance_index,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m5_entry_and_gate_scaffolding_m5_evidence_records_and_acceptance_index.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	t.Cleanup(func() {
		if m5eiGateBin != "" {
			os.RemoveAll(filepath.Dir(m5eiGateBin))
		}
	})
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
