//go:build e2e

package e2e

// The steps the 22.x features bind (implementation-plan Stage 5.1). Every
// feature's scenarios open with the browser preflight -- the check
// browser.Require makes, returned as the step's error so godog fails the
// scenario instead of the suite's goroutine calling t.Fatal -- and then either
// bridge one scenario-package test through runScenario (s22Bridged) or, for
// DH-E-UIKIT-5 (TC-25m), record its manual legs only (s22Manual).

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

const (
	// s22PreflightStep is the first step of every 22.x scenario; the catalogue
	// test checks it.
	s22PreflightStep = "Given the browser preflight passes"
	s22RowPattern    = `(DH-E-[A-Z0-9]+-\d+)`

	// The step patterns the bindings register; the catalogue matches every
	// feature step against them, so a feature cannot drift from its binding.
	s22PreflightRe = `^the browser preflight passes$`
	// s22BridgeRe names one or more tests (comma-separated) and, for a row of
	// brgPackages, their package: "the bridge runs TestA, TestB of
	// internal/testkit/web for DH-E-X-1 and the row reads passed".
	s22BridgeRe = `^the bridge runs (Test\w+(?:, Test\w+)*) (?:of (internal/testkit/\w+) )?for ` + s22RowPattern + ` and the row reads passed$`
	s22WalkRe   = `^the operator's Firefox walk of the checklist for ` + s22RowPattern + ` is recorded manual from (DSH_\w+)$`
	s22SafariRe = `^the Safari leg of ` + s22RowPattern + ` is recorded not run \(([a-z-]+)\)$`

	// s22FirefoxEnv names the Firefox binary of the lane machine (e2e-scenarios.md
	// "Environment variables"); its `--version` is the service:firefox-geckodriver
	// preflight (architecture.md, provided services).
	s22FirefoxEnv = "DSH_FIREFOX"
)

// s22Step12Rows are the rows step 22.12 (TC-25m) records from the DH-E-UIKIT-5
// feature, each with a Firefox and a Safari leg: DH-E-UIKIT-5, DH-E-UICONV-1
// (M3-DEC-4) and the engine-sensitive scenarios of 22.4 and 22.6 (M3-DEC-3), as
// harness-gate's m3S22Rows owes them. The catalogue maps each id to one feature,
// so the repeats' manual legs are recorded here, not from their Chromium features.
var s22Step12Rows = []string{"DH-E-UIKIT-5", "DH-E-UICONV-1", "DH-E-API-1", "DH-E-GOUISTACK-1", "DH-E-GOUISTACK-2", "DH-E-UICORE-2", "DH-E-UICORE-3"}

// s22ManualRow refuses a row the manual binding of id does not record.
func s22ManualRow(id, row string) error {
	if row == id || (id == s22Step12Rows[0] && slices.Contains(s22Step12Rows, row)) {
		return nil
	}
	return fmt.Errorf("this binding records the step 22.12 rows of %s, not %s", id, row)
}

// s22Preflight is the per-scenario preflight state.
type s22Preflight struct {
	done bool
	info browser.Info
}

func (p *s22Preflight) step(t testing.TB) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		info, err := browser.Preflight(ctx)
		if err != nil {
			return fmt.Errorf("browser preflight (%s): %w", browser.EnvBrowser, err)
		}
		p.done, p.info = true, info
		t.Logf("preflight: %s %s from %s", info.Path, info.Version, info.Source)
		return nil
	}
}

func (p *s22Preflight) require() error {
	if !p.done {
		return errors.New("the browser preflight must pass first: " + s22PreflightStep)
	}
	return nil
}

// s22Bridged binds the steps of an automated 22.x feature for the row id: the
// preflight, then runScenario for the tests the feature names, in the row's
// package (brgRoute).
func s22Bridged(t testing.TB, id string) func(*godog.ScenarioContext) {
	return func(sc *godog.ScenarioContext) {
		p := &s22Preflight{}
		sc.Step(s22PreflightRe, p.step(t))
		sc.Step(s22BridgeRe, func(tests, pkg, row string) error {
			if err := p.require(); err != nil {
				return err
			}
			if row != id {
				return fmt.Errorf("this binding records %s, not %s", id, row)
			}
			pkg, err := brgRoute(id, pkg)
			if err != nil {
				return err
			}
			return runScenario(t, id, pkg, strings.Split(tests, ", ")...)
		})
	}
}

// s22Manual binds the steps of DH-E-UIKIT-5 (TC-25m): no scenario runs; for each
// row of s22Step12Rows the Firefox leg records the operator's written checklist
// walk as "manual" and the Safari leg records "not run" with the decision's reason.
func s22Manual(t testing.TB, id string) func(*godog.ScenarioContext) {
	return func(sc *godog.ScenarioContext) {
		p := &s22Preflight{}
		sc.Step(s22PreflightRe, p.step(t))
		sc.Step(s22WalkRe, func(ctx context.Context, row, env string) error {
			if err := p.require(); err != nil {
				return err
			}
			if err := s22ManualRow(id, row); err != nil {
				return err
			}
			root, err := brgRepoRoot()
			if err != nil {
				return err
			}
			installed, probeErr := s22FirefoxVersion(ctx)
			return s22RecordWalk(t, root, os.Stdout, row, os.Getenv(env), env, installed, probeErr)
		})
		sc.Step(s22SafariRe, func(row, reason string) error {
			if err := p.require(); err != nil {
				return err
			}
			if err := s22ManualRow(id, row); err != nil {
				return err
			}
			root, err := brgRepoRoot()
			if err != nil {
				return err
			}
			_, err = s22Record(t, root, os.Stdout, row, "safari", "not run ("+reason+")",
				"no macOS machine in this story (decision platforms-windows-wsl); no walk ran\n")
			return err
		})
	}
}

