//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

// paDriverSource replaces main.go of harness-gate through "go build -overlay": it
// runs the real DH-S-39 preflight and scenarios gates (Config.S32Gates with stage
// DH-S-39) over the real acceptance.HostS39Probe, so every TEC-3 program is
// resolved by exec.LookPath on the PATH the driver was started with. The entry
// gate (DH-S-39 closure evidence, covered by s39run_test.go) is left out. The
// DH-S-32 base probe (the lane host) announces itself and passes; the scenario
// run only announces the rows it was asked to run ("pa-ran:").
//
// Started under the name soffice the binary is a stand-in LibreOffice that
// answers "soffice --version".
//
//	gate-driver <lane> <comma-separated rows>
const paDriverSource = `package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

func main() {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "soffice" {
		if len(os.Args) == 2 && os.Args[1] == "--version" {
			fmt.Println("LibreOffice 24.8.4.2 480(Build:2)")
			return
		}
		os.Exit(1)
	}
	lane, ids := os.Args[1], os.Args[2]
	rows, err := acceptance.SelectS39(lane, acceptance.SplitRequired(ids))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	base := func(_ context.Context, s acceptance.Service) error {
		fmt.Fprintf(os.Stdout, "pa-probe: %s\n", s)
		return nil
	}
	d := s32Deps{
		stage:  acceptance.S39Stage,
		lookup: os.LookupEnv,
		probe:  acceptance.HostS39Probe(base).Check,
		run: func(_ context.Context, _ *Config, w io.Writer, _ acceptance.Route, ids []string) error {
			_, err := fmt.Fprintf(w, "pa-ran: %s\n", strings.Join(ids, ","))
			return err
		},
	}
	c := &Config{Root: os.TempDir()}
	os.Exit(ExitCode(Run(context.Background(), os.Stdout, c.S32Gates(lane, acceptance.RouteClaudeCode, rows, d)[1:])))
}
`

var (
	paBuildOnce sync.Once
	paBuildDir  string
	paDriverBin string
	paBuildErr  error
)

func paExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// paModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func paModuleRoot() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(mod, "s32run.go")); err != nil {
		return "", fmt.Errorf("%s is not tools/harness-gate: %w", mod, err)
	}
	return mod, nil
}

// paEnv is this process's environment without PATH, DSH_SOFFICE and the Go
// settings a child build must not inherit, plus extra.
func paEnv(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "PATH", acceptance.SofficeEnv, "CI", "GOFLAGS", "GOWORK", "GOOS", "GOARCH":
			return true
		}
		return false
	})
	return append(env, extra...)
}

func paBuildDriver() error {
	paBuildOnce.Do(func() {
		mod, err := paModuleRoot()
		if err != nil {
			paBuildErr = err
			return
		}
		if paBuildDir, err = os.MkdirTemp("", "harness-gate-e2e-s39-"); err != nil {
			paBuildErr = err
			return
		}
		src := filepath.Join(paBuildDir, "driver.go")
		if err := os.WriteFile(src, []byte(paDriverSource), 0o644); err != nil {
			paBuildErr = err
			return
		}
		overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(mod, "main.go"): src}})
		ov := filepath.Join(paBuildDir, "overlay.json")
		if err := os.WriteFile(ov, overlay, 0o644); err != nil {
			paBuildErr = err
			return
		}
		paDriverBin = filepath.Join(paBuildDir, paExe("s39-driver"))
		cmd := exec.Command("go", "build", "-overlay", ov, "-o", paDriverBin, ".")
		cmd.Dir = mod
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
			k, _, _ := strings.Cut(kv, "=")
			switch strings.ToUpper(k) {
			case "GOFLAGS", "GOWORK", "GOOS", "GOARCH":
				return true
			}
			return false
		}), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			paBuildErr = fmt.Errorf("build the DH-S-39 runner driver: %v\n%s", err, out)
		}
	})
	return paBuildErr
}

// paRunner runs the DH-S-39 runner driver with path as its whole PATH.
func paRunner(path, lane string, ids []string) (string, int, error) {
	if err := paBuildDriver(); err != nil {
		return "", -1, err
	}
	cmd := exec.Command(paDriverBin, lane, strings.Join(ids, ","))
	cmd.Env = paEnv("PATH=" + path)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0, nil
	case errors.As(err, &exit):
		return out.String(), exit.ExitCode(), nil
	default:
		return out.String(), -1, fmt.Errorf("run the DH-S-39 runner: %w\n%s", err, out.String())
	}
}

