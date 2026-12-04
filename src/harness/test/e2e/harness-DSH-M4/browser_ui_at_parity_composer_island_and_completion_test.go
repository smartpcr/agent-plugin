//go:build e2e

package e2e

// Stage 8.3 (implementation-plan.md), the composer island and completion
// (DH-S-41, TC-29):
//
//   - Completion candidates (in-process): ui/complete's registry over a fake
//     catalogue of commands, files, subagents and sessions, registered out of
//     menu order; "/com" and "@src/ma" give the expected rows in order.
//   - Draft survives host restart (service:dsh-process): the probe in
//     testdata/ui/composer/draft_restart_probe.go.txt is overlaid into
//     internal/testkit/scenarios (go test -overlay; the source tree is
//     untouched) and run as a child go test under the scenario tag against the
//     dsh this suite builds (DSH_BIN). It starts dsh web on a temporary home
//     (modernc SQLite), saves a draft carrying one upload's chip, restarts the
//     host and reports the draft before and after; the steps assert on that.
//   - Chips typed in the Lexical island (service:chromium): the probe in
//     testdata/ui/composer/chips_probe.go.txt is overlaid into
//     internal/ui/composer and run the same way; it types "@" in the island in
//     headless Chromium, picks the file, presses undo, and reports the page and
//     the draft store after each. The browser is DSH_BROWSER, else the
//     machine's Chrome; a failed preflight fails the scenario, never skips it.

import (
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
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
)

var cicOuterT *testing.T

const (
	cicProbeWait = 12 * time.Minute

	cicDraftDir    = "internal/testkit/scenarios"
	cicDraftName   = "TestE2ECICDraftRestart"
	cicDraftFile   = "zz_e2e_cic_draft_test.go"
	cicDraftSource = "testdata/ui/composer/draft_restart_probe.go.txt"

	cicChipsDir    = "internal/ui/composer"
	cicChipsName   = "TestE2ECICChipsInTheLexicalIsland"
	cicChipsFile   = "zz_e2e_cic_chips_test.go"
	cicChipsSource = "testdata/ui/composer/chips_probe.go.txt"
)

// cicHarnessDir is src/harness, three levels above this package's directory.
func cicHarnessDir() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }

// --- Completion candidates -----------------------------------------------------

// cicSource is a fake completion source over a fixed list, ranked by
// complete.Rank on its label as the product's sources are.
type cicSource struct {
	trigger rune
	group   string
	kind    complete.Kind
	items   []string
}

func (f cicSource) Trigger() rune { return f.trigger }
func (f cicSource) Group() string { return f.group }
func (f cicSource) Candidates(_ context.Context, q complete.Query) ([]complete.Candidate, error) {
	all := make([]complete.Candidate, 0, len(f.items))
	for _, it := range f.items {
		all = append(all, complete.Candidate{Kind: f.kind, Token: string(f.trigger) + it, Label: it})
	}
	return complete.Rank(all, q.Text, func(c complete.Candidate) string { return c.Label }), nil
}

type cicRow struct{ group, token, kind string }

func (r cicRow) String() string { return r.group + ": " + r.token + " (" + r.kind + ")" }

// --- Draft survives host restart -------------------------------------------------

type cicDraft struct {
	Rev       string   `json:"rev"`
	RequestID string   `json:"requestId"`
	Text      string   `json:"text"`
	Refs      []string `json:"refs"`
}

type cicDraftOut struct {
	Reached []string `json:"reached"`
	Session string   `json:"session"`
	Ref     string   `json:"ref"`
	Saved   string   `json:"saved"`
	PIDs    []int    `json:"pids"`
	Stopped bool     `json:"stopped"`
	Before  cicDraft `json:"before"`
	After   cicDraft `json:"after"`
}

// --- Chips typed in the Lexical island -------------------------------------------

type cicView struct {
	Chips      []string `json:"chips"`
	ChipText   []string `json:"chipText"`
	Value      string   `json:"value"`
	MenuHidden bool     `json:"menuHidden"`
	Stored     string   `json:"stored"`
}

type cicChipsOut struct {
	Reached  []string `json:"reached"`
	Offered  string   `json:"offered"`
	Picked   cicView  `json:"picked"`
	Undone   cicView  `json:"undone"`
	Sent     int      `json:"sent"`
	PageErr  string   `json:"pageErr"`
	Finished bool     `json:"finished"`
}

