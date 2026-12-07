//go:build e2e

package e2e

import (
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

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// s105World is the state of one scenario of the harness:DSH-M4 Stage 10.5 suite.
type s105World struct {
	root     string // repository root
	src      string // the DH-S-48 record under check
	path     string // where src was read from or written to
	record   *closure.Record
	blockers []string
	tmp      []string

	// harness-trace verify
	traceDir  string // the -repo the last verify ran against
	traceCode int
	traceOut  string

	// enabling table
	feature    closure.FeatureProof
	winProving []string // the feature's scenarios with a Windows half
	input      string   // the DH-S-48 record fed to the generator
	table      string   // the committed enabling table
	generated  string
}

const s105GoldenCommit = "0123abcd"

// s105BinDir holds the harness-gate and harness-trace binaries the suite builds once.
var (
	s105BinDir   string
	s105BuildMu  sync.Mutex
	s105Binaries = map[string]string{}
)

// s105Binary builds the command of module dir (relative to the repository root) once
// and returns its path.
func s105Binary(root, dir string) (string, error) {
	s105BuildMu.Lock()
	defer s105BuildMu.Unlock()
	if p, ok := s105Binaries[dir]; ok {
		return p, nil
	}
	if s105BinDir == "" {
		d, err := os.MkdirTemp("", "dhs48-e2e-bin-")
		if err != nil {
			return "", err
		}
		s105BinDir = d
	}
	exe := filepath.Join(s105BinDir, filepath.Base(dir))
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", exe, ".")
	cmd.Dir = filepath.Join(root, filepath.FromSlash(dir))
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %v\n%s", dir, err, out)
	}
	s105Binaries[dir] = exe
	return exe, nil
}

// s105Run runs the binary of module dir with args and returns its exit code and
// combined stdout and stderr; an error only when it could not run.
func (w *s105World) run(dir string, args ...string) (int, string, error) {
	exe, err := s105Binary(w.root, dir)
	if err != nil {
		return 0, "", err
	}
	out, err := exec.Command(exe, args...).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out), nil
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out), nil
	}
	return 0, string(out), err
}

func (w *s105World) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dhs48-e2e-")
	if err == nil {
		w.tmp = append(w.tmp, d)
	}
	return d, err
}

func (w *s105World) readFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), nil
}

func (w *s105World) load(path string) error {
	src, err := w.readFile(path)
	if err != nil {
		return err
	}
	w.src, w.path = src, path
	return nil
}

func (w *s105World) goldenPath() string {
	return filepath.Join(w.root, "tools", "harness-gate", "closure", "testdata", "dhs48_closure", "closed", "DH-S-48.md")
}

// --- Closure needs every required row -------------------------------------------

func (w *s105World) goldenRecord(required, macos int) error {
	if err := w.load(w.goldenPath()); err != nil {
		return err
	}
	if n := len(acceptance.S48Rows()); n != required {
		return fmt.Errorf("acceptance.S48Rows has %d rows, want %d", n, required)
	}
	if got := strings.Count(w.src, "| pass |"); got != required {
		return fmt.Errorf("golden record holds %d pass rows, want %d", got, required)
	}
	if got := strings.Count(w.src, "| -- | -- | -- | not run (macos-return-stage) |"); got != macos {
		return fmt.Errorf("golden record holds %d macOS or Safari rows, want %d", got, macos)
	}
	return nil
}