func paLines(out, prefix string) []string {
	var hits []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, prefix) {
			hits = append(hits, l)
		}
	}
	return hits
}

// paWorld is the state of one scenario of the Stage 7.1 suite.
type paWorld struct {
	temps   []string
	restore []func()

	ids   []string
	table string

	path string
	lane string
	rows []acceptance.AcceptanceRow
	pre  []acceptance.RowPreflight
}

func (w *paWorld) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dhs39-e2e-")
	if err == nil {
		w.temps = append(w.temps, d)
	}
	return d, err
}

// setenv sets (or, for "", unsets) k in this process until the scenario ends.
func (w *paWorld) setenv(k, v string) error {
	old, had := os.LookupEnv(k)
	w.restore = append(w.restore, func() {
		if had {
			os.Setenv(k, old)
		} else {
			os.Unsetenv(k)
		}
	})
	if v == "" {
		return os.Unsetenv(k)
	}
	return os.Setenv(k, v)
}

// --- Scenario: Every DH-S-39 row has a preflight ---

func (w *paWorld) committedScenarioList() error {
	mod, err := paModuleRoot()
	if err != nil {
		return err
	}
	x, err := acceptance.ReadIndex(filepath.Join(mod, "..", ".."))
	if err != nil {
		return fmt.Errorf("the committed acceptance index: %w", err)
	}
	if w.ids, err = x.Required(acceptance.S39Stage); err != nil {
		return err
	}
	if len(w.ids) != 44 {
		return fmt.Errorf("the index's %s entry lists %d scenarios, want 44", acceptance.S39Stage, len(w.ids))
	}
	return nil
}

func (w *paWorld) preflightTableChecked() error {
	w.table = acceptance.S39PreflightTable(w.ids, acceptance.RouteClaudeCode)
	return nil
}

// paTableRows are the table's data rows by scenario: its halves and its extra services.
func (w *paWorld) paTableRows() (map[string][2]string, error) {
	lines := strings.Split(strings.TrimSuffix(w.table, "\n"), "\n")
	if len(lines) < 1 || !strings.HasPrefix(lines[0], "scenario | ") {
		return nil, fmt.Errorf("preflight table has no header:\n%s", w.table)
	}
	out := map[string][2]string{}
	for _, l := range lines[1:] {
		cells := strings.Split(l, " | ")
		if len(cells) != 6 {
			return nil, fmt.Errorf("row %q has %d cells, want 6", l, len(cells))
		}
		if _, dup := out[cells[0]]; dup {
			return nil, fmt.Errorf("%s appears twice in the preflight table", cells[0])
		}
		out[cells[0]] = [2]string{cells[4], cells[5]}
	}
	return out, nil
}

func (w *paWorld) everyScenarioMapped(n int, none string) error {
	rows, err := w.paTableRows()
	if err != nil {
		return err
	}
	if len(rows) != n {
		return fmt.Errorf("preflight table has %d rows, want %d", len(rows), n)
	}
	for _, id := range w.ids {
		r, ok := rows[id]
		s, known := acceptance.S39ScenarioOf(id)
		switch {
		case !ok:
			return fmt.Errorf("%s is not in the preflight table", id)
		case !known || r[0] == "no preflight":
			return fmt.Errorf("%s has no preflight", id)
		case s.MacOSOnly():
			continue
		case r[1] == "":
			return fmt.Errorf("%s maps to no preflight and not to %q", id, none)
		}
		for _, half := range s.Rows() {
			var svcs []string
			for _, sv := range half.Services(acceptance.RouteClaudeCode) {
				svcs = append(svcs, string(sv))
			}
			if len(svcs) == 0 {
				return fmt.Errorf("%s [%s] checks no preflight service", id, half.Lane)
			}
			if want := half.Lane + ": " + strings.Join(svcs, ", "); !strings.Contains(r[0], want) {
				return fmt.Errorf("%s: halves %q lack %q", id, r[0], want)
			}
		}
		if len(s.Extra) == 0 && !s.Browser && r[1] != none {
			return fmt.Errorf("%s uses no TEC-3 service and reads %q, want %q", id, r[1], none)
		}
		for _, sv := range s.Extra {
			if !strings.Contains(r[1], string(sv)) {
				return fmt.Errorf("%s: extra services %q lack %s", id, r[1], sv)
			}
		}
	}
	return nil
}

