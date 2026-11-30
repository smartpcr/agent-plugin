//go:build e2e

package e2e

// The Stage 5.5 suite (implementation-plan Stage 5.5, impl.md step 22.4): TC-20s,
// rows DH-E-API-1, DH-E-GOUISTACK-1 and DH-E-GOUISTACK-2, bridged to the scenario
// package's TestEventStreamAcrossCutParkAndRestart,
// TestConnectionStateHonestAcrossCutParkAndRestart and
// TestUnsentTextSurvivesCutParkAndRestart with the dsh this checkout builds,
// the replay model and a real Chromium. Each run file's evidence: line is read
// back, so the first tab's state sequence, its stream ids, its transcript, its
// composer and the storage.db draft row are judged here as well as by the
// scenario.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	s55Feature = "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_event_stream_across_cut_park_and_restart.feature"
	s55API     = "DH-E-API-1"
	s55State   = "DH-E-GOUISTACK-1"
	s55Draft   = "DH-E-GOUISTACK-2"
	s55Stream  = "TestEventStreamAcrossCutParkAndRestart"
	s55Honest  = "TestConnectionStateHonestAcrossCutParkAndRestart"
	s55Unsent  = "TestUnsentTextSurvivesCutParkAndRestart"
	s55Oracle  = "TestStreamIDProblems"
	// s55Source is the scenario file whose inputs the Given steps pin.
	s55Source = "internal/testkit/scenarios/stream_cut_park_restart_scenario_test.go"
	// s55Cap is the file declaring the host's streams-per-peer cap.
	s55Cap = "internal/host/web/web.go"
	// s55WebArgs starts the scenario's web hosts; unset, the suite gives it the
	// value that works on any machine ("web"), as the Stage 5.3 suite does.
	s55WebArgs = "DSH_SCENARIO_WEB_ARGS"
)

// s55Want is the first tab's state sequence TC-20s names, in order.
var s55Want = []string{"reconnecting", "parked", "live", "reset", "live"}

// The evidence: lines the three scenario tests log.
var (
	s55StreamEvidence = regexp.MustCompile(`evidence: first tab states ([a-z,\-]*); (\d+) session events, (\d+) id problems; resets (\d+); parts shown (\d+),(\d+); transcript (\d+) nodes, equal to stored: (true|false)$`)
	s55StateEvidence  = regexp.MustCompile(`evidence: first tab states ([a-z,\-]*); tab 2 ([a-z\-]*)$`)
	s55DraftEvidence  = regexp.MustCompile(`evidence: first tab states ([a-z,\-]*); composer ("(?:[^"\\]|\\.)*"); storage\.db draft ("(?:[^"\\]|\\.)*")$`)
	s55UnsentDecl     = regexp.MustCompile(`tcUnsent\s*=\s*("(?:[^"\\]|\\.)*")`)
)

var s55T testing.TB

// s55Entry is the DH-S-22 entry's verdict, taken once per run.
var s55Entry struct {
	once sync.Once
	root string
	live bool
	err  error
}

// s55Written are the run files this suite wrote into the live tree, moved aside
// while a later bridge run reads the tree's commit (s58Aside).
var s55Written []string

type s55Run struct {
	run *brgRun
	out string
}

type s55Scenario struct {
	pre     s22Preflight
	repo    string
	root    string
	src     string
	unsent  string
	runs    map[string]*s55Run
	restore func()
}

