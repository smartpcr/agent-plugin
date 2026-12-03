//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

// pcDriverSource replaces main.go of harness-gate through "go build -overlay": it
// runs the real DH-S-32 runner gates (Config.S32Gates: entry, preflight, scenarios)
// through the real Run on root. The tester's shell is the driver's own environment
// (os.LookupEnv, as on the host), so a scenario injects or removes the owner key
// through the child environment. Every probed service is there and announces
// itself; the scenario run only announces the rows it was asked to run, so a line
// "pc-ran:" proves a scenario started and "pc-probe:" that a preflight probe ran.
//
//	gate-driver <root> <lane> <comma-separated rows>
const pcDriverSource = `package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

func main() {
	root, lane, ids := os.Args[1], os.Args[2], os.Args[3]
	rows, err := acceptance.SelectS32(lane, acceptance.SplitRequired(ids))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	d := s32Deps{
		lookup: os.LookupEnv,
		probe: func(_ context.Context, s acceptance.Service) error {
			fmt.Fprintf(os.Stdout, "pc-probe: %s\n", s)
			return nil
		},
		run: func(_ context.Context, _ *Config, w io.Writer, _ acceptance.Route, ids []string) error {
			_, err := fmt.Fprintf(w, "pc-ran: %s\n", strings.Join(ids, ","))
			return err
		},
	}
	c := &Config{Root: root}
	os.Exit(ExitCode(Run(context.Background(), os.Stdout, c.S32Gates(lane, acceptance.RouteClaudeCode, rows, d))))
}
`

var (
	pcBuildOnce sync.Once
	pcBuildDir  string
	pcDriverBin string
	pcBuildErr  error
)

// pcModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func pcModuleRoot() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(mod, "s32run.go")); err != nil {
		return "", fmt.Errorf("%s is not tools/harness-gate: %w", mod, err)
	}
	return mod, nil
}

// pcFixture is the committed closure fixture tree closure/testdata/dhs32_entry/<name>.
func pcFixture(name string) (string, error) {
	mod, err := pcModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(mod, "closure", "testdata", "dhs32_entry", name), nil
}

// pcEnv is this process's environment without the owner key and the Go settings a
// child build must not inherit, plus extra.
func pcEnv(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case acceptance.OwnerKeyEnv, acceptance.OwnerAccountEnv, "CI", "GOFLAGS", "GOWORK", "GOOS", "GOARCH":
			return true
		}
		return false
	})
	return append(env, extra...)
}

func pcBuildDriver() error {
	pcBuildOnce.Do(func() {
		mod, err := pcModuleRoot()
		if err != nil {
			pcBuildErr = err
			return
		}
		if pcBuildDir, err = os.MkdirTemp("", "harness-gate-e2e-s32-"); err != nil {
			pcBuildErr = err
			return
		}
		src := filepath.Join(pcBuildDir, "driver.go")
		if err := os.WriteFile(src, []byte(pcDriverSource), 0o644); err != nil {
			pcBuildErr = err
			return
		}
		overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(mod, "main.go"): src}})
		ov := filepath.Join(pcBuildDir, "overlay.json")
		if err := os.WriteFile(ov, overlay, 0o644); err != nil {
			pcBuildErr = err
			return
		}
		name := "s32-driver"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		pcDriverBin = filepath.Join(pcBuildDir, name)
		cmd := exec.Command("go", "build", "-overlay", ov, "-o", pcDriverBin, ".")
		cmd.Dir, cmd.Env = mod, pcEnv("GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			pcBuildErr = fmt.Errorf("build the DH-S-32 runner driver: %v\n%s", err, out)
		}
	})
	return pcBuildErr
}

