//go:build e2e

package e2e

// The Stage 5.7 suite (implementation-plan Stage 5.7, impl.md step 22.7):
// TC-20s, the Chromium rows of DH-E-UIKIT-1 and DH-E-UIKIT-2, bridged to the
// scenario package's TestDialogTrapsAndReturnsFocus and
// TestDarkAppearanceApplied (bridge_test.go) with the testhook dsh this checkout
// builds, ui.gallery inserted, and a real Chromium. Each scenario skips only
// after every check it implements held, so its row reads "not run (skipped:
// <summary>)" while its open list is not empty; the suite asserts exactly that
// row (a failed check reads "failed" and fails here), and reads the run file's
// evidence: lines back to assert, apart from the scenario's own checks, that
// focus stayed in each dialog and returned to its opener, and that body showed
// the stylesheet's dark token after dark was applied and after a reload.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

const (
	s57Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_widgets_and_appearance_in_chromium.feature"
	s57Kit1    = "DH-E-UIKIT-1"
	s57Kit2    = "DH-E-UIKIT-2"
	s57Dialog  = "TestDialogTrapsAndReturnsFocus"
	s57Dark    = "TestDarkAppearanceApplied"
	// s57Source is the scenario file both tests live in, relative to src/harness.
	s57Source = "internal/testkit/scenarios/ui_kit_scenario_test.go"
	// s57Sheet is the served stylesheet the tokens are declared in.
	s57Sheet = "internal/ui/assets/files/style.css"
)

var (
	s57Openers  = regexp.MustCompile(`^evidence: the gallery shows (\d+) overlay openers: (.+)$`)
	s57Focus    = regexp.MustCompile(`^evidence: (\S+): focus stayed inside the open dialog for (\d+) Tab presses over its (\d+) tabbable controls, wrapped from the last control to the first, and after Escape returned to "([^"]*)"$`)
	s57Look     = regexp.MustCompile(`^evidence: (.+): <html> data-appearance (\S*); body shows background (.*); tokens dark (.*) light (.*)$`)
	s57Hex      = regexp.MustCompile(`^#([0-9a-fA-F]{2})([0-9a-fA-F]{2})([0-9a-fA-F]{2})$`)
	s57OpenItem = regexp.MustCompile(`^\s*("(?:[^"\\]|\\.)*"),\s*$`)
)

var s57T testing.TB

// s57Entry is the DH-S-22 entry's verdict, taken once per run.
var s57Entry struct {
	once sync.Once
	root string
	live bool
	err  error
}

// s57Written are the run files this suite wrote into the live tree; they are
// moved aside while a later bridge run reads the tree's commit (s57Aside).
var s57Written []string

// s57Bridged is one bridged run with its run file's text and evidence: lines.
type s57Bridged struct {
	run      *brgRun
	text     string
	evidence []string
}

type s57Scenario struct {
	pre         s22Preflight
	repo, root  string
	src         string
	runs        map[string]*s57Bridged
	dark, light string
	restore     []func()
}

// s57Defaults are the scenario inputs with a value that works on any machine:
// the arguments starting the gallery's listening web host.
var s57Defaults = map[string]string{"DSH_SCENARIO_WEB_ARGS": "web"}

// defaults sets each unset s57Defaults input for the bridged run, keeping a
// value the operator provides; After restores the environment.
func (s *s57Scenario) defaults() {
	for k, v := range s57Defaults {
		if _, had := os.LookupEnv(k); had {
			continue
		}
		os.Setenv(k, v)
		s.restore = append(s.restore, func() { os.Unsetenv(k) })
	}
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over
// this checkout. When it holds the rows are the story's evidence; when it is
// refused (M3-DEC-1) the refusal must be the gate's own non-zero exit naming
// its cause, and the rows go to a scratch tree holding a copy of the index.
func (s *s57Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s57Entry.once.Do(func() {
		err := s22Entry(s57T, s.repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s57Entry.root, s57Entry.live = s.repo, true
			return
		case !errors.As(err, &refused):
			s57Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s57Entry.err = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s57T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); rows go to a scratch tree")
		root, err := os.MkdirTemp("", "s57-root-")
		if err != nil {
			s57Entry.err = err
			return
		}
		s57T.Cleanup(func() { _ = os.RemoveAll(root) })
		index, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(brgIndex)))
		if err == nil {
			dst := filepath.Join(root, filepath.FromSlash(brgIndex))
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.WriteFile(dst, index, 0o644)
			}
		}
		s57Entry.root, s57Entry.err = root, err
	})
	s.root = s57Entry.root
	return s57Entry.err
}