// entry runs harness-gate entry --story harness:DSH-M3 --stage DH-S-22 over
// this checkout: when it holds the rows are the story's evidence; when it is
// refused (M3-DEC-1) the refusal must name its cause, and the rows go to a
// scratch tree holding a copy of the index.
func (s *s55Scenario) entry() error {
	if err := s.pre.require(); err != nil {
		return err
	}
	s55Entry.once.Do(func() {
		err := s22Entry(s55T, s.repo)
		var refused *brgRefused
		switch {
		case err == nil:
			s55Entry.root, s55Entry.live = s.repo, true
			return
		case !errors.As(err, &refused):
			s55Entry.err = fmt.Errorf("the DH-S-22 entry could not be evaluated: %w", err)
			return
		case refused.Code == 0 || !strings.Contains(refused.Stdout+refused.Stderr, "DH-S-22 entry"):
			s55Entry.err = fmt.Errorf("the DH-S-22 entry was refused without naming its cause: %w", err)
			return
		}
		s55T.Logf("the DH-S-22 entry does not hold yet (M3-DEC-1); the Stage 5.5 rows go to a scratch tree")
		root, err := os.MkdirTemp("", "s55-root-")
		if err != nil {
			s55Entry.err = err
			return
		}
		s55T.Cleanup(func() { _ = os.RemoveAll(root) })
		index, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(brgIndex)))
		if err == nil {
			dst := filepath.Join(root, filepath.FromSlash(brgIndex))
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.WriteFile(dst, index, 0o644)
			}
		}
		s55Entry.root, s55Entry.err = root, err
	})
	s.root = s55Entry.root
	return s55Entry.err
}

// source reads the scenario file once per scenario and checks it declares the
// three tests with their rows.
func (s *s55Scenario) source() (string, error) {
	if s.src != "" {
		return s.src, nil
	}
	b, err := os.ReadFile(filepath.Join(s.repo, "src", "harness", filepath.FromSlash(s55Source)))
	if err != nil {
		return "", err
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for test, id := range map[string]string{s55Stream: s55API, s55Honest: s55State, s55Unsent: s55Draft} {
		if !strings.Contains(src, "//dsh:scenario "+id+"\nfunc "+test+"(") {
			return "", fmt.Errorf("%s declares no %s marked //dsh:scenario %s", s55Source, test, id)
		}
	}
	s.src = src
	return src, nil
}

// sequence pins the TC-20s inputs: a two-step replay reply held on an
// approval, a cut of cut seconds and a cap of cap streams per peer, so the
// fifth tab parks the first.
func (s *s55Scenario) sequence(cut, cap int) error {
	src, err := s.source()
	if err != nil {
		return err
	}
	for _, re := range []string{
		`const tcCut = ` + strconv.Itoa(cut) + ` \* time\.Second\b`,
		`for i := 2; i <= 5; i\+\+ \{`,
		`proxy\.Cut\(\)`,
		`tools\.testkit-ask`,
		`stopHost\(t, h\.dshHost\)`,
	} {
		if !regexp.MustCompile(re).MatchString(src) {
			return fmt.Errorf("%s does not hold %s", s55Source, re)
		}
	}
	web, err := os.ReadFile(filepath.Join(s.repo, "src", "harness", filepath.FromSlash(s55Cap)))
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`DefaultStreamsPerPeer\s*=\s*` + strconv.Itoa(cap) + `\b`).Match(web) {
		return fmt.Errorf("%s does not cap streams per peer at %d", s55Cap, cap)
	}
	return nil
}

// typed pins the unsent text and that the scenario reads the draft row from
// the run's own storage.db.
func (s *s55Scenario) typed() error {
	src, err := s.source()
	if err != nil {
		return err
	}
	m := s55UnsentDecl.FindStringSubmatch(src)
	if m == nil {
		return fmt.Errorf("%s declares no tcUnsent", s55Source)
	}
	if s.unsent, err = strconv.Unquote(m[1]); err != nil || s.unsent == "" {
		return fmt.Errorf("tcUnsent %s: %v", m[1], err)
	}
	for _, want := range []string{`first.SendKeys("#composer-text", tcUnsent)`, `filepath.Join(home, "dsh.db")`, `namespace = 'draft'`} {
		if !strings.Contains(src, want) {
			return fmt.Errorf("%s holds no %q", s55Source, want)
		}
	}
	return nil
}