func (w *s105World) committedRecord() error {
	return w.load(filepath.Join(w.root, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", acceptance.S48Stage))))
}

// setRow sets the Result cell of the one ClosureRecord row of id whose OS cell is osCell,
// in | Scenario | Step | OS | Credential | Run id | Commit | Result |.
func (w *s105World) setRow(osCell, id, result string) error {
	lines := strings.Split(w.src, "\n")
	hit := -1
	for i, l := range lines {
		if !strings.HasPrefix(l, "| "+id+" | ") {
			continue
		}
		cells := strings.Split(strings.Trim(l, "|"), "|")
		if len(cells) != 7 || strings.TrimSpace(cells[2]) != osCell {
			continue
		}
		if hit >= 0 {
			return fmt.Errorf("record holds the %s row %s twice", osCell, id)
		}
		hit = i
	}
	if hit < 0 {
		return fmt.Errorf("record has no ClosureRecord row %s on %s", id, osCell)
	}
	cells := strings.Split(strings.Trim(lines[hit], "|"), "|")
	if strings.TrimSpace(cells[6]) != "pass" {
		return fmt.Errorf("row %s on %s reads %q before the change, want pass", id, osCell, strings.TrimSpace(cells[6]))
	}
	cells[6] = " " + result + " "
	lines[hit] = "|" + strings.Join(cells, "|") + "|"
	w.src = strings.Join(lines, "\n")
	return nil
}

func (w *s105World) rowChangedInTempCopy(osCell, id, result string) error {
	if err := w.setRow(osCell, id, result); err != nil {
		return err
	}
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.path = filepath.Join(dir, "DH-S-48.md")
	if err := os.WriteFile(w.path, []byte(w.src), 0o644); err != nil {
		return err
	}
	return w.load(w.path)
}

func (w *s105World) check() error {
	rec, err := closure.ParseDocument(w.path, strings.NewReader(w.src), closure.S48ClosureHeading)
	if err != nil {
		return err
	}
	w.record, w.blockers = rec, closure.S48Ready(rec)
	return nil
}

func (w *s105World) stateIs(want string) error {
	if got := closure.S48State(w.record); got != want {
		return fmt.Errorf("DH-S-48 is %s, want %s; blockers %q", got, want, w.blockers)
	}
	refusal, _ := closure.S48Close(w.record)
	if want == "closed" && (len(w.blockers) != 0 || refusal != "") {
		return fmt.Errorf("closed with refusal %q and blockers %q", refusal, w.blockers)
	}
	if want == "open" && refusal == "" {
		return fmt.Errorf("S48Close admits an open record")
	}
	return nil
}

func s105Names(s string, parts ...string) error {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return fmt.Errorf("%q does not name %q", s, p)
		}
	}
	return nil
}

func (w *s105World) oneBlockerNames(a, b, c, d string) error {
	if len(w.blockers) != 1 {
		return fmt.Errorf("blockers %q, want exactly one", w.blockers)
	}
	return s105Names(w.blockers[0], a, b, c, d)
}

// scratchRepo writes src as the DH-S-48 record of a new scratch repository.
func (w *s105World) scratchRepo(src string) (string, error) {
	dir, err := w.tempDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, filepath.FromSlash(closure.RecordPath("harness:DSH-M4", acceptance.S48Stage)))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return dir, os.WriteFile(path, []byte(src), 0o644)
}

func (w *s105World) scratchStates() (closure.StageState, error) {
	dir, err := w.scratchRepo(w.src)
	if err != nil {
		return closure.StageState{}, err
	}
	st, err := closure.ReadStageStates(dir, &acceptance.Index{}, []string{acceptance.S48Stage})
	if err != nil {
		return closure.StageState{}, err
	}
	return st[acceptance.S48Stage], nil
}

func (w *s105World) scratchClosedAt(commit string) error {
	st, err := w.scratchStates()
	if err != nil {
		return err
	}
	if !st.Closed || st.ClosedAt != commit || len(st.OpenSteps) != 0 {
		return fmt.Errorf("stage state %+v, want closed at %s with no open step", st, commit)
	}
	return nil
}

func (w *s105World) scratchNotClosed() error {
	st, err := w.scratchStates()
	if err != nil {
		return err
	}
	if st.Closed {
		return fmt.Errorf("stage state %+v, want not closed", st)
	}
	return nil
}

func (w *s105World) closeArgs(root string) []string {
	return []string{"close", "--root", root, "--story", "harness:DSH-M4", "--stage", acceptance.S48Stage}
}

func (w *s105World) cliClosesScratch(want string) error {
	dir, err := w.scratchRepo(w.src)
	if err != nil {
		return err
	}
	code, out, err := w.run("tools/harness-gate", w.closeArgs(dir)...)
	if err != nil {
		return err
	}
	if code != 0 || !strings.Contains(out, "closed; every required ClosureRecord row passed") || !strings.Contains(out, want) {
		return fmt.Errorf("harness-gate close exits %d, want 0 reporting %q\n%s", code, want, out)
	}
	return nil
}