// s57Aside takes this suite's earlier run files out of the live tree so the
// bridge reads the commit the suite started from; restore puts them back (a
// file the new run rewrote is kept as written).
func s57Aside() (restore func() error, err error) {
	held := map[string][]byte{}
	put := func() error {
		var errs []error
		for p, b := range held {
			if _, err := os.Stat(p); err == nil {
				continue
			}
			errs = append(errs, os.WriteFile(p, b, 0o644))
		}
		return errors.Join(errs...)
	}
	for _, p := range s57Written {
		if _, ok := held[p]; ok {
			continue
		}
		b, rerr := os.ReadFile(p)
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		if rerr == nil {
			held[p] = b
			rerr = os.Remove(p)
		}
		if rerr != nil {
			return nil, errors.Join(fmt.Errorf("moving the suite's run file %s aside: %w", p, rerr), put())
		}
	}
	return put, nil
}

// source reads the scenario file once per scenario.
func (s *s57Scenario) source() (string, error) {
	if s.src == "" {
		b, err := os.ReadFile(filepath.Join(s.repo, "src", "harness", filepath.FromSlash(s57Source)))
		if err != nil {
			return "", err
		}
		s.src = strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	return s.src, nil
}

// declared checks that test is declared under id's //dsh:scenario marker and
// that the source holds every part in want.
func (s *s57Scenario) declared(id, test string, want ...string) error {
	src, err := s.source()
	if err != nil {
		return err
	}
	for _, w := range append([]string{"//dsh:scenario " + id + "\nfunc " + test + "(t *testing.T) {"}, want...) {
		if !strings.Contains(src, w) {
			return fmt.Errorf("%s holds no %q", s57Source, w)
		}
	}
	return nil
}

func (s *s57Scenario) dialogs() error {
	return s.declared(s57Kit1, s57Dialog, `[id^="gallery-open-"]`, "drive.press(t, keyTab)", "drive.press(t, keyEscape)")
}

// tokens reads the dark and light tokens from the served stylesheet and
// resolves them as Chromium reports a computed colour.
func (s *s57Scenario) tokens(dark, light string) error {
	b, err := os.ReadFile(filepath.Join(s.repo, "src", "harness", filepath.FromSlash(s57Sheet)))
	if err != nil {
		return err
	}
	sheet := string(b)
	for _, t := range []struct {
		name string
		out  *string
	}{{dark, &s.dark}, {light, &s.light}} {
		m := regexp.MustCompile(regexp.QuoteMeta(t.name) + `\s*:\s*(#[0-9a-fA-F]{6})\s*;`).FindStringSubmatch(sheet)
		if m == nil {
			return fmt.Errorf("%s declares no six-digit %s", s57Sheet, t.name)
		}
		if *t.out, err = s57RGB(m[1]); err != nil {
			return err
		}
	}
	if s.dark == s.light {
		return fmt.Errorf("the dark and light tokens are both %s", s.dark)
	}
	s57T.Logf("tokens: dark %s, light %s", s.dark, s.light)
	return s.declared(s57Kit2, s57Dark, `apply("dark", "18", "serif")`, `dark(normal, "after reload")`)
}

// s57RGB writes #rrggbb as getComputedStyle reports it.
func s57RGB(hex string) (string, error) {
	m := s57Hex.FindStringSubmatch(hex)
	if m == nil {
		return "", fmt.Errorf("%q is no #rrggbb colour", hex)
	}
	var c [3]int64
	for i := range c {
		c[i], _ = strconv.ParseInt(m[i+1], 16, 0)
	}
	return fmt.Sprintf("rgb(%d, %d, %d)", c[0], c[1], c[2]), nil
}

func (s *s57Scenario) bridge(id, test string) error {
	if s.root == "" {
		return errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	b := &brgBridge{harness: filepath.Join(s.repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout}
	s.defaults()
	var r *brgRun
	var err error
	if s.root == s.repo {
		restore, aerr := s57Aside()
		if aerr != nil {
			return aerr
		}
		r, err = b.run(s57T, id, test)
		if rerr := restore(); rerr != nil && err == nil {
			err = rerr
		}
		if r != nil && r.File != "" {
			s57Written = append(s57Written, r.File)
		}
	} else {
		r, err = b.run(s57T, id, test)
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
	_, section, _ := strings.Cut(text, "\nevidence:\n")
	section, _, _ = strings.Cut(section, "\noutput:\n")
	var evidence []string
	for _, l := range strings.Split(section, "\n") {
		if l != "" {
			evidence = append(evidence, l)
		}
	}
	s.runs[id] = &s57Bridged{run: r, text: text, evidence: evidence}
	// A row that did not pass is judged by the Then steps, not here.
	return nil
}

func (s *s57Scenario) bridged(id string) (*s57Bridged, error) {
	b := s.runs[id]
	if b == nil {
		return nil, fmt.Errorf("%s has not run", id)
	}
	return b, nil
}

// noFailure: the go test process exited 0, no test failed, the row is the
// Chromium replay row, and the only skips are the test and its "open" subtest.
func (s *s57Scenario) noFailure(id string) error {
	b, err := s.bridged(id)
	if err != nil {
		return err
	}
	r := b.run
	if len(r.Fails) != 0 || r.Exit != nil || strings.HasPrefix(r.Result, "failed") {
		return fmt.Errorf("%s %s: result %q, failed %q, exit %v; the run's output is in %s:\n%s", id, r.Test, r.Result, r.Fails, r.Exit, r.File, b.text)
	}
	if r.Variant != "chromium" || !strings.HasPrefix(r.Row, "| "+id+" | chromium | acceptance | required | ") {
		return fmt.Errorf("%s: the row %q is not the chromium acceptance row", id, r.Row)
	}
	for _, sk := range r.Skips {
		if sk != r.Test && sk != r.Test+"/open" {
			return fmt.Errorf("%s: %s skipped, which is neither %s nor its open subtest; the run's output is in %s", id, sk, r.Test, r.File)
		}
	}
	if !r.passed() && !slices.Contains(r.Skips, r.Test) {
		return fmt.Errorf("%s: result %q, yet %s neither passed nor skipped as partial", id, r.Result, r.Test)
	}
	return nil
}

// s57FocusRun is one opener's focus evidence.
type s57FocusRun struct {
	presses, controls int
	returned          string
}

// focus parses the UIKIT-1 evidence: the openers the gallery shows and one
// focus line for each of them, exactly once.
func (s *s57Scenario) focus() ([]string, map[string]s57FocusRun, error) {
	b, err := s.bridged(s57Kit1)
	if err != nil {
		return nil, nil, err
	}
	var openers []string
	runs := map[string]s57FocusRun{}
	for _, l := range b.evidence {
		if m := s57Openers.FindStringSubmatch(l); m != nil {
			if openers != nil {
				return nil, nil, fmt.Errorf("the run file %s lists the openers twice", b.run.File)
			}
			openers = strings.Split(m[2], ", ")
			if n, _ := strconv.Atoi(m[1]); n != len(openers) || n == 0 {
				return nil, nil, fmt.Errorf("the evidence %q counts %s openers but names %d", l, m[1], len(openers))
			}
			continue
		}
		if m := s57Focus.FindStringSubmatch(l); m != nil {
			if _, dup := runs[m[1]]; dup {
				return nil, nil, fmt.Errorf("the run file %s records %s twice", b.run.File, m[1])
			}
			p, _ := strconv.Atoi(m[2])
			c, _ := strconv.Atoi(m[3])
			runs[m[1]] = s57FocusRun{presses: p, controls: c, returned: m[4]}
		}
	}
	if len(openers) == 0 {
		return nil, nil, fmt.Errorf("the run file %s names no overlay opener:\n%s", b.run.File, b.text)
	}
	for _, o := range openers {
		if _, ok := runs[o]; !ok {
			return nil, nil, fmt.Errorf("the run file %s holds no focus evidence for %s (the scenario stopped before its Escape):\n%s", b.run.File, o, strings.Join(b.evidence, "\n"))
		}
	}
	if len(runs) != len(openers) {
		return nil, nil, fmt.Errorf("the run file %s holds focus evidence for %d dialogs, the gallery shows %d openers", b.run.File, len(runs), len(openers))
	}
	return openers, runs, nil
}

// stayedInside: every Tab press, past the last control and once more, kept
// focus inside the open dialog (the scenario fails fatally before its focus
// line otherwise).
func (s *s57Scenario) stayedInside() error {
	openers, runs, err := s.focus()
	if err != nil {
		return err
	}
	for _, o := range openers {
		r := runs[o]
		if r.controls < 1 || r.presses <= r.controls {
			return fmt.Errorf("%s: %d Tab presses over %d controls never went past the last control", o, r.presses, r.controls)
		}
	}
	s57T.Logf("DH-E-UIKIT-1: focus stayed inside %d dialogs: %s", len(openers), strings.Join(openers, ", "))
	return nil
}

// wrapped: the scenario logs an opener's focus line only after Tab from the
// dialog's last control landed on its first (awaitTrue fails fatally first).
func (s *s57Scenario) wrapped() error {
	if err := s.declared(s57Kit1, s57Dialog, `": Tab from the last control lands on the first"`); err != nil {
		return err
	}
	_, _, err := s.focus()
	return err
}

func (s *s57Scenario) returned() error {
	openers, runs, err := s.focus()
	if err != nil {
		return err
	}
	for _, o := range openers {
		if got := runs[o].returned; got != o {
			return fmt.Errorf("%s: after Escape focus is on %q, not on its opener", o, got)
		}
	}
	return nil
}

// looks parses the UIKIT-2 evidence lines by step name.
func (s *s57Scenario) looks() (map[string][]string, error) {
	b, err := s.bridged(s57Kit2)
	if err != nil {
		return nil, err
	}
	if s.dark == "" {
		return nil, errors.New("the stylesheet's tokens have not been read")
	}
	out := map[string][]string{}
	for _, l := range b.evidence {
		if m := s57Look.FindStringSubmatch(l); m != nil {
			if _, dup := out[m[1]]; dup {
				return nil, fmt.Errorf("the run file %s records the look of %q twice", b.run.File, m[1])
			}
			out[m[1]] = m[2:]
		}
	}
	return out, nil
}

// darkShown: the look read at step shows appearance dark, the served tokens
// equal the stylesheet's, and body's background is the dark token.
func (s *s57Scenario) darkShown(step string) error {
	ls, err := s.looks()
	if err != nil {
		return err
	}
	l, ok := ls[step]
	if !ok {
		return fmt.Errorf("the run file %s holds no look of step %q (the scenario stopped before it):\n%s", s.runs[s57Kit2].run.File, step, strings.Join(s.runs[s57Kit2].evidence, "\n"))
	}
	appearance, shown, dark, light := l[0], l[1], l[2], l[3]
	if dark != s.dark || light != s.light {
		return fmt.Errorf("%s: the page resolves the tokens to dark %q and light %q, the stylesheet declares %s and %s", step, dark, light, s.dark, s.light)
	}
	if appearance != "dark" {
		return fmt.Errorf("%s: <html> data-appearance is %q, want dark", step, appearance)
	}
	if shown != s.dark || shown == s.light {
		return fmt.Errorf("%s: body shows background %q, want the dark token %s, not the light %s", step, shown, s.dark, s.light)
	}
	s57T.Logf("DH-E-UIKIT-2 %s: body shows %s, the dark token", step, shown)
	return nil
}

func (s *s57Scenario) appliedDark(appearance string) error {
	if appearance != "dark" {
		return fmt.Errorf("unexpected appearance %q", appearance)
	}
	return s.darkShown("dark")
}

// reloadedDark: the "after reload" look is read only once a new document
// replaced the one marked window.dshOld.
func (s *s57Scenario) reloadedDark() error {
	if err := s.declared(s57Kit2, s57Dark, "(window.dshOld = true)", `"the reloaded page", `+"`!window.dshOld"); err != nil {
		return err
	}
	return s.darkShown("after reload")
}

// s57OpenList is the scenario source's open list named list.
func s57OpenList(src, list string) ([]string, error) {
	head := "var " + list + " = []string{\n"
	_, rest, ok := strings.Cut(src, head)
	if !ok {
		return nil, fmt.Errorf("%s declares no %s", s57Source, list)
	}
	body, _, ok := strings.Cut(rest, "\n}\n")
	if !ok {
		return nil, fmt.Errorf("%s: %s is not closed", s57Source, list)
	}
	var items []string
	for _, l := range strings.Split(body, "\n") {
		m := s57OpenItem.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("%s: %s holds a line that is no quoted item: %q", s57Source, list, l)
		}
		v, err := strconv.Unquote(m[1])
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, nil
}

// rowOpen: while the scenario's open list is not empty, the row reads exactly
// "not run (skipped: <summary>)", the run logged that list as its reason, and
// no open item names what this scenario of the feature asserts (avoid). An
// empty list must give a passed row.
func (s *s57Scenario) rowOpen(id, list, summary string, avoid ...string) error {
	b, err := s.bridged(id)
	if err != nil {
		return err
	}
	src, err := s.source()
	if err != nil {
		return err
	}
	open, err := s57OpenList(src, list)
	if err != nil {
		return err
	}
	if len(open) == 0 {
		if !b.run.passed() {
			return fmt.Errorf("%s: %s is empty, yet the row reads %q", id, list, b.run.Result)
		}
		return nil
	}
	m := regexp.MustCompile(`(?m)^const ` + summary + ` = ("(?:[^"\\]|\\.)*")$`).FindStringSubmatch(src)
	if m == nil {
		return fmt.Errorf("%s declares no %s", s57Source, summary)
	}
	sum, err := strconv.Unquote(m[1])
	if err != nil {
		return err
	}
	if want := "not run (skipped: " + brgCell(sum); !strings.HasPrefix(b.run.Result, want) {
		return fmt.Errorf("%s: the row reads %q, want it to start %q; the run's output is in %s:\n%s", id, b.run.Result, want, b.run.File, b.text)
	}
	if reason := "partial, open: " + strings.Join(open, "; "); !strings.Contains(strings.Join(strings.Fields(b.text), " "), strings.Join(strings.Fields(reason), " ")) {
		return fmt.Errorf("%s: the run did not log its open list %q as the skip reason", id, reason)
	}
	for _, item := range open {
		for _, a := range avoid {
			if strings.Contains(strings.ToLower(item), a) {
				return fmt.Errorf("%s: the open item %q names %q, which this scenario asserts", id, item, a)
			}
		}
	}
	s57T.Logf("%s stays open: %s", id, b.run.Result)
	return nil
}

// TestS57Parsers: the open-list reader keeps escaped quotes and refuses a
// stray line; s57RGB writes Chromium's computed form.
func TestS57Parsers(t *testing.T) {
	src := "var x = []string{\n\t\"a \\\"b\\\": c\",\n\t\"d\",\n}\n"
	if got, err := s57OpenList(src, "x"); err != nil || !slices.Equal(got, []string{`a "b": c`, "d"}) {
		t.Fatalf("open list: %q, %v", got, err)
	}
	if _, err := s57OpenList("var x = []string{\n\tfoo,\n}\n", "x"); err == nil {
		t.Fatal("an unquoted item was read")
	}
	if got, err := s57RGB("#202123"); err != nil || got != "rgb(32, 33, 35)" {
		t.Fatalf("s57RGB: %q, %v", got, err)
	}
	if _, err := s57RGB("#fff"); err == nil {
		t.Fatal("a three-digit colour was read")
	}
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_widgets_and_appearance_in_chromium(ctx *godog.ScenarioContext) {
	s := &s57Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		repo, err := brgRepoRoot()
		*s = s57Scenario{repo: repo, runs: map[string]*s57Bridged{}}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		for _, f := range s.restore {
			f()
		}
		return c, nil
	})
	ctx.Step(s22PreflightRe, func(c context.Context) error { return s.pre.step(s57T)(c) })
	ctx.Step(`^the DH-S-22 entry decides where the Stage 5\.7 rows are recorded$`, s.entry)

	ctx.Step(`^the gallery's overlay dialogs, each opened from its own opener$`, s.dialogs)
	ctx.Step(`^the bridge runs (Test\w+) for (DH-E-UIKIT-[12]) in Chromium$`, func(test, id string) error {
		if want := map[string]string{s57Kit1: s57Dialog, s57Kit2: s57Dark}[id]; test != want {
			return fmt.Errorf("%s bridges %s, not %s", id, want, test)
		}
		return s.bridge(id, test)
	})
	ctx.Step(`^no check of the (DH-E-UIKIT-[12]) run failed$`, s.noFailure)
	ctx.Step(`^for every opener the evidence shows focus stayed inside the open dialog while Tab went past its last control$`, s.stayedInside)
	ctx.Step(`^for every opener the evidence shows Tab from the last control wrapped to the first$`, s.wrapped)
	ctx.Step(`^for every opener the evidence shows that after Esc focus returned to the opener$`, s.returned)
	ctx.Step(`^the DH-E-UIKIT-1 row stays open naming only its unproven parts, none of them the dialog's focus$`, func() error {
		return s.rowOpen(s57Kit1, "uikit1Open", "uikit1Summary", "focus", "trap")
	})

	ctx.Step(`^the stylesheet's dark token (--[\w-]+) and light token (--[\w-]+)$`, s.tokens)
	ctx.Step(`^after appearance "([^"]*)" is applied the computed background body shows equals the dark token$`, s.appliedDark)
	ctx.Step(`^after the page is reloaded the computed background body shows still equals the dark token, not the light one$`, s.reloadedDark)
	ctx.Step(`^the DH-E-UIKIT-2 row stays open naming only its unproven parts, none of them the dark background or the reload$`, func() error {
		return s.rowOpen(s57Kit2, "uikit2Open", "uikit2Summary", "reload", "body")
	})
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_widgets_and_appearance_in_chromium(t *testing.T) {
	s57T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_widgets_and_appearance_in_chromium",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_widgets_and_appearance_in_chromium,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s57Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.7 scenarios failed")
	}
}