func (s *s55Scenario) bridge(id, test string) error {
	if s.root == "" {
		return errors.New("the DH-S-22 entry must decide where the rows go first")
	}
	b := &brgBridge{harness: filepath.Join(s.repo, "src", "harness"), pkg: brgScenarios, root: s.root, out: os.Stdout}
	var r *brgRun
	var err error
	if s.root == s.repo {
		restore, aerr := s58Aside(s55Written)
		if aerr != nil {
			return aerr
		}
		r, err = b.run(s55T, id, test)
		if rerr := restore(); rerr != nil && err == nil {
			err = rerr
		}
		if r != nil && r.File != "" {
			s55Written = append(s55Written, r.File)
		}
	} else {
		r, err = b.run(s55T, id, test)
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
	s.runs[id] = &s55Run{run: r, out: text}
	if strings.HasSuffix(r.Commit, brgDirty) {
		s55T.Logf("%s ran on a tree with changes (commit %s): the row is recorded but the gate will not take it as evidence", id, r.Commit)
	}
	// A failed run still records its row; the Then step reports it with its output.
	return nil
}

func (s *s55Scenario) runRecover() error {
	return errors.Join(s.bridge(s55API, s55Stream), s.bridge(s55State, s55Honest))
}

func (s *s55Scenario) runUnsent() error { return s.bridge(s55Draft, s55Unsent) }

func (s *s55Scenario) passed(ids ...string) error {
	var errs []error
	for _, id := range ids {
		r := s.runs[id]
		if r == nil {
			errs = append(errs, fmt.Errorf("%s has not run", id))
			continue
		}
		if !r.run.passed() || !strings.Contains(r.run.Row, "| "+id+" | chromium | acceptance | required | ") {
			errs = append(errs, fmt.Errorf("the %s row %q reads %q, want a passed chromium row; the run's output is in %s:\n%s",
				id, r.run.Row, r.run.Result, r.run.File, r.out))
		}
	}
	return errors.Join(errs...)
}

// evidence is the one match of re in id's run-file evidence section.
func (s *s55Scenario) evidence(id string, re *regexp.Regexp) ([]string, error) {
	if err := s.passed(id); err != nil {
		return nil, err
	}
	r := s.runs[id]
	_, section, _ := strings.Cut(r.out, "\nevidence:\n")
	section, _, _ = strings.Cut(section, "\noutput:\n")
	var ms [][]string
	for _, l := range strings.Split(section, "\n") {
		if m := re.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			ms = append(ms, m)
		}
	}
	if len(ms) != 1 {
		return nil, fmt.Errorf("the %s run file %s holds %d evidence lines matching %s, want 1:\n%s", id, r.run.File, len(ms), re, r.out)
	}
	return ms[0], nil
}

func (s *s55Scenario) states(id string) ([]string, error) {
	re := map[string]*regexp.Regexp{s55API: s55StreamEvidence, s55State: s55StateEvidence, s55Draft: s55DraftEvidence}[id]
	m, err := s.evidence(id, re)
	if err != nil {
		return nil, err
	}
	if m[1] == "" {
		return nil, nil
	}
	return strings.Split(m[1], ","), nil
}

// s55Ordered checks that got passes through want in order and ends with
// want's last state.
func s55Ordered(want, got []string) error {
	i := 0
	for _, st := range got {
		if i < len(want) && st == want[i] {
			i++
		}
	}
	if i != len(want) || len(got) == 0 || got[len(got)-1] != want[len(want)-1] {
		return fmt.Errorf("the first tab's states %q do not pass through %q in order and end %q", got, want, want[len(want)-1])
	}
	return nil
}

func (s *s55Scenario) ordered(ids ...string) func(a, b, c, d, e string) error {
	return func(a, b, c, d, e string) error {
		want := []string{a, b, c, d, e}
		if !slices.Equal(want, s55Want) {
			return fmt.Errorf("the feature names %q, TC-20s names %q", want, s55Want)
		}
		var errs []error
		for _, id := range ids {
			got, err := s.states(id)
			if err == nil {
				err = s55Ordered(want, got)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", id, err))
				continue
			}
			s55T.Logf("%s: the first tab read %s", id, strings.Join(got, " -> "))
		}
		return errors.Join(errs...)
	}
}