func (w *paWorld) macOSRowsExcluded(label string) error {
	if label != acceptance.NotRunMacOS {
		return fmt.Errorf("feature label %q, acceptance.NotRunMacOS is %q", label, acceptance.NotRunMacOS)
	}
	rows, err := w.paTableRows()
	if err != nil {
		return err
	}
	only, halves := 0, 0
	for _, s := range acceptance.S39Scenarios {
		r := rows[s.ID]
		switch {
		case s.MacOSOnly():
			only++
			if r[0] != "macOS: "+label || r[1] != label {
				return fmt.Errorf("%s is macOS-only and reads %q / %q, want the excluded label", s.ID, r[0], r[1])
			}
			if _, err := acceptance.SelectS39("wsl", []string{s.ID}); err == nil || !strings.Contains(err.Error(), label) {
				return fmt.Errorf("selecting macOS-only %s: %v, want refused as %s", s.ID, err, label)
			}
		case s.MacOS:
			halves++
			if !strings.HasSuffix(r[0], "; macOS: "+label) {
				return fmt.Errorf("%s has a macOS half and reads %q, want it labelled %q", s.ID, r[0], label)
			}
		case strings.Contains(r[0], "macOS"):
			return fmt.Errorf("%s has no macOS half and reads %q", s.ID, r[0])
		}
	}
	if only != 4 || halves != 1 {
		return fmt.Errorf("%d macOS-only rows and %d macOS halves, want 4 and 1 (DH-E-MEDIA-2)", only, halves)
	}
	return nil
}

func (w *paWorld) tableMatchesGolden(name string) error {
	mod, err := paModuleRoot()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(mod, "acceptance", "testdata", name))
	if err != nil {
		return err
	}
	if g := strings.ReplaceAll(string(want), "\r\n", "\n"); g != w.table {
		return fmt.Errorf("preflight table differs from %s:\ngot\n%s\nwant\n%s", name, w.table, g)
	}
	return nil
}

// --- Scenario: Missing program fails, never skips ---

func (w *paWorld) environmentWithout(program string) error {
	// The driver is built with the host's go before this process's PATH is emptied.
	if err := paBuildDriver(); err != nil {
		return err
	}
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.path = dir
	if err := w.setenv("PATH", dir); err != nil {
		return err
	}
	if err := w.setenv(acceptance.SofficeEnv, ""); err != nil {
		return err
	}
	if p, err := exec.LookPath(program); err == nil {
		return fmt.Errorf("%s still resolves to %s", program, p)
	}
	return nil
}

func (w *paWorld) rowSelectedOnLane(id, lane string) error {
	var err error
	w.ids, w.lane = []string{id}, lane
	if w.rows, err = acceptance.SelectS39(lane, w.ids); err != nil {
		return err
	}
	base := func(context.Context, acceptance.Service) error { return nil }
	w.pre, err = acceptance.PreflightRows(context.Background(), lane, acceptance.RouteClaudeCode, w.rows, os.LookupEnv, acceptance.HostS39Probe(base).Check)
	return err
}

func (w *paWorld) rowRecordsAndStageOpen(result string) error {
	if len(w.pre) != 1 {
		return fmt.Errorf("preflight %v, want one row", w.pre)
	}
	p := w.pre[0]
	if p.Ready() || p.Result() != result {
		return fmt.Errorf("%s: result %q (%s), want %q", p.Row.ID, p.Result(), p.Reason, result)
	}
	if !strings.Contains(p.Reason, "soffice") || !strings.Contains(p.Reason, "not on PATH") {
		return fmt.Errorf("the failure does not name the missing soffice: %q", p.Reason)
	}
	out := acceptance.S39Outstanding(func(r acceptance.AcceptanceRow) string {
		if r == w.rows[0] {
			return p.Result()
		}
		return "pass"
	})
	if want := []string{fmt.Sprintf("%s [%s]: %s", p.Row.ID, w.lane, result)}; !slices.Equal(out, want) {
		return fmt.Errorf("outstanding %q, want %q: DH-S-39 must stay open on this row", out, want)
	}
	return nil
}