// pcRunner runs the DH-S-32 runner driver over root with env as the tester's shell.
func pcRunner(root, lane string, ids []string, env []string) (string, int, error) {
	if err := pcBuildDriver(); err != nil {
		return "", -1, err
	}
	cmd := exec.Command(pcDriverBin, root, lane, strings.Join(ids, ","))
	cmd.Env = env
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
		return out.String(), -1, fmt.Errorf("run the DH-S-32 runner: %w\n%s", err, out.String())
	}
}

// pcCopyTree copies src into dst.
func pcCopyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(out, data, 0o644)
	})
}

// pcGolden compares lines with the committed golden testdata/dhs32_entry/<name>.golden.
func pcGolden(name string, lines []string) error {
	dir, err := pcFixture("")
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(dir, name+".golden"))
	if err != nil {
		return err
	}
	got := strings.Join(lines, "\n") + "\n"
	if w := strings.ReplaceAll(string(want), "\r\n", "\n"); w != got {
		return fmt.Errorf("%s.golden differs:\ngot\n%s\nwant\n%s", name, got, w)
	}
	return nil
}

func pcLines(out, prefix string) []string {
	var hits []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, prefix) {
			hits = append(hits, l)
		}
	}
	return hits
}

// pcWorld is the state of one scenario of the Stage 5.1 suite.
type pcWorld struct {
	temps []string

	root string
	env  []string
	ids  []string
	out  string
	code int

	key        string
	leaked     string
	clean      string
	leakedLine int
	scanErr    error
	hits       []acceptance.SecretHit

	refusals []string
}

func (w *pcWorld) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dhs32-e2e-")
	if err == nil {
		w.temps = append(w.temps, d)
	}
	return d, err
}

// --- Scenario: Missing key fails the preflight ---

func (w *pcWorld) runnerWithoutKey() error {
	root, err := pcFixture("closed")
	if err != nil {
		return err
	}
	w.root, w.env = root, pcEnv()
	if slices.ContainsFunc(w.env, func(kv string) bool { return strings.HasPrefix(kv, acceptance.OwnerKeyEnv+"=") }) {
		return fmt.Errorf("%s still in the runner's environment", acceptance.OwnerKeyEnv)
	}
	return nil
}

func (w *pcWorld) rowSelected(id string) error {
	w.ids = []string{id}
	var err error
	w.out, w.code, err = pcRunner(w.root, "wsl", w.ids, w.env)
	return err
}

func (w *pcWorld) rowFailsPreflight(result string) error {
	if w.code != 1 {
		return fmt.Errorf("runner exit %d, want 1:\n%s", w.code, w.out)
	}
	want := fmt.Sprintf("preflight: %s (step 32.1, lane wsl, credential owner-runtime-key): preflight linux-wsl, owner-runtime-key: %s", w.ids[0], result)
	if !strings.Contains(w.out, want) {
		return fmt.Errorf("record lacks %q:\n%s", want, w.out)
	}
	if !strings.Contains(w.out, "DH-S-32 stays open") {
		return fmt.Errorf("record does not keep DH-S-32 open:\n%s", w.out)
	}
	if strings.Contains(strings.ToLower(w.out), "skip") {
		return fmt.Errorf("the row was skipped, not failed:\n%s", w.out)
	}
	return nil
}

func (w *pcWorld) nothingRanKeyNotProbed() error {
	if ran := pcLines(w.out, "pc-ran:"); len(ran) != 0 {
		return fmt.Errorf("scenarios started after a failed preflight: %q", ran)
	}
	probed := pcLines(w.out, "pc-probe:")
	if slices.Contains(probed, "pc-probe: "+string(acceptance.ServiceOwnerKey)) {
		return fmt.Errorf("the owner key was probed as a service (%q); it is read from the shell alone", probed)
	}
	if !slices.Contains(probed, "pc-probe: "+string(acceptance.ServiceLinuxWSL)) {
		return fmt.Errorf("the lane host was not probed (%q): the preflight did not run", probed)
	}
	return nil
}