func (w *s105World) cliRefusesScratch(refusal, row string) error {
	dir, err := w.scratchRepo(w.src)
	if err != nil {
		return err
	}
	code, out, err := w.run("tools/harness-gate", w.closeArgs(dir)...)
	if err != nil {
		return err
	}
	if code != 1 || !strings.Contains(out, "REFUSED "+refusal+", 1 blocker:") || !strings.Contains(out, row) {
		return fmt.Errorf("harness-gate close exits %d, want 1 refusing %s with one blocker on %q\n%s", code, refusal, row, out)
	}
	return nil
}

// --- The committed DH-S-48 record ----------------------------------------------

func (w *s105World) tableRows(n int) error {
	t := w.record.Extra[closure.S48ClosureHeading]
	if t == nil || !t.Present || len(t.Rows) != n {
		return fmt.Errorf("%s: want a %q table of %d rows", w.path, closure.S48ClosureHeading, n)
	}
	if n != len(acceptance.S48Rows())+4 {
		return fmt.Errorf("want %d rows, acceptance.S48Rows has %d plus 4 macOS or Safari rows", n, len(acceptance.S48Rows()))
	}
	return nil
}

func (w *s105World) closedIffReady() error {
	if closed := w.record.Status == closure.StatusClosed; closed != (len(w.blockers) == 0) {
		return fmt.Errorf("%s reads %s, but its ClosureRecord has %d blockers: %q", w.path, w.record.Status, len(w.blockers), w.blockers)
	}
	return nil
}

func (w *s105World) closedOnlyIfAllPass(want string) error {
	var notPass []string
	for _, r := range w.record.Extra[closure.S48ClosureHeading].Rows {
		if strings.HasPrefix(strings.TrimSpace(r.Get("os")), "macOS") {
			continue
		}
		if res := strings.TrimSpace(r.Get("result")); res != want {
			notPass = append(notPass, fmt.Sprintf("%s [%s] %s", r.Get("scenario"), r.Get("os"), res))
		}
	}
	if closure.S48State(w.record) == "closed" && len(notPass) != 0 {
		return fmt.Errorf("DH-S-48 reads closed with %d required rows not %q: %q", len(notPass), want, notPass)
	}
	if len(notPass) != 0 && len(w.blockers) < len(notPass) {
		return fmt.Errorf("%d required rows are not %q but only %d blockers: %q", len(notPass), want, len(w.blockers), w.blockers)
	}
	return nil
}

func (w *s105World) indexAgrees() error {
	x, err := acceptance.ReadIndex(w.root)
	if err != nil {
		return err
	}
	want := acceptance.StageStatusOpen
	if closure.S48State(w.record) == "closed" {
		want = acceptance.StageStatusClosed
	}
	if st, _ := x.Stage(acceptance.S48Stage); st.Status != want {
		return fmt.Errorf("acceptance index stage-status %s = %q, want %q as its record reads", acceptance.S48Stage, st.Status, want)
	}
	return nil
}

func (w *s105World) cliAgreesOnRepo() error {
	code, out, err := w.run("tools/harness-gate", w.closeArgs(w.root)...)
	if err != nil {
		return err
	}
	refusal, blockers := closure.S48Close(w.record)
	if refusal == "" {
		if code != 0 {
			return fmt.Errorf("record admits closure, but harness-gate close exits %d\n%s", code, out)
		}
		return nil
	}
	if code != 1 || !strings.Contains(out, "REFUSED "+refusal) {
		return fmt.Errorf("record is refused %s, but harness-gate close exits %d\n%s", refusal, code, out)
	}
	for _, b := range blockers {
		if !strings.Contains(out, b) {
			return fmt.Errorf("harness-gate close does not name the blocker %q\n%s", b, out)
		}
	}
	return nil
}

// --- Trace verify clean ---------------------------------------------------------