func (w *paWorld) runnerRecordsFailure() error {
	out, code, err := paRunner(w.path, w.lane, w.ids)
	if err != nil {
		return err
	}
	if code != 1 {
		return fmt.Errorf("runner exit %d, want 1:\n%s", code, out)
	}
	want := fmt.Sprintf("preflight: %s (step 39.18, lane %s, credential none): preflight linux-wsl, libreoffice: fail (preflight: libreoffice)", w.ids[0], w.lane)
	if !strings.Contains(out, want) {
		return fmt.Errorf("record lacks %q:\n%s", want, out)
	}
	if !strings.Contains(out, "DH-S-39 stays open") {
		return fmt.Errorf("record does not keep DH-S-39 open:\n%s", out)
	}
	if strings.Contains(strings.ToLower(out), "skip") {
		return fmt.Errorf("the row was skipped, not failed:\n%s", out)
	}
	if ran := paLines(out, "pa-ran:"); len(ran) != 0 {
		return fmt.Errorf("scenarios started after a failed preflight: %q", ran)
	}
	if !slices.Contains(paLines(out, "pa-probe:"), "pa-probe: "+string(acceptance.ServiceLinuxWSL)) {
		return fmt.Errorf("the lane host was not probed: the preflight did not run:\n%s", out)
	}
	return nil
}

func (w *paWorld) withSofficeRowRuns(program string) error {
	if err := paBuildDriver(); err != nil {
		return err
	}
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(paDriverBin)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, paExe(program)), bin, 0o755); err != nil {
		return err
	}
	out, code, err := paRunner(dir, w.lane, w.ids)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("with %s on PATH: exit %d, want 0:\n%s", program, code, out)
	}
	if want := fmt.Sprintf("%s (step 39.18, lane %s, credential none): preflight linux-wsl, libreoffice: ready", w.ids[0], w.lane); !strings.Contains(out, want) {
		return fmt.Errorf("with %s on PATH the row is not ready:\n%s", program, out)
	}
	if ran := paLines(out, "pa-ran:"); !slices.Equal(ran, []string{"pa-ran: " + w.ids[0]}) {
		return fmt.Errorf("with %s on PATH ran %q, want %s alone", program, ran, w.ids[0])
	}
	return nil
}

func InitializeScenario_platform_acceptance_on_real_systems_platform_acceptance_preflight_and_environment_inventory(ctx *godog.ScenarioContext) {
	w := &paWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = paWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for i := len(w.restore) - 1; i >= 0; i-- {
			w.restore[i]()
		}
		for _, d := range w.temps {
			os.RemoveAll(d)
		}
		return c, nil
	})

	ctx.Step(`^the DH-S-39 scenario list from the committed acceptance index$`, w.committedScenarioList)
	ctx.Step(`^the preflight table is checked$`, w.preflightTableChecked)
	ctx.Step(`^each of the (\d+) scenarios maps to at least one preflight or to "([^"]*)"$`, w.everyScenarioMapped)
	ctx.Step(`^every macOS row maps to the excluded label "([^"]*)"$`, w.macOSRowsExcluded)
	ctx.Step(`^the preflight table matches the committed golden "([^"]*)"$`, w.tableMatchesGolden)

	ctx.Step(`^a runner environment without "([^"]*)" on its PATH$`, w.environmentWithout)
	ctx.Step(`^"([^"]*)" is selected on lane "([^"]*)"$`, w.rowSelectedOnLane)
	ctx.Step(`^its row records "([^"]*)" and DH-S-39 stays open$`, w.rowRecordsAndStageOpen)
	ctx.Step(`^the DH-S-39 runner records the same failure, starts no scenario and skips nothing$`, w.runnerRecordsFailure)
	ctx.Step(`^with a LibreOffice "([^"]*)" on the PATH the same row passes its preflight and runs$`, w.withSofficeRowRuns)
}

func TestE2E_platform_acceptance_on_real_systems_platform_acceptance_preflight_and_environment_inventory(t *testing.T) {
	t.Cleanup(func() {
		if paBuildDir != "" {
			os.RemoveAll(paBuildDir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_platform_acceptance_on_real_systems_platform_acceptance_preflight_and_environment_inventory,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"platform_acceptance_on_real_systems_platform_acceptance_preflight_and_environment_inventory.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