func (s *s55Scenario) never(a, b, c string) error {
	var errs []error
	for _, id := range []string{s55API, s55State} {
		got, err := s.states(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, bad := range []string{a, b, c} {
			if slices.Contains(got, bad) {
				errs = append(errs, fmt.Errorf("%s: the first tab read %s: %q", id, bad, got))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *s55Scenario) displaced(want string) error {
	m, err := s.evidence(s55State, s55StateEvidence)
	if err != nil {
		return err
	}
	if m[2] != want {
		return fmt.Errorf("tab 2 reads %q after the first tab took the stream back, want %q", m[2], want)
	}
	return nil
}

func (s *s55Scenario) exactlyOnce() error {
	m, err := s.evidence(s55API, s55StreamEvidence)
	if err != nil {
		return err
	}
	events, _ := strconv.Atoi(m[2])
	problems, _ := strconv.Atoi(m[3])
	resets, _ := strconv.Atoi(m[4])
	if events == 0 || problems != 0 || resets == 0 {
		return fmt.Errorf("the first tab received %d session events with %d id problems across %d resets, want events, no problem and a reset: %s", events, problems, resets, m[0])
	}
	s55T.Logf("DH-E-API-1: %d session events, none missing or repeated, across %d resets", events, resets)
	return nil
}

func (s *s55Scenario) transcript() error {
	m, err := s.evidence(s55API, s55StreamEvidence)
	if err != nil {
		return err
	}
	if m[5] != "1" || m[6] != "1" || m[7] == "0" || m[8] != "true" {
		return fmt.Errorf("the first tab showed the reply's parts %s and %s times over %s nodes (equal to stored: %s), want each once and equal: %s", m[5], m[6], m[7], m[8], m[0])
	}
	return nil
}

// oracle runs the scenario package's exactly-once oracle self-check (no
// browser): it fails unless the oracle refuses a gap, a duplicate and a reset
// past the tab.
func (s *s55Scenario) oracle() error {
	cmd := exec.Command("go", "test", "-tags", "scenario", "-v", "-run", "^"+s55Oracle+"$", brgScenarios)
	cmd.Dir = filepath.Join(s.repo, "src", "harness")
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil || !strings.Contains(text, "--- PASS: "+s55Oracle) {
		return fmt.Errorf("go test -run %s: %v\n%s", s55Oracle, err, out)
	}
	for _, sub := range []string{"gap", "duplicate", "reset_past_the_tab", "backward_reset_replays"} {
		if !strings.Contains(text, "--- PASS: "+s55Oracle+"/"+sub) {
			return fmt.Errorf("the oracle self-check ran no passing %s case:\n%s", sub, out)
		}
	}
	return nil
}

func (s *s55Scenario) draftValues() (composer, draft string, err error) {
	if s.unsent == "" {
		return "", "", errors.New("the unsent text has not been pinned")
	}
	m, err := s.evidence(s55Draft, s55DraftEvidence)
	if err != nil {
		return "", "", err
	}
	if composer, err = strconv.Unquote(m[2]); err != nil {
		return "", "", fmt.Errorf("composer %s: %w", m[2], err)
	}
	if draft, err = strconv.Unquote(m[3]); err != nil {
		return "", "", fmt.Errorf("draft %s: %w", m[3], err)
	}
	return composer, draft, nil
}

func (s *s55Scenario) composerHolds() error {
	composer, _, err := s.draftValues()
	if err != nil {
		return err
	}
	if composer != s.unsent {
		return fmt.Errorf("the composer holds %q after the sequence, want the unsent %q", composer, s.unsent)
	}
	return nil
}

func (s *s55Scenario) draftMatches() error {
	composer, draft, err := s.draftValues()
	if err != nil {
		return err
	}
	if draft != s.unsent || draft != composer {
		return fmt.Errorf("storage.db's draft row holds %q, want the composer's %q (typed %q)", draft, composer, s.unsent)
	}
	return nil
}

// TestS55Ordered: the state check passes the TC-20s order with states between
// and refuses a missing, reordered or non-live ending sequence.
func TestS55Ordered(t *testing.T) {
	for _, c := range []struct {
		got []string
		ok  bool
	}{
		{[]string{"live", "reconnecting", "live", "parked", "reconnecting", "live", "reset", "live"}, true},
		{[]string{"reconnecting", "parked", "live", "reset", "live"}, true},
		{[]string{"reconnecting", "live", "reset", "live"}, false},
		{[]string{"parked", "reconnecting", "live", "reset", "live"}, false},
		{[]string{"reconnecting", "parked", "live", "reset", "live", "reconnecting"}, false},
		{nil, false},
	} {
		if err := s55Ordered(s55Want, c.got); (err == nil) != c.ok {
			t.Errorf("s55Ordered(%q) = %v, want ok %v", c.got, err, c.ok)
		}
	}
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_event_stream_across_cut_park_and_restart(ctx *godog.ScenarioContext) {
	s := &s55Scenario{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		repo, err := brgRepoRoot()
		*s = s55Scenario{repo: repo, runs: map[string]*s55Run{}}
		if v, ok := os.LookupEnv(s55WebArgs); !ok || strings.TrimSpace(v) == "" {
			s.restore = func() {
				if ok {
					os.Setenv(s55WebArgs, v)
				} else {
					os.Unsetenv(s55WebArgs)
				}
			}
			os.Setenv(s55WebArgs, "web")
		}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.restore != nil {
			s.restore()
		}
		return c, err
	})
	ctx.Step(s22PreflightRe, func(c context.Context) error { return s.pre.step(s55T)(c) })
	ctx.Step(`^the DH-S-22 entry decides where the Stage 5\.5 rows are recorded$`, s.entry)
	ctx.Step(`^a replay-model reply in progress held on an approval, a network cut of (\d+) s and a stream cap of (\d+) per peer$`, s.sequence)
	ctx.Step(`^the bridge runs TestEventStreamAcrossCutParkAndRestart for DH-E-API-1 and TestConnectionStateHonestAcrossCutParkAndRestart for DH-E-GOUISTACK-1$`, s.runRecover)
	ctx.Step(`^the DH-E-API-1 and DH-E-GOUISTACK-1 rows read passed$`, func() error { return s.passed(s55API, s55State) })
	ctx.Step(`^the first tab's #ui-state read "([^"]*)", then "([^"]*)", then "([^"]*)", then "([^"]*)" and finally "([^"]*)"$`, s.ordered(s55API, s55State))
	ctx.Step(`^the first tab never read "([^"]*)", "([^"]*)" or "([^"]*)"$`, s.never)
	ctx.Step(`^the tab the focus displaced reads "([^"]*)"$`, s.displaced)
	ctx.Step(`^the first tab received every session event id once, in order, across at least one reset$`, s.exactlyOnce)
	ctx.Step(`^the first tab's transcript shows each part of the reply once and equals the stored one$`, s.transcript)
	ctx.Step(`^the exactly-once oracle refuses a gap, a repeat and a reset past the tab$`, s.oracle)
	ctx.Step(`^text typed in the first tab's composer and never sent$`, s.typed)
	ctx.Step(`^the bridge runs TestUnsentTextSurvivesCutParkAndRestart for DH-E-GOUISTACK-2 through the same sequence$`, s.runUnsent)
	ctx.Step(`^the DH-E-GOUISTACK-2 row reads passed$`, func() error { return s.passed(s55Draft) })
	ctx.Step(`^the run's first tab read "([^"]*)", then "([^"]*)", then "([^"]*)", then "([^"]*)" and finally "([^"]*)"$`, s.ordered(s55Draft))
	ctx.Step(`^the composer holds the unsent text afterwards$`, s.composerHolds)
	ctx.Step(`^the draft row in the run's storage\.db holds the same text$`, s.draftMatches)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_event_stream_across_cut_park_and_restart(t *testing.T) {
	s55T = t
	suite := godog.TestSuite{
		Name:                "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_event_stream_across_cut_park_and_restart",
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_event_stream_across_cut_park_and_restart,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{s55Feature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.5 scenarios failed")
	}
}