func (w *pcWorld) keyInjectedRowRuns() error {
	out, code, err := pcRunner(w.root, "wsl", w.ids, pcEnv(acceptance.OwnerKeyEnv+"=dsh-owner-"+pcRandom(), acceptance.OwnerAccountEnv+"=owner's test API account"))
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("with the key injected: exit %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, w.ids[0]+" (step 32.1, lane wsl, credential owner-runtime-key): preflight linux-wsl, owner-runtime-key: ready") {
		return fmt.Errorf("with the key injected the row is not ready:\n%s", out)
	}
	if ran := pcLines(out, "pc-ran:"); !slices.Equal(ran, []string{"pc-ran: " + w.ids[0]}) {
		return fmt.Errorf("with the key injected ran %q, want %s alone", ran, w.ids[0])
	}
	return nil
}

func pcRandom() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Scenario: Secret scan catches a leaked key ---

func (w *pcWorld) syntheticLeakedRecord() error {
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.key = "dsh-owner-" + pcRandom()
	w.leaked = filepath.Join(dir, "DH-S-32-leaked.txt")
	w.leakedLine = 3
	text := "harness-gate evidence record\npreflight: DH-E-LLM-4: ready\nscenarios: model echoed " + w.key + " back\nexit: 0\n"
	if err := os.WriteFile(w.leaked, []byte(text), 0o644); err != nil {
		return err
	}
	cleanDir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.clean = filepath.Join(cleanDir, "DH-S-32-clean.txt")
	return os.WriteFile(w.clean, []byte("harness-gate evidence record\npreflight: DH-E-LLM-4: ready\nscenarios: passed\nexit: 0\n"), 0o644)
}

func (w *pcWorld) scanRuns() error {
	secrets := []acceptance.Secret{{Kind: string(acceptance.CredentialOwnerKey), Value: w.key}}
	var err error
	if w.hits, err = acceptance.ScanSecrets([]string{w.leaked}, secrets); err != nil {
		return err
	}
	w.scanErr = acceptance.CheckSecrets([]string{w.leaked}, secrets)
	return nil
}

func (w *pcWorld) scanNamesFileAndLine() error {
	file := filepath.ToSlash(w.leaked)
	want := acceptance.SecretHit{File: file, Line: w.leakedLine, Kind: string(acceptance.CredentialOwnerKey)}
	if !slices.Equal(w.hits, []acceptance.SecretHit{want}) {
		return fmt.Errorf("hits %+v, want exactly %+v", w.hits, want)
	}
	if w.scanErr == nil {
		return errors.New("the scan passed a record holding the injected key")
	}
	if loc := fmt.Sprintf("%s:%d: %s", file, w.leakedLine, acceptance.CredentialOwnerKey); !strings.Contains(w.scanErr.Error(), loc) {
		return fmt.Errorf("scan failure %q does not name %s", w.scanErr, loc)
	}
	return nil
}

func (w *pcWorld) scanHidesValue() error {
	if strings.Contains(w.scanErr.Error(), w.key) {
		return errors.New("the scan failure holds the key value")
	}
	return nil
}

func (w *pcWorld) cleanRecordPasses() error {
	secrets := []acceptance.Secret{{Kind: string(acceptance.CredentialOwnerKey), Value: w.key}}
	if err := acceptance.CheckSecrets([]string{w.clean}, secrets); err != nil {
		return fmt.Errorf("clean record: %v", err)
	}
	return nil
}

// --- Scenario: Entry refuses a run before S22 closes ---

func (w *pcWorld) committedIndexS22Open() error {
	mod, err := pcModuleRoot()
	if err != nil {
		return err
	}
	src, err := pcFixture("s22_open")
	if err != nil {
		return err
	}
	if w.root, err = w.tempDir(); err != nil {
		return err
	}
	if err := pcCopyTree(src, w.root); err != nil {
		return err
	}
	index, err := os.ReadFile(filepath.Join(mod, "..", "..", filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		return fmt.Errorf("the committed acceptance index: %w", err)
	}
	p := filepath.Join(w.root, filepath.FromSlash(acceptance.IndexPath))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, index, 0o644); err != nil {
		return err
	}
	w.env = pcEnv(acceptance.OwnerKeyEnv+"=dsh-owner-"+pcRandom(), acceptance.OwnerAccountEnv+"=owner's test API account")
	return nil
}

