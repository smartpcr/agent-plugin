//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 9.5 (DH-S-47 47.16): the known-limits pages generated from the
// publication set, their link check, the exit-table closure check and the Pages
// redeployment. Proofs, per the plan's [proof: ...] tags:
//   - link check: golden. The real `harness-trace limits`, built from
//     tools/harness-trace of this checkout, runs over the committed tree; its
//     listing must equal set.golden, the pages it regenerates in a scratch copy
//     must equal the committed pages, and a scratch copy without the
//     UP-DEBT-found.Q3.1 anchor must fail naming that id;
//   - closure check: golden over the committed evidence/DH-S-47.md, held to the
//     full M4-C-21 rule both by the tool and by this file's own reading of the
//     exit table; separately, tempfs copies of the table prove the checker:
//     completed with synthetic runs (passes) and with wrong evidence (fails
//     naming each row);
//   - pages live: service:website-host, the real GitHub Pages site at
//     DSH_PAGES_URL, else hugo.toml's baseURL, after a preflight HEAD, whose
//     commit.txt must name a commit carrying this checkout's known-limits pages,
//     equal to the commit the "Pages live (Stage 9.5)" row of evidence/DH-S-47.md
//     records (DSH_E2E_PAGES_COMMIT overrides it, as in Stage 9.4) and differ
//     from the first deployment's in evidence/DH-S-46.md; the operator guide of
//     the first deployment must still answer 200.
//     The artifact docs.yml deploys, built with the tools/hugo pin and served on
//     loopback, is checked too, but does not stand in for the live site.
//
// Venues (e2e-scenarios.md, architecture.md TC-38): every row but "Pages live"
// is @venue:gate (Phase 14, nothing reaches GitHub Releases or Pages); "Pages
// live" is @venue:guarded (Phase 15). Rows are picked as in Stage 9.4 by
// cgwTags: DSH_E2E_VENUES ("gate", "guarded" or "gate,guarded"), else gate plus
// guarded when DSH_PAGES_URL is set, else gate only. A selected guarded row is
// required and never skipped: a site that does not answer the preflight HEAD
// with 200 fails it.

const (
	kppTotal          = 179
	kppGroupCount     = 16
	kppEvidenceRel    = "docs/stories/harness-DSH-M4/evidence/DH-S-47.md"
	kppLimitsRel      = "docs/harness/limits"
	kppIndexPage      = "_index.md"
	kppPending        = "pending (release candidate, M4-C-21)"
	kppMacNotRun      = "not run (macos-return-stage)"
	kppPageText       = "page text only"
	kppEndMark        = "<!-- End of the generated part."
	kppLinuxRun       = "e2e-kpp-linux"
	kppWinRun         = "e2e-kpp-win"
	kppPagesURLEnv    = "DSH_PAGES_URL"
	kppPagesCommitEnv = cgwPagesSHAEnv // DSH_E2E_PAGES_COMMIT, the Stage 9.4 name
	kppLinkOK         = "link check: "

	kppFirstEvidenceRel = "docs/stories/harness-DSH-M4/evidence/DH-S-46.md"
	kppFirstDeployRow   = "Pages deployment (D-4, M4-DOD-4)" // DH-S-46 deliverables table
	kppFirstDeployCol   = 3                                  // its Commit cell
	kppPagesLiveRow     = "Pages live (Stage 9.5)"           // DH-S-47 Scenarios table
	kppPagesLiveCol     = 6                                  // its Commit cell
	kppGuidePath        = "operator/guide/"                  // the first deployment's operator guide
)

// kppGroups are the groups of the publication set in impl.md order, with the
// title the index links and the page that holds their rows.
var kppGroups = []struct{ Step, Title, Page string }{
	{"47.1", "Tools", "tools.md"},
	{"47.2", "Model providers", "llm.md"},
	{"47.3", "Session store", "session-store.md"},
	{"47.4", "Session views", "session-views.md"},
	{"47.5", "Filesystem", "filesystem.md"},
	{"47.6", "Execution", "execution.md"},
	{"47.7", "Sandbox and SSH", "sandbox-ssh.md"},
	{"47.8", "Script calling and workflows", "ptc-workflow.md"},
	{"47.9", "Subagents and teams", "subagent-team.md"},
	{"47.10", "Jobs, schedules, goals and plan mode", "jobs-schedule-goal-plan.md"},
	{"47.11", "Context, compaction and skills", "context-compaction-skill.md"},
	{"47.12", "MCP, language servers, web and connectors", "mcp-lsp-web-connector.md"},
	{"47.13", "Documents", "document-browser-computer.md"},
	{"47.14", "Interactions and credentials", "interaction-credentials.md"},
	{"47.15", "Host and telemetry", "host-telemetry.md"},
	{"D-7", "Vendor contract gaps (D-7)", "vendor-contract-gaps.md"},
}

// kppRoot is the repository root, five levels above this package.
func kppRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func kppReadFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func kppRead(rel string) (string, error) {
	root, err := kppRoot()
	if err != nil {
		return "", err
	}
	s, err := kppReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("the committed %s: %w", rel, err)
	}
	if s == "" {
		return "", fmt.Errorf("the committed %s is empty", rel)
	}
	return s, nil
}

// kppGoEnv is the parent environment with the workspace off and GOFLAGS empty:
// tools/harness-trace and tools/hugo are not part of the root go.work.
func kppGoEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

// Suite-wide builds: the harness-trace binary, the site, and the index of the
// repository's Go tests. kppOuterT removes the build directories at the end
// and resets the trace and site caches so a repeated run rebuilds them.
var (
	kppOuterT    *testing.T
	kppTraceOnce sync.Once
	kppTraceBin  string
	kppTraceErr  error
	kppSiteOnce  sync.Once
	kppSiteDir   string
	kppSiteErr   error
	kppTestsOnce sync.Once
	kppTests     map[string][]string
	kppTestsErr  error
)

func kppTempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err == nil && kppOuterT != nil {
		kppOuterT.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	return dir, err
}

func kppBuildTrace() (string, error) {
	kppTraceOnce.Do(func() {
		root, err := kppRoot()
		if err != nil {
			kppTraceErr = err
			return
		}
		dir, err := kppTempDir("dsh-kpp-bin-*")
		if err != nil {
			kppTraceErr = err
			return
		}
		bin := filepath.Join(dir, "harness-trace")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		cmd := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
		cmd.Dir, cmd.Env = filepath.Join(root, "tools", "harness-trace"), kppGoEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			kppTraceErr = fmt.Errorf("go build tools/harness-trace: %v\n%s", err, out)
			return
		}
		kppTraceBin = bin
	})
	return kppTraceBin, kppTraceErr
}

// kppBuildSite builds website/ with the Hugo tools/hugo pins, warnings as errors,
// as the docs workflow's "Build the site" step does.
func kppBuildSite() (string, error) {
	kppSiteOnce.Do(func() {
		root, err := kppRoot()
		if err != nil {
			kppSiteErr = err
			return
		}
		dir, err := kppTempDir("dsh-kpp-site-*")
		if err != nil {
			kppSiteErr = err
			return
		}
		cmd := exec.Command("go", "tool", "hugo", "--source", filepath.Join(root, "website"),
			"--panicOnWarning", "--quiet", "--destination", dir)
		cmd.Dir, cmd.Env = filepath.Join(root, "tools", "hugo"), kppGoEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			kppSiteErr = fmt.Errorf("hugo build of website/: %v\n%s", err, out)
			return
		}
		kppSiteDir = dir
	})
	return kppSiteDir, kppSiteErr
}

