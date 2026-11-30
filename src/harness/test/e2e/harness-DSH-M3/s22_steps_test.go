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
	"path/filepath"
	"runtime"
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
)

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

// s22Manual binds the steps of DH-E-UIKIT-5 (TC-25m): no scenario runs; the
// Firefox leg records the operator's written checklist walk as "manual" and the
// Safari leg records "not run" with the decision's reason.
func s22Manual(t testing.TB, id string) func(*godog.ScenarioContext) {
	return func(sc *godog.ScenarioContext) {
		p := &s22Preflight{}
		sc.Step(s22PreflightRe, p.step(t))
		sc.Step(s22WalkRe, func(row, env string) error {
			if err := p.require(); err != nil {
				return err
			}
			if row != id {
				return fmt.Errorf("this binding records %s, not %s", id, row)
			}
			root, err := brgRepoRoot()
			if err != nil {
				return err
			}
			return s22RecordWalk(t, root, os.Stdout, id, os.Getenv(env), env)
		})
		sc.Step(s22SafariRe, func(row, reason string) error {
			if err := p.require(); err != nil {
				return err
			}
			if row != id {
				return fmt.Errorf("this binding records %s, not %s", id, row)
			}
			root, err := brgRepoRoot()
			if err != nil {
				return err
			}
			_, err = s22Record(t, root, os.Stdout, id, "safari", "not run ("+reason+")",
				"no macOS machine in this story (decision platforms-windows-wsl); no walk ran\n")
			return err
		})
	}
}

// s22RecordWalk reads the checklist file the operator wrote and records the
// Firefox manual row. The file has a "version: Firefox <v>" line and one line
// per checklist item, "pass: <item>" or "differs: <item> -- <defect or fallback>".
// An absent or malformed walk records "not run" and fails the step.
func s22RecordWalk(t testing.TB, root string, out io.Writer, id, path, env string) error {
	result, body := s22ReadWalk(path, env)
	if _, err := s22Record(t, root, out, id, "firefox", result, body); err != nil {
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
	row := fmt.Sprintf("| %s | %s | acceptance | manual | %s | %s | %s | %s | evidence/runs/%s |",
		id, variant, evidence, env, commit, result, name)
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