func (w *pcWorld) runnerStarts() error {
	var err error
	w.out, w.code, err = pcRunner(w.root, "wsl", nil, w.env)
	if err != nil {
		return err
	}
	w.refusals, err = closure.CheckStageEntryAt(w.root, "DH-S-32", true, "")
	return err
}

func (w *pcWorld) refusedNamingStep2212() error {
	if w.code == 0 {
		return fmt.Errorf("runner exit 0, want non-zero:\n%s", w.out)
	}
	if !strings.Contains(w.out, "step 22.12") || !strings.Contains(w.out, "DH-S-22") {
		return fmt.Errorf("refusal does not name DH-S-22 and step 22.12:\n%s", w.out)
	}
	if p, r := pcLines(w.out, "pc-probe:"), pcLines(w.out, "pc-ran:"); len(p) != 0 || len(r) != 0 {
		return fmt.Errorf("before the entry admitted the run: probed %q, ran %q", p, r)
	}
	if strings.Contains(w.out, "preflight: DH-E-") {
		return fmt.Errorf("a row preflight was recorded after the entry refused:\n%s", w.out)
	}
	return nil
}

func (w *pcWorld) refusalMatchesGolden(name string) error {
	if err := pcGolden(name, w.refusals); err != nil {
		return err
	}
	for _, r := range w.refusals {
		if !strings.Contains(w.out, r) {
			return fmt.Errorf("the runner's record lacks the refusal %q:\n%s", r, w.out)
		}
	}
	return nil
}

// --- Scenario: Entry refuses built-but-not-closed prerequisites ---

func (w *pcWorld) fixturesS17Built() error {
	var err error
	if w.root, err = pcFixture("s17_built"); err != nil {
		return err
	}
	x, err := acceptance.ReadIndex(w.root)
	if err != nil {
		return err
	}
	st, err := closure.ReadStageStates(w.root, x, closure.StageEntryNeeds("DH-S-32", ""))
	if err != nil {
		return err
	}
	if s := st["DH-S-17"]; !s.Built || s.Closed {
		return fmt.Errorf("fixture: DH-S-17 is %+v, want built and not closed", s)
	}
	if s := st["DH-S-18"]; !s.Closed {
		return fmt.Errorf("fixture: DH-S-18 is %+v, want closed", s)
	}
	w.env = pcEnv(acceptance.OwnerKeyEnv+"=dsh-owner-"+pcRandom(), acceptance.OwnerAccountEnv+"=owner's test API account")
	return nil
}

func (w *pcWorld) refusedNaming(stage, phrase string) error {
	if w.code == 0 {
		return fmt.Errorf("runner exit 0, want non-zero:\n%s", w.out)
	}
	if len(w.refusals) != 1 || !strings.Contains(w.refusals[0], "entry needs "+stage+" closed") || !strings.Contains(w.refusals[0], phrase) {
		return fmt.Errorf("refusals %q, want one naming %s as %q", w.refusals, stage, phrase)
	}
	if !strings.Contains(w.out, w.refusals[0]) {
		return fmt.Errorf("the runner's record lacks %q:\n%s", w.refusals[0], w.out)
	}
	if p, r := pcLines(w.out, "pc-probe:"), pcLines(w.out, "pc-ran:"); len(p) != 0 || len(r) != 0 {
		return fmt.Errorf("before the entry admitted the run: probed %q, ran %q", p, r)
	}
	return nil
}

