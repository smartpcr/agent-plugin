//go:build e2e

package e2e

// The Stage 5.6 suite (implementation-plan Stage 5.6, impl.md step 22.6):
// TC-20s, DH-E-UICORE-1, -2 and -3, bridged to the scenario package's
// TestFeatureLeavesAndReturnsLive, TestReconnectKeepsScrollAndPaneSizes and
// TestKeyboardOnlyRoundTrip (bridge_test.go) with the dsh this checkout
// builds, the replay model and a real Chromium. Each row's run file is read
// back: the feature's unload and reload times (UICORE-1), every layout reading
// (UICORE-2) and any step the run owes to a script (UICORE-2, UICORE-3) are
// asserted here as well as by the scenario.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

const (
	s56Feature  = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_feature_lifecycle_reconnect_and_keyboard_in_chromium.feature"
	s56Source   = "internal/testkit/scenarios/uicore_scenario_test.go"
	s56Testhook = "internal/boot/builtin/testhook_feature.go"
	// s56Within is the acceptance statement's 1 px bound; s56Scroll, s56Aside and
	// s56Rail its values.
	s56Within = 1.0
	s56Scroll = 1200.0
	s56Aside  = 420.0
	s56Rail   = 56.0
)

// s56Lived is the line TestFeatureLeavesAndReturnsLive logs per leg.
var s56Lived = regexp.MustCompile(`the feature (unloaded|reloaded) on the open page (\S+) after its layer changed`)

// s56Layout is the evidence: line TestReconnectKeepsScrollAndPaneSizes logs per reading.
var s56Layout = regexp.MustCompile(`evidence: DH-E-UICORE-2 ([^:]+): state (\S+); #main\.scrollTop (\S+) \(max \S+\); aside width (\S+); nav width (\S+) \(rail (true|false)\)`)

var s56T testing.TB

// s56Entry is the DH-S-22 entry's verdict, taken once per run.
var s56Entry struct {
	once sync.Once
	root string
	err  error
}

type s56Scenario struct {
	pre  s22Preflight
	repo string
	root string
	runs map[string]*brgRun
	outs map[string]string
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over the
// tree -root names (this checkout by default), as s22Run does. Only an entry
// that holds lets a row run, and its rows go to that tree as the story's
// evidence. A refusal fails the step with the gate's own output, so no browser
// run precedes the entry (M3-DEC-1) and none is recorded anywhere else.
func (s *s56Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s56Entry.once.Do(func() {
		root := *brgRootFlag
		if root == "" {
			root = s.repo
		}
		err := s22Entry(s56T, root)
		var refused *brgRefused
		switch {
		case err == nil:
			s56Entry.root = root
		case errors.As(err, &refused):
			s56Entry.err = fmt.Errorf("NOT RUN: the DH-S-22 entry does not hold, and no Stage 5.6 row runs before it does (M3-DEC-1): %w", err)
		default:
			s56Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
		}
	})
	s.root = s56Entry.root
	return s56Entry.err
}

// s56Written are the run files this suite wrote into the tree. They are
// untracked, so the next bridge run would read the tree as dirty; s56Aside
// moves them aside while it runs.
var s56Written []string

// s56MoveAside takes this suite's earlier run files out of the tree and returns a
// restore that puts back each one the new run did not rewrite. Any other change
// still marks the run "+dirty".
func s56MoveAside() (restore func() error, err error) {
	held := map[string][]byte{}
	restore = func() error {
		var errs []error
		for p, b := range held {
			if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
				errs = append(errs, os.WriteFile(p, b, 0o644))
			}
		}
		return errors.Join(errs...)
	}
	for _, p := range s56Written {
		b, rerr := os.ReadFile(p)
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		if rerr == nil {
			held[p] = b
			rerr = os.Remove(p)
		}
		if rerr != nil {
			return nil, errors.Join(fmt.Errorf("moving the suite's run file %s aside: %w", p, rerr), restore())
		}
	}
	return restore, nil
}

// source checks that file (under src/harness) holds every want.
func (s *s56Scenario) source(file string, want ...string) error {
	src, err := os.ReadFile(filepath.Join(s.repo, "src", "harness", filepath.FromSlash(file)))
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	for _, w := range want {
		if !strings.Contains(text, w) {
			return fmt.Errorf("%s holds no %q", file, w)
		}
	}
	return nil
}

func (s *s56Scenario) feature() error {
	return s.source(s56Testhook, `"ui.testkit-feature"`, "shell.RegionNav", "sh.AddIsland(")
}

func (s *s56Scenario) layoutInputs() error {
	return s.source(s56Source, "uicore2Width   = 1600", "uicore2Scroll  = 1200", "uicore2Aside   = 420",
		"uicore2Rail    = 56", "uicore2Within  = 1.0", "uicore2Offline = 5 * time.Second", "/auth/revoke-all", `drive.start(t, "second")`)
}