// s22FirefoxVersion is the service:firefox-geckodriver preflight: the first line
// `$DSH_FIREFOX --version` prints, or why Firefox is absent.
func s22FirefoxVersion(ctx context.Context) (string, error) {
	path := strings.TrimSpace(os.Getenv(s22FirefoxEnv))
	if path == "" {
		return "", errors.New(s22FirefoxEnv + " is unset")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %v", path, err)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if line = strings.TrimSpace(line); !strings.Contains(line, "Firefox") {
		return "", fmt.Errorf("%s --version printed %q, no Firefox version", path, line)
	}
	return line, nil
}

// s22CheckInstalled holds a walk's result to the Firefox of the lane machine:
// without Firefox the row reads "not run (firefox absent: ...)"; a manual walk
// whose version is not the installed one (a token of `--version`, e.g.
// "140.0.2" of "Mozilla Firefox 140.0.2") is not this machine's evidence.
func s22CheckInstalled(result, installed string, probeErr error) string {
	if probeErr != nil {
		return "not run (firefox absent: " + brgCell(probeErr.Error()) + ")"
	}
	rest, ok := strings.CutPrefix(result, "manual (Firefox ")
	if !ok {
		return result
	}
	version, _, _ := strings.Cut(rest, ";")
	if !slices.Contains(strings.Fields(installed), version) {
		return "not run (the walk names Firefox " + version + " but " + s22FirefoxEnv + " is " + brgCell(installed) + ")"
	}
	return result
}

// s22RecordWalk reads the checklist file the operator wrote and records the
// Firefox manual row. The file has a "version: Firefox <v>" line and one line
// per checklist item, "pass: <item>" or "differs: <item> -- <defect or fallback>".
// An absent Firefox, or an absent, malformed or other-version walk records
// "not run" and fails the step.
func s22RecordWalk(t testing.TB, root string, out io.Writer, id, path, env, installed string, probeErr error) error {
	result, body := s22ReadWalk(path, env)
	result = s22CheckInstalled(result, installed, probeErr)
	firefox := installed
	if probeErr != nil {
		firefox = "absent (" + probeErr.Error() + ")"
	}
	if _, err := s22Record(t, root, out, id, "firefox", result, "firefox: "+firefox+"\n"+body); err != nil {
		return err
	}
	if !strings.HasPrefix(result, "manual (") {
		return fmt.Errorf("%s firefox: %s", id, result)
	}
	return nil
}

func s22ReadWalk(path, env string) (result, body string) {
	if strings.TrimSpace(path) == "" {
		return "not run (no Firefox walk recorded: " + env + " is unset)", ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "not run (the Firefox walk " + brgCell(path) + " cannot be read)", ""
	}
	version, pass, differ := "", 0, 0
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "version:"):
			version = strings.TrimSpace(strings.TrimPrefix(line, "version:"))
		case strings.HasPrefix(line, "pass:"):
			pass++
		case strings.HasPrefix(line, "differs:"):
			if !strings.Contains(line, " -- ") {
				return "not run (a differing item names no defect or fallback: " + brgCell(line) + ")", string(data)
			}
			differ++
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			return "not run (the walk holds a line that is no version, pass or differs item: " + brgCell(line) + ")", string(data)
		}
	}
	if err := sc.Err(); err != nil {
		// A line past the scanner's limit stops the read; the items after it
		// were never seen, so the walk is incomplete, not evidence.
		return "not run (the walk could not be read to its end: " + brgCell(err.Error()) + ")", string(data)
	}
	switch {
	case !strings.HasPrefix(version, "Firefox "):
		return "not run (the walk names no Firefox version)", string(data)
	case pass+differ == 0:
		return "not run (the walk records no checklist item)", string(data)
	}
	return fmt.Sprintf("manual (%s; %d items: %d pass, %d differ)", brgCell(version), pass+differ, pass, differ), string(data)
}

// s22Record writes one manual-leg run file and prints its row: line. The file
// name carries the variant, since one row id has a leg per browser.
func s22Record(t testing.TB, root string, out io.Writer, id, variant, result, body string) (string, error) {
	commit, dirty, err := brgCommit(root)
	if err != nil {
		return "", err
	}
	evidence, err := brgEvidenceKind(filepath.Join(root, filepath.FromSlash(brgIndex)), id)
	if err != nil {
		return "", err
	}
	env := runtime.GOOS + "/" + runtime.GOARCH
	name := fmt.Sprintf("%s-%s-%s-%s.txt", brgStage, id, variant, commit)
	row := s22Row(id, variant, evidence, env, commit, result, name)
	tree := "clean"
	if dirty {
		tree = "dirty"
	}
	doc := fmt.Sprintf("%s %s %s (manual leg, TC-25m)\ncommit: %s (tree %s)\nenvironment: %s\nresult: %s\nrow: %s\n\nwalk:\n%s",
		brgStage, id, variant, commit, tree, env, result, row, body)
	file := filepath.Join(root, filepath.FromSlash(brgRuns), name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, []byte(doc), 0o644); err != nil {
		return "", err
	}
	fmt.Fprintln(out, "row: "+row)
	t.Logf("%s %s: %s (%s)", id, variant, result, file)
	return row, nil
}

// s22Row is the DH-S-22 scenario row of one manual leg. Its leg is "required":
// harness-gate owes each [firefox] and [safari] row of step 22.12 at venue
// acceptance, leg required (m3S22Rows), and refuses any leg but required or
// recorded; the result cell carries "manual (...)" or "not run (...)".
func s22Row(id, variant, evidence, env, commit, result, name string) string {
	return fmt.Sprintf("| %s | %s | acceptance | required | %s | %s | %s | %s | evidence/runs/%s |",
		id, variant, evidence, env, commit, result, name)
}