var kppTestFunc = regexp.MustCompile(`(?m)^func (Test\w+)\(`)

// kppTestIndex maps every Go test function under src/ and tools/ to the files
// (repository-relative) that declare it.
func kppTestIndex() (map[string][]string, error) {
	kppTestsOnce.Do(func() {
		root, err := kppRoot()
		if err != nil {
			kppTestsErr = err
			return
		}
		idx := map[string][]string{}
		for _, top := range []string{"src", "tools"} {
			err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
				switch {
				case err != nil:
					return err
				case d.IsDir() && (d.Name() == "node_modules" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")):
					return filepath.SkipDir
				case d.IsDir() || !strings.HasSuffix(p, "_test.go"):
					return nil
				}
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				rel, _ := filepath.Rel(root, p)
				for _, m := range kppTestFunc.FindAllStringSubmatch(string(b), -1) {
					idx[m[1]] = append(idx[m[1]], filepath.ToSlash(rel))
				}
				return nil
			})
			if err != nil {
				kppTestsErr = err
				return
			}
		}
		kppTests = idx
	})
	return kppTests, kppTestsErr
}

// kppRun is one run of harness-trace: its exit code and streams.
type kppRun struct {
	code           int
	stdout, stderr string
}

func kppTrace(repo string, args ...string) (kppRun, error) {
	bin, err := kppBuildTrace()
	if err != nil {
		return kppRun{}, err
	}
	argv := append([]string{"limits", "-repo", repo}, args...)
	cmd := exec.Command(bin, argv...)
	cmd.Dir = repo
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	r := kppRun{stdout: strings.ReplaceAll(out.String(), "\r\n", "\n"), stderr: strings.ReplaceAll(errb.String(), "\r\n", "\n")}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		return r, fmt.Errorf("harness-trace %s: %w", strings.Join(argv, " "), err)
	}
	if strings.Contains(r.stderr, "error:") && r.code != 0 && !strings.Contains(r.stderr, " problems:") {
		return r, fmt.Errorf("harness-trace %s failed outright (exit %d):\n%s", strings.Join(argv, " "), r.code, r.stderr)
	}
	return r, nil
}

// problems is the list `limits` writes to stderr after "N problems:".
func (r kppRun) problems() []string {
	var out []string
	in := false
	for _, l := range strings.Split(r.stderr, "\n") {
		if strings.HasSuffix(l, " problems:") {
			in = true
			continue
		}
		if p, ok := strings.CutPrefix(l, "  - "); in && ok {
			out = append(out, p)
		}
	}
	return out
}

// kppIsLinkProblem tells the link check's problems from the closure check's.
func kppIsLinkProblem(p string) bool {
	return strings.Contains(p, " resolves to no anchor on ") ||
		strings.Contains(p, "the index does not link ") ||
		strings.HasPrefix(p, "the record states a publication total") ||
		strings.Contains(p, `states no "Publication total`) ||
		(strings.Contains(p, "docs/harness/limits/") &&
			(strings.HasSuffix(p, " is missing") || strings.Contains(p, "is not the page of the set") || strings.Contains(p, "is not the index of the set")))
}

func (r kppRun) linkProblems() []string {
	var out []string
	for _, p := range r.problems() {
		if kppIsLinkProblem(p) {
			out = append(out, p)
		}
	}
	return out
}

func (r kppRun) dump() string {
	const max = 4000
	s := r.stderr
	if len(s) > max {
		s = s[:max] + "\n..."
	}
	return fmt.Sprintf("exit %d, stderr:\n%s", r.code, s)
}

// kppMember is one line of the set listing.
type kppMember struct{ Group, ID, Class, Platform string }

func kppParseListing(s string) ([]kppMember, error) {
	var out []kppMember
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("listing line %q has %d fields, want 5", l, len(f))
		}
		out = append(out, kppMember{f[0], f[1], f[2], f[3]})
	}
	return out, nil
}

func kppGroupPage(step string) string {
	for _, g := range kppGroups {
		if g.Step == step {
			return g.Page
		}
	}
	return ""
}

// kppSection is the lines of md under heading, up to the next "## " heading.
func kppSection(md, heading string) (start int, lines []string) {
	all := strings.Split(md, "\n")
	for i, l := range all {
		if strings.TrimSpace(l) != heading {
			continue
		}
		for _, m := range all[i+1:] {
			if strings.HasPrefix(m, "## ") {
				break
			}
			lines = append(lines, m)
		}
		return i + 1, lines
	}
	return -1, nil
}