func (w *s105World) finalRepoState() error {
	for _, rel := range []string{"docs/harness/trace/fragments", "docs/harness/trace/inventory", "docs/harness/trace/clusters.json", acceptance.IndexPath} {
		if _, err := os.Stat(filepath.Join(w.root, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("the committed %s is missing: %w", rel, err)
		}
	}
	return nil
}

func (w *s105World) verify(repo string) error {
	code, out, err := w.run("tools/harness-trace", "verify", "-repo", repo)
	if err != nil {
		return err
	}
	w.traceDir, w.traceCode, w.traceOut = repo, code, strings.ReplaceAll(out, "\r\n", "\n")
	return nil
}

func (w *s105World) verifyRepo() error { return w.verify(w.root) }

func (w *s105World) verifyScratch() error { return w.verify(w.traceDir) }

func (w *s105World) exitsPrinting(code int, line string) error {
	if w.traceCode != code || !slices.Contains(strings.Split(w.traceOut, "\n"), line) {
		return fmt.Errorf("harness-trace verify exits %d, want %d printing %q\n%s", w.traceCode, code, line, s105Tail(w.traceOut))
	}
	return nil
}

// s105Categories are the "FAIL <category>: n" and "OPEN <category>: n" lines of a
// verify report.
func s105Categories(out string) []string {
	var cats []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "FAIL ") || strings.HasPrefix(l, "OPEN ") {
			cats = append(cats, l)
		}
	}
	return cats
}

func s105Tail(out string) string {
	lines := strings.Split(out, "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}

func (w *s105World) noFailedCategory() error {
	if cats := s105Categories(w.traceOut); len(cats) != 0 {
		return fmt.Errorf("harness-trace verify reports %q", cats)
	}
	for _, c := range []string{"row for a unit that is not in the inventory", "unit has no owner", "link to an ID that is not defined", "malformed ID", "unit has no disposition"} {
		if strings.Contains(w.traceOut, c) {
			return fmt.Errorf("harness-trace verify reports %q", c)
		}
	}
	return nil
}

func (w *s105World) everyUnitDisposed() error {
	for _, l := range strings.Split(w.traceOut, "\n") {
		var total, done int
		var pct float64
		if _, err := fmt.Sscanf(l, "units: %d, with a disposition: %d (%f%%)", &total, &done, &pct); err == nil {
			if total == 0 || total != done {
				return fmt.Errorf("%q: want every unit with a disposition", l)
			}
			return nil
		}
	}
	return fmt.Errorf("harness-trace verify printed no units line\n%s", s105Tail(w.traceOut))
}

func (w *s105World) traceTestsClean() error {
	r, err := acceptance.TraceTests(w.root, "")
	if err != nil {
		return err
	}
	if err := r.Err(); err != nil {
		return fmt.Errorf("trace-tests through %s: %w", r.Through, err)
	}
	req, tagged, deferred, missing := r.Totals("")
	if req == 0 || missing != 0 || tagged+deferred != req {
		return fmt.Errorf("trace-tests through %s: required %d, tagged %d, deferred %d, missing %d", r.Through, req, tagged, deferred, missing)
	}
	return nil
}

func (w *s105World) indexMatchesCatalogue() error {
	x, err := acceptance.ReadIndex(w.root)
	if err != nil {
		return err
	}
	indexed, err := x.Required(acceptance.S48Stage)
	if err != nil {
		return err
	}
	var catalogue []string
	for _, s := range acceptance.S48Scenarios {
		catalogue = append(catalogue, s.ID)
	}
	var orphans, unresolved []string
	for _, id := range indexed {
		if !slices.Contains(catalogue, id) {
			orphans = append(orphans, id)
		}
	}
	for _, id := range catalogue {
		if !slices.Contains(indexed, id) {
			unresolved = append(unresolved, id)
		}
	}
	if len(orphans) != 0 || len(unresolved) != 0 || len(indexed) != 40 {
		return fmt.Errorf("index has %d DH-S-48 scenarios (want 40); not in the catalogue %q; not in the index %q", len(indexed), orphans, unresolved)
	}
	return nil
}

// --- Orphan or unresolved trace ids ---------------------------------------------

func s105CopyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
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
}

func (w *s105World) scratchTraceWithout(category string) error {
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	if err := s105CopyTree(filepath.Join(w.root, "docs", "harness"), filepath.Join(dir, "docs", "harness")); err != nil {
		return err
	}
	if err := w.verify(dir); err != nil {
		return err
	}
	for _, c := range s105Categories(w.traceOut) {
		if strings.Contains(c, " "+category+":") {
			return fmt.Errorf("the unchanged scratch copy already reports %q", c)
		}
	}
	return nil
}

func (w *s105World) fragmentsDir() string {
	return filepath.Join(w.traceDir, "docs", "harness", "trace", "fragments")
}

func (w *s105World) gainOrphanRow(unit string) error {
	p := filepath.Join(w.fragmentsDir(), "A01.jsonl")
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	row := fmt.Sprintf(`{"unit":%q,"disposition":"ported","reason":"an orphan row injected by the Stage 10.5 e2e suite","links":["DH-D-SESSION-1"],"spec":"areas/core-session.md"}`, unit)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	return os.WriteFile(p, append(data, []byte(row+"\n")...), 0o644)
}

func (w *s105World) gainDanglingLink(id string) error {
	files, err := filepath.Glob(filepath.Join(w.fragmentsDir(), "*.jsonl"))
	if err != nil {
		return err
	}
	changed := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		n := strings.Count(string(data), `"links":[`)
		if n == 0 {
			continue
		}
		changed += n
		out := strings.ReplaceAll(string(data), `"links":[`, `"links":["`+id+`",`)
		out = strings.ReplaceAll(out, `"links":["`+id+`",]`, `"links":["`+id+`"]`)
		if err := os.WriteFile(f, []byte(out), 0o644); err != nil {
			return err
		}
	}
	if changed == 0 {
		return fmt.Errorf("no fragment row has links")
	}
	return nil
}