func (w *pcWorld) allClosedPasses() error {
	root, err := pcFixture("closed")
	if err != nil {
		return err
	}
	got, err := closure.CheckStageEntryAt(root, "DH-S-32", true, "")
	if err != nil || len(got) != 0 {
		return fmt.Errorf("every prerequisite closed: refusals %q (%v), want the run admitted", got, err)
	}
	out, code, err := pcRunner(root, "wsl", []string{"DH-E-LLM-4"}, w.env)
	if err != nil {
		return err
	}
	if code != 0 || !strings.Contains(out, "entry: DH-S-22 closed at 22c9d07") || len(pcLines(out, "pc-ran:")) != 1 {
		return fmt.Errorf("every prerequisite closed: runner exit %d, want 0 with the entry passed and the row run:\n%s", code, out)
	}
	w.root = root
	return nil
}

func (w *pcWorld) citationsMatchGolden(name string) error {
	x, err := acceptance.ReadIndex(w.root)
	if err != nil {
		return err
	}
	states, err := closure.ReadStageStates(w.root, x, closure.StageEntryNeeds("DH-S-32", ""))
	if err != nil {
		return err
	}
	return pcGolden(name, closure.ClosureCitations("DH-S-32", states))
}

func InitializeScenario_core_acceptance_on_linux_core_acceptance_preflight_and_credentials(ctx *godog.ScenarioContext) {
	w := &pcWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = pcWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range w.temps {
			os.RemoveAll(d)
		}
		return c, nil
	})

	ctx.Step(`^the DH-S-32 runner with no key in the environment$`, w.runnerWithoutKey)
	ctx.Step(`^"([^"]*)" is selected$`, w.rowSelected)
	ctx.Step(`^its row records "([^"]*)" and the stage stays open$`, w.rowFailsPreflight)
	ctx.Step(`^no scenario ran and the owner key was never probed as a service$`, w.nothingRanKeyNotProbed)
	ctx.Step(`^with the key injected into the environment the same row passes its preflight and runs$`, w.keyInjectedRowRuns)

	ctx.Step(`^a synthetic run record in a temporary directory containing a key-shaped value equal to the injected test key$`, w.syntheticLeakedRecord)
	ctx.Step(`^the scan runs$`, w.scanRuns)
	ctx.Step(`^it fails naming the file and line$`, w.scanNamesFileAndLine)
	ctx.Step(`^the failure never holds the key value$`, w.scanHidesValue)
	ctx.Step(`^on a clean record the scan passes$`, w.cleanRecordPasses)

	ctx.Step(`^the committed acceptance index with DH-S-22 not closed$`, w.committedIndexS22Open)
	ctx.Step(`^the DH-S-32 runner starts$`, w.runnerStarts)
	ctx.Step(`^it exits non-zero naming step 22\.12 before running any scenario$`, w.refusedNamingStep2212)
	ctx.Step(`^its refusal matches the committed golden "([^"]*)"$`, w.refusalMatchesGolden)

	ctx.Step(`^closure fixtures where DH-S-17 is built with no ClosureRecord and DH-S-18 is closed$`, w.fixturesS17Built)
	ctx.Step(`^the DH-S-32 entry check runs$`, w.runnerStarts)
	ctx.Step(`^it exits non-zero naming (DH-S-\d+) as "([^"]*)"$`, w.refusedNaming)
	ctx.Step(`^with both closed and S22 closed the check passes$`, w.allClosedPasses)
	ctx.Step(`^the closure citations match the committed golden "([^"]*)"$`, w.citationsMatchGolden)
}

func TestE2E_core_acceptance_on_linux_core_acceptance_preflight_and_credentials(t *testing.T) {
	t.Cleanup(func() {
		if pcBuildDir != "" {
			os.RemoveAll(pcBuildDir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_acceptance_on_linux_core_acceptance_preflight_and_credentials,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_acceptance_on_linux_core_acceptance_preflight_and_credentials.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