type cicState struct {
	// Completion candidates.
	reg     *complete.Registry
	owner   *cordis.Fiber
	queries []string
	menus   map[string]complete.Menu

	// Draft survives host restart.
	bin        string
	prefix     string
	attachment string
	draft      cicDraftOut

	// Chips typed in the Lexical island.
	info     browser.Info
	offered  string
	typed    string
	chips    cicChipsOut
	chipsErr error // a probe failure after the pick, reported by undo
}

func (s *cicState) catalogue(table *godog.Table) error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.reg = complete.New(complete.Config{})
	var srcs []complete.Source
	for _, row := range table.Rows[1:] {
		trig := []rune(strings.TrimSpace(row.Cells[0].Value))
		if len(trig) != 1 {
			return fmt.Errorf("bad trigger %q", row.Cells[0].Value)
		}
		var items []string
		for _, it := range strings.Split(row.Cells[3].Value, ",") {
			items = append(items, strings.TrimSpace(it))
		}
		srcs = append(srcs, cicSource{trigger: trig[0], group: strings.TrimSpace(row.Cells[1].Value),
			kind: complete.Kind(strings.TrimSpace(row.Cells[2].Value)), items: items})
	}
	f, err := root.Apply("e2e-completion-sources", func(ctx *cordis.Context) error {
		for _, src := range srcs {
			if err := s.reg.Register(ctx, src); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := f.Wait(); err != nil {
		return err
	}
	s.owner = f
	return nil
}

func (s *cicState) menuFor(query string) (complete.Menu, error) {
	r := []rune(query)
	if len(r) == 0 {
		return complete.Menu{}, errors.New("empty query")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.reg.Menu(ctx, r[0], complete.Query{Text: string(r[1:])})
}

func (s *cicState) completed(a, b string) error {
	s.queries = []string{a, b}
	s.menus = map[string]complete.Menu{}
	for _, q := range s.queries {
		m, err := s.menuFor(q)
		if err != nil {
			return fmt.Errorf("completing %q: %w", q, err)
		}
		s.menus[q] = m
	}
	return nil
}

func cicRows(m complete.Menu) []cicRow {
	var out []cicRow
	for _, g := range m.Groups {
		for _, c := range g.Candidates {
			out = append(out, cicRow{group: g.Name, token: c.Token, kind: string(c.Kind)})
		}
	}
	return out
}

func (s *cicState) candidatesAre(query string, table *godog.Table) error {
	m, ok := s.menus[query]
	if !ok {
		return fmt.Errorf("%q was not completed", query)
	}
	var want []cicRow
	for _, row := range table.Rows[1:] {
		want = append(want, cicRow{group: strings.TrimSpace(row.Cells[0].Value), token: strings.TrimSpace(row.Cells[1].Value),
			kind: strings.TrimSpace(row.Cells[2].Value)})
	}
	if got := cicRows(m); !slices.Equal(got, want) {
		return fmt.Errorf("%s:\n got %v\nwant %v", query, got, want)
	}
	return nil
}

func (s *cicState) noFailedGroup() error {
	for _, q := range s.queries {
		for _, g := range s.menus[q].Groups {
			if g.Failed {
				return fmt.Errorf("%s: group %s is marked failed", q, g.Name)
			}
		}
	}
	return nil
}

func (s *cicState) stableOrder() error {
	for range 5 {
		for _, q := range s.queries {
			m, err := s.menuFor(q)
			if err != nil {
				return err
			}
			if got, want := cicRows(m), cicRows(s.menus[q]); !slices.Equal(got, want) {
				return fmt.Errorf("%s changed on a repeat:\n got %v\nwant %v", q, got, want)
			}
		}
	}
	return nil
}

// --- child probes -------------------------------------------------------------

func cicExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func cicEnv(drop []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// cicProbe overlays source as file into the package dir and runs name there
// as a child go test under the scenario tag; the probe writes its JSON report
// to CIC_OUT, decoded into out. A probe that fails is reported with its log
// even when it wrote a partial report.
func cicProbe(source, dir, file, name string, extra []string, out any) error {
	h, err := cicHarnessDir()
	if err != nil {
		return err
	}
	src, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	tmp := cicOuterT.TempDir()
	probe := filepath.Join(tmp, file)
	if err := os.WriteFile(probe, src, 0o644); err != nil {
		return err
	}
	ov, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(h, filepath.FromSlash(dir), file): probe,
	}})
	if err != nil {
		return err
	}
	overlay := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(overlay, ov, 0o644); err != nil {
		return err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	outFile := filepath.Join(tmp, "out.json")
	ctx, cancel := context.WithTimeout(context.Background(), cicProbeWait+2*time.Minute)
	defer cancel()
	// -count=1: the probe drives a built dsh and a browser, which the test cache does not track.
	cmd := exec.CommandContext(ctx, tool, "test", "-overlay", overlay, "-count=1", "-v", "-tags", "scenario",
		"-timeout", cicProbeWait.String(), "-run", "^"+name+"$", "./"+dir+"/")
	cmd.Dir = h
	keys := []string{"GOWORK", "GOFLAGS", "CIC_OUT"}
	for _, kv := range extra {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	cmd.Env = cicEnv(keys, append([]string{"GOWORK=off", "CIC_OUT=" + outFile}, extra...)...)
	log, runErr := cmd.CombinedOutput()
	data, err := os.ReadFile(outFile)
	if err != nil {
		return fmt.Errorf("the probe %s wrote no result (%v): %v\n%s", name, runErr, err, log)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the probe %s's result %s: %w", name, data, err)
	}
	if runErr != nil {
		return fmt.Errorf("the probe %s failed (%s): %v\n%s", name, data, runErr, log)
	}
	fmt.Printf("    [probe %s: %s]\n", name, data)
	return nil
}

// --- Draft survives host restart --------------------------------------------------

// dshWeb builds dsh only; starting it and signing in run inside the probe
// (restart), whose error names this Given when that phase fails.
func (s *cicState) dshWeb() error {
	h, err := cicHarnessDir()
	if err != nil {
		return err
	}
	s.bin = filepath.Join(cicOuterT.TempDir(), cicExe("dsh"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", s.bin, "./cmd/dsh")
	cmd.Dir = h
	cmd.Env = cicEnv([]string{"GOWORK", "GOFLAGS"}, "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building dsh: %v\n%s", err, b)
	}
	return nil
}

// savedDraft records the draft; the probe (restart) creates the session,
// uploads and saves it, and its error names this Given when that phase fails.
func (s *cicState) savedDraft(prefix, attachment string) error {
	s.prefix, s.attachment = prefix, attachment
	return nil
}

func (s *cicState) restart() error {
	if s.bin == "" || s.attachment == "" {
		return errors.New("no dsh built or no draft declared")
	}
	err := cicProbe(cicDraftSource, cicDraftDir, cicDraftFile, cicDraftName,
		[]string{"DSH_BIN=" + s.bin, "CIC_PREFIX=" + s.prefix, "CIC_ATTACHMENT=" + s.attachment}, &s.draft)
	if err != nil {
		return fmt.Errorf("the probe stopped after %v, failing at %s: %w", s.draft.Reached, cicDraftPhase(s.draft.Reached), err)
	}
	return nil
}

// cicDraftPhase names the scenario step the draft probe was carrying out when
// it stopped, from the last phase it reported: the probe also performs the
// Given steps' start, sign-in, upload and save, so a failure there must not
// read as a failure of the restart.
func cicDraftPhase(reached []string) string {
	last := ""
	if len(reached) > 0 {
		last = reached[len(reached)-1]
	}
	switch last {
	case "":
		return `Given "dsh web" on a fresh temporary home with the owner signed in (starting the first host or signing in)`
	case "started":
		return "Given a session whose saved draft ... (creating the workspace or session)"
	case "session":
		return "Given a session whose saved draft ... (uploading the attachment)"
	case "uploaded":
		return "Given a session whose saved draft ... (saving or reading back the draft)"
	case "saved":
		return "When the host is stopped (stopping the first host)"
	case "stopped":
		return "When the host is started again (starting the second host or signing in afresh)"
	case "restarted":
		return "Then the draft read by a client signed in afresh (reading the draft after the restart)"
	default:
		return "the end of the probe (after every phase completed)"
	}
}

func (s *cicState) differentProcess() error {
	d := s.draft
	if !d.Stopped || len(d.PIDs) != 2 {
		return fmt.Errorf("the host was stopped %v and started %d times (%v), want stopped and started twice", d.Stopped, len(d.PIDs), d.PIDs)
	}
	if d.PIDs[0] <= 0 || d.PIDs[0] == d.PIDs[1] {
		return fmt.Errorf("host pids %v: the restart is not a new process", d.PIDs)
	}
	return nil
}

func (s *cicState) sameText() error {
	d := s.draft
	want := s.prefix + "[" + s.attachment + "](dsh-attachment:" + d.Ref + ")"
	if d.Saved != want {
		return fmt.Errorf("the probe saved %q, want %q", d.Saved, want)
	}
	if d.Before.Text != want {
		return fmt.Errorf("before the restart the draft reads %q, want %q", d.Before.Text, want)
	}
	if d.After.Text != d.Before.Text {
		return fmt.Errorf("after the restart the draft reads %q, before it read %q", d.After.Text, d.Before.Text)
	}
	return nil
}

func (s *cicState) sameAttachment() error {
	d := s.draft
	if d.Ref == "" {
		return errors.New("the upload returned no attachment id")
	}
	want := []string{d.Ref}
	if !slices.Equal(d.Before.Refs, want) {
		return fmt.Errorf("before the restart the draft lists %q, want %q", d.Before.Refs, want)
	}
	if !slices.Equal(d.After.Refs, want) {
		return fmt.Errorf("after the restart the draft lists %q, want %q", d.After.Refs, want)
	}
	return nil
}

func (s *cicState) sameRequestID() error {
	d := s.draft
	if d.Before.RequestID == "" || d.After.RequestID != d.Before.RequestID {
		return fmt.Errorf("request id %q before, %q after the restart", d.Before.RequestID, d.After.RequestID)
	}
	return nil
}

// --- Chips typed in the Lexical island ----------------------------------------------

func (s *cicState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the chip scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *cicState) lexicalPage(offered string) error {
	// The probe's page (composerPageWith with Lexical) answers the mention
	// menu with exactly this file.
	if offered != "@src/main.go" {
		return fmt.Errorf("the composer page offers @src/main.go, not %s", offered)
	}
	s.offered = offered
	return nil
}

// typeAndPick runs the whole browser probe (open, type, pick, undo) in one
// session. A failure before the pick completed fails this step, naming the
// phase; a failure after it is kept for undo, so each step reports its own.
func (s *cicState) typeAndPick(typed string) error {
	if !strings.HasSuffix(typed, "@") {
		return fmt.Errorf("%q does not end in the mention trigger", typed)
	}
	if s.offered == "" {
		return errors.New("no composer page declared")
	}
	s.typed = typed
	err := cicProbe(cicChipsSource, cicChipsDir, cicChipsFile, cicChipsName,
		[]string{"CIC_TYPED=" + s.typed, "CIC_OFFERED=" + s.offered, browser.EnvBrowser + "=" + s.info.Path}, &s.chips)
	if err == nil {
		return nil
	}
	err = fmt.Errorf("the probe stopped after %v, failing at %s: %w", s.chips.Reached, cicChipsPhase(s.chips.Reached), err)
	if slices.Contains(s.chips.Reached, "picked") {
		s.chipsErr = err
		return nil
	}
	return err
}

// undo checks the probe's undo phase, which typeAndPick already ran in the
// same browser session.
func (s *cicState) undo() error {
	if s.chipsErr != nil {
		return s.chipsErr
	}
	if !slices.Contains(s.chips.Reached, "undone") {
		return fmt.Errorf("the probe stopped after %v, failing at %s", s.chips.Reached, cicChipsPhase(s.chips.Reached))
	}
	return nil
}

// cicChipsPhase names the scenario step the chips probe was carrying out when
// it stopped, from the last phase it reported.
func cicChipsPhase(reached []string) string {
	last := ""
	if len(reached) > 0 {
		last = reached[len(reached)-1]
	}
	switch last {
	case "":
		return "Given the composer page ... is open (starting the page or the browser)"
	case "browser":
		return "Given the composer page ... is open (loading the page and the Lexical island)"
	case "ready":
		return "When the user types ... (typing or waiting for the menu to offer the file)"
	case "menu":
		return "When the user ... picks the highlighted file with Enter (pressing Enter or settling the pick)"
	case "picked":
		return "When ... then presses undo (pressing undo or settling the undone text)"
	default:
		return "the end of the probe (after every phase completed)"
	}
}

func (s *cicState) oneChip(chip string) error {
	p := s.chips.Picked
	if !slices.Equal(p.Chips, []string{chip}) || !slices.Equal(p.ChipText, []string{chip}) {
		return fmt.Errorf("after the pick the chips are %q reading %q, want one %q", p.Chips, p.ChipText, chip)
	}
	if !p.MenuHidden {
		return errors.New("after the pick the menu is still open")
	}
	return nil
}

func (s *cicState) pickedText(want string) error {
	p := s.chips.Picked
	if p.Value != want || p.Stored != want {
		return fmt.Errorf("after the pick the message reads %q and the draft %q, want %q", p.Value, p.Stored, want)
	}
	return nil
}

func (s *cicState) nothingSent() error {
	if s.chips.Sent != 0 {
		return fmt.Errorf("picking the file sent %d messages", s.chips.Sent)
	}
	return nil
}

func (s *cicState) undoneText(want string) error {
	u := s.chips.Undone
	if len(u.Chips) != 0 {
		return fmt.Errorf("after undo the editor still holds the chips %q", u.Chips)
	}
	if u.Value != want {
		return fmt.Errorf("after undo the message reads %q, want %q", u.Value, want)
	}
	return nil
}

func (s *cicState) undoneStored(want string) error {
	if got := s.chips.Undone.Stored; got != want {
		return fmt.Errorf("after undo the saved draft reads %q, want %q", got, want)
	}
	return nil
}

func (s *cicState) noPageError() error {
	if !s.chips.Finished {
		return fmt.Errorf("the probe stopped after %v", s.chips.Reached)
	}
	if s.chips.PageErr != "" {
		return fmt.Errorf("the page raised: %s", s.chips.PageErr)
	}
	return nil
}

func InitializeScenario_browser_ui_at_parity_composer_island_and_completion(ctx *godog.ScenarioContext) {
	s := &cicState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = cicState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.owner != nil {
			s.owner.Dispose()
		}
		return c, nil
	})

	ctx.Step(`^a fake completion catalogue registered in this order:$`, s.catalogue)
	ctx.Step(`^"([^"]*)" and "([^"]*)" are completed$`, s.completed)
	ctx.Step(`^the candidates for "([^"]*)" are, in order:$`, s.candidatesAre)
	ctx.Step(`^no group of either menu is marked failed$`, s.noFailedGroup)
	ctx.Step(`^completing both again gives the same candidates in the same order$`, s.stableOrder)

	ctx.Step(`^the built dsh runs "dsh web" on a fresh temporary home and the owner is signed in$`, s.dshWeb)
	ctx.Step(`^a session whose saved draft reads "([^"]*)" followed by the chip of its one attachment "([^"]*)"$`, s.savedDraft)
	ctx.Step(`^the host is stopped and started again on the same home$`, s.restart)
	ctx.Step(`^the second host is a different process than the first$`, s.differentProcess)
	ctx.Step(`^the draft read by a client signed in afresh has the same text as before the restart$`, s.sameText)
	ctx.Step(`^it lists the same single attachment id as the upload returned$`, s.sameAttachment)
	ctx.Step(`^its request id is unchanged$`, s.sameRequestID)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^the composer page with the vendored Lexical island is open and offers the file "([^"]*)" for "@"$`, s.lexicalPage)
	ctx.Step(`^the user types "([^"]*)" and picks the highlighted file with Enter$`, s.typeAndPick)
	ctx.Step(`^then presses undo$`, s.undo)
	ctx.Step(`^after the pick the editor holds exactly one chip "([^"]*)" and the menu is closed$`, s.oneChip)
	ctx.Step(`^after the pick the message reads "([^"]*)" and the saved draft says the same$`, s.pickedText)
	ctx.Step(`^picking the file sent no message$`, s.nothingSent)
	ctx.Step(`^after undo the editor holds no chip and the message reads "([^"]*)"$`, s.undoneText)
	ctx.Step(`^after undo the saved draft reads "([^"]*)"$`, s.undoneStored)
	ctx.Step(`^the page raised no script error$`, s.noPageError)
}

func TestE2E_browser_ui_at_parity_composer_island_and_completion(t *testing.T) {
	cicOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_composer_island_and_completion,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_composer_island_and_completion.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the composer island and completion scenarios failed")
	}
}