func (w *s105World) reportsCategory(category, named string) error {
	lines := strings.Split(w.traceOut, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "FAIL "+category+": ") {
			continue
		}
		for _, m := range lines[i+1:] {
			if !strings.HasPrefix(m, "  ") {
				break
			}
			if strings.Contains(m, named) {
				return nil
			}
		}
		return fmt.Errorf("%q lists no entry naming %q\n%s", l, named, s105Tail(w.traceOut))
	}
	return fmt.Errorf("harness-trace verify reports no %q category\n%s", category, s105Tail(w.traceOut))
}

// --- Feature without a pass stays disabled ---------------------------------------

func (w *s105World) linuxOnlyInput(feature, windows string) error {
	i := slices.IndexFunc(closure.S48Features, func(f closure.FeatureProof) bool { return f.Feature == feature })
	if i < 0 {
		return fmt.Errorf("%q is not a feature of closure.S48Features", feature)
	}
	w.feature = closure.S48Features[i]
	golden, err := w.readFile(w.goldenPath())
	if err != nil {
		return err
	}
	var out []string
	linux, win := 0, 0
	for _, l := range strings.Split(golden, "\n") {
		if !strings.HasPrefix(l, "| DH-E-") {
			out = append(out, l)
			continue
		}
		cells := strings.Split(strings.Trim(l, "|"), "|")
		if len(cells) != 7 || !slices.Contains(w.feature.Scenarios, strings.TrimSpace(cells[0])) {
			continue
		}
		switch strings.TrimSpace(cells[2]) {
		case "Linux (WSL)":
			linux++
		case "Windows":
			win++
			w.winProving = append(w.winProving, strings.TrimSpace(cells[0]))
			if windows == "" {
				continue
			}
			cells[6] = " " + windows + " "
			l = "|" + strings.Join(cells, "|") + "|"
		}
		out = append(out, l)
	}
	if linux == 0 || win == 0 {
		return fmt.Errorf("%q has %d Linux and %d Windows proving rows in the golden record, want both", feature, linux, win)
	}
	w.input = strings.Join(out, "\n")
	table, err := w.readFile(filepath.Join(w.root, filepath.FromSlash(closure.EnablingTablePath)))
	if err != nil {
		return err
	}
	w.table = table
	return nil
}

func (w *s105World) generate() error {
	rec, err := closure.ParseDocument("DH-S-48.md", strings.NewReader(w.input), closure.S48ClosureHeading)
	if err != nil {
		return err
	}
	states, err := closure.FeatureStates(rec, acceptance.S48Scenarios, w.feature)
	if err != nil {
		return err
	}
	w.generated, err = closure.RegenerateFeature(w.table, w.feature, states)
	return err
}