func (s *s56Scenario) keysOnly() error {
	return s.source(s56Source, "b.PressChord(chord)", `press("Ctrl+Enter")`, `uicore3Chord  = "Alt+Enter"`, "press(uicore3Chord)")
}

// bridge runs test for id and keeps its run file's text.
func (s *s56Scenario) bridge(test, id string) error {
	if s.root == "" {
		return errors.New("NOT RUN: the DH-S-22 entry must hold before a row runs (M3-DEC-1)")
	}
	if err := s.source(s56Source, "//dsh:scenario "+id+"\nfunc "+test+"("); err != nil {
		return err
	}
	b := &brgBridge{harness: filepath.Join(s.repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout}
	restore, err := s56MoveAside()
	if err != nil {
		return err
	}
	r, err := b.run(s56T, id, test)
	if rerr := restore(); rerr != nil {
		return rerr
	}
	if r != nil && r.File != "" {
		s56Written = append(s56Written, r.File)
	}
	if r == nil {
		return fmt.Errorf("the bridge did not run %s %s: %v", id, test, err)
	}
	data, rerr := os.ReadFile(r.File)
	if rerr != nil {
		return fmt.Errorf("%s's run file %s: %w", id, r.File, rerr)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.Contains(text, "result: "+r.Result+"\n") || !strings.Contains(text, "row: "+r.Row+"\n") {
		return fmt.Errorf("%s's run file %s does not record its result %q and row", id, r.File, r.Result)
	}
	s.runs[id], s.outs[id] = r, text
	return nil
}

func (s *s56Scenario) passed(id string) error {
	r := s.runs[id]
	if r == nil {
		return fmt.Errorf("%s has not run", id)
	}
	if !r.passed() || !strings.Contains(r.Row, "| "+id+" | chromium |") {
		return fmt.Errorf("the %s row %q reads %q, want a passed chromium row; the run file %s:\n%s", id, r.Row, r.Result, r.File, s.failures(id))
	}
	return nil
}

// failures are the run's failure and OWED lines, else its whole file.
func (s *s56Scenario) failures(id string) string {
	var keep []string
	for _, l := range strings.Split(s.outs[id], "\n") {
		if strings.Contains(l, "OWED") || strings.Contains(l, "want") || strings.Contains(l, "evidence: ") {
			keep = append(keep, strings.TrimSpace(l))
		}
	}
	if len(keep) == 0 {
		return s.outs[id]
	}
	return strings.Join(keep, "\n")
}

// section is the run file's evidence section, or its output section.
func (s *s56Scenario) section(id string, evidence bool) string {
	_, ev, _ := strings.Cut(s.outs[id], "\nevidence:\n")
	ev, out, _ := strings.Cut(ev, "\noutput:\n")
	if evidence {
		return ev
	}
	return out
}

func (s *s56Scenario) lived(leg, within string) error {
	limit, err := time.ParseDuration(within)
	if err != nil {
		return err
	}
	const id = "DH-E-UICORE-1"
	if err := s.passed(id); err != nil {
		return err
	}
	for _, m := range s56Lived.FindAllStringSubmatch(s.section(id, false), -1) {
		if m[1] != leg {
			continue
		}
		took, err := time.ParseDuration(m[2])
		if err != nil {
			return fmt.Errorf("the run's %s time %q: %w", leg, m[2], err)
		}
		if took > limit {
			return fmt.Errorf("the feature %s from the open page in %v, want within %v", leg, took, limit)
		}
		return nil
	}
	return fmt.Errorf("the DH-E-UICORE-1 run file %s records no %q time", s.runs[id].File, leg)
}

// noOwed fails when the run of id owes a step of the scenario to a script or
// to a control the product does not draw.
func (s *s56Scenario) noOwed(id string) error {
	if s.runs[id] == nil {
		return fmt.Errorf("%s has not run", id)
	}
	for _, l := range strings.Split(s.section(id, false), "\n") {
		if strings.Contains(l, "OWED ("+id+")") {
			return fmt.Errorf("NOT PROVEN: the %s run owes a step: %s", id, strings.TrimSpace(l))
		}
	}
	return nil
}

func (s *s56Scenario) givenSet() error { return s.noOwed("DH-E-UICORE-2") }

func (s *s56Scenario) keyboardAlone() error { return s.noOwed("DH-E-UICORE-3") }

// reading checks the run's evidence line for step against the bounds.
func (s *s56Scenario) reading(step string, withScroll bool) error {
	const id = "DH-E-UICORE-2"
	if s.runs[id] == nil {
		return fmt.Errorf("%s has not run", id)
	}
	var found []string
	for _, m := range s56Layout.FindAllStringSubmatch(s.section(id, true), -1) {
		if m[1] != step {
			continue
		}
		found = append(found, m[0])
		num := func(v string) float64 { f, _ := strconv.ParseFloat(v, 64); return f }
		var errs []error
		if m[2] != "live" {
			errs = append(errs, fmt.Errorf("the stream state reads %q, want live (connected)", m[2]))
		}
		if v := num(m[3]); withScroll && math.Abs(v-s56Scroll) > s56Within {
			errs = append(errs, fmt.Errorf("#main.scrollTop reads %v, want %v within %v px", v, s56Scroll, s56Within))
		}
		if v := num(m[4]); math.Abs(v-s56Aside) > s56Within {
			errs = append(errs, fmt.Errorf("the aside reads %v px, want %v within %v px", v, s56Aside, s56Within))
		}
		if v := num(m[5]); m[6] != "true" || math.Abs(v-s56Rail) > s56Within {
			errs = append(errs, fmt.Errorf("nav reads %v px (rail %s), want the %v px rail", v, m[6], s56Rail))
		}
		if err := errors.Join(errs...); err != nil {
			return fmt.Errorf("%s: %w", step, err)
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("the DH-E-UICORE-2 run file %s holds %d evidence readings for %q, want 1", s.runs[id].File, len(found), step)
	}
	return nil
}

// TestS56ReadingOracle: the evidence oracle accepts a reading within 1 px and
// refuses one off by more, off the rail, or not live.
func TestS56ReadingOracle(t *testing.T) {
	line := func(state, scroll, aside, nav, rail string) string {
		return fmt.Sprintf("evidence: DH-E-UICORE-2 leg: state %s; #main.scrollTop %s (max 9000.0); aside width %s; nav width %s (rail %s); window 1600 px", state, scroll, aside, nav, rail)
	}
	for _, c := range []struct {
		ev string
		ok bool
	}{
		{line("live", "1200.0", "420.0", "56.0", "true"), true},
		{line("live", "1200.9", "419.1", "56.0", "true"), true},
		{line("live", "1201.5", "420.0", "56.0", "true"), false},
		{line("live", "1200.0", "0.0", "56.0", "true"), false},
		{line("live", "1200.0", "420.0", "280.0", "false"), false},
		{line("offline", "1200.0", "420.0", "56.0", "true"), false},
	} {
		s := &s56Scenario{runs: map[string]*brgRun{"DH-E-UICORE-2": {File: "f"}}, outs: map[string]string{"DH-E-UICORE-2": "x\nevidence:\n" + c.ev + "\noutput:\n"}}
		if err := s.reading("leg", true); (err == nil) != c.ok {
			t.Errorf("reading(%q) = %v, want ok %v", c.ev, err, c.ok)
		}
	}
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_feature_lifecycle_reconnect_and_keyboard_in_chromium(ctx *godog.ScenarioContext) {
	s := &s56Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		repo, err := brgRepoRoot()
		*s = s56Scenario{repo: repo, runs: map[string]*brgRun{}, outs: map[string]string{}}
		return c, err
	})
	ctx.Step(s22PreflightRe, func(c context.Context) error { return s.pre.step(s56T)(c) })
	ctx.Step(`^the DH-S-22 entry holds before any Stage 5\.6 row runs$`, s.entry)
	ctx.Step(`^a test feature contributing a nav item and an island$`, s.feature)
	ctx.Step(`^a 1600 px Chromium window on a long replay session with #main at scrollTop 1200, the aside at 420 px and nav on its 56 px rail$`, s.layoutInputs)
	ctx.Step(`^the driver sending keys only$`, s.keysOnly)
	ctx.Step(`^the bridge runs (Test\w+) for (DH-E-[A-Z0-9]+-\d+)$`, s.bridge)
	ctx.Step(`^the (DH-E-[A-Z0-9]+-\d+) row reads passed$`, s.passed)
	ctx.Step(`^the run shows the feature "(unloaded|reloaded)" (?:from|on) the open page within (\S+)$`, s.lived)
	ctx.Step(`^the run sets up every value of the Given through the driver$`, s.givenSet)
	ctx.Step(`^the run's evidence after "([^"]+)" reads live, scrollTop 1200, aside 420 px and the rail within 1 px$`, func(step string) error { return s.reading(step, true) })
	ctx.Step(`^the run's evidence in the "([^"]+)" reads nav on the rail and the aside at 420 px within 1 px$`, func(step string) error { return s.reading(step, false) })
	ctx.Step(`^the run took every action of the round trip by keyboard alone$`, s.keyboardAlone)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_feature_lifecycle_reconnect_and_keyboard_in_chromium(t *testing.T) {
	s56T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_feature_lifecycle_reconnect_and_keyboard_in_chromium",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_feature_lifecycle_reconnect_and_keyboard_in_chromium,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s56Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.6 scenarios failed")
	}
}