// kppCells splits a Markdown table line into trimmed cells; nil for a non-row
// or the separator.
func kppCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| ---") {
		return nil
	}
	parts := strings.Split(strings.Trim(line, "|"), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// kppExitRow is one row of the exit table: Unit | Step | Platform | Page |
// Surface | Test | Observation.
type kppExitRow struct {
	Unit, Step, Platform, Page, Surface, Test, Observation string
}

var kppTicked = regexp.MustCompile("`([^`]+)`")

func (r kppExitRow) runs() []string {
	var out []string
	for _, m := range kppTicked.FindAllStringSubmatch(r.Observation, -1) {
		out = append(out, m[1])
	}
	return out
}

func kppParseExit(md string) ([]kppExitRow, error) {
	start, lines := kppSection(md, "## Exit table")
	if start < 0 {
		return nil, errors.New("the record has no \"## Exit table\" section")
	}
	var out []kppExitRow
	for _, l := range lines {
		c := kppCells(l)
		if c == nil || c[0] == "Unit" {
			continue
		}
		if len(c) != 7 {
			return nil, fmt.Errorf("exit-table row %q has %d cells, want 7", l, len(c))
		}
		out = append(out, kppExitRow{strings.Trim(c[0], "` "), c[1], strings.Trim(c[2], "` "), c[3], c[4], c[5], c[6]})
	}
	return out, nil
}

// kppParseObs maps each run id of the record's Observations table to its platform.
func kppParseObs(md string) (map[string]string, error) {
	start, lines := kppSection(md, "## Observations")
	if start < 0 {
		return nil, errors.New("the record has no \"## Observations\" section")
	}
	out := map[string]string{}
	for _, l := range lines {
		c := kppCells(l)
		if len(c) != 4 || c[0] == "Run id" {
			continue
		}
		out[strings.Trim(c[0], "` ")] = c[1]
	}
	if len(out) == 0 {
		return nil, errors.New("the record's Observations table names no run")
	}
	return out, nil
}

// kppLanes is the platforms a row must be observed on (M4-C-21, D-2): macOS is
// not run at M4, so a macos row needs none and a macos+windows row its Windows half.
func kppLanes(platform string) []string {
	switch platform {
	case "windows", "macos+windows":
		return []string{"windows"}
	case "linux+windows":
		return []string{"linux", "windows"}
	case "macos":
		return nil
	default: // any, linux
		return []string{"linux"}
	}
}

// kppState is one scenario's state.
type kppState struct {
	root     string
	evidence string // the committed record, LF line endings
	listing  []kppMember

	alone, withRecord, regen, check kppRun

	exit []kppExitRow
	obs  map[string]string

	scratch    string
	scratchEv  string // scratch record path
	scratchMD  string // scratch record text being edited
	scratchErr error

	server   *httptest.Server
	client   *http.Client
	siteURL  *url.URL
	indexURL *url.URL
	status   int
	index    []byte
	deployed string // the commit the site's commit.txt names
}

func (s *kppState) close() {
	if s.server != nil {
		s.server.Close()
	}
	if s.scratch != "" {
		_ = os.RemoveAll(s.scratch)
	}
}

func (s *kppState) ensureRoot() error {
	if s.root != "" {
		return nil
	}
	root, err := kppRoot()
	s.root = root
	return err
}

func (s *kppState) loadEvidence() error {
	if s.evidence != "" {
		return nil
	}
	var err error
	s.evidence, err = kppRead(kppEvidenceRel)
	return err
}

func (s *kppState) loadListing(stdout string) error {
	l, err := kppParseListing(stdout)
	if err != nil {
		return err
	}
	s.listing = l
	return nil
}

func (s *kppState) member(id string) (kppMember, bool) {
	for _, m := range s.listing {
		if m.ID == id {
			return m, true
		}
	}
	return kppMember{}, false
}

// ---- Scenario: Every publication row has a page ----

func (s *kppState) committedInputs(limitsDir, record string) error {
	if limitsDir != kppLimitsRel || record != kppEvidenceRel {
		return fmt.Errorf("the scenario names %q and %q; this suite checks %q and %q", limitsDir, record, kppLimitsRel, kppEvidenceRel)
	}
	if err := s.ensureRoot(); err != nil {
		return err
	}
	if _, err := kppRead("docs/harness/trace/ledger.jsonl"); err != nil {
		return err
	}
	if _, err := kppRead("docs/harness/debt/carried-core.md"); err != nil {
		return err
	}
	for _, p := range append([]string{kppIndexPage}, kppPageNames()...) {
		if _, err := kppRead(kppLimitsRel + "/" + p); err != nil {
			return err
		}
	}
	return s.loadEvidence()
}

func kppPageNames() []string {
	var out []string
	for _, g := range kppGroups {
		out = append(out, g.Page)
	}
	return out
}

var kppRecordedTotal = regexp.MustCompile(`\*\*Publication total: [^=\n]*= (\d+)\.\*\*`)

func (s *kppState) recordedTotal(n int) error {
	ms := kppRecordedTotal.FindAllStringSubmatch(s.evidence, -1)
	if len(ms) != 1 {
		return fmt.Errorf("the record states %d publication totals, want exactly 1", len(ms))
	}
	got, _ := strconv.Atoi(ms[0][1])
	if got != n || n != kppTotal {
		return fmt.Errorf("the record states the publication total %d; the scenario expects %d (operator decision s47-publication-total: %d)", got, n, kppTotal)
	}
	return nil
}

func (s *kppState) runLinkCheckCommitted() error {
	var err error
	if s.alone, err = kppTrace(s.root, "-check"); err != nil {
		return err
	}
	if s.withRecord, err = kppTrace(s.root, "-check", "-evidence", filepath.Join(s.root, filepath.FromSlash(kppEvidenceRel))); err != nil {
		return err
	}
	return s.loadListing(s.alone.stdout)
}

func (s *kppState) aloneExits0(report string) error {
	if s.alone.code != 0 || len(s.alone.problems()) > 0 {
		return fmt.Errorf("the link check alone failed: %s", s.alone.dump())
	}
	if !strings.Contains(s.alone.stderr, kppLinkOK+report+"\n") {
		return fmt.Errorf("the link check alone does not report %q: %s", report, s.alone.dump())
	}
	if !strings.HasSuffix(strings.TrimRight(s.alone.stderr, "\n"), "\nok") {
		return fmt.Errorf("the link check alone does not end with ok: %s", s.alone.dump())
	}
	return nil
}

func (s *kppState) withRecordHoldsTotal(n int) error {
	if lp := s.withRecord.linkProblems(); len(lp) > 0 {
		return fmt.Errorf("with the record the link check names %d problems:\n  %s", len(lp), strings.Join(lp, "\n  "))
	}
	want := fmt.Sprintf("%s%d of %d ids resolve to a page anchor\n", kppLinkOK, n, n)
	if !strings.Contains(s.withRecord.stderr, want) {
		return fmt.Errorf("with the record the link check does not report %q: %s", strings.TrimSpace(want), s.withRecord.dump())
	}
	if !strings.Contains(s.withRecord.stderr, fmt.Sprintf("publication set: %d ids\n", n)) {
		return fmt.Errorf("the set does not hold %d ids: %s", n, s.withRecord.dump())
	}
	return nil
}

func (s *kppState) listingEqualsGolden(rel string) error {
	want, err := kppRead(rel)
	if err != nil {
		return err
	}
	if s.alone.stdout != want {
		return fmt.Errorf("the set listing (%d lines) differs from %s (%d lines)", strings.Count(s.alone.stdout, "\n"), rel, strings.Count(want, "\n"))
	}
	return nil
}

func kppAnchor(id string) string { return `<a id="` + id + `"></a>` }

func (s *kppState) everyIDOneAnchor(n int) error {
	if len(s.listing) != n {
		return fmt.Errorf("the listing holds %d ids, want %d", len(s.listing), n)
	}
	pages := map[string]string{}
	for _, p := range kppPageNames() {
		text, err := kppRead(kppLimitsRel + "/" + p)
		if err != nil {
			return err
		}
		pages[p] = text
	}
	seen := map[string]bool{}
	var problems []string
	for _, m := range s.listing {
		if seen[m.ID] {
			problems = append(problems, m.ID+" is listed twice")
		}
		seen[m.ID] = true
		own := kppGroupPage(m.Group)
		if own == "" {
			problems = append(problems, fmt.Sprintf("%s: group %q is not a group of the set", m.ID, m.Group))
			continue
		}
		for p, text := range pages {
			c := strings.Count(text, kppAnchor(m.ID))
			switch {
			case p == own && c != 1:
				problems = append(problems, fmt.Sprintf("%s has %d anchors on its page %s, want 1", m.ID, c, p))
			case p != own && c != 0:
				problems = append(problems, fmt.Sprintf("%s also has an anchor on %s", m.ID, p))
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

var kppIndexRow = regexp.MustCompile(`^\| (\S+) \| \[([^\]]+)\]\(([^)]+)\) \| (\d+) \| (\d+) \| (\d+) \|$`)

func (s *kppState) indexListsGroups(groups, total int) error {
	if groups != kppGroupCount || len(kppGroups) != groups {
		return fmt.Errorf("the scenario expects %d groups; the set has %d", groups, len(kppGroups))
	}
	index, err := kppRead(kppLimitsRel + "/" + kppIndexPage)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, m := range s.listing {
		counts[m.Group]++
	}
	rows := map[string][]string{}
	var order []string
	for _, l := range strings.Split(index, "\n") {
		if m := kppIndexRow.FindStringSubmatch(l); m != nil {
			rows[m[1]] = m
			order = append(order, m[1])
		}
	}
	var want []string
	sum := 0
	for _, g := range kppGroups {
		want = append(want, g.Step)
		r, ok := rows[g.Step]
		switch {
		case !ok:
			return fmt.Errorf("the index has no row for %s %s", g.Step, g.Title)
		case r[2] != g.Title || r[3] != g.Page:
			return fmt.Errorf("the index row of %s links [%s](%s), want [%s](%s)", g.Step, r[2], r[3], g.Title, g.Page)
		case r[4] != strconv.Itoa(counts[g.Step]):
			return fmt.Errorf("the index row of %s counts %s rows; the set lists %d", g.Step, r[4], counts[g.Step])
		}
		sum += counts[g.Step]
	}
	if !slices.Equal(order, want) {
		return fmt.Errorf("the index lists the groups %v, want %v", order, want)
	}
	if sum != total || !strings.Contains(index, fmt.Sprintf("| | **Total** | **%d** |", total)) {
		return fmt.Errorf("the index total is not %d (the groups sum to %d)", total, sum)
	}
	return nil
}

// makeScratch copies the inputs of `harness-trace limits` into a scratch
// repository: every Markdown file of docs/harness, the merged ledger, the
// evidence record at its own path, and the real test files that declare each
// test the record's exit table names, so the closure check reads the same
// repository facts it reads in the checkout.
func (s *kppState) makeScratch() error {
	if s.scratch != "" {
		return s.scratchErr
	}
	if err := s.ensureRoot(); err != nil {
		return err
	}
	if err := s.loadEvidence(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "dsh-kpp-repo-*")
	if err != nil {
		return err
	}
	s.scratch = dir
	copyRel := func(rel string) error {
		b, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	}
	docs := filepath.Join(s.root, "docs", "harness")
	err = filepath.WalkDir(docs, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasSuffix(p, ".md") || d.Name() == "ledger.jsonl" {
			rel, _ := filepath.Rel(s.root, p)
			return copyRel(filepath.ToSlash(rel))
		}
		return nil
	})
	if err == nil {
		err = copyRel(kppEvidenceRel)
	}
	if err == nil {
		err = s.copyAssertingTests(copyRel)
	}
	if err != nil {
		s.scratchErr = fmt.Errorf("scratch repository: %w", err)
		return s.scratchErr
	}
	s.scratchEv = filepath.Join(dir, filepath.FromSlash(kppEvidenceRel))
	s.scratchMD = s.evidence
	return nil
}

func (s *kppState) copyAssertingTests(copyRel func(string) error) error {
	rows, err := kppParseExit(s.evidence)
	if err != nil {
		return err
	}
	idx, err := kppTestIndex()
	if err != nil {
		return err
	}
	done := map[string]bool{}
	for _, r := range rows {
		for _, m := range kppTicked.FindAllStringSubmatch(r.Test, -1) {
			for _, f := range idx[m[1]] {
				if !done[f] {
					done[f] = true
					if err := copyRel(f); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (s *kppState) scratchPage(name string) string {
	return filepath.Join(s.scratch, filepath.FromSlash(kppLimitsRel), name)
}

func (s *kppState) regenerateInScratch() error {
	if err := s.makeScratch(); err != nil {
		return err
	}
	for _, p := range kppPageNames() {
		text, err := kppReadFile(s.scratchPage(p))
		if err != nil {
			return err
		}
		// Keep only the end-mark line and the hand-written text below it, which
		// the generator must carry over; the generated part must be written anew.
		i := strings.Index(text, kppEndMark)
		if i < 0 {
			return fmt.Errorf("the committed %s has no end mark %q", p, kppEndMark)
		}
		if err := os.WriteFile(s.scratchPage(p), []byte(text[i:]), 0o644); err != nil {
			return err
		}
	}
	if err := os.Remove(s.scratchPage(kppIndexPage)); err != nil {
		return err
	}
	var err error
	s.regen, err = kppTrace(s.scratch)
	return err
}

func (s *kppState) regenEqualsCommitted(n int) error {
	if s.regen.code != 0 {
		return fmt.Errorf("the regeneration failed: %s", s.regen.dump())
	}
	if n != kppGroupCount {
		return fmt.Errorf("the scenario expects %d pages; the set has %d groups", n, kppGroupCount)
	}
	var diff []string
	for _, p := range append(kppPageNames(), kppIndexPage) {
		want, err := kppRead(kppLimitsRel + "/" + p)
		if err != nil {
			return err
		}
		got, err := kppReadFile(s.scratchPage(p))
		if err != nil {
			return fmt.Errorf("the regeneration wrote no %s: %w", p, err)
		}
		if got != want {
			diff = append(diff, fmt.Sprintf("%s (%d bytes, committed %d)", p, len(got), len(want)))
		}
	}
	if len(diff) > 0 {
		return fmt.Errorf("regenerated pages differ from the committed files: %s", strings.Join(diff, ", "))
	}
	return nil
}

func (s *kppState) removeAnchorAndCheck(id, page string) error {
	if err := s.makeScratch(); err != nil {
		return err
	}
	text, err := kppReadFile(s.scratchPage(page))
	if err != nil {
		return err
	}
	if c := strings.Count(text, kppAnchor(id)); c != 1 {
		return fmt.Errorf("the scratch %s holds %d anchors for %s, want 1 before removal", page, c, id)
	}
	if err := os.WriteFile(s.scratchPage(page), []byte(strings.Replace(text, kppAnchor(id), "", 1)), 0o644); err != nil {
		return err
	}
	s.check, err = kppTrace(s.scratch, "-check", "-evidence", s.scratchEv)
	return err
}

func (s *kppState) linkCheckFails() error {
	if s.check.code == 0 || len(s.check.linkProblems()) == 0 {
		return fmt.Errorf("the link check did not fail on a link problem: %s", s.check.dump())
	}
	return nil
}

func (s *kppState) itNames(p string) error {
	if slices.Contains(s.check.problems(), p) {
		return nil
	}
	return fmt.Errorf("no problem reads %q; problems:\n  %s", p, strings.Join(s.check.linkProblems(), "\n  "))
}

func (s *kppState) noOtherUnresolved() error {
	var un []string
	for _, p := range s.check.problems() {
		if strings.Contains(p, " resolves to no anchor on ") {
			un = append(un, p)
		}
	}
	if len(un) != 1 {
		return fmt.Errorf("%d ids are named unresolved, want 1:\n  %s", len(un), strings.Join(un, "\n  "))
	}
	return nil
}

func (s *kppState) doesNotReport(text string) error {
	if strings.Contains(s.check.stderr, text) {
		return fmt.Errorf("the failing link check still reports %q", text)
	}
	return nil
}

// ---- Scenario: Every row was observed on its platform ----

func (s *kppState) committedExitTable(record string) error {
	if record != kppEvidenceRel {
		return fmt.Errorf("the scenario names %q; this suite checks %q", record, kppEvidenceRel)
	}
	if err := s.ensureRoot(); err != nil {
		return err
	}
	if err := s.loadEvidence(); err != nil {
		return err
	}
	var err error
	if s.exit, err = kppParseExit(s.evidence); err != nil {
		return err
	}
	s.obs, err = kppParseObs(s.evidence)
	return err
}

func (s *kppState) closureCommitted() error {
	var err error
	if s.check, err = kppTrace(s.root, "-check", "-evidence", filepath.Join(s.root, filepath.FromSlash(kppEvidenceRel))); err != nil {
		return err
	}
	return s.loadListing(s.check.stdout)
}

func (s *kppState) exitHoldsEveryID(n int) error {
	if len(s.listing) != n {
		return fmt.Errorf("the set listing holds %d ids, want %d", len(s.listing), n)
	}
	seen := map[string]int{}
	var problems []string
	for _, r := range s.exit {
		seen[r.Unit]++
		m, ok := s.member(r.Unit)
		switch {
		case !ok:
			problems = append(problems, r.Unit+" is in the exit table but not in the set")
		case r.Step != m.Group:
			problems = append(problems, fmt.Sprintf("%s: step %q, the set says %q", r.Unit, r.Step, m.Group))
		case r.Platform != m.Platform:
			problems = append(problems, fmt.Sprintf("%s: platform %q, the set says %q", r.Unit, r.Platform, m.Platform))
		}
	}
	for _, m := range s.listing {
		if seen[m.ID] != 1 {
			problems = append(problems, fmt.Sprintf("%s is in the exit table %d times, want once", m.ID, seen[m.ID]))
		}
	}
	if len(s.exit) != n {
		problems = append(problems, fmt.Sprintf("the exit table has %d rows, want %d", len(s.exit), n))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

var kppPageLink = regexp.MustCompile(`^\[[^\]]*\]\(([^)\s]+)\)$`)

func (s *kppState) pagesResolve() error {
	evDir := path.Dir(kppEvidenceRel)
	pages := map[string]string{}
	var problems []string
	for _, r := range s.exit {
		m := kppPageLink.FindStringSubmatch(r.Page)
		if m == nil {
			problems = append(problems, fmt.Sprintf("%s: page %q is not one Markdown link", r.Unit, r.Page))
			continue
		}
		u, err := url.Parse(m[1])
		if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(u.Path, "/") {
			problems = append(problems, fmt.Sprintf("%s: page link %q is not relative", r.Unit, m[1]))
			continue
		}
		want := kppLimitsRel + "/" + kppGroupPage(r.Step)
		if got := path.Join(evDir, u.Path); got != want {
			problems = append(problems, fmt.Sprintf("%s: page link resolves to %s, want %s", r.Unit, got, want))
			continue
		}
		if u.Fragment != "" && u.Fragment != r.Unit {
			problems = append(problems, fmt.Sprintf("%s: page link names anchor %q", r.Unit, u.Fragment))
		}
		text, ok := pages[want]
		if !ok {
			if text, err = kppRead(want); err != nil {
				return err
			}
			pages[want] = text
		}
		if c := strings.Count(text, kppAnchor(r.Unit)); c != 1 {
			problems = append(problems, fmt.Sprintf("%s: %s holds %d anchors for it, want 1", r.Unit, want, c))
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

// everyRowObserved holds each non-macos row of the committed exit table to
// M4-C-21: it cites a run of the record's observations on each platform it
// needs. Rows that cite no run are reported together, naming every one, so the
// failure states exactly which release-candidate observations are missing.
func (s *kppState) everyRowObserved(macLabel string) error {
	if macLabel != kppMacNotRun {
		return fmt.Errorf("the scenario names %q; DH-S-47 uses %q", macLabel, kppMacNotRun)
	}
	var problems, unobserved []string
	pending := 0
	for _, r := range s.exit {
		if r.Platform == "macos" {
			continue
		}
		ids := r.runs()
		if len(ids) == 0 {
			unobserved = append(unobserved, fmt.Sprintf("%s (%s): %s", r.Unit, r.Platform, r.Observation))
			if kppIsPending(r, kppPending) {
				pending++
			}
			continue
		}
		on := map[string]bool{}
		for _, id := range ids {
			p, ok := s.obs[id]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s cites run %s, which the observations do not record", r.Unit, id))
				continue
			}
			on[p] = true
		}
		for _, need := range kppLanes(r.Platform) {
			if !on[need] {
				problems = append(problems, fmt.Sprintf("%s (%s) cites no %s run: %s", r.Unit, r.Platform, need, r.Observation))
			}
		}
		if r.Platform == "macos+windows" && !strings.Contains(r.Observation, kppMacNotRun) {
			problems = append(problems, fmt.Sprintf("%s: the macOS half must read %q", r.Unit, kppMacNotRun))
		}
	}
	if len(unobserved) > 0 {
		problems = append(problems, fmt.Sprintf(
			"%d of %d rows cite no observation run of their platform (%d read %q: the release-candidate observations of the Stage 9.5 exit-table step are not recorded):\n  %s",
			len(unobserved), len(s.exit), pending, kppPending, strings.Join(unobserved, "\n  ")))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func (s *kppState) platformRowsRead(platform, text string) error {
	n := 0
	for _, r := range s.exit {
		if r.Platform != platform {
			continue
		}
		n++
		if r.Observation != text || len(r.runs()) > 0 {
			return fmt.Errorf("%s (%s) reads %q, want %q and no run", r.Unit, platform, r.Observation, text)
		}
	}
	if n == 0 {
		return fmt.Errorf("the exit table has no %s row", platform)
	}
	return nil
}

// kppIsPending reports whether a row awaits its release-candidate run: it reads
// the pending marker, or, on a macos+windows row, the marker for its Windows half
// and the macOS label for the other (the form DH-S-47's Platform column states).
func kppIsPending(r kppExitRow, pending string) bool {
	if r.Observation == pending {
		return true
	}
	return r.Platform == "macos+windows" && r.Observation == pending+" (Windows half); "+kppMacNotRun
}

func (s *kppState) surfacesNameExistingTests() error {
	idx, err := kppTestIndex()
	if err != nil {
		return err
	}
	var problems []string
	surfaced := 0
	for _, r := range s.exit {
		if r.Surface == kppPageText {
			continue
		}
		surfaced++
		if r.Surface == "" || r.Surface == "-" {
			problems = append(problems, r.Unit+": empty surface cell")
		}
		names := kppTicked.FindAllStringSubmatch(r.Test, -1)
		if len(names) == 0 {
			problems = append(problems, fmt.Sprintf("%s has a product surface but names no test (%q)", r.Unit, r.Test))
		}
		for _, m := range names {
			if len(idx[m[1]]) == 0 {
				problems = append(problems, fmt.Sprintf("%s names %s, which no _test.go under src/ or tools/ declares", r.Unit, m[1]))
			}
		}
	}
	if surfaced == 0 {
		problems = append(problems, "no row of the exit table has a product surface")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

// fillPending gives every pending row of the scratch record the run its
// platform needs, from two runs added to the scratch observations.
func (s *kppState) fillPending() error {
	if err := s.makeScratch(); err != nil {
		return err
	}
	lines := strings.Split(s.scratchMD, "\n")
	start, obs := kppSection(s.scratchMD, "## Observations")
	last := -1
	for i, l := range obs {
		if c := kppCells(l); len(c) == 4 && c[0] != "Run id" {
			last = start + i
		}
	}
	if last < 0 {
		return errors.New("the scratch record has no observation row")
	}
	added := []string{
		"| `" + kppLinuxRun + "` | linux | e2e stand-in for a release-candidate run | the row's limit as its page states it |",
		"| `" + kppWinRun + "` | windows | e2e stand-in for a release-candidate run | the row's limit as its page states it |",
	}
	lines = slices.Insert(lines, last+1, added...)
	s.scratchMD = strings.Join(lines, "\n")
	rows, err := kppParseExit(s.scratchMD)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !kppIsPending(r, kppPending) {
			continue
		}
		cell := kppMacNotRun
		switch r.Platform {
		case "any", "linux":
			cell = "`" + kppLinuxRun + "`"
		case "windows":
			cell = "`" + kppWinRun + "`"
		case "linux+windows":
			cell = "`" + kppLinuxRun + "`, `" + kppWinRun + "`"
		case "macos+windows":
			cell = "`" + kppWinRun + "`, " + kppMacNotRun
		}
		if err := s.editRow(r.Unit, func(c []string) []string { c[6] = cell; return c }); err != nil {
			return err
		}
	}
	return s.writeScratch()
}

func (s *kppState) writeScratch() error {
	return os.WriteFile(s.scratchEv, []byte(s.scratchMD), 0o644)
}

// editRow rewrites (or, with a nil result, deletes) the exit-table line of unit
// in the scratch record.
func (s *kppState) editRow(unit string, f func([]string) []string) error {
	lines := strings.Split(s.scratchMD, "\n")
	start, section := kppSection(s.scratchMD, "## Exit table")
	for i, l := range section {
		c := kppCells(l)
		if len(c) != 7 || strings.Trim(c[0], "` ") != unit {
			continue
		}
		at := start + i
		if nc := f(c); nc == nil {
			lines = slices.Delete(lines, at, at+1)
		} else {
			lines[at] = "| " + strings.Join(nc, " | ") + " |"
		}
		s.scratchMD = strings.Join(lines, "\n")
		return nil
	}
	return fmt.Errorf("the scratch exit table has no row %s", unit)
}

func (s *kppState) closureOverCopy() error {
	if err := s.writeScratch(); err != nil {
		return err
	}
	var err error
	s.check, err = kppTrace(s.scratch, "-check", "-evidence", s.scratchEv)
	return err
}

func (s *kppState) closurePasses(n int) error {
	if s.check.code != 0 || len(s.check.problems()) > 0 {
		return fmt.Errorf("the closure check failed (exit %d) with %d problems: %s", s.check.code, len(s.check.problems()), s.check.dump())
	}
	if !strings.Contains(s.check.stderr, fmt.Sprintf("%s%d of %d ids resolve to a page anchor\n", kppLinkOK, n, n)) {
		return fmt.Errorf("the closure check does not resolve %d ids: %s", n, s.check.dump())
	}
	return nil
}

func (s *kppState) copyRowCites(platform, unit, cell string) error {
	if err := s.ensureListing(); err != nil {
		return err
	}
	if m, ok := s.member(unit); !ok || m.Platform != platform {
		return fmt.Errorf("%s is not a %s row of the set (%+v)", unit, platform, m)
	}
	return s.editRow(unit, func(c []string) []string { c[6] = cell; return c })
}

func (s *kppState) ensureListing() error {
	if len(s.listing) > 0 {
		return nil
	}
	return s.loadListing(s.check.stdout)
}

func (s *kppState) copyRowTests(unit, tests string) error {
	surfaced := true
	err := s.editRow(unit, func(c []string) []string {
		surfaced = c[4] != kppPageText
		c[5] = tests
		return c
	})
	if err == nil && !surfaced {
		return fmt.Errorf("%s has no product surface in the exit table", unit)
	}
	return err
}

func (s *kppState) copyRowDeleted(unit string) error {
	return s.editRow(unit, func([]string) []string { return nil })
}

func (s *kppState) closureFailsWith(n int) error {
	ps := s.check.problems()
	if s.check.code == 0 || len(ps) != n {
		return fmt.Errorf("the closure check names %d problems (exit %d), want %d:\n  %s", len(ps), s.check.code, n, strings.Join(ps, "\n  "))
	}
	return nil
}

func (s *kppState) problemReads(p string) error {
	if slices.Contains(s.check.problems(), p) {
		return nil
	}
	return fmt.Errorf("no problem reads %q:\n  %s", p, strings.Join(s.check.problems(), "\n  "))
}

func (s *kppState) problemStarts(p string) error {
	for _, q := range s.check.problems() {
		if strings.HasPrefix(q, p) {
			return nil
		}
	}
	return fmt.Errorf("no problem starts %q:\n  %s", p, strings.Join(s.check.problems(), "\n  "))
}

// ---- Scenarios: the known-limits index on a site ----

func kppSiteBase() (*url.URL, error) {
	toml, err := kppRead("website/hugo.toml")
	if err != nil {
		return nil, err
	}
	m := regexp.MustCompile(`(?m)^baseURL\s*=\s*"([^"]+)"`).FindStringSubmatch(toml)
	if m == nil {
		return nil, errors.New("website/hugo.toml has no baseURL")
	}
	u, err := url.Parse(m[1])
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u, nil
}

func (s *kppState) setIndexURL() error {
	var err error
	s.indexURL, err = s.siteURL.Parse("harness/limits/")
	return err
}

// artifactHost serves the Hugo build docs.yml deploys from an in-process host
// under the baseURL path. It proves the artifact, not the live deployment.
func (s *kppState) artifactHost() error {
	wf, err := kppRead(".github/workflows/docs.yml")
	if err != nil {
		return err
	}
	for _, want := range []string{"go -C tools/hugo tool hugo --source ../../website --panicOnWarning", "actions/deploy-pages@"} {
		if !strings.Contains(wf, want) {
			return fmt.Errorf("docs.yml no longer has %q", want)
		}
	}
	base, err := kppSiteBase()
	if err != nil {
		return err
	}
	site, err := kppBuildSite()
	if err != nil {
		return err
	}
	prefix := strings.TrimSuffix(base.Path, "/")
	mux := http.NewServeMux()
	mux.Handle(prefix+"/", http.StripPrefix(prefix, http.FileServer(http.Dir(site))))
	s.server = httptest.NewServer(mux)
	if s.siteURL, err = url.Parse(s.server.URL + prefix + "/"); err != nil {
		return err
	}
	s.client = &http.Client{Timeout: 30 * time.Second}
	return s.setIndexURL()
}

// pagesSite targets the real GitHub Pages site: DSH_PAGES_URL, else hugo.toml's
// baseURL. An override must keep baseURL's path, which the build bakes into
// every link.
func (s *kppState) pagesSite() error {
	base, err := kppSiteBase()
	if err != nil {
		return err
	}
	u := base
	if raw := strings.TrimSpace(os.Getenv(kppPagesURLEnv)); raw != "" {
		o, err := url.Parse(raw)
		if err != nil || !o.IsAbs() {
			return fmt.Errorf("%s=%q is not an absolute URL", kppPagesURLEnv, raw)
		}
		if !strings.HasSuffix(o.Path, "/") {
			o.Path += "/"
		}
		if o.Path != base.Path {
			return fmt.Errorf("%s=%q serves the site under %q, but website/hugo.toml bakes every link under %q", kppPagesURLEnv, raw, o.Path, base.Path)
		}
		u = o
	}
	s.siteURL = u
	s.client = &http.Client{Timeout: 30 * time.Second}
	return s.setIndexURL()
}

func (s *kppState) preflight() error {
	req, err := http.NewRequest(http.MethodHead, s.indexURL.String(), nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("website-host preflight HEAD %s: %w", s.indexURL, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("website-host preflight HEAD %s returned %d (GitHub Pages must serve the redeployed site; set %s for another provided site)", s.indexURL, resp.StatusCode, kppPagesURLEnv)
	}
	return nil
}

func (s *kppState) get(u *url.URL) (int, []byte, error) {
	resp, err := s.client.Get(u.String())
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

func (s *kppState) fetchIndex() error {
	status, body, err := s.get(s.indexURL)
	if err != nil {
		return fmt.Errorf("GET %s: %w", s.indexURL, err)
	}
	s.status, s.index = status, body
	return nil
}

func (s *kppState) returns200() error {
	if s.status != http.StatusOK {
		return fmt.Errorf("GET %s returned %d", s.indexURL, s.status)
	}
	return nil
}

var kppHTMLLink = regexp.MustCompile(`<a\s[^>]*href="([^"]*)"[^>]*>([^<]*)</a>`)

// groupLinks is, for each group title linked from body, the URL it links.
func (s *kppState) groupLinks(body []byte, base *url.URL) map[string]*url.URL {
	out := map[string]*url.URL{}
	for _, m := range kppHTMLLink.FindAllSubmatch(body, -1) {
		ref, err := url.Parse(html.UnescapeString(string(m[1])))
		if err != nil {
			continue
		}
		title := strings.TrimSpace(html.UnescapeString(string(m[2])))
		if _, ok := out[title]; !ok {
			out[title] = base.ResolveReference(ref)
		}
	}
	return out
}

func kppSlugPath(indexURL *url.URL, page string) string {
	return indexURL.Path + strings.TrimSuffix(page, ".md") + "/"
}

func (s *kppState) listsEveryGroup(d7 string) error {
	if kppGroups[len(kppGroups)-1].Title != d7 {
		return fmt.Errorf("the D-7 group is %q, the scenario names %q", kppGroups[len(kppGroups)-1].Title, d7)
	}
	links := s.groupLinks(s.index, s.indexURL)
	var missing []string
	for _, g := range kppGroups {
		u, ok := links[g.Title]
		if !ok {
			missing = append(missing, fmt.Sprintf("%s %q is not linked", g.Step, g.Title))
			continue
		}
		if u.Host != s.indexURL.Host || u.Path != kppSlugPath(s.indexURL, g.Page) {
			missing = append(missing, fmt.Sprintf("%s %q links %s, want %s", g.Step, g.Title, u, kppSlugPath(s.indexURL, g.Page)))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the known-limits index at %s:\n  %s", s.indexURL, strings.Join(missing, "\n  "))
	}
	return nil
}

func (s *kppState) groupPagesCarryAnchors() error {
	golden, err := kppRead("tools/harness-trace/testdata/limits/set.golden")
	if err != nil {
		return err
	}
	listing, err := kppParseListing(golden)
	if err != nil {
		return err
	}
	if len(listing) != kppTotal {
		return fmt.Errorf("set.golden lists %d ids, want %d", len(listing), kppTotal)
	}
	var problems []string
	resolved := 0
	for _, g := range kppGroups {
		u, err := s.indexURL.Parse(strings.TrimSuffix(g.Page, ".md") + "/")
		if err != nil {
			return err
		}
		status, body, err := s.get(u)
		if err != nil {
			return fmt.Errorf("GET %s: %w", u, err)
		}
		if status != http.StatusOK {
			problems = append(problems, fmt.Sprintf("GET %s returned %d", u, status))
			continue
		}
		for _, m := range listing {
			if m.Group != g.Step {
				continue
			}
			if c := bytes.Count(body, []byte(`id="`+html.EscapeString(m.ID)+`"`)); c != 1 {
				problems = append(problems, fmt.Sprintf("%s has %d anchors on %s, want 1", m.ID, c, u))
				continue
			}
			resolved++
		}
	}
	if resolved != kppTotal {
		problems = append(problems, fmt.Sprintf("%d of %d ids resolve to an anchor on the site", resolved, kppTotal))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func (s *kppState) homeLinksIndex() error {
	status, body, err := s.get(s.siteURL)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET %s returned %d", s.siteURL, status)
	}
	for _, u := range s.groupLinks(body, s.siteURL) {
		if u.Host == s.indexURL.Host && u.Path == s.indexURL.Path {
			return nil
		}
	}
	return fmt.Errorf("the home page %s does not link %s", s.siteURL, s.indexURL.Path)
}

var kppCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func kppGit(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// deployedCommit is the commit docs.yml wrote into the site's commit.txt.
func (s *kppState) deployedCommit() (string, error) {
	if s.deployed != "" {
		return s.deployed, nil
	}
	u, err := s.siteURL.Parse("commit.txt")
	if err != nil {
		return "", err
	}
	status, body, err := s.get(u)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", u, err)
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("GET %s returned %d (docs.yml records the deployed commit there)", u, status)
	}
	sha := strings.TrimSpace(string(body))
	if !kppCommitSHA.MatchString(sha) {
		return "", fmt.Errorf("%s holds %q, not a commit id", u, sha)
	}
	s.deployed = sha
	return sha, nil
}

// deployedCommitCarriesPages proves the site is a redeployment of these pages,
// not an earlier one: docs.yml writes the commit it built into commit.txt, and
// that commit's docs/harness/limits must equal this checkout's. A commit absent
// from the clone is fetched from origin.
func (s *kppState) deployedCommitCarriesPages() error {
	sha, err := s.deployedCommit()
	if err != nil {
		return err
	}
	if err := s.ensureRoot(); err != nil {
		return err
	}
	if _, err := kppGit(s.root, "cat-file", "-e", sha+"^{commit}"); err != nil {
		if _, ferr := kppGit(s.root, "fetch", "--quiet", "--no-tags", "origin", sha); ferr != nil {
			return fmt.Errorf("the deployed commit %s is not in this clone and cannot be fetched: %w", sha, ferr)
		}
	}
	diff, err := kppGit(s.root, "diff", "--name-only", sha, "--", kppLimitsRel)
	if err != nil {
		return err
	}
	if d := strings.TrimSpace(diff); d != "" {
		return fmt.Errorf("the site deploys commit %s, whose known-limits pages differ from this checkout's (redeploy Pages):\n  %s", sha, strings.ReplaceAll(d, "\n", "\n  "))
	}
	return nil
}

// kppRecordedSHA is a commit as an evidence record writes it: it may be
// abbreviated to at least 7 hex digits.
var kppRecordedSHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// kppRecordCommit is the commit in cell col (1-based) of the first table row of
// the committed record rel whose first cell is row.
func kppRecordCommit(rel, row string, col int) (string, error) {
	text, err := kppRead(rel)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(text, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) <= col+1 || strings.TrimSpace(cells[0]) != "" || strings.TrimSpace(cells[1]) != row {
			continue
		}
		c := strings.Trim(strings.TrimSpace(cells[col]), "`")
		if !kppRecordedSHA.MatchString(c) {
			return "", fmt.Errorf("%s records no deployed commit in its %q row (%q)", rel, row, c)
		}
		return c, nil
	}
	return "", fmt.Errorf("%s has no %q row", rel, row)
}

// deployedCommitIsRecorded ties the site to the evidence (e2e-scenarios.md,
// Pages redeployment at DH-S-47): the deployed commit equals the one the
// "Pages live (Stage 9.5)" row of DH-S-47 records, or DSH_E2E_PAGES_COMMIT
// when set, and is not the first deployment's that DH-S-46 records.
func (s *kppState) deployedCommitIsRecorded() error {
	sha, err := s.deployedCommit()
	if err != nil {
		return err
	}
	want := strings.TrimSpace(os.Getenv(kppPagesCommitEnv))
	if want == "" {
		if want, err = kppRecordCommit(kppEvidenceRel, kppPagesLiveRow, kppPagesLiveCol); err != nil {
			return fmt.Errorf("%w; set %s", err, kppPagesCommitEnv)
		}
	} else if !kppRecordedSHA.MatchString(want) {
		return fmt.Errorf("%s=%q is not a commit id", kppPagesCommitEnv, want)
	}
	first, err := kppRecordCommit(kppFirstEvidenceRel, kppFirstDeployRow, kppFirstDeployCol)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(sha, want) {
		return fmt.Errorf("the site deploys commit %s, not the recorded %s", sha, want)
	}
	if strings.HasPrefix(sha, first) {
		return fmt.Errorf("the site deploys commit %s, the first deployment's (%s in %s), not a redeployment", sha, first, kppFirstEvidenceRel)
	}
	return nil
}

// operatorGuideServed: the redeployment keeps the first deployment's pages.
func (s *kppState) operatorGuideServed() error {
	u, err := s.siteURL.Parse(kppGuidePath)
	if err != nil {
		return err
	}
	status, _, err := s.get(u)
	if err != nil {
		return fmt.Errorf("GET %s: %w", u, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET %s returned %d: the redeployment no longer serves the operator guide of the first deployment", u, status)
	}
	return nil
}

func InitializeScenario_signed_release_and_known_limits_known_limits_pages_publication(ctx *godog.ScenarioContext) {
	s := &kppState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		return c, err
	})

	// Every publication row has a page.
	ctx.Step(`^the committed ledger, the generated pages under "([^"]*)" and the evidence record "([^"]*)"$`, s.committedInputs)
	ctx.Step(`^the record states the publication total (\d+)$`, s.recordedTotal)
	ctx.Step(`^the harness-trace link check runs over the committed tree, alone and with the evidence record$`, s.runLinkCheckCommitted)
	ctx.Step(`^the link check alone exits 0 and reports "([^"]*)"$`, s.aloneExits0)
	ctx.Step(`^with the record it holds the total (\d+) and names no link problem$`, s.withRecordHoldsTotal)
	ctx.Step(`^the set listing equals the committed golden "([^"]*)"$`, s.listingEqualsGolden)
	ctx.Step(`^each of the (\d+) ids of the listing has exactly one anchor, on its group's page$`, s.everyIDOneAnchor)
	ctx.Step(`^the index lists the (\d+) groups, the D-7 group among them, with their counts and the total (\d+)$`, s.indexListsGroups)
	ctx.Step(`^the pages are regenerated from the set in a scratch copy whose pages hold only their hand-written text$`, s.regenerateInScratch)
	ctx.Step(`^the regeneration exits 0 and each of the (\d+) group pages and the index equals its committed file$`, s.regenEqualsCommitted)
	ctx.Step(`^the "([^"]*)" anchor is removed from "([^"]*)" in the scratch copy and the link check runs there with the evidence record$`, s.removeAnchorAndCheck)
	ctx.Step(`^the link check fails$`, s.linkCheckFails)
	ctx.Step(`^it names "([^"]*)"$`, s.itNames)
	ctx.Step(`^it names no other id as unresolved$`, s.noOtherUnresolved)
	ctx.Step(`^it does not report "([^"]*)"$`, s.doesNotReport)

	// Every row was observed on its platform.
	ctx.Step(`^the committed exit table of "([^"]*)"$`, s.committedExitTable)
	ctx.Step(`^the closure check runs over every step of the committed record$`, s.closureCommitted)
	ctx.Step(`^the exit table holds each of the (\d+) ids of the set listing exactly once, on the step and platform the set gives it$`, s.exitHoldsEveryID)
	ctx.Step(`^each row's page is one relative link that resolves to its group's page, which holds the row's anchor$`, s.pagesResolve)
	ctx.Step(`^each "([^"]*)" row reads "([^"]*)" and cites no run$`, s.platformRowsRead)
	ctx.Step(`^every other row cites a run of the record's observations on each platform it needs, a "macos\+windows" row reading "([^"]*)" for its macOS half$`, s.everyRowObserved)
	ctx.Step(`^each row with a product surface names asserting tests that exist in the repository$`, s.surfacesNameExistingTests)
	ctx.Step(`^in a scratch copy every row still awaiting its release-candidate run cites a synthetic run of its own platform, recorded in the copy's observations$`, s.fillPending)
	ctx.Step(`^the closure check runs over the copy$`, s.closureOverCopy)
	ctx.Step(`^the closure check passes over all (\d+) rows$`, s.closurePasses)
	ctx.Step(`^in the copy the "([^"]*)" row "([^"]*)" cites "([^"]*)"$`, s.copyRowCites)
	ctx.Step(`^in the copy the surfaced row "([^"]*)" names the tests "([^"]*)"$`, s.copyRowTests)
	ctx.Step(`^in the copy the row "([^"]*)" is deleted$`, s.copyRowDeleted)
	ctx.Step(`^the closure check fails with exactly (\d+) problems$`, s.closureFailsWith)
	ctx.Step(`^a problem reads "([^"]*)"$`, s.problemReads)
	ctx.Step(`^a problem starts "([^"]*)"$`, s.problemStarts)

	// The known-limits index on the artifact host and on GitHub Pages.
	ctx.Step(`^the site docs\.yml deploys, built from this checkout and served by an in-process host under the baseURL path$`, s.artifactHost)
	ctx.Step(`^the redeployed site at DSH_PAGES_URL, else the baseURL of "website/hugo\.toml"$`, s.pagesSite)
	ctx.Step(`^the preflight HEAD on its known-limits index answers 200$`, s.preflight)
	ctx.Step(`^the known-limits index is fetched$`, s.fetchIndex)
	ctx.Step(`^it returns 200$`, s.returns200)
	ctx.Step(`^it lists every area group 47\.1 to 47\.15 and the "([^"]*)" group, each linked to its page$`, s.listsEveryGroup)
	ctx.Step(`^every group page returns 200 and carries one anchor for each id the set lists in its group$`, s.groupPagesCarryAnchors)
	ctx.Step(`^the home page links the known-limits index$`, s.homeLinksIndex)
	ctx.Step(`^the commit it records in commit\.txt is the deployed build of this checkout's known-limits pages$`, s.deployedCommitCarriesPages)
	ctx.Step(`^the deployed commit differs from the first deployment's in evidence/DH-S-46\.md and equals the one recorded in evidence/DH-S-47\.md$`, s.deployedCommitIsRecorded)
	ctx.Step(`^the operator guide from the first deployment is still served$`, s.operatorGuideServed)
}

func TestE2E_signed_release_and_known_limits_known_limits_pages_publication(t *testing.T) {
	tags, err := cgwTags()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("known-limits pages rows (tags %q)", tags)
	kppOuterT = t
	// Registered before any build, so it runs after the build directories are
	// removed: a later run in the same process (-count=N) rebuilds them.
	t.Cleanup(func() {
		kppOuterT = nil
		kppTraceOnce, kppTraceBin, kppTraceErr = sync.Once{}, "", nil
		kppSiteOnce, kppSiteDir, kppSiteErr = sync.Once{}, "", nil
	})
	suite := godog.TestSuite{
		Name:                "signed_release_and_known_limits_known_limits_pages_publication",
		ScenarioInitializer: InitializeScenario_signed_release_and_known_limits_known_limits_pages_publication,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"signed_release_and_known_limits_known_limits_pages_publication.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