// generatedRow returns the State and Reason cells of the generated row of feature on
// platform, failing unless there is exactly one.
func (w *s105World) generatedRow(feature, platform string) (string, string, error) {
	var hits [][]string
	for _, l := range strings.Split(w.generated, "\n") {
		if !strings.HasPrefix(l, "| "+feature+" |") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), " | ")
		if len(cells) != 6 {
			return "", "", fmt.Errorf("generated row %q has %d cells, want 6", l, len(cells))
		}
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		if cells[3] == platform {
			hits = append(hits, cells)
		}
	}
	if len(hits) != 1 {
		return "", "", fmt.Errorf("generated table has %d %q rows on %s, want 1", len(hits), feature, platform)
	}
	if hits[0][2] != w.feature.ProvingCell() {
		return "", "", fmt.Errorf("%s Proving rows cell %q, want %q", platform, hits[0][2], w.feature.ProvingCell())
	}
	return hits[0][4], hits[0][5], nil
}

func (w *s105World) enabledOnLinux(feature string) error {
	state, reason, err := w.generatedRow(feature, "Linux")
	if err != nil {
		return err
	}
	var proving []string
	for _, l := range strings.Split(w.input, "\n") {
		cells := strings.Split(strings.Trim(l, "|"), "|")
		if strings.HasPrefix(l, "| DH-E-") && len(cells) == 7 && strings.TrimSpace(cells[2]) == "Linux (WSL)" {
			proving = append(proving, strings.TrimSpace(cells[0]))
		}
	}
	var ordered []string
	for _, id := range w.feature.Scenarios {
		if slices.Contains(proving, id) {
			ordered = append(ordered, id)
		}
	}
	want := fmt.Sprintf("enabled (%s, %s record)", strings.Join(ordered, ", "), acceptance.S48Stage)
	if state != want {
		return fmt.Errorf("Linux State %q, want %q", state, want)
	}
	if n := len(ordered); !strings.Contains(reason, fmt.Sprintf("%d of %d proving rows on Linux `pass`", n, n)) {
		return fmt.Errorf("Linux Reason %q, want all %d proving rows pass", reason, n)
	}
	return nil
}

func (w *s105World) disabledOnWindows(feature, named, summary string) error {
	state, reason, err := w.generatedRow(feature, "Windows")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(state, "disabled (") || !strings.Contains(state, named) {
		return fmt.Errorf("Windows State %q, want disabled naming %q", state, named)
	}
	for _, id := range w.winProving {
		if !strings.Contains(state, id) {
			return fmt.Errorf("Windows State %q does not name the proving row %s", state, id)
		}
	}
	if !strings.Contains(reason, summary) {
		return fmt.Errorf("Windows Reason %q, want it to name %q", reason, summary)
	}
	return nil
}

func (w *s105World) disabledOnMacOS(feature, why string) error {
	state, reason, err := w.generatedRow(feature, "macOS")
	if err != nil {
		return err
	}
	if state != "disabled ("+why+")" || !strings.Contains(reason, "macos-return-stage") {
		return fmt.Errorf("macOS State %q Reason %q, want disabled (%s)", state, reason, why)
	}
	return nil
}

func (w *s105World) onlyFeatureRowsChanged(feature string) error {
	want, got := strings.Split(w.table, "\n"), strings.Split(w.generated, "\n")
	if len(want) != len(got) {
		return fmt.Errorf("generated table has %d lines, the committed %d", len(got), len(want))
	}
	changed := 0
	for i := range want {
		if want[i] == got[i] {
			continue
		}
		if !strings.HasPrefix(want[i], "| "+feature+" |") {
			return fmt.Errorf("line %d outside the %q rows changed\n was: %s\n now: %s", i+1, feature, want[i], got[i])
		}
		changed++
	}
	if changed == 0 {
		return fmt.Errorf("no %q row changed, yet the committed rows are not enabled on Linux", feature)
	}
	return nil
}

func InitializeScenario_ui_and_release_candidate_acceptance_m4_closure_and_enabling_table(ctx *godog.ScenarioContext) {
	w := &s105World{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		root, err := s54RepoRoot()
		*w = s105World{root: root}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		for _, d := range w.tmp {
			_ = os.RemoveAll(d)
		}
		return c, nil
	})

	ctx.Step(`^the committed golden DH-S-48 record with (\d+) required "pass" rows and (\d+) macOS or Safari rows$`, w.goldenRecord)
	ctx.Step(`^the committed DH-S-48 evidence record of the repository$`, w.committedRecord)
	ctx.Step(`^tools/harness-gate/closure checks the DH-S-48 record$`, w.check)
	ctx.Step(`^DH-S-48 is "(closed|open)"$`, w.stateIs)
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-48 closed at "([0-9a-f]+)"$`, w.scratchClosedAt)
	ctx.Step(`^the stage states of a scratch repository holding the record read DH-S-48 not closed$`, w.scratchNotClosed)
	ctx.Step(`^"harness-gate close" of DH-S-48 on a scratch repository holding the record exits 0 reporting "([^"]+)"$`, w.cliClosesScratch)
	ctx.Step(`^"harness-gate close" of DH-S-48 on a scratch repository holding the record exits 1 refusing "([^"]+)" on "([^"]+)"$`, w.cliRefusesScratch)
	ctx.Step(`^the "([^"]+)" row "([^"]+)" is changed to "([^"]+)" in a copy in a temp dir$`, w.rowChangedInTempCopy)
	ctx.Step(`^the one blocker names "([^"]+)", "([^"]+)", "([^"]+)" and "([^"]+)"$`, w.oneBlockerNames)
	ctx.Step(`^its ClosureRecord table holds (\d+) rows$`, w.tableRows)
	ctx.Step(`^the record reads closed exactly when it has no blocker$`, w.closedIffReady)
	ctx.Step(`^DH-S-48 reads closed only if every required row is "([^"]+)"$`, w.closedOnlyIfAllPass)
	ctx.Step(`^the acceptance index stage-status of DH-S-48 agrees with the record$`, w.indexAgrees)
	ctx.Step(`^"harness-gate close" of DH-S-48 on the repository agrees with the record$`, w.cliAgreesOnRepo)

	ctx.Step(`^the final repository state with its committed trace fragments and acceptance index$`, w.finalRepoState)
	ctx.Step(`^"harness-trace verify" runs against the repository$`, w.verifyRepo)
	ctx.Step(`^"harness-trace verify" runs against the scratch copy$`, w.verifyScratch)
	ctx.Step(`^it exits (\d+) and prints "([^"]+)"$`, w.exitsPrinting)
	ctx.Step(`^it reports no failed or open category, so no orphan or unresolved id$`, w.noFailedCategory)
	ctx.Step(`^every inventory unit has a disposition$`, w.everyUnitDisposed)
	ctx.Step(`^the trace-tests check through the acceptance index's built-through reports no missing test and no problem$`, w.traceTestsClean)
	ctx.Step(`^the DH-S-48 scenarios of the acceptance index are exactly the DH-S-48 ClosureRecord catalogue$`, w.indexMatchesCatalogue)
	ctx.Step(`^a scratch copy of docs/harness whose verify reports no "([^"]+)"$`, w.scratchTraceWithout)
	ctx.Step(`^the scratch trace fragments gain a row for the unit "([^"]+)"$`, w.gainOrphanRow)
	ctx.Step(`^the scratch trace fragments gain a link from every row to "([^"]+)"$`, w.gainDanglingLink)
	ctx.Step(`^it reports "([^"]+)" naming "([^"]+)"$`, w.reportsCategory)

	ctx.Step(`^an enabling-table input where "([^"]+)" passes only on Linux and its Windows rows (?:read "([^"]+)"|are missing)$`, w.linuxOnlyInput)
	ctx.Step(`^the enabling table is generated from it$`, w.generate)
	ctx.Step(`^"([^"]+)" is enabled on Linux by every proving row there$`, w.enabledOnLinux)
	ctx.Step(`^"([^"]+)" is disabled on Windows naming "([^"]+)" and "([^"]+)"$`, w.disabledOnWindows)
	ctx.Step(`^"([^"]+)" is disabled on macOS for "([^"]+)"$`, w.disabledOnMacOS)
	ctx.Step(`^the generated table changes no line outside the "([^"]+)" rows$`, w.onlyFeatureRowsChanged)
}

func TestE2E_ui_and_release_candidate_acceptance_m4_closure_and_enabling_table(t *testing.T) {
	// Each run gets a fresh binary directory and cache: t.TempDir is removed when the
	// test ends, so paths cached by an earlier run (-count=2, reruns) would be stale.
	s105BuildMu.Lock()
	s105BinDir = t.TempDir()
	s105Binaries = map[string]string{}
	s105BuildMu.Unlock()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_ui_and_release_candidate_acceptance_m4_closure_and_enabling_table,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"ui_and_release_candidate_acceptance_m4_closure_and_enabling_table.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
