//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"
)

// Stage 3.13 (P-78): the e2e suite of the operator test gate lane proof on main. It reads
// the evidence of PR #752 live (P-87 (3)), and the lane files in a clean worktree of its
// head, and holds both to git. It starts no lane. The command runner and the step trace are
// Stage 22.1's (mcr), the checkout and the runner of a quoted go command Stage 22.4's (pts).

const (
	glpName = "senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main"
	glpPR   = 752
	glpHead = "d213525f244d9aaf915ea1576a63c2a365fbd05e"
	glpE    = "50d2e0e479872f25feacc02e99b2a8c34d161d96"
	glpS    = "3c1706b6dd2d59b9b7443ae37ea68cbc5bab8511" // Stage 3.12's squash commit
	glpM    = "23bb9fd1bb65512ff69e022ebf83da0a9d9c2360" // the PR's own
	glpRuns = "docs/stories/harness-DSH-M1/evidence/runs"
	glpDoc  = "docs/stories/harness-DSH-M1/evidence/README.md"
	glpPins = "tools/harness-gate/coverage.go"
	glpMod  = "github.com/smartpcr/agent-plugin/src/harness/internal/"
	glpSpan = 1440 * time.Minute // P-64 (4)

	glpFailedLine = `(?m)^--- FAIL: (Test\w+)`
	glpEnded      = "tries ended (P-157 (4a) (iv))"
	glpWin        = "win-50d2e0e-20261228T0835Z.txt" // E's one lane record

	// Stage 22.13 repairs the seal of glpBadSeal (P-258 (4)).
	glpSealBranch = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-redacted-lane-record-seal-repair-on-main"
	glpBadSeal    = "win-c9a00a2-20261225T1255Z.txt: the sha256: line does not match the bytes before it"
)

var (
	glp *mcrSuite

	// The first seven characters of every E and G the stage ran a lane or a refusal on.
	glpCommits = []string{"da2be04", "12109f3", "79a5ac4", "c658001", "8ff61cc", "d923bf1", "1c7ce1d", "dbd8188", "9d29921", "da272a7", "6b7ea6b", "ed6678f", "50d2e0e"}

	glpRefusals = []string{"lockbusy-win", "lockbusy-wsl", "lockturn-win", "lockturn-wsl"}
)

// ---- the evidence ----

type glpComment struct {
	id, node, pointer, url, body string
}

type glpWorld struct {
	s        *mcrSuite
	pts      *ptsWorld
	dir, rev string // the checkout the lane files are read in, and its commit
	body     string
	comments []glpComment
	files    []string // the names under runs/, those of interrupted/ with that prefix

	merged       []string // E's lane files in the PR's merge commit
	sDiff, mDiff string
	changed      []string
	loader       mcrRun
	repaired     mcrRun
	answers      [][]string // the rows of the failed tests: test, gates, two alone runs, answer
	copies       []mcrRun
	outcome      string
	repairs      []string // the main-repair commits
}

// glpLive is read once: every scenario judges the same evidence.
var glpLive struct {
	node, body string
	comments   []glpComment
}

func (w *glpWorld) given() error {
	if err := w.readEvidence(); err != nil {
		return err
	}
	return w.checkoutAt(glpHead)
}

func (w *glpWorld) givenMain() error {
	if err := w.readEvidence(); err != nil {
		return err
	}
	return w.mainCheckout()
}

// mainCheckout reads the lane files in a clean checkout of origin/main.
func (w *glpWorld) mainCheckout() error {
	w.s.pr, w.s.head = glpPR, glpHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	main, err := w.s.git("rev-parse", "origin/main")
	if err != nil {
		return err
	}
	return w.checkoutAt(strings.TrimSpace(main))
}

func (w *glpWorld) readEvidence() error {
	w.s.pr = glpPR
	if err := w.readLive(); err != nil {
		return err
	}
	w.body, w.comments = glpLive.body, glpLive.comments
	if has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", glpHead+"^{commit}"); err != nil {
		return err
	} else if has.code != 0 {
		if _, err := w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", glpPR)); err != nil {
			return err
		}
	}
	w.s.head = glpHead
	return (&mcrRepair{s: w.s}).fetched()
}

func (w *glpWorld) checkoutAt(sha string) (err error) {
	w.rev, w.files = sha, nil
	if w.dir, err = w.pts.checkout(sha); err != nil {
		return err
	}
	for _, sub := range []string{"", "interrupted/"} {
		es, err := os.ReadDir(filepath.Join(w.dir, filepath.FromSlash(glpRuns+"/"+sub)))
		if err != nil {
			return err
		}
		for _, e := range es {
			if !e.IsDir() {
				w.files = append(w.files, sub+e.Name())
			}
		}
	}
	return nil
}

func (w *glpWorld) readLive() error {
	if glpLive.body != "" {
		return nil
	}
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("api", fmt.Sprintf("repos/%s/pulls/%d", mcrSlug, glpPR))
	if err != nil {
		return err
	}
	var pr struct {
		Node string `json:"node_id"`
		Body string `json:"body"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := glpJSON(out, &pr); err != nil {
		return fmt.Errorf("PR #%d: %w", glpPR, err)
	}
	if pr.Head.SHA != glpHead {
		return fmt.Errorf("PR #%d's head is %s, the scenarios check out %s", glpPR, pr.Head.SHA, glpHead)
	}
	body := strings.ReplaceAll(pr.Body, "\r\n", "\n")
	var cs []glpComment
	for _, l := range strings.Split(body, "\n") {
		m := mcrPointer.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		raw, err := w.s.gh("api", "repos/"+mcrSlug+"/issues/comments/"+m[1])
		if err != nil {
			return err
		}
		var c struct {
			Node     string `json:"node_id"`
			IssueURL string `json:"issue_url"`
			Body     string `json:"body"`
		}
		if err := glpJSON(raw, &c); err != nil {
			return fmt.Errorf("evidence comment %s: %w", m[1], err)
		}
		cs = append(cs, glpComment{id: m[1], node: c.Node, pointer: m[2], url: c.IssueURL, body: strings.ReplaceAll(c.Body, "\r\n", "\n")})
	}
	if len(cs) == 0 {
		return fmt.Errorf("the body of PR #%d has no evidence comment pointer", glpPR)
	}
	glpLive.node, glpLive.body, glpLive.comments = pr.Node, body, cs
	return nil
}

// glpJSON decodes gh's reply: the first value of out, since s.gh appends gh's stderr hints.
func glpJSON(out string, v any) error { return json.NewDecoder(strings.NewReader(out)).Decode(v) }

func (w *glpWorld) evidence() string {
	all := []string{w.body}
	for _, c := range w.comments {
		all = append(all, c.body)
	}
	return strings.Join(all, "\n")
}

// block is the text of the block whose heading starts with name: its evidence comments,
// joined, or else its section of the body.
func (w *glpWorld) block(name string) (string, error) {
	var parts []string
	for _, c := range w.comments {
		if strings.HasPrefix(c.pointer, "### "+name) {
			parts = append(parts, c.body)
		}
	}
	if len(parts) == 0 {
		if _, rest, ok := strings.Cut("\n"+w.body, "\n### "+name); ok {
			end := regexp.MustCompile(`(?m)^(###? |Evidence comment \d+: )`).FindStringIndex(rest)
			if end == nil {
				return rest, nil
			}
			return rest[:end[0]], nil
		}
		return "", fmt.Errorf("the evidence has no %q block", name)
	}
	return strings.Join(parts, "\n"), nil
}

// section is every section of a block whose heading starts with head, up to the next one
// of its level.
func (w *glpWorld) section(name, head string) (string, error) {
	b, err := w.block(name)
	if err != nil {
		return "", err
	}
	var out []string
	in := false
	for _, l := range strings.Split(b, "\n") {
		if strings.HasPrefix(l, "#### ") {
			in = strings.HasPrefix(l, head)
		}
		if in {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return "", fmt.Errorf("the block %q has no section %q", name, head)
	}
	return strings.Join(out, "\n"), nil
}

// glpHolds: text holds each row, inside or outside of backticks.
func glpHolds(what, text string, rows []string) error {
	plain := strings.ReplaceAll(text, "`", "")
	var errs []error
	for _, r := range rows {
		if !strings.Contains(plain, strings.ReplaceAll(r, "`", "")) {
			errs = append(errs, fmt.Errorf("%s does not hold %q", what, r))
		}
	}
	return errors.Join(errs...)
}

func glpColumn(t *godog.Table) (rows []string) {
	for _, r := range t.Rows {
		rows = append(rows, r.Cells[0].Value)
	}
	return rows
}

func (w *glpWorld) blockHolds(name string, t *godog.Table) error {
	b, err := w.block(name)
	return errors.Join(err, glpHolds("the block "+name, b, glpColumn(t)))
}

// ---- the lane files ----

func (w *glpWorld) read(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(glpRuns), filepath.FromSlash(name)))
	return string(b), err
}

var glpFile = regexp.MustCompile(`^(interrupted/)?(alone-gatetest|alone-win|alone-wsl|gatetest|lanerun-win|lanerun-wsl|lockbusy-win|lockbusy-wsl|lockturn-win|lockturn-wsl|win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-\w+)?\.txt$`)

// stage is the stage's files of one kind, by commit.
func (w *glpWorld) stage(kinds ...string) map[string][]string {
	out := map[string][]string{}
	for _, f := range w.files {
		m := glpFile.FindStringSubmatch(f)
		if m != nil && slices.Contains(kinds, m[2]) && slices.Contains(glpCommits, m[3]) {
			out[m[3]] = append(out[m[3]], f)
		}
	}
	return out
}

func glpStamp(name string) (time.Time, error) {
	m := glpFile.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, fmt.Errorf("%s has no lane file name", name)
	}
	return time.Parse("20060102T1504Z", m[4])
}

// glpSealed: the last line is the SHA-256 of the bytes before it.
func glpSealed(text string) error {
	i := strings.LastIndex(strings.TrimRight(text, "\r\n"), "\n") + 1
	if want := fmt.Sprintf("sha256: %x", sha256.Sum256([]byte(text[:i]))); strings.TrimSpace(text[i:]) != want {
		return fmt.Errorf("its last line is %q, want %q", strings.TrimSpace(text[i:]), want)
	}
	return nil
}

func (w *glpWorld) refusals() error {
	b, err := w.block("Lock refusals")
	if err != nil {
		return err
	}
	var errs []error
	n := 0
	for _, fs := range w.stage(glpRefusals...) {
		for _, f := range fs {
			text, err := w.read(f)
			if err != nil {
				return err
			}
			want := "lanerun: not acquired within 0s"
			if strings.HasPrefix(f, "lockturn-") {
				want = "lanerun: turn of "
			}
			if !strings.Contains(text, want) || strings.Contains(text, "lanerun: acquired after") {
				errs = append(errs, fmt.Errorf("%s is no refusal: it lacks %q or acquired the lock", f, want))
			}
			errs = append(errs, glpHolds("Lock refusals", b, []string{f}))
			n++
		}
	}
	fmt.Printf("    | %d refusal logs\n", n)
	if n == 0 {
		errs = append(errs, errors.New("no refusal log was found"))
	}
	return errors.Join(errs...)
}

// glpRow is one entry of the block "Lock refusals": a try that did not get the lock.
type glpRow struct {
	n                         int
	log, lane, sha            string
	at                        time.Time
	holder, disposition, kind string
}

var (
	glpRowLog = regexp.MustCompile(`(?:lockbusy|lockturn|lanerun)-(win|wsl)-([0-9a-f]{7})-(?:budget-)?(\d{8}T\d{4}Z)(?:-session)?\.txt`)

	// The dispositions P-64 (3) and P-90 (C1), (C2) give; a refusal has exactly one.
	glpKinds = map[string]*regexp.Regexp{
		"held":        regexp.MustCompile(`\*\*held\*\*|^held\b`),
		"not counted": regexp.MustCompile("`not counted \\(P-64 \\(3\\)"),
		"no holder":   regexp.MustCompile("`no holder \\(P-64 \\(3\\)"),
		"queue fault": regexp.MustCompile("`queue fault \\(P-90 "),
		"queue busy":  regexp.MustCompile("`queue busy \\(P-90 "),
		"undeclared":  regexp.MustCompile("undeclared turn refusal \\(P-90 \\(C2\\) \\(ii\\)\\)"),
	}
	glpPid = regexp.MustCompile("^`?\\d+\\b")
)

// glpTable reads the refusal tables of the block by their header rows.
func glpTable(text string) (map[string][]glpRow, error) {
	out := map[string][]glpRow{}
	var head []string
	var errs []error
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "| ") {
			continue
		}
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(l, "| "), " |"), " | ")
		if cells[0] == "#" {
			head = cells
			continue
		}
		n, err := strconv.Atoi(cells[0])
		if err != nil || head == nil {
			continue
		}
		m := glpRowLog.FindStringSubmatch(cells[1])
		at := slices.IndexFunc(head, func(h string) bool { return strings.HasPrefix(h, "holder pid") })
		if m == nil || at < 0 || len(cells) != len(head) {
			errs = append(errs, fmt.Errorf("the refusal entry has not its table's form: %.200s", l))
			continue
		}
		r := glpRow{n: n, log: m[0], lane: m[1], sha: m[2], holder: cells[at], disposition: cells[len(cells)-1]}
		if r.at, err = time.Parse("20060102T1504Z", m[3]); err != nil {
			return nil, err
		}
		var kinds []string
		for k, re := range glpKinds {
			if re.MatchString(r.disposition) {
				kinds = append(kinds, k)
			}
		}
		if len(kinds) != 1 {
			errs = append(errs, fmt.Errorf("%s has the dispositions %v, want one: %.300s", r.log, kinds, r.disposition))
			continue
		}
		r.kind = kinds[0]
		out[r.sha] = append(out[r.sha], r)
	}
	return out, errors.Join(errs...)
}

// The entries of 79a5ac4 that P-159 (1) and (2) fix: R closes its first span, and F2 opens
// its second, which has no count and lasts 4320 minutes (the operator's answer B).
const (
	glpR  = "lockbusy-win-79a5ac4-20261221T0258Z.txt"
	glpF2 = "lockbusy-win-79a5ac4-20261221T0402Z.txt"
)

// glpBoundMark is the mark of the refusal that ends a span. P-157 (3) gave the mark its
// form after da2be04 had ended.
func glpBoundMark(sha string, second bool) string {
	switch {
	case second:
		return "`bound reached (P-64 (4), P-159 (2))`"
	case sha == "79a5ac4":
		return "`span 1 bound reached (P-64 (4), P-157 (3), P-159 (1))`"
	case sha == "da2be04":
		return "P-64 (4) bound reached, no further try on E"
	}
	return "`bound reached (P-64 (4), P-157 (3))`"
}

func glpCounted(r glpRow) bool { return r.kind == "held" || r.kind == "undeclared" }

// glpTwoSpans: R is the last entry of 79a5ac4's first span, each later entry is marked as the
// second span's, and F2, the first refusal that span counts, alone has the mark of P-159 (2).
func glpTwoSpans(rows []glpRow) error {
	at := slices.IndexFunc(rows, func(r glpRow) bool { return r.log == glpR })
	if at < 0 {
		return fmt.Errorf("the entries of 79a5ac4 lack %s", glpR)
	}
	var errs []error
	first := ""
	for i, r := range rows {
		if second := strings.Contains(r.disposition, "`span 2`"); second != (i > at) {
			errs = append(errs, fmt.Errorf("%s: marked `span 2` %v, after %s %v", r.log, second, glpR, i > at))
		}
		if i > at && first == "" && glpCounted(r) {
			first = r.log
		}
		if f2 := strings.Contains(r.disposition, "`F2 (P-159 (2))`"); f2 != (i > at && first == r.log) {
			errs = append(errs, fmt.Errorf("%s: marked F2 %v, the first refusal of the second span is %q", r.log, f2, first))
		}
	}
	if first != glpF2 {
		errs = append(errs, fmt.Errorf("the second span starts at %q, want %s", first, glpF2))
	}
	return errors.Join(errs...)
}

// glpBound holds a commit's refusals to P-64 (3), (4): a holder where the disposition says
// so, and tries that end at the first counted refusal that is the sixth held one or lies past
// the span. That refusal has the mark of its span, and no other entry has one.
func glpBound(sha string, rows []glpRow) error {
	var errs []error
	spans := [][]glpRow{rows}
	if i := slices.IndexFunc(rows, func(r glpRow) bool { return strings.Contains(r.disposition, "`span 2`") }); i >= 0 {
		if spans = [][]glpRow{rows[:i], rows[i:]}; sha != "79a5ac4" {
			errs = append(errs, fmt.Errorf("%s has a second span", sha))
		}
	}
	if sha == "79a5ac4" {
		errs = append(errs, glpTwoSpans(rows))
	}
	for i, r := range rows {
		if r.n != i+1 || i > 0 && r.at.Before(rows[i-1].at) {
			errs = append(errs, fmt.Errorf("%s: entry %d is number %d, or earlier than the one before it", sha, i+1, r.n))
		}
		if r.kind != "undeclared" && glpPid.MatchString(r.holder) == (r.kind == "no holder") {
			errs = append(errs, fmt.Errorf("%s is %q with the holder %q", r.log, r.kind, r.holder))
		}
		if m := glpRowLog.FindStringSubmatch(r.disposition); r.kind == "no holder" && (m == nil || m[1] != r.lane || m[2] != sha) {
			errs = append(errs, fmt.Errorf("%s has no holder and names no retry of its lane", r.log))
		}
		if r.kind == "undeclared" && !strings.HasPrefix(r.log, "lockturn-") {
			errs = append(errs, fmt.Errorf("%s is an undeclared turn refusal in no lockturn log", r.log))
		}
	}
	for s, span := range spans {
		limit, held := glpSpan*time.Duration(1+2*s), 0
		var first time.Time
		for i, r := range span {
			ends := false
			if glpCounted(r) {
				if first.IsZero() {
					first = r.at
				}
				if r.kind == "held" {
					held++
				}
				ends = s == 0 && held == 6 || r.at.Sub(first) > limit
			}
			marked := strings.Contains(r.disposition, "bound reached")
			if want := glpBoundMark(sha, s == 1); marked && !strings.Contains(r.disposition, want) {
				errs = append(errs, fmt.Errorf("%s has not the mark %q of its bound", r.log, want))
			}
			if ends && (i != len(span)-1 || !marked) || marked && !ends {
				errs = append(errs, fmt.Errorf("%s: span %d, held refusal %d, %s after the first: at its bound %v, marked %v, last %v",
					r.log, s+1, held, r.at.Sub(first), ends, marked, i == len(span)-1))
			}
		}
	}
	return errors.Join(errs...)
}

// glpNoneAfter: no lane file of a commit is later than the refusal that ended its tries. The
// mark of 79a5ac4's first span ends no tries: its second span may run lanes after R.
func glpNoneAfter(rows []glpRow, files []string) error {
	if len(rows) == 0 {
		return nil
	}
	end := rows[len(rows)-1]
	if !strings.Contains(end.disposition, "bound reached") || strings.Contains(end.disposition, glpBoundMark("79a5ac4", false)) {
		return nil
	}
	var errs []error
	for _, f := range files {
		if t, err := glpStamp(f); err != nil {
			errs = append(errs, err)
		} else if t.After(end.at) {
			errs = append(errs, fmt.Errorf("%s is later than %s, which ended the tries of its commit", f, end.log))
		}
	}
	return errors.Join(errs...)
}

// glpClaimed holds the first count the block states for a commit to its entries.
func glpClaimed(text, sha string, rows []glpRow) error {
	count := regexp.MustCompile(`(\d+) held refusals? of 6`)
	names := regexp.MustCompile("`([0-9a-f]{7,40})`")
	for _, l := range strings.Split(text, "\n") {
		m, who := count.FindStringSubmatch(l), names.FindStringSubmatch(l)
		if m == nil || who == nil || !strings.HasPrefix(who[1], sha) {
			continue
		}
		n := map[string]int{}
		for _, r := range rows {
			if !strings.Contains(r.disposition, "`span 2`") {
				n[r.kind]++
			}
		}
		und := regexp.MustCompile(`(\d+) undeclared 124`).FindStringSubmatch(l)
		if m[1] != strconv.Itoa(n["held"]) || und != nil && und[1] != strconv.Itoa(n["undeclared"]) {
			return fmt.Errorf("%s: the block counts %q and %v, its entries give %v", sha, m[0], und, n)
		}
		return nil
	}
	return fmt.Errorf("the block states no count of held refusals for %s", sha)
}

func (w *glpWorld) bounds() error {
	b, err := w.block("Lock refusals")
	if err != nil {
		return err
	}
	table, err := glpTable(b)
	errs := []error{err}
	files, lanes := w.stage(glpRefusals...), w.stage("win", "wsl", "lanerun-win", "lanerun-wsl")
	for i, sha := range glpCommits {
		var logs []string
		for _, r := range table[sha] {
			if !strings.Contains(r.log, "-budget-") { // a P-176 session, quoted and not committed
				logs = append(logs, r.log)
			}
		}
		slices.Sort(logs)
		slices.Sort(files[sha])
		if !slices.Equal(logs, files[sha]) {
			errs = append(errs, fmt.Errorf("%s: the entries are of %v, the refusal logs are %v", sha, logs, files[sha]))
		}
		errs = append(errs, glpBound(sha, table[sha]), glpNoneAfter(table[sha], lanes[sha]))
		if i > 1 && len(logs) > 0 { // the first two sections state no such count
			errs = append(errs, glpClaimed(b, sha, table[sha]))
		}
	}
	return errors.Join(errs...)
}

// fresh: the block starts the commit's counts at zero, and its first entry is number 1.
func (w *glpWorld) fresh(sha string) error {
	b, err := w.block("Lock refusals")
	if err != nil {
		return err
	}
	if !regexp.MustCompile("`" + sha + "` is [^\n]*its counts start(ed)? at zero").MatchString(b) {
		err = fmt.Errorf("the block does not start the counts of %s at zero", sha)
	}
	table, err2 := glpTable(b)
	rows := table[sha[:7]]
	if len(rows) == 0 {
		return errors.Join(err, err2, fmt.Errorf("%s has no refusal entry", sha))
	}
	return errors.Join(err, err2, glpBound(sha[:7], rows), glpClaimed(b, sha[:7], rows))
}

func (w *glpWorld) runsNamed() error {
	b, err := w.block("Lanes")
	if err != nil {
		return err
	}
	var errs []error
	for _, fs := range w.stage("lanerun-win", "lanerun-wsl", "win", "wsl") {
		for _, f := range fs {
			errs = append(errs, glpHolds("Lanes", b, []string{strings.TrimSuffix(filepath.Base(f), ".txt")}))
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) attempts() error {
	var errs []error
	for _, lane := range []string{"lanerun-win", "lanerun-wsl"} {
		for sha, fs := range w.stage(lane) {
			n := 0
			for _, f := range fs {
				if !strings.HasSuffix(f, "-inner.txt") {
					n++
				}
			}
			if n > 3 {
				errs = append(errs, fmt.Errorf("%s-%s has %d attempts, want at most 3", lane, sha, n))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) holds() error {
	var errs []error
	n := 0
	for sha, fs := range w.stage("lanerun-win", "lanerun-wsl") {
		if i := slices.Index(glpCommits, sha); i < 2 {
			continue // P-157 (1) set the holds from 79a5ac4 on
		}
		for _, f := range fs {
			text, err := w.read(f)
			if err != nil {
				return err
			}
			inner := strings.HasSuffix(f, "-inner.txt")
			if glpSealed(text) != nil || !inner && !strings.Contains(text, "lanerun: acquired after") {
				continue
			}
			want := "6h40m0s"
			switch base := filepath.Base(f); {
			case inner:
				want = "3h55m0s"
			case strings.HasPrefix(base, "lanerun-wsl-"), base == "lanerun-win-79a5ac4-20261219T1226Z.txt", base == "lanerun-win-79a5ac4-20261220T0806Z.txt":
				want = "4h0m0s"
			}
			n++
			if !strings.Contains(text, "\nlanerun: hold "+want+"\n") {
				errs = append(errs, fmt.Errorf("%s does not hold the lock for %s", f, want))
			}
		}
	}
	if n == 0 {
		errs = append(errs, errors.New("no log of an acquired lock was found"))
	}
	return errors.Join(errs...)
}

// glpOneTry: the log acquired the lock at its one look, which found the lane lock free.
func glpOneTry(text string) error {
	_, rest, ok := strings.Cut(text, "lanerun: lock C:\\ProgramData\\dsh-lanes\\lanes.lock\n")
	before, _, got := strings.Cut(rest, "\nlanerun: acquired after ")
	switch {
	case !ok || !got || strings.Count(text, "lanerun: acquired after ") != 1:
		return errors.New("it does not acquire the shared lane lock once")
	case strings.Count(before, "lanerun: queue state ") != 1 || !strings.HasSuffix(before, " lane lock free"):
		return fmt.Errorf("its look does not show a free lane lock:\n%s", before)
	case strings.Contains(text, "not acquired within") || strings.Contains(text, "queue busy after"):
		return errors.New("it holds a refusal")
	}
	return glpSealed(text)
}

func (w *glpWorld) finalLog() error {
	fs := w.stage("lanerun-win", "lanerun-wsl")[glpE[:7]]
	if len(fs) == 0 {
		return fmt.Errorf("no lanerun log of %s", glpE[:7])
	}
	var errs []error
	for _, f := range fs {
		text, err := w.read(f)
		if err == nil && !strings.HasSuffix(f, "-inner.txt") {
			err = glpOneTry(text)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) interrupted() error {
	b, err := w.block("Lanes")
	if err != nil {
		return err
	}
	var errs []error
	n := 0
	for _, f := range w.files {
		if !strings.Contains(f, "-f6bea7d-") {
			continue
		}
		n++
		base, ok := strings.CutPrefix(f, "interrupted/")
		now, err1 := w.s.git("rev-parse", w.rev+":"+glpRuns+"/"+f)
		then, err2 := w.s.git("rev-parse", "d6f3a8d0:"+glpRuns+"/"+base)
		if !ok || now != then {
			errs = append(errs, fmt.Errorf("%s is not under interrupted/ as d6f3a8d0 committed it", f))
		}
		errs = append(errs, err1, err2, glpHolds("Lanes", b, []string{"f6bea7d"}))
	}
	if n == 0 {
		errs = append(errs, errors.New("no f6bea7d file was found"))
	}
	return errors.Join(errs...)
}

// glpMerged is the merge commit of the one merged PR in gh's reply.
func glpMerged(reply string) (string, error) {
	var prs []struct {
		MergeCommit struct{ Oid string }
	}
	if err := glpJSON(reply, &prs); err != nil {
		return "", fmt.Errorf("gh pr list: %w", err)
	}
	if len(prs) != 1 || len(prs[0].MergeCommit.Oid) != 40 {
		return "", fmt.Errorf("Stage 22.13, which repairs the seal of %s, has %d merged PRs, want one", strings.SplitN(glpBadSeal, ":", 2)[0], len(prs))
	}
	return prs[0].MergeCommit.Oid, nil
}

// holdsRepair: the checkout is clean and holds Stage 22.13's squash commit (P-258 (4)).
func (w *glpWorld) holdsRepair() error {
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--state", "merged", "--head", glpSealBranch, "--json", "number,mergeCommit")
	if err != nil {
		return err
	}
	r, err := glpMerged(out)
	if err != nil {
		return err
	}
	if _, err := w.s.must(w.dir, "git", "merge-base", "--is-ancestor", r, "HEAD"); err != nil {
		return fmt.Errorf("the checkout does not hold Stage 22.13's commit: %w", err)
	}
	st, err := w.s.must(w.dir, "git", "status", "--porcelain")
	if err == nil && st != "" {
		err = fmt.Errorf("the checkout is not clean:\n%s", st)
	}
	return err
}

func (w *glpWorld) quotedCheck() error {
	sec, err := w.section("Lanes", "#### E "+glpE[:7])
	return errors.Join(err, glpQuotedCheck(sec))
}

// glpQuotedCheck: the section names the build's origin/main commit, the command over the
// whole runs/ and its exit code. The run was made before Stage 22.13, so it may show exit 1
// with the line of that one seal, and no other line.
func glpQuotedCheck(sec string) error {
	m := regexp.MustCompile("(?s)`lanediag --check`, launcher built from `origin/main` `[0-9a-f]{40}`.*?\n```text\n(.*?)\n```").FindStringSubmatch(sec)
	if m == nil {
		return errors.New("the block does not quote its lanediag --check with the origin/main commit of the build")
	}
	run := regexp.MustCompile(`(?s)^1\. [^\n]*\n\S+\.exe lanediag --check --out \S+\\evidence\\runs\n(.*?)\nexit (\d+)(?:\n|$)`).FindStringSubmatch(glpIndent.ReplaceAllString(m[1], ""))
	if run == nil {
		return fmt.Errorf("the quoted check has no command over the runs folder with its exit code:\n%s", m[1])
	}
	if run[1] == glpCheck+glpBadSeal && run[2] == "1" {
		return nil
	}
	code, err := strconv.Atoi(run[2])
	return errors.Join(err, glpCheckLines(run[1], code, nil))
}

// lanediag reads X off the PR and the checkout before the check is built or run, so what the
// check prints cannot shape what is expected of it.
func (w *glpWorld) lanediag() error {
	b, err := w.block("Lanes")
	if err != nil {
		return err
	}
	want, err := glpExpected(b, w.files, w.read)
	if err != nil {
		return err
	}
	fmt.Printf("    | X, before the check runs: %q\n", want)
	bin := filepath.Join(w.s.t.TempDir(), "harness-gate.exe")
	built, err := w.s.run(w.dir, []string{"GOWORK=off"}, "go", "-C", "tools/harness-gate", "build", "-o", bin, ".")
	if err := errors.Join(err, ptsZero(built)); err != nil {
		return err
	}
	r, err := w.s.run(w.dir, nil, bin, "lanediag", "--check", "--out", filepath.Join(w.dir, filepath.FromSlash(glpRuns)))
	return errors.Join(err, glpCheckLines(r.out, r.code, want))
}

const glpCheck = "lanediag: check: "

var (
	glpRunName  = regexp.MustCompile(`\b(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z\b`)
	glpDiagFile = regexp.MustCompile(`^(class|diag)-((?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z)-a(\d+)(?:-\w+)*\.txt$`)
	glpGoesOn   = regexp.MustCompile("`diagnosis continues \\(a\\d+\\)`|Diagnosis filing \\(a\\d+\\): (?:stopped, |pending, )?(\\d+) of (\\d+) files")
	glpStopped  = regexp.MustCompile(`left undiagnosed|P-90 \(C3\) \(d\)`)
)

// glpOpenRuns are the runs the block leaves without a full diagnosis (P-157 (4e)): marked
// "diagnosis continues (a<n>)", with a filing line that is pending or stopped, named as left
// undiagnosed by an end, or ended by P-90 (C3) (d)'s queue fault. A mark on a line that names
// no run is of the last run its section names.
func glpOpenRuns(lanes string) (runs []string, err error) {
	last := ""
	for _, l := range strings.Split(lanes, "\n") {
		if strings.HasPrefix(l, "#") {
			last = ""
		}
		named := glpRunName.FindAllString(l, -1)
		m := glpGoesOn.FindStringSubmatch(l)
		switch {
		case m != nil && (m[1] == "" || m[1] != m[2] || strings.Contains(l, "): stopped, ")):
			if len(named) == 0 && last == "" {
				return nil, fmt.Errorf("an open diagnosis names no record: %q", l)
			} else if len(named) == 0 {
				named = []string{last}
			}
			runs = append(runs, named...)
		case glpStopped.MatchString(l):
			runs = append(runs, named...)
		}
		if len(named) != 0 {
			last = named[len(named)-1]
		}
	}
	slices.Sort(runs)
	return slices.Compact(runs), nil
}

// glpExpected is P-157 (4e)'s X: for each open run the check lines that hold of the files
// under runs/, whatever an attempt wrote elsewhere.
func glpExpected(lanes string, files []string, read func(string) (string, error)) (want []string, err error) {
	runs, err := glpOpenRuns(lanes)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		lines, err := glpOpenLines(run, files, read)
		if err != nil {
			return nil, err
		}
		for _, l := range lines {
			want = append(want, glpCheck+l)
		}
	}
	return want, nil
}

func glpOpenLines(run string, files []string, read func(string) (string, error)) (want []string, err error) {
	class, diag := map[int]string{}, map[int][]string{}
	var moved []string
	for _, f := range files {
		if strings.HasPrefix(f, "interrupted/") && strings.Contains(f, run) {
			moved = append(moved, f)
		}
		if m := glpDiagFile.FindStringSubmatch(f); m != nil && m[2] == run {
			n, err := strconv.Atoi(m[3])
			if err != nil {
				return nil, err
			}
			if m[1] == "class" {
				class[n] = f
			} else {
				diag[n] = append(diag[n], f)
			}
		}
	}
	if len(moved) != 0 {
		whole, err := glpRunWhole(moved, read)
		if err == nil && whole {
			want = []string{"interrupted/" + run + ": every file is sealed and paired"}
		}
		return want, err
	}
	// The queue fault stands alone, and only once its second class file is here.
	for _, n := range slices.Sorted(maps.Keys(class)) {
		if n == 1 || class[n-1] == "" {
			continue
		}
		busy := true
		for _, f := range []string{class[n-1], class[n]} {
			text, err := read(f)
			if err != nil {
				return nil, err
			}
			l := strings.Split(strings.TrimRight(text, "\n"), "\n")
			busy = busy && len(l) > 1 && l[len(l)-2] == "run queue-busy"
		}
		if busy {
			return []string{class[n] + ": a second consecutive run queue-busy"}, nil
		}
	}
	text, err := read(run + ".txt")
	if err != nil {
		return nil, err
	}
	k := strings.Count(text, "panic: test timed out after ")
	if k == 0 {
		return nil, fmt.Errorf("%s has an open diagnosis and no package timeout", run)
	}
	if len(class) == 0 {
		want = append(want, fmt.Sprintf("%s.txt: %d package timeouts and no class file", run, k))
	}
	for _, n := range slices.Sorted(maps.Keys(diag)) {
		if class[n] == "" {
			slices.Sort(diag[n])
			want = append(want, fmt.Sprintf("%s: attempt %d has no class file", strings.Join(diag[n], " "), n))
		}
	}
	return want, nil
}

// glpRunWhole: each file is sealed, and each lanerun log of a WSL run that got the lock has its
// inner log, so the run was no interrupted one.
func glpRunWhole(files []string, read func(string) (string, error)) (bool, error) {
	for _, f := range files {
		text, err := read(f)
		if err != nil {
			return false, err
		}
		if glpSealed(text) != nil {
			return false, nil
		}
		outer, inner := strings.CutSuffix(f, "-inner.txt")
		pair := outer + ".txt"
		if !inner {
			if pair = ""; strings.Contains(f, "lanerun-wsl-") && strings.Contains(text, "lanerun: acquired after ") {
				pair = strings.TrimSuffix(f, ".txt") + "-inner.txt"
			}
		}
		if pair != "" && !slices.Contains(files, pair) {
			return false, nil
		}
	}
	return true, nil
}

// glpCheckLines: with nothing expected the check exits 0 with its one count line, else it
// exits 1 with the expected lines, each once. Any other line of its output is refused, whatever
// it starts with.
func glpCheckLines(out string, code int, want []string) error {
	got := strings.Split(strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n")
	if len(want) == 0 {
		if code != 0 || len(got) != 1 || !regexp.MustCompile(`^lanediag: check: [1-9]\d* records, every class recomputes$`).MatchString(got[0]) {
			return fmt.Errorf("lanediag --check exits %d, and only its count line is expected:\n%s", code, out)
		}
		return nil
	}
	if code != 1 || !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		return fmt.Errorf("lanediag --check exits %d with %q, want exit 1 with %q", code, got, want)
	}
	return nil
}

// ---- the lane records ----

// glpRunOf returns the runs of a test in text, which open lines with the given word.
func glpRunOf(text, opens, holds string) (out []string) {
	parts := regexp.MustCompile(`(?m)^`+opens+`: `).Split(glpIndent.ReplaceAllString(strings.ReplaceAll(text, "\r\n", "\n"), ""), -1)
	for _, p := range parts[1:] {
		if strings.Contains(p, holds) {
			out = append(out, p)
		}
	}
	return out
}

// glpThrice: the run made the test three times on the final E and each one passed.
func glpThrice(run, test string) error {
	switch {
	case !regexp.MustCompile(`-count=3\b`).MatchString(run) || !regexp.MustCompile(`\^`+test+`\$`).MatchString(run):
		return fmt.Errorf("the run is not one of %s alone with a count of 3", test)
	case strings.Contains(run, "\ncommit: ") && !strings.Contains(run, "\ncommit: "+glpE+"\n"):
		return errors.New("the run is on another commit")
	case !slices.Equal(glpExit.FindAllString(run, -1), []string{"exit: 0"}):
		return errors.New("the run has not one exit: 0")
	case regexp.MustCompile(`(?m)^(--- FAIL|FAIL|panic:)`).MatchString(run):
		return errors.New("the run holds a failure")
	case !regexp.MustCompile(`(?m)^ok  \t`+glpMod).MatchString(run) && strings.Count(run, "--- PASS: "+test+" (") != 3:
		return errors.New("the run has neither its ok line nor three passes")
	}
	return nil
}

// glpGateText is what the record prints for a gate, and whether the gate passed.
func glpGateText(rec, gate string) (string, bool, error) {
	rec = strings.ReplaceAll(rec, "\r\n", "\n")
	all := regexp.MustCompile(`(?ms)^harness-gate: gate \d+/14 `+regexp.QuoteMeta(gate)+` -- [^\n]*\n(.*?)^harness-gate: (PASS|FAIL) `+regexp.QuoteMeta(gate)+` \(`).FindAllStringSubmatch(rec, -1)
	if len(all) != 1 {
		return "", false, fmt.Errorf("the record runs the %s gate %d times", gate, len(all))
	}
	return all[0][1], all[0][2] == "PASS", nil
}

// glpAlone is the result of the alone run of a test for a gate, "none" without one.
func glpAlone(alone, gate, test string) (string, error) {
	runs := glpRunOf(alone, "run", gate+" "+test+"\n")
	if len(runs) == 0 {
		return "none", nil
	}
	run := runs[0]
	if len(runs) != 1 || !strings.Contains(run, "\ncommit: "+glpE+"\n") || !strings.Contains(run, "count=3") {
		return "", fmt.Errorf("%s of the %s gate has %d alone runs, want one of three on E", test, gate, len(runs))
	}
	exit, passes, fails := glpExit.FindAllString(run, -1), strings.Count(run, "\n--- PASS: "+test+" ("), strings.Count(run, "\n--- FAIL: "+test+" (")
	switch got := fmt.Sprintf("%v %d %d", exit, passes, fails); got {
	case "[exit: 0] 3 0":
		return "passed 3 of 3", nil
	case "[exit: 1] 0 3":
		return "failed 3 of 3", nil
	case "[exit: 1] 0 1": // the run ended at its first failure
		return "exited 1", nil
	default:
		return "", fmt.Errorf("the alone run of %s for the %s gate gives exit, passes and failures %s", test, gate, got)
	}
}

// glpFailures lists each test that failed in the record: its name, the gates it failed in
// and its alone runs for the test and the coverage gate.
func glpFailures(rec, alone string) (rows []string, err error) {
	in := map[string][]string{}
	for _, gate := range []string{"test", "coverage", "budget"} {
		text, passed, err := glpGateText(rec, gate)
		if err != nil || passed {
			return nil, errors.Join(err, fmt.Errorf("the %s gate does not fail once", gate))
		}
		for _, m := range regexp.MustCompile(glpFailedLine).FindAllStringSubmatch(text, -1) {
			in[m[1]] = append(in[m[1]], gate)
		}
	}
	if n := len(regexp.MustCompile(`(?m)^harness-gate: FAIL `).FindAllString(rec, -1)); n != 3 {
		return nil, fmt.Errorf("%d gates fail, want test, coverage and budget", n)
	}
	due := 0
	for test, gates := range in {
		row := []string{test, strings.Join(gates, " ")}
		for _, gate := range []string{"test", "coverage", "budget"} {
			got, err := glpAlone(alone, gate, test)
			if err != nil {
				return nil, err
			}
			ran := got != "none"
			if ran != (slices.Contains(gates, gate) && gate != "budget") {
				return nil, fmt.Errorf("%s failed in %v, and its alone run for the %s gate is %q", test, gates, gate, got)
			}
			if ran {
				due++
			}
			if gate != "budget" {
				row = append(row, got)
			}
		}
		rows = append(rows, strings.Join(row, " | "))
	}
	if n := len(glpRunOf(alone, "run", "")); n != due {
		return nil, fmt.Errorf("the alone file has %d runs, the failed tests account for %d", n, due)
	}
	slices.Sort(rows)
	return rows, nil
}

func (w *glpWorld) failures() (rec string, rows []string, err error) {
	rec, err1 := w.read(glpWin)
	alone, err2 := w.read("alone-" + glpWin)
	if err := errors.Join(err1, err2); err != nil {
		return "", nil, err
	}
	rows, err = glpFailures(rec, alone)
	return rec, rows, errors.Join(err, glpSealed(rec))
}

func (w *glpWorld) failedAre(t *godog.Table) error {
	_, got, err := w.failures()
	if err != nil {
		return err
	}
	var want []string
	for _, r := range t.Rows[1:] {
		var cells []string
		for _, c := range r.Cells {
			cells = append(cells, c.Value)
		}
		w.answers = append(w.answers, cells)
		want = append(want, strings.Join(cells[:4], " | "))
	}
	slices.Sort(want)
	return sabSame("the failed tests", got, want...)
}

// answered: every answer of the table is one its evidence bears out (P-258 (3)).
func (w *glpWorld) answered() error {
	rec, _, err := w.failures()
	if err != nil {
		return err
	}
	budget, _, err := glpGateText(rec, "budget")
	errs := []error{err}
	for _, a := range w.answers {
		if sha, ok := strings.CutPrefix(a[4], "repaired by "); ok {
			errs = append(errs, w.onMain(sha))
			continue
		}
		errs = append(errs, glpAnswer(a, budget))
	}
	return errors.Join(errs...)
}

// glpP95 is the one error a budget may be pending for; glpBudgetLog is what the budget test
// logs whether it passes or fails.
var (
	glpP95       = regexp.MustCompile(`^\s+budget_test\.go:\d+: p95 = \S+ over \d+ searches, over the budget of 3s$`)
	glpBudgetLog = regexp.MustCompile(`^\s+(corpus_test\.go:\d+: tree(: \d+ files \(\d+ hidden\), .* written in \S+| read once in \S+)|budget_test\.go:\d+: (n=\d+ p50=\S+ p95=\S+ max=\S+ lines=\d+ \(budget 3s\)|ns/op \d+ over \d+ searches \(\S+\)|Linux baseline \d+ ns/op .*: not compared on windows \(non-blocking\)))$`)
)

// glpAnswer judges an answer that names no repair: a test set aside passed alone for every
// gate it failed in, and the pending budget failed by its p95 lines alone.
func glpAnswer(a []string, budget string) error {
	switch test, gates, runs := a[0], a[1], a[2:4]; {
	case a[4] == "set aside" && slices.Contains(runs, "passed 3 of 3") && !slices.ContainsFunc(runs, func(r string) bool { return r != "passed 3 of 3" && r != "none" }):
		return nil
	case a[4] == "pending" && gates == "budget":
		_, block, _ := strings.Cut(budget, "--- FAIL: "+test+" (")
		parts, over := 0, 0
		for _, l := range strings.Split(block, "\n")[1:] {
			if !strings.HasPrefix(l, " ") {
				break
			}
			switch {
			case strings.HasPrefix(strings.TrimSpace(l), "--- FAIL: "+test+"/") && parts == over:
				parts++
			case glpP95.MatchString(l) && over == parts-1:
				over++
			case !glpBudgetLog.MatchString(l):
				return fmt.Errorf("%s fails by %q too", test, l)
			}
		}
		if parts == 0 || parts != over || strings.Contains(budget, "panic:") {
			return fmt.Errorf("%s has %d failed parts and %d p95 lines over the budget, want one line for each part and no panic", test, parts, over)
		}
		return nil
	}
	return fmt.Errorf("%s: its runs %v do not bear out %q", a[0], a[1:4], a[4])
}

func (w *glpWorld) repairedPass() error {
	n := 0
	errs := []error{ptsZero(w.repaired)}
	for _, a := range w.answers {
		if strings.HasPrefix(a[4], "repaired by ") {
			n++
			errs = append(errs, glpPassed(w.repaired.out, a[0]))
		}
	}
	if n != 3 {
		errs = append(errs, fmt.Errorf("%d tests are repaired, the command runs 3", n))
	}
	return errors.Join(errs...)
}

// glpPassed: go test's -v output has three passes of the test, and no skip in it.
func glpPassed(out, test string) error {
	if n := strings.Count("\n"+out, "\n--- PASS: "+test+" ("); n != 3 || regexp.MustCompile(`--- SKIP: `+test+`[ /]`).MatchString(out) {
		return fmt.Errorf("%s passes %d times, want three and no skip", test, n)
	}
	return nil
}

// ---- scenario 1 ----

func (w *glpWorld) listMerged() error {
	out, err := w.s.git("ls-tree", "-r", "--name-only", glpM, "--", glpRuns)
	for _, f := range strings.Fields(out) {
		if strings.Contains(f, glpE[:7]) {
			w.merged = append(w.merged, strings.TrimPrefix(f, glpRuns+"/"))
		}
	}
	return err
}

func (w *glpWorld) mergedRecord(t *godog.Table) error {
	rec, err := w.s.git("show", glpM+":"+glpRuns+"/"+glpWin)
	if err != nil {
		return err
	}
	errs := []error{glpSealed(rec)}
	lines := strings.Split(strings.ReplaceAll(rec, "\r\n", "\n"), "\n")
	for _, want := range glpColumn(t) {
		if !slices.Contains(lines, want) {
			errs = append(errs, fmt.Errorf("%s has no line %q", glpWin, want))
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) noProof() error {
	b, err1 := w.block("Lanes")
	sec, err2 := w.section("Lanes", "#### E "+glpE[:7])
	return errors.Join(err1, err2, glpNoProof(b, sec))
}

// glpNoProof: the section of E gives its record the mark of ended tries, and neither it nor a
// line that names a file of E calls one qualifying.
func glpNoProof(lanes, sec string) error {
	var errs []error
	if !slices.ContainsFunc(strings.Split(sec, "\n"), func(l string) bool {
		return strings.Contains(l, "`"+glpWin+"`") && strings.Contains(l, "`"+glpEnded+"`")
	}) {
		errs = append(errs, fmt.Errorf("the block does not mark %s %q", glpWin, glpEnded))
	}
	if strings.Contains(sec, "qualifying") {
		errs = append(errs, errors.New("the section of E calls a record qualifying"))
	}
	for _, l := range strings.Split(lanes, "\n") {
		if strings.Contains(l, "qualifying") && strings.Contains(l, "-"+glpE[:7]+"-") {
			errs = append(errs, fmt.Errorf("the block calls a record of E qualifying: %q", l))
		}
	}
	return errors.Join(errs...)
}

// ended: the block's sections on a commit give its lane records these final marks.
func (w *glpWorld) ended(sha string, t *godog.Table) error {
	sec, err := w.section("Lanes", "#### E "+sha+" ")
	if err != nil {
		return err
	}
	var rows [][2]string
	for _, r := range t.Rows {
		rows = append(rows, [2]string{r.Cells[0].Value, r.Cells[1].Value})
	}
	return glpFinal(sec, sha, w.stage("win", "wsl", "lanerun-win", "lanerun-wsl")[sha], rows)
}

// glpFinal reads one commit's sections: each of its records and rehearsals is in rows, and has that mark in
// its own row of the "Final mark" table or, with no such row, in the status line, behind its
// name. "WSL" stands for a lane with no run: no file, no attempt, and "not run" as its status.
func glpFinal(sec, sha string, files []string, rows [][2]string) error {
	var errs []error
	marks := map[string][]string{}
	final := false
	lane := map[string]string{"win": "Windows", "wsl": "WSL"}
	for _, l := range strings.Split(sec, "\n") {
		if !strings.HasPrefix(l, "|") {
			final = false
			continue
		}
		c := strings.Split(strings.TrimSuffix(strings.TrimPrefix(l, "| "), " |"), " | ")
		if c[len(c)-1] == "Final mark" {
			final = true
			continue
		}
		if m := glpFile.FindStringSubmatch(strings.Trim(c[0], "`")); final && len(c) == 6 && m != nil && (c[1] == "record" || c[1] == "rehearsal") {
			if m[3] != sha || c[2] != lane[m[2]] {
				errs = append(errs, fmt.Errorf("the sections of %s list a record of another commit or lane: %q", sha, l))
			}
			marks[m[0]] = append(marks[m[0]], c[5])
		}
	}
	listed := map[string]bool{}
	for _, r := range rows {
		listed[r[0]] = true
		if r[0] == "WSL" {
			some := slices.ContainsFunc(files, func(f string) bool { return strings.Contains(f, "wsl-") })
			status := regexp.MustCompile("(?m)\\bWSL(?: 0 of 3)?:(?:\\*\\*)? " + regexp.QuoteMeta(r[1])).MatchString(sec)
			none := regexp.MustCompile("WSL 0 of 3|WSL:\\*\\* `not run`, 0 of 3").MatchString(sec)
			if some || !status || !none || regexp.MustCompile(`WSL [1-9]\d* of 3`).MatchString(sec) {
				errs = append(errs, fmt.Errorf("WSL on %s: a file %v, the status %s %v, 0 of 3 attempts alone %v", sha, some, r[1], status, none))
			}
			continue
		}
		if !slices.Contains(files, r[0]) {
			errs = append(errs, fmt.Errorf("runs/ has no %s", r[0]))
		}
		got := marks[r[0]]
		if len(got) == 0 && strings.Contains(sec, "`"+r[0]+"`: "+r[1]) {
			got = []string{r[1]}
		}
		if !slices.Equal(got, []string{r[1]}) {
			errs = append(errs, fmt.Errorf("%s is marked %q, want %q once", r[0], got, r[1]))
		}
	}
	for _, f := range files {
		if (strings.HasPrefix(f, "win-") || strings.HasPrefix(f, "wsl-")) && !listed[f] {
			errs = append(errs, fmt.Errorf("the record %s has no expected mark", f))
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) prMerged() error {
	out, err := w.s.gh("pr", "view", strconv.Itoa(glpPR), "--repo", mcrSlug, "--json", "state,mergeCommit")
	if err != nil {
		return err
	}
	var pr struct {
		State       string
		MergeCommit struct{ Oid string }
	}
	if err := glpJSON(out, &pr); err != nil {
		return err
	}
	if pr.State != "MERGED" || pr.MergeCommit.Oid != glpM {
		return fmt.Errorf("PR #%d is %s with the merge commit %q, want MERGED with %s", glpPR, pr.State, pr.MergeCommit.Oid, glpM)
	}
	return w.onMain(glpM)
}

func (w *glpWorld) onMain(sha string) error {
	_, err := w.s.git("merge-base", "--is-ancestor", sha, "origin/main")
	return err
}

// recordsOf: the lane records of a commit are sealed and say whose they are.
func (w *glpWorld) recordsOf(sha string) error {
	b, err := w.block("Lanes")
	if err != nil {
		return err
	}
	full, err := w.s.git("rev-parse", sha+"^{commit}")
	if err != nil {
		return err
	}
	fs := w.stage("win", "wsl")[sha]
	if len(fs) == 0 {
		return fmt.Errorf("%s has no lane record", sha)
	}
	var errs []error
	for _, f := range fs {
		text, err := w.read(f)
		if err != nil {
			return err
		}
		if err := glpSealed(text); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
		}
		errs = append(errs, glpHolds("Lanes", b, []string{f}), glpHolds(f, text, []string{"commit: " + strings.TrimSpace(full), f}))
	}
	return errors.Join(errs...)
}

// ---- git ----

func (w *glpWorld) readDiffs() (err error) {
	if w.sDiff, err = w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", glpS+"~1", glpS); err != nil {
		return err
	}
	w.mDiff, err = w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", glpM+"~1", glpM)
	return err
}

// glpOf is one file's part of a diff.
func glpOf(diff, path string) string {
	for _, d := range strings.Split("\n"+diff, "\ndiff --git ") {
		if strings.HasPrefix(d, "a/"+path+" ") {
			return d
		}
	}
	return ""
}

func glpChanges(diff string, sign byte) (out []string) {
	for _, l := range strings.Split(diff, "\n") {
		if l != "" && l[0] == sign && !strings.HasPrefix(l, "+++ ") && !strings.HasPrefix(l, "--- ") {
			out = append(out, l[1:])
		}
	}
	return out
}

func (w *glpWorld) entriesRemoved(t *godog.Table) error {
	d := glpOf(w.sDiff, glpPins) + "\n" + glpOf(w.mDiff, glpPins)
	if add := glpChanges(d, '+'); len(add) != 0 {
		return fmt.Errorf("the coverage.go diffs add lines:\n%s", strings.Join(add, "\n"))
	}
	var want []string
	for _, p := range glpColumn(t) {
		want = append(want, `"`+glpMod+p+`":`)
	}
	return glpHolds("the removed lines", strings.Join(glpChanges(d, '-'), "\n"), want)
}

var (
	glpFunc   = regexp.MustCompile(`^func (Test\w+)\(`)
	glpSkip   = regexp.MustCompile(`\bt\.(Skip|Skipf|SkipNow)\(`)
	glpBudget = regexp.MustCompile(`^\s*(?:const |var )?(\w*[bB]udget\w*)\s*(?:[\w.]+\s*)?=`)
)

// glpLoosens refuses a diff that adds a skip, or removes a test or a budget constant or
// gives one another value. A test or constant that only moved is in both signs.
func glpLoosens(diff string) error {
	var errs []error
	add := glpChanges(diff, '+')
	for _, l := range add {
		if glpSkip.MatchString(l) {
			errs = append(errs, fmt.Errorf("the diff adds %q", l))
		}
	}
	for _, l := range glpChanges(diff, '-') {
		if m := glpFunc.FindStringSubmatch(l); m != nil && !slices.ContainsFunc(add, func(a string) bool { return strings.HasPrefix(a, m[0]) }) {
			errs = append(errs, fmt.Errorf("the diff removes %s", m[1]))
		}
		if m := glpBudget.FindStringSubmatch(l); m != nil && !slices.Contains(add, l) {
			errs = append(errs, fmt.Errorf("the diff changes the budget %s: %q", m[1], l))
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) absent(pattern, path, rev string) error {
	r, err := w.s.run(w.s.root, nil, "git", "grep", "-n", "-e", pattern, rev, "--", path)
	if err == nil && (r.code != 1 || r.out != "") {
		err = fmt.Errorf("%s exits %d, want 1 and no line:\n%s", r.line, r.code, r.out)
	}
	return err
}

func (w *glpWorld) ancestors(list, of string) error {
	var errs []error
	for _, a := range regexp.MustCompile(`[0-9a-f]{8}`).FindAllString(list, -1) {
		r, err := w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", a, of)
		errs = append(errs, err, ptsZero(r))
	}
	return errors.Join(errs...)
}

// evidenceCommit: Forge's one-parent commit that changes the evidence README alone, and
// whose README, unlike its parent's, holds the last of the entries.
func (w *glpWorld) evidenceCommit(sha, entries string) error {
	who, err1 := w.s.git("log", "-1", "--format=%ae %P", sha)
	names, err2 := w.s.git("diff", "--name-status", sha+"^", sha)
	now, err3 := w.s.git("show", sha+":"+glpDoc)
	before, err4 := w.s.git("show", sha+"^:"+glpDoc)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	if f := strings.Fields(who); len(f) != 2 || f[0] != "forge-engineer@local" {
		return fmt.Errorf("%s is no one-parent commit of forge-engineer@local: %s", sha, who)
	}
	if strings.TrimSpace(names) != "M\t"+glpDoc {
		return fmt.Errorf("%s changes more than the evidence README:\n%s", sha, names)
	}
	want := strings.Split(strings.Trim(entries, `"`), `" and "`)
	if now == before {
		return fmt.Errorf("%s adds nothing to the README", sha)
	}
	return glpHolds("the README at "+sha, now, want)
}

func (w *glpWorld) filesAre(want []string, keep func(string) bool) error {
	var got []string
	for _, f := range w.files {
		if keep(f) {
			got = append(got, f)
		}
	}
	slices.Sort(got)
	return sabSame("the files", got, slices.Sorted(slices.Values(want))...)
}

func (w *glpWorld) unchanged(path string) error {
	d, err := w.s.git("diff", "--name-only", "origin/main..."+glpHead, "--", path)
	if err == nil && d != "" {
		err = fmt.Errorf("the PR changes:\n%s", d)
	}
	return err
}

// ---- scenario 4 ----

func (w *glpWorld) listChanged() error {
	out, err := w.s.git("diff", "--name-status", "--no-renames", "origin/main..."+glpHead)
	w.changed = strings.Split(strings.TrimSpace(out), "\n")
	return err
}

func (w *glpWorld) onlyAllowed(t *godog.Table) error {
	var alone []string
	var errs []error
	for _, l := range w.changed {
		st, path, _ := strings.Cut(l, "\t")
		if st == "M" && (path == glpDoc || path == "src/go/loader/loader_test.go") {
			continue
		}
		name, in := strings.CutPrefix(path, glpRuns+"/")
		if st != "A" || !in || !glpFile.MatchString(name) {
			errs = append(errs, fmt.Errorf("the PR changes %q", l))
		}
		if strings.HasPrefix(name, "alone-gatetest-") {
			alone = append(alone, name)
		}
	}
	return errors.Join(append(errs, sabSame("the alone-gatetest- files", alone, glpColumn(t)...))...)
}

func (w *glpWorld) oneParagraph() error {
	out, err := w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", "origin/main..."+glpHead, "--", glpDoc)
	if err != nil {
		return err
	}
	add := slices.DeleteFunc(glpChanges(out, '+'), func(l string) bool { return strings.TrimSpace(l) == "" })
	if len(add) != 1 || len(glpChanges(out, '-')) != 0 || !strings.HasPrefix(add[0], "The code of Stage 3.12 (Operator Test Gate Commit on Main) is proved on both lanes by Stage 3.13 (P-78)") {
		return fmt.Errorf("the README change is not the one paragraph:\n%s", out)
	}
	return nil
}

func (w *glpWorld) added(prefix string) (out []string) {
	for _, l := range w.changed {
		if name, ok := strings.CutPrefix(l, "A\t"+glpRuns+"/"); ok && strings.HasPrefix(name, prefix) {
			out = append(out, name)
		}
	}
	return out
}

const (
	// glpP52 is the one command of a gatetest- log (P-52, P-124 (3)).
	glpP52 = `GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...`

	glpNotRerun = "`recorded, not rerun (P-194 (9))`"

	glpPassing = "passing"
	glpFailing = "non-passing"
	glpOutside = "failures outside the diff only (P-194 (9))"
)

var (
	glpLogVerdict = regexp.MustCompile("[vV]erdict:? (?:\\*\\*)?`?(non-passing|passing|failures outside the diff only \\(P-194 \\(9\\)\\))")
	glpFailed     = regexp.MustCompile(`(?m)^--- FAIL: (Test\w+)`)
	glpNoResult   = regexp.MustCompile(`(?m)^panic: |\[(?:build|setup) failed\]`)
)

// glpLogged is the text of a gatetest- log's own P-124 (4) entry in the block: it opens at the
// line that files the log and ends at the next such line, paragraph or heading.
func glpLogged(block, log string) (string, error) {
	files := regexp.MustCompile(`^\s*- (?:\*\*P-124 \(4\) entry[,:] |File: |log: )[^\n]*?gatetest-[0-9a-f]{7}-\d{8}T\d{4}Z\.txt`)
	var found []string
	in := false
	for _, l := range strings.Split(block, "\n") {
		if at := files.FindString(l); at != "" {
			// A log under E:\work\lanes is the run's own, not yet filed.
			in = strings.HasSuffix(at, log) && !strings.HasSuffix(at, "alone-"+log) && !strings.Contains(at, `E:\work\lanes`)
			if in {
				found = append(found, "")
			}
		} else if strings.HasPrefix(l, "**") || strings.HasPrefix(l, "#") || strings.TrimSpace(l) == "---" {
			in = false
		}
		if in {
			found[len(found)-1] += l + "\n"
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%s has %d P-124 (4) entries, want one", log, len(found))
	}
	return found[0], nil
}

// glpClassed holds a gatetest- log to the verdict of its entry (P-124 (3), P-194 (9)). own is
// the tests that failed in it and are declared in a file of the stage's own diff; seen is the
// entries of the block Other failures seen.
func glpClassed(log, text, block, verdict string, seen []glpNoted, own func([]string) ([]string, error)) error {
	entry, err := glpLogged(block, log)
	if err != nil {
		return err
	}
	var errs []error
	if m := glpLogVerdict.FindStringSubmatch(entry); m == nil || m[1] != verdict {
		errs = append(errs, fmt.Errorf("the entry of %s gives the verdict %q, want %q", log, m, verdict))
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); !strings.Contains(strings.ToLower(entry), sum) {
		errs = append(errs, fmt.Errorf("the entry of %s does not give the SHA-256 %s of the committed log", log, sum))
	}
	sha := regexp.MustCompile(`(?m)^commit: ([0-9a-f]{40})\r?$`).FindStringSubmatch(text)
	if sha == nil || !strings.HasPrefix(log, "gatetest-"+sha[1][:7]+"-") || !strings.Contains(block, sha[1]) {
		return errors.Join(append(errs, fmt.Errorf("%s is of the commit %q, which is not its name's or not in the block", log, sha))...)
	}
	errs = append(errs, glpQuotes(log, text, entry))
	passes := glpGatetest(text, sha[1])
	switch verdict {
	case glpPassing:
		errs = append(errs, passes)
	case glpFailing, glpOutside:
		var failed []string
		for _, m := range glpFailed.FindAllStringSubmatch(text, -1) {
			failed = append(failed, m[1])
		}
		if passes == nil || len(failed) == 0 {
			errs = append(errs, fmt.Errorf("%s is called %q, and passes or names no failed test", log, verdict))
		}
		if verdict == glpFailing {
			break
		}
		errs = append(errs, glpOutsideOnly(log, text, sha[1], seen))
		in, err := own(failed)
		if err != nil || len(in) != 0 {
			errs = append(errs, fmt.Errorf("%s: %v failed in the stage's own diff: %w", log, in, err))
		}
	default:
		errs = append(errs, fmt.Errorf("P-124 (4) has no verdict %q", verdict))
	}
	return errors.Join(errs...)
}

// glpQuotes: the entry of a gatetest- log quotes its commit, tree, ended and last lines and
// each failure line (P-124 (4)).
func glpQuotes(log, text, entry string) error {
	l := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	if len(l) < 5 {
		return fmt.Errorf("%s has %d lines", log, len(l))
	}
	due := []string{l[1], l[2], l[len(l)-2], l[len(l)-1]}
	for _, s := range l {
		if strings.HasPrefix(s, "--- FAIL: ") {
			due = append(due, s)
		}
	}
	var errs []error
	for _, s := range due {
		if !strings.Contains(entry, s) {
			errs = append(errs, fmt.Errorf("the entry of %s does not quote its line %q", log, s))
		}
	}
	return errors.Join(errs...)
}

// glpOutsideOnly holds a log to P-194 (9): its lines are complete and end in exit: 1, each
// package that fails names a failed test of its own, nothing died without a result, and the
// block Other failures seen records each failure of this log as not rerun.
func glpOutsideOnly(log, text, sha string, seen []glpNoted) error {
	out, err := glpLogLines(text, sha, 1)
	if err != nil {
		return fmt.Errorf("%s: %w", log, err)
	}
	var errs []error
	if m := glpNoResult.FindString(text); m != "" {
		errs = append(errs, fmt.Errorf("%s holds %q, which P-194 (9) does not set aside", log, m))
	}
	packages, names := 0, 0
	for _, l := range out {
		switch {
		case strings.HasPrefix(l, "--- FAIL: "):
			names++
			test := strings.Fields(l)[2]
			if !slices.ContainsFunc(seen, func(e glpNoted) bool {
				return e.test == test && e.record == log && e.verdict == glpNotRerun && strings.Contains(e.text, l)
			}) {
				errs = append(errs, fmt.Errorf("the block Other failures seen has no entry of %s in %s with %q that is %s", test, log, l, glpNotRerun))
			}
		case strings.HasPrefix(l, "FAIL\t"):
			packages++
			if names == 0 {
				errs = append(errs, fmt.Errorf("%s names no failed test for %q", log, l))
			}
			names = 0
		case strings.HasPrefix(l, "ok  \t"), strings.HasPrefix(l, "?"):
			if names != 0 {
				errs = append(errs, fmt.Errorf("%s has a failed test before %q", log, l))
			}
			names = 0
		}
	}
	if packages == 0 || names != 0 {
		errs = append(errs, fmt.Errorf("%s has %d failed packages, and %d failed tests of no package", log, packages, names))
	}
	return errors.Join(errs...)
}

// gatetestsClassed: the PR's gatetest- logs are those of the table, each with its verdict.
func (w *glpWorld) gatetestsClassed(t *godog.Table) error {
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	seen, err := w.seen()
	if err != nil {
		return err
	}
	own, err := w.ownFiles()
	if err != nil {
		return err
	}
	errs := []error{sabSame("the gatetest- logs", w.added("gatetest-"), slices.Sorted(slices.Values(glpColumn(t)))...)}
	for _, r := range t.Rows {
		text, err := w.read(r.Cells[0].Value)
		if err != nil {
			return err
		}
		errs = append(errs, glpClassed(r.Cells[0].Value, text, b, r.Cells[1].Value, seen, func(tests []string) (in []string, err error) {
			for _, name := range tests {
				out, err := w.s.git("grep", "-l", "-E", "^func "+name+`\(`, glpHead, "--", "*_test.go")
				if err != nil {
					return nil, err
				}
				for _, f := range strings.Fields(out) {
					if slices.Contains(own, strings.TrimPrefix(f, glpHead+":")) {
						in = append(in, name)
					}
				}
			}
			return in, nil
		}))
	}
	return errors.Join(errs...)
}

// ownFiles are the files of the stage's combined diff (P-78 (4)): S's and the main repairs'.
func (w *glpWorld) ownFiles() ([]string, error) {
	repairs, err := w.mainRepairs()
	if err != nil {
		return nil, err
	}
	var own []string
	for _, sha := range append(repairs, glpS) {
		out, err := w.s.git("diff", "--name-only", sha+"^", sha)
		if err != nil {
			return nil, err
		}
		own = append(own, strings.Fields(out)...)
	}
	return own, nil
}

// glpEntries splits the evidence where a line starts a bullet, a bold line or a heading.
func glpEntries(text string) []string {
	return regexp.MustCompile(`(?m)^(?:- |\*\*|#)`).Split(text, -1)
}

// glpNoted is one test's entry in the block Other failures seen (P-194).
type glpNoted struct{ test, record, gates, verdict, text string }

var (
	glpNotedRecord = regexp.MustCompile("^- \\*\\*`((?:win|wsl)-[0-9a-f]{7}-\\d{8}T\\d{4}Z\\.txt)`")
	glpNotedTest   = regexp.MustCompile("^(  )?- \\*\\*`(Test\\w+)`\\*\\* \\(([^)]*)\\)(?:, in `([^`]+)`)?: (\\*\\*[^*]+\\*\\*|`[^`]+`)")
	glpSetAside    = regexp.MustCompile(`^\*\*set aside: passed alone 3 of 3 \(P-194 \([23]\), \(8\)\)\*\*$`)
)

// glpNotedIn reads the block's entries. An entry under a record's bullet is of that record; one
// of the top level names its own.
func glpNotedIn(block string) (all []glpNoted) {
	record, open, nested := "", false, false
	for _, l := range strings.Split(block, "\n") {
		top := strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "#")
		if top {
			record = ""
			if m := glpNotedRecord.FindStringSubmatch(l); m != nil {
				record = m[1]
			}
		}
		if top || nested && strings.HasPrefix(l, "  - ") {
			open = false
		}
		if m := glpNotedTest.FindStringSubmatch(l); m != nil && (m[1] == "") == (m[4] != "") {
			of := m[4]
			if of == "" {
				of = record
			}
			open, nested = true, m[1] != ""
			all = append(all, glpNoted{test: m[2], record: of, gates: m[3], verdict: m[5]})
		}
		if open {
			all[len(all)-1].text += l + "\n"
		}
	}
	return all
}

func (w *glpWorld) seen() ([]glpNoted, error) {
	b, err := w.block("Other failures seen (P-194)")
	if err != nil {
		return nil, err
	}
	all := glpNotedIn(b)
	if len(all) == 0 {
		return nil, errors.New("the block Other failures seen has no entry")
	}
	return all, nil
}

// glpGaps is the plan gap sections of the PR body, settled or not.
func glpGaps(body string) (gaps []string) {
	head := regexp.MustCompile(`^### (?:Plan|Settled plan) gaps?\b`)
	in := false
	md := plpParseMD(body)
	for i, l := range md.lines {
		if !md.inFence[i] && (regexp.MustCompile(`^#{1,3} `).MatchString(l) || strings.HasPrefix(l, "Evidence comment ")) {
			if in = head.MatchString(l); in {
				gaps = append(gaps, "")
			}
		}
		if in {
			gaps[len(gaps)-1] += l + "\n"
		}
	}
	return gaps
}

// glpAloneRun is one section of an alone- file; from and to are its lines in the file.
type glpAloneRun struct {
	gate, test string
	from, to   int
	passed     bool
}

func glpAloneRuns(text string) (runs []glpAloneRun, err error) {
	l := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	opens := regexp.MustCompile(`^run: (\S+) (Test\w+)$`)
	for i, s := range l {
		if m := opens.FindStringSubmatch(s); m != nil {
			runs = append(runs, glpAloneRun{gate: m[1], test: m[2], from: i + 1})
		} else if i == 0 || strings.HasPrefix(s, "run: ") {
			return nil, fmt.Errorf("line %d opens no section: %q", i+1, s)
		}
		runs[len(runs)-1].to = i + 1
	}
	for i, r := range runs {
		part := strings.Join(l[r.from-1:r.to], "\n")
		passes := strings.Count(part, "\n--- PASS: "+r.test+" (")
		fails := regexp.MustCompile(`(?m)^(?:--- FAIL|FAIL|panic:)`).MatchString(part)
		switch exits := glpExit.FindAllString(part, -1); {
		case slices.Equal(exits, []string{"exit: 0"}) && passes == 3 && !fails:
			runs[i].passed = true
		case !slices.Equal(exits, []string{"exit: 1"}) || !fails:
			return nil, fmt.Errorf("the section of %s for the %s gate has the exits %q with %d passes, failures: %v", r.test, r.gate, exits, passes, fails)
		}
	}
	return runs, nil
}

// glpInGap: the plan gap names the alone- file and the test, and places the section by its
// number or its lines, which only a file of one section may leave out.
func glpInGap(gap, file string, runs []glpAloneRun, n int) bool {
	r := runs[n]
	named := regexp.MustCompile(`\b` + r.test + `\b`)
	if !strings.Contains(gap, "`"+file+"`") || !named.MatchString(gap) {
		return false
	}
	if len(runs) == 1 {
		return true
	}
	var others []string
	for _, o := range runs {
		if o.test != r.test {
			others = append(others, o.test)
		}
	}
	other := regexp.MustCompile(`\b(?:` + strings.Join(append(others, "$^"), "|") + `)\b`)
	place := regexp.MustCompile(fmt.Sprintf(`\bsections? (?:\d+(?:, | and ))*%d\b|\b%d(?:-| to )%d\b`, n+1, r.from, r.to))
	for _, e := range glpEntries(gap) {
		if named.MatchString(e) && !other.MatchString(e) && place.MatchString(e) {
			return true
		}
		// Of an entry on several tests, what follows this test's name is its own.
		for _, at := range named.FindAllStringIndex(e, -1) {
			own := e[at[1]:]
			if next := other.FindStringIndex(own); next != nil {
				own = own[:next[0]]
			}
			if place.MatchString(own) {
				return true
			}
		}
	}
	return false
}

// glpOwnRepairs are P-219 (5)'s four tests, which the stage may repair without a plan gap.
var glpOwnRepairs = []string{"TestEveryReasonHasAStatus", "TestCataloguesEqualCommittedFiles", "TestRunWritesTheCataloguesIntoOut", "TestReleaseWebServesTheCatalogue"}

// glpUnentered is the sections of an alone- file with no entry where P-78 wants it: for a test
// that passed alone, in the block Other failures seen, under its record and gate; for one that
// failed alone, in a plan gap or, for one of glpOwnRepairs, in the block Main repairs.
func glpUnentered(file, text string, seen []glpNoted, gaps []string, repairs string) (out []string, err error) {
	runs, err := glpAloneRuns(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	record := strings.TrimPrefix(file, "alone-")
	for n, r := range runs {
		what := fmt.Sprintf("%s: %s %s", file, r.gate, r.test)
		aside := slices.ContainsFunc(seen, func(e glpNoted) bool {
			if e.test != r.test || e.record != record || !strings.Contains(e.gates, "`"+r.gate+"`") {
				return false
			}
			if strings.HasPrefix(record, "gatetest-") { // P-208 (5): the run sets nothing aside
				return e.verdict == glpNotRerun && strings.Contains(e.text, "`"+file+"`")
			}
			return glpSetAside.MatchString(e.verdict)
		})
		if !slices.ContainsFunc(runs, func(o glpAloneRun) bool { return o.test == r.test && !o.passed }) {
			if !aside {
				out = append(out, what+", which passed, has no entry in Other failures seen")
			}
			continue
		}
		repaired := slices.Contains(glpOwnRepairs, r.test) && slices.ContainsFunc(glpEntries(repairs), func(e string) bool {
			return strings.Contains(e, file) && regexp.MustCompile(`\brun: `+r.gate+` `+r.test+`\b`).MatchString(e)
		})
		switch {
		case aside || slices.ContainsFunc(seen, func(e glpNoted) bool {
			return e.test == r.test && e.record == record && glpSetAside.MatchString(e.verdict)
		}):
			out = append(out, what+" is set aside, and the test failed alone")
		case !repaired && !slices.ContainsFunc(gaps, func(g string) bool { return glpInGap(g, file, runs, n) }):
			out = append(out, what+", of a test that failed alone, has no entry in a plan gap")
		}
	}
	return out, nil
}

func (w *glpWorld) aloneEntered() error {
	seen, err := w.seen()
	if err != nil {
		return err
	}
	repairs, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	gaps, files := glpGaps(w.body), w.added("alone-")
	if len(files) == 0 {
		return errors.New("the PR adds no alone- file")
	}
	var missing []string
	for _, f := range files {
		text, err := w.read(f)
		if err != nil {
			return err
		}
		m, err := glpUnentered(f, text, seen, gaps, repairs)
		if err != nil {
			return err
		}
		missing = append(missing, m...)
	}
	if len(missing) != 0 {
		return fmt.Errorf("alone runs without their entry:\n%s", strings.Join(missing, "\n"))
	}
	return nil
}

// mainRepairs are the PR's own commits that change a file outside the evidence folder.
func (w *glpWorld) mainRepairs() ([]string, error) {
	if w.repairs != nil {
		return w.repairs, nil
	}
	out, err := w.s.git("log", "--first-parent", "--no-merges", "--format=%H", "origin/main.."+glpHead, "--", ":/", ":(exclude,top)docs/stories/harness-DSH-M1/evidence")
	if err != nil {
		return nil, err
	}
	if w.repairs = strings.Fields(out); len(w.repairs) == 0 {
		return nil, errors.New("the PR has no main-repair commit")
	}
	return w.repairs, nil
}

var (
	glpLabel  = regexp.MustCompile("^(?:- )?\\*\\*(.+?)\\*\\*(?: `[0-9a-f]{40}`)?")
	glpHash   = regexp.MustCompile("`([0-9a-f]{40})`")
	glpReason = regexp.MustCompile(`(?:\b(?:Reason|Cause)\b[^\n.:]*[.:]\*{0,2}|Main repair by) \S[^\n]*`)
)

// glpRepairEntries are the entries of the block that name the commit as their own repair: a
// bullet whose bold label ends in its hash, or a paragraph with that label or a "Repair
// commit" bullet of it.
func glpRepairEntries(block, sha string) (out []string) {
	lines := strings.Split(block, "\n")
	para := func(l string) bool {
		return strings.HasPrefix(l, "**") || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "---")
	}
	for i, l := range lines {
		m := glpLabel.FindStringSubmatch(l)
		if m == nil || !regexp.MustCompile(`(?i)commit|fix|correction`).MatchString(m[1]) {
			continue
		}
		if h := glpHash.FindAllStringSubmatch(m[0], -1); len(h) == 0 || h[len(h)-1][1] != sha {
			continue
		}
		from, ends := i, para
		if strings.HasPrefix(l, "- **Repair commit") {
			for from > 0 && !para(lines[from]) {
				from--
			}
		} else if strings.HasPrefix(l, "- ") {
			ends = func(l string) bool { return l != "" && l[0] != ' ' }
		}
		to := i + 1
		for to < len(lines) && !ends(lines[to]) {
			to++
		}
		out = append(out, strings.Join(lines[from:to], "\n"))
	}
	return out
}

// glpRepairEntered: one entry of the repair names each of its files, and gives this reason
// where it states one.
func glpRepairEntered(block, sha, reason string, files []string) error {
	entries := glpRepairEntries(block, sha)
	var errs []error
	for _, e := range entries {
		var lacks []string
		for _, f := range files {
			if !strings.Contains(e, f[strings.LastIndex(f, "/")+1:]) {
				lacks = append(lacks, f)
			}
		}
		why := glpHolds("the reason", strings.Join(glpReason.FindAllString(e, -1), "\n"), []string{reason})
		if why == nil && len(lacks) == 0 {
			return nil
		}
		errs = append(errs, fmt.Errorf("the entry %.80q lacks the files %v: %w", e, lacks, why))
	}
	return fmt.Errorf("%s has %d entries, and none with its files and its reason: %w", sha, len(entries), errors.Join(errs...))
}

// repairsEntered: the table is the PR's main-repair commits, each with exactly its files and
// with an entry that names them and gives the reason. One that takes main's bytes takes them.
func (w *glpWorld) repairsEntered(t *godog.Table) error {
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	repairs, err := w.mainRepairs()
	if err != nil {
		return err
	}
	errs := []error{sabSame("the main-repair commits", slices.Sorted(slices.Values(repairs)), slices.Sorted(slices.Values(glpColumn(t)))...)}
	for _, r := range t.Rows {
		sha, reason := r.Cells[0].Value, r.Cells[2].Value
		out, err := w.s.git("diff", "--name-only", sha+"^", sha)
		if err != nil {
			return err
		}
		files, want := strings.Fields(out), strings.Split(r.Cells[1].Value, ", ")
		if len(files) != len(want) || slices.ContainsFunc(want, func(p string) bool {
			return !slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(f, "/"+p) })
		}) {
			errs = append(errs, fmt.Errorf("%s changes %v, want %v", sha, files, want))
		}
		errs = append(errs, glpRepairEntered(b, sha, reason, files))
		if !strings.Contains(reason, "main's bytes") {
			continue
		}
		for _, f := range files {
			blob, err1 := w.s.git("rev-parse", sha+":"+f)
			had, err2 := w.s.git("log", "--first-parent", "--format=", "--raw", "--no-abbrev", "-m", "origin/main", "--", f)
			if err := errors.Join(err1, err2); err != nil {
				return err
			}
			if !strings.Contains(had, " "+strings.TrimSpace(blob)+" ") {
				errs = append(errs, fmt.Errorf("%s: main never had the blob of %s", sha, f))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) repairsLoosenNothing() error {
	repairs, err := w.mainRepairs()
	errs := []error{err}
	for _, sha := range repairs {
		d, err := w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", sha+"^", sha)
		errs = append(errs, err, glpLoosens(d))
		if add := glpChanges(glpOf(d, glpPins), '+'); len(add) != 0 {
			errs = append(errs, fmt.Errorf("%s adds to coverage.go: %q", sha, add))
		}
	}
	return errors.Join(errs...)
}

// ---- scenario 5 ----

func (w *glpWorld) renameCopies() error {
	bin := filepath.Join(w.s.t.TempDir(), "loader.test.exe")
	b, err := w.pts.run(w.dir, "GOWORK=off go -C src/go test -race -c -o <file> ./loader", bin)
	if err := errors.Join(err, ptsZero(b)); err != nil {
		return err
	}
	for range 3 {
		runs, errs := make([]mcrRun, 12), make([]error, 12)
		var wg sync.WaitGroup
		for i := range runs {
			wg.Go(func() {
				runs[i], errs[i] = w.s.run(filepath.Join(w.dir, "src", "go", "loader"), nil, bin,
					"-test.run", "^(TestASavedFileKeepsTheExpressionSource|TestConfigFileReadsAndRewritesAJSONFile)$", "-test.count", "40")
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
		w.copies = append(w.copies, runs...)
	}
	return nil
}

func glpCopy(r mcrRun) error {
	for _, bad := range []string{"The process cannot access the file", "The system cannot find the file specified"} {
		if strings.Contains(r.out, bad) {
			return fmt.Errorf("a copy prints %q:\n%s", bad, r.out)
		}
	}
	if r.code != 0 || !regexp.MustCompile(`(?m)^PASS\r?$`).MatchString(r.out) || strings.Contains(r.out, "no tests to run") {
		return fmt.Errorf("a copy exits %d without PASS:\n%s", r.code, r.out)
	}
	return nil
}

func (w *glpWorld) copiesPass() error {
	if len(w.copies) != 36 {
		return fmt.Errorf("%d copies ran, want 36", len(w.copies))
	}
	var errs []error
	for _, r := range w.copies {
		errs = append(errs, glpCopy(r))
	}
	return errors.Join(errs...)
}

func (w *glpWorld) retries() error {
	src, err := w.s.git("show", glpHead+":src/go/loader/loader_test.go")
	if err != nil {
		return err
	}
	_, fn, _ := strings.Cut(src, "\nfunc readFile(")
	fn, _, _ = strings.Cut(fn, "\n}\n")
	return glpHolds("readFile", fn, []string{"i < 100", `runtime.GOOS == "windows"`, "errors.Is(err, syscall.Errno(32))", "errors.Is(err, syscall.Errno(2))"})
}

func (w *glpWorld) loaderCommit() error {
	const l = "f6c243209bd3cd21e49e68649ce2189582ab2ee2"
	d, err1 := w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", l+"^", l)
	b, err2 := w.block("Main repairs")
	if err := errors.Join(err1, err2, glpHolds("Main repairs", b, []string{l[:8]})); err != nil {
		return err
	}
	if strings.Count(d, "diff --git ") != 1 || glpOf(d, "src/go/loader/loader_test.go") == "" {
		return fmt.Errorf("%s changes more than loader_test.go", l[:8])
	}
	var errs []error
	for _, c := range append(glpChanges(d, '+'), glpChanges(d, '-')...) {
		if c = strings.TrimSpace(c); !strings.HasPrefix(c, "//") && !strings.HasPrefix(c, "for i := 0; i < 100") {
			errs = append(errs, fmt.Errorf("%s changes %q", l[:8], c))
		}
	}
	return errors.Join(errs...)
}

// ---- scenario 6 ----

func (w *glpWorld) onePin() error {
	d, err := w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", "6d9b6ec9^", "6d9b6ec9")
	if err == nil && (strings.Count(d, "diff --git ") != 1 || len(glpChanges(glpOf(d, glpPins), '-')) != 1 || len(glpChanges(d, '+')) != 0) {
		err = fmt.Errorf("6d9b6ec9 is not the deletion of one line of coverage.go:\n%s", d)
	}
	return err
}

func (w *glpWorld) launches() error {
	sec, err := w.section("Lanes", "#### E "+glpE[:7])
	if err != nil {
		return err
	}
	tmp := regexp.MustCompile(`(?m)^\s*tmp-bytes: (\d+)$`).FindAllStringSubmatch(sec, -1)
	unset := regexp.MustCompile(`(?m)^\s*runner-temp: unset$`).FindAllString(sec, -1)
	want := len(w.stage("lanerun-win", "lanerun-wsl")[glpE[:7]])
	if want == 0 || len(tmp) < want || len(unset) < want {
		return fmt.Errorf("%d launches, but %d tmp-bytes and %d unset runner-temp lines", want, len(tmp), len(unset))
	}
	for _, m := range tmp {
		if n, err := strconv.Atoi(m[1]); err != nil || n > 63 {
			return fmt.Errorf("a launch has %s", m[0])
		}
	}
	return nil
}

var (
	glpLaunched = regexp.MustCompile("(?m)^##### (Windows|WSL) attempt (\\d+) on `([0-9a-f]{8})`: launched (\\S+Z)\\b")
	glpInvoked  = regexp.MustCompile(`(?m)^\s*invocation: .*harness-gate(?:\.exe)? lanerun .*--ticket ([0-9a-f]{7})-(win|wsl) --wait 0s --hold \S+ --log \S*lanerun-(win|wsl)-([0-9a-f]{7})-\d{8}T\d{4}Z\.txt -- \S`)
)

// glpLaunches ties a commit's launch entries to its files: the attempts of a lane count from
// 1, each was launched after the commit with its ticket and log, and each has one lanerun log
// and at most one lane record, none of them older than the first launch.
func glpLaunches(lanes, sha string, made time.Time, files []string) error {
	at := map[string][]time.Time{}
	var errs []error
	all := glpLaunched.FindAllStringSubmatchIndex(lanes, -1)
	for i, m := range all {
		if lanes[m[6]:m[7]] != sha {
			continue
		}
		end := len(lanes)
		if i+1 < len(all) {
			end = all[i+1][0]
		}
		lane := map[string]string{"Windows": "win", "WSL": "wsl"}[lanes[m[2]:m[3]]]
		n, launched := lanes[m[4]:m[5]], lanes[m[8]:m[9]]
		t, err := time.Parse(time.RFC3339, launched)
		if err != nil {
			return err
		}
		if inv := glpInvoked.FindStringSubmatch(lanes[m[1]:end]); inv == nil || !slices.Equal(inv[1:], []string{sha[:7], lane, lane, sha[:7]}) {
			errs = append(errs, fmt.Errorf("%s attempt %s on %s has no invocation with its ticket and log: %q", lane, n, sha, inv))
		}
		if at[lane] = append(at[lane], t); n != strconv.Itoa(len(at[lane])) || !t.After(made) || len(at[lane]) > 1 && !t.After(at[lane][len(at[lane])-2]) {
			errs = append(errs, fmt.Errorf("%s attempt %s on %s, launched %s, is out of order or before the commit (%s)", lane, n, sha, launched, made))
		}
	}
	if len(at) == 0 {
		errs = append(errs, fmt.Errorf("no launch entry of %s", sha))
	}
	for _, lane := range []string{"win", "wsl"} {
		count := map[string][]int{"lanerun-" + lane: make([]int, len(at[lane])), lane: make([]int, len(at[lane]))}
		for _, f := range files {
			m := glpFile.FindStringSubmatch(f)
			if m == nil || m[3] != sha[:7] || m[5] != "" || count[m[2]] == nil {
				continue
			}
			t, err := glpStamp(f)
			if err != nil {
				return err
			}
			own := -1
			for i, l := range at[lane] {
				if !t.Before(l.Truncate(time.Minute)) {
					own = i
				}
			}
			if own < 0 {
				errs = append(errs, fmt.Errorf("%s belongs to no launch", f))
				continue
			}
			count[m[2]][own]++
		}
		for i := range at[lane] {
			if count["lanerun-"+lane][i] != 1 || count[lane][i] > 1 {
				errs = append(errs, fmt.Errorf("%s attempt %d on %s has %d lanerun logs and %d records", lane, i+1, sha, count["lanerun-"+lane][i], count[lane][i]))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *glpWorld) launchesTied(sha string) error {
	b, err := w.block("Lanes")
	if err != nil {
		return err
	}
	ct, err := w.s.git("show", "-s", "--format=%ct", sha)
	if err != nil {
		return err
	}
	made, err := strconv.ParseInt(strings.TrimSpace(ct), 10, 64)
	if err != nil {
		return err
	}
	errs := []error{glpLaunches(b, sha, time.Unix(made, 0), w.files)}
	for _, f := range w.stage("lanerun-win", "lanerun-wsl")[sha[:7]] {
		text, err := w.read(f)
		if err != nil {
			return err
		}
		if !strings.HasSuffix(f, "-inner.txt") && !strings.Contains(text, "lanerun: acquired after ") {
			errs = append(errs, fmt.Errorf("%s never acquired the lock", f))
		}
	}
	return errors.Join(errs...)
}

// glpLogLines is the output of a gatetest- log whose lines are complete and in P-124 (3)'s
// order: P-52's exact command, the commit, a clean tree, the start, the output, the end and
// last the exit code.
func glpLogLines(text, sha string, exit int) ([]string, error) {
	text, whole := strings.CutSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	l := strings.Split(text, "\n")
	if !whole || len(l) < 7 {
		return nil, fmt.Errorf("the log ends early, after %d lines", len(l))
	}
	n := len(l)
	for i, want := range map[int]string{0: "command: " + glpP52, 1: "commit: " + sha, 2: "tree: clean", n - 1: fmt.Sprintf("exit: %d", exit)} {
		if l[i] != want {
			return nil, fmt.Errorf("line %d of the log is %q, want %q", i+1, l[i], want)
		}
	}
	var at [2]time.Time
	for i, word := range []string{"started: ", "ended: "} {
		line := l[[]int{3, n - 2}[i]]
		t, err := time.Parse(time.RFC3339, strings.TrimPrefix(line, word))
		if err != nil || !strings.HasPrefix(line, word) {
			return nil, fmt.Errorf("the log has %q where its %stime is due", line, word)
		}
		at[i] = t
	}
	if at[1].Before(at[0]) {
		return nil, errors.New("the log ends before it starts")
	}
	return l[4 : n-2], nil
}

// glpGatetest reads a passing gatetest- log by P-124 (3).
func glpGatetest(text, sha string) error {
	l, err := glpLogLines(text, sha, 0)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(l, func(s string) bool { return strings.HasPrefix(s, "ok  \t"+mcrGateMod+"\t") }) {
		return errors.New("the root package is not ok")
	}
	if i := slices.IndexFunc(l, func(s string) bool { return strings.HasPrefix(s, "FAIL") || strings.HasPrefix(s, "panic:") }); i >= 0 {
		return fmt.Errorf("the log holds %q", l[i])
	}
	return nil
}

func (w *glpWorld) finalGatetest() error {
	fs := w.stage("gatetest")[glpE[:7]]
	if len(fs) != 1 {
		return fmt.Errorf("%d gatetest logs of the final E, want one", len(fs))
	}
	text, err := w.read(fs[0])
	if err != nil {
		return err
	}
	at, err := glpStamp(fs[0])
	if err != nil {
		return err
	}
	for _, f := range w.stage("win", "wsl", "lanerun-win", "lanerun-wsl")[glpE[:7]] {
		if t, err := glpStamp(f); err != nil || !at.Before(t) {
			return fmt.Errorf("%s is not after %s: %v", f, fs[0], err)
		}
	}
	// The block's section on E gives the log and, below it, its verdict.
	b, err := w.block("Evidence commit E")
	if err == nil && !slices.ContainsFunc(strings.Split(b, "\n"), func(l string) bool {
		return strings.Contains(l, fs[0]) && strings.Contains(l, "`passing`")
	}) {
		err = fmt.Errorf("the block does not call %s passing", fs[0])
	}
	return errors.Join(err, glpGatetest(text, glpE))
}

const (
	glpMerge = "ungated (P-57)"
	glpLog   = "log commit (P-104 (5))"
	glpGated = "Forge"
)

// glpMarked: a line of text names the commit in backticks or as "# <hash>" in a quoted list,
// and that line, or a bullet it is under, holds the mark.
func glpMarked(lines []string, sha8, mark string) bool {
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	for i, l := range lines {
		if !strings.Contains(l, "`"+sha8) && !strings.HasPrefix(strings.TrimSpace(l), "# "+sha8) {
			continue
		}
		if strings.Contains(l, mark) {
			return true
		}
		at := indent(l)
		for j := i - 1; j >= 0 && at > 0; j-- {
			if strings.TrimSpace(lines[j]) != "" && indent(lines[j]) < at {
				if at = indent(lines[j]); strings.Contains(lines[j], mark) {
					return true
				}
			}
		}
	}
	return false
}

// class is the mark P-104 (5) asks for: a clean Forge merge, a commit of lane files alone,
// or a commit whose entry gives Forge's result.
func (w *glpWorld) class(sha, who string, parents []string) (string, error) {
	if len(parents) == 2 {
		tree, err1 := w.s.git("rev-parse", sha+"^{tree}")
		clean, err2 := w.s.git("merge-tree", "--write-tree", parents[0], parents[1])
		if err := errors.Join(err1, err2); err != nil {
			return "", err
		}
		if who != "forge-merger@local" || clean != tree {
			return "", fmt.Errorf("%s is no clean merge of Forge's", sha)
		}
		return glpMerge, nil
	}
	out, err := w.s.git("diff", "--name-status", "-M100%", sha+"^", sha)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(l, "A\t"+glpRuns+"/") && !strings.HasPrefix(l, "R100\t"+glpRuns+"/") {
			return glpGated, nil
		}
	}
	return glpLog, nil
}

// glpCommit is a first-parent commit; Forge's gates on it ran between it and the next one.
type glpCommit struct {
	sha, who, iter string
	parents        []string
	from, to       time.Time
}

var (
	glpGateLog = regexp.MustCompile(`\b(build|test)(?:-retry)?-(\d+)-(\d{18})\.log\b`)
	glpVerdict = regexp.MustCompile(`(?i)\b(?:gate|result|run|retry)\b[^\n]{0,80}?(?::|\*\*|, )\s*\*{0,2}(pass(?:ed)?|fail(?:ed)?|red)\b`)
)

// glpForge is Forge's result on a commit as the block states it: the verdict beside the
// commit's own build and test logs, found by Forge's iteration and the time in their names
// (.NET ticks); or the commit whose gates it carries; or the verdict of its iteration.
func glpForge(lines []string, c glpCommit) (string, error) {
	verdict := func(i int) string {
		at := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
		for j := i; j >= 0; j-- {
			in := len(lines[j]) - len(strings.TrimLeft(lines[j], " "))
			if j < i && (strings.TrimSpace(lines[j]) == "" || in >= at) {
				continue
			}
			if m := glpVerdict.FindStringSubmatch(lines[j]); m != nil {
				return strings.ToLower(m[1])
			}
			if at = in; at == 0 {
				break
			}
		}
		return ""
	}
	got := map[string]string{}
	last := map[string]int64{}
	for i, l := range lines {
		for _, m := range glpGateLog.FindAllStringSubmatch(l, -1) {
			ticks, err := strconv.ParseInt(m[3], 10, 64)
			if err != nil {
				return "", err
			}
			const epoch = 621355968000000000 // 1970 in ticks of 100 ns since the year 1
			t := time.Unix((ticks-epoch)/1e7, 0)
			if m[2] != c.iter || t.Before(c.from) || !t.Before(c.to) || ticks < last[m[1]] {
				continue
			}
			if v := verdict(i); v != "" {
				got[m[1]], last[m[1]] = v, ticks
			}
		}
	}
	if len(got) == 2 {
		return "build " + got["build"] + ", test " + got["test"], nil
	}
	carried := regexp.MustCompile("`gates: carried from ([0-9a-f]{7,40}) \\(P-147\\)`")
	stated := regexp.MustCompile(`\(iteration ` + c.iter + `\): gates passed`)
	for _, l := range lines {
		if !strings.Contains(l, "`"+c.sha[:8]) {
			continue
		}
		if m := carried.FindStringSubmatch(l); m != nil && len(got) == 0 {
			return "carried from " + m[1], nil
		}
		if stated.MatchString(l) {
			return "build passed, test passed", nil
		}
	}
	return "", fmt.Errorf("the block gives no build and test result of Forge's iteration %s on %s: %v", c.iter, c.sha[:8], got)
}

// glpGreen: what Forge must have said of each kind of commit. Only f73d6957 may be red: it
// ended unconfirmed for that (P-196). Gates are carried only onto files of evidence/ (P-147).
func glpGreen(c glpCommit, result string, carries bool, before map[string]string) error {
	if from, ok := strings.CutPrefix(result, "carried from "); ok {
		if !carries {
			return fmt.Errorf("%s changes more than the evidence README and may not carry gates", c.sha[:8])
		}
		for sha, r := range before {
			if strings.HasPrefix(sha, from) {
				result = r
			}
		}
	}
	red := strings.Contains(result, "test fail") || strings.Contains(result, "test red")
	if !strings.HasPrefix(result, "build pass") || red != strings.HasPrefix(c.sha, "f73d6957") || !red && !strings.Contains(result, "test pass") {
		return fmt.Errorf("Forge's result on %s is %q", c.sha[:8], result)
	}
	return nil
}

func (w *glpWorld) classified() error {
	out, err := w.s.git("log", "--first-parent", "--reverse", "--format=%H%x09%ae%x09%ct%x09%P%x09%s", "12109f35.."+glpE)
	if err != nil {
		return err
	}
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	e, err := w.block("Evidence commit E")
	if err != nil {
		return err
	}
	var cs []glpCommit
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.SplitN(l, "\t", 5)
		sec, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return err
		}
		c := glpCommit{sha: f[0], who: f[1], parents: strings.Fields(f[3]), from: time.Unix(sec, 0), to: time.Unix(sec, 0).Add(24 * time.Hour)}
		if m := regexp.MustCompile(`\biter (\d+)`).FindStringSubmatch(f[4]); m != nil {
			c.iter = m[1]
		}
		if len(cs) > 0 {
			cs[len(cs)-1].to = c.from
		}
		cs = append(cs, c)
	}
	lines, all := strings.Split(b, "\n"), strings.Split(b+"\n"+e, "\n")
	n, results := map[string]int{}, map[string]string{}
	var errs []error
	for _, c := range cs {
		mark, err := w.class(c.sha, c.who, c.parents)
		if err != nil {
			return err
		}
		n[mark]++
		if !glpMarked(lines, c.sha[:8], mark) {
			errs = append(errs, fmt.Errorf("%s is not listed with %q", c.sha[:8], mark))
		}
		if mark != glpGated {
			continue
		}
		files, err := w.s.git("diff", "--name-only", c.sha+"^", c.sha)
		if err != nil {
			return err
		}
		result, err := glpForge(all, c)
		if err == nil {
			fmt.Printf("    | %s, iteration %s: %s\n", c.sha[:8], c.iter, result)
			err = glpGreen(c, result, strings.TrimSpace(files) == glpDoc, results)
		}
		results[c.sha] = result
		errs = append(errs, err)
	}
	fmt.Printf("    | %v\n", n)
	return errors.Join(errs...)
}

// ---- scenarios 7 to 10 ----

func (w *glpWorld) sections(head string) error {
	_, err1 := w.section("Lanes", head)
	_, err2 := w.section("Lock refusals", head)
	return errors.Join(err1, err2)
}

func (w *glpWorld) noRepairOfOthers() error {
	others := regexp.MustCompile(`src/harness/internal/(delegate/subagent|delegate/workflow/tools|world/shellexec/pwsh|world/ssh/install|wire/plugin/host|testkit/stubplugin)/\S*`)
	repairs, err := w.mainRepairs()
	if err != nil {
		return err
	}
	for _, sha := range repairs {
		if r, err := w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", sha, "d923bf1d"); err != nil {
			return err
		} else if r.code != 0 {
			continue
		}
		out, err := w.s.git("diff", "--name-only", sha+"^", sha)
		if err != nil {
			return err
		}
		if m := others.FindString(out); m != "" {
			return fmt.Errorf("%s touches %s", sha, m)
		}
	}
	return nil
}

// glpRecordOf: name is a lane record or an alone- file of the commit.
func glpRecordOf(sha string) func(string) bool {
	return func(name string) bool {
		m := glpFile.FindStringSubmatch(name)
		return m != nil && m[3] == sha && (m[2] == "win" || m[2] == "wsl" || strings.HasPrefix(m[2], "alone-"))
	}
}

func (w *glpWorld) recordsAdded(sha, by string) error {
	out, err := w.s.git("diff", "--name-only", "--diff-filter=A", by+"^", by)
	if err != nil {
		return err
	}
	var want []string
	for _, f := range strings.Fields(out) {
		if n := strings.TrimPrefix(f, glpRuns+"/"); glpRecordOf(sha)(n) {
			want = append(want, n)
		}
	}
	if len(want) == 0 {
		return fmt.Errorf("%s adds no record of %s", by, sha)
	}
	return w.filesAre(want, glpRecordOf(sha))
}

// glpCmds are the checks of P-235 (4); the pre-check runs the first four, P-219's the first three.
var glpCmds = []string{
	"GOWORK=off go -C src/harness test -count=1 -run '^TestEveryReasonHasAStatus$' ./internal/cli/output",
	"GOWORK=off go -C src/harness test -count=1 -run '^(TestCataloguesEqualCommittedFiles|TestRunWritesTheCataloguesIntoOut)$' ./tools/catalog",
	"GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5 --root ../..",
	"GOWORK=off go -C src/harness test -count=1 ./internal/ui/msg/ ./internal/ui/settings/",
	"DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestS17InputsValueShapes$' .",
}

var (
	glpExit   = regexp.MustCompile(`(?m)^exit: .*$`)
	glpIndent = regexp.MustCompile(`(?m)^[ \t]+`)
)

// glpRan: the runs are the first commands of glpCmds, in order, each with one exit: 0.
func glpRan(parts []string, n int) error {
	if len(parts) != n {
		return fmt.Errorf("%d runs are quoted, want %d", len(parts), n)
	}
	for i, p := range parts {
		if !strings.HasPrefix(p, glpCmds[i]+"\n") || !slices.Equal(glpExit.FindAllString(p, -1), []string{"exit: 0"}) {
			return fmt.Errorf("run %d is not %q with exit: 0:\n%s", i+1, glpCmds[i], p)
		}
	}
	return nil
}

// glpPreCheck finds the checks a repair ran on its starting head, before the edit: the fence
// after "Pre-check on that head", where the fence or the entry names that head.
func glpPreCheck(text, parent string, n int) error {
	flat := glpIndent.ReplaceAllString(text, "")
	head := regexp.MustCompile("starting head `([0-9a-f]{8})`")
	for _, at := range regexp.MustCompile(`\*\*Pre-check on that head`).FindAllStringIndex(flat, -1) {
		_, rest, _ := strings.Cut(flat[at[0]:], "\n```")
		fence, _, closed := strings.Cut(rest, "\n```")
		named := head.FindAllStringSubmatch(flat[:at[0]], -1)
		if !strings.Contains(fence, "\ncommit: "+parent+"\n") && (len(named) == 0 || strings.Contains(fence, "\ncommit: ") || named[len(named)-1][1] != parent[:8]) {
			continue
		}
		if !closed {
			return errors.New("the pre-check's fence does not end")
		}
		return glpRan(regexp.MustCompile(`(?m)^(?:> |run: )`).Split(fence, -1)[1:], n)
	}
	return fmt.Errorf("no pre-check on %s is quoted", parent)
}

func (w *glpWorld) preChecked(n int, sha string) error {
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	parent, err := w.s.git("rev-parse", sha+"^")
	return errors.Join(err, glpPreCheck(b, strings.TrimSpace(parent), n))
}

// glpChecks finds the five checks of P-235 (4) in the last fence that opens with commit and
// tree (an earlier one quotes only the log's first lines), and returns when they ended.
func glpChecks(text, sha string) (time.Time, error) {
	flat := glpIndent.ReplaceAllString(text, "")
	opens := "commit: " + sha + "\ntree: clean\nrun: "
	at := strings.LastIndex(flat, opens)
	fence, _, closed := strings.Cut(flat[max(at, 0):], "\n```")
	parts := strings.Split(strings.TrimPrefix(fence, opens), "\nrun: ")
	if at < 0 || !closed {
		return time.Time{}, fmt.Errorf("the checks of %s are not quoted in one fence", sha)
	}
	if err := glpRan(parts, len(glpCmds)); err != nil {
		return time.Time{}, err
	}
	if !strings.Contains(parts[4], "--- PASS: TestS17InputsValueShapes") {
		return time.Time{}, errors.New("the last run does not pass its test")
	}
	m := regexp.MustCompile(`(?m)^ended: (\S+)$`).FindAllStringSubmatch(fence, -1)
	if len(m) == 0 {
		return time.Time{}, errors.New("the checks have no ended: line")
	}
	return time.Parse(time.RFC3339, m[len(m)-1][1])
}

func (w *glpWorld) fiveChecks() error {
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	ended, err := glpChecks(b, "da272a7c4c5522fde4afb14fdafa0f1c55e44156")
	if err != nil {
		return err
	}
	for _, f := range w.stage("win", "wsl")["da272a7"] {
		if t, err := glpStamp(f); err != nil || !ended.Before(t) {
			return fmt.Errorf("the checks ended at %s, not before %s: %v", ended, f, err)
		}
	}
	return nil
}

func (w *glpWorld) mainsBytes() error {
	d, err1 := w.s.git("diff", "--name-only", "origin/main..."+glpE, "--", "src/harness/internal/testkit/browser", "tools/harness-gate")
	who, err2 := w.s.git("log", "--first-parent", "--merges", "--format=%ae", "ed6678fb.."+glpE)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if d != "" {
		return fmt.Errorf("the final E differs from its merge base with main in:\n%s", d)
	}
	if f := slices.Compact(strings.Fields(who)); !slices.Equal(f, []string{"forge-merger@local"}) {
		return fmt.Errorf("the merges after ed6678fb are by %v", f)
	}
	return nil
}

// ---- scenarios 11 and 12 ----

var glpOutcomeLine = regexp.MustCompile("^\\s*(?:- )?`?P-254 outcome of 50d2e0e4: ([^`]*)`?")

// glpOutcome is the outcome line that counts: the one line of the block, or the last rewrite
// of it in an "Update to part <k>" entry after it, in reading order.
func glpOutcome(block string) (string, error) {
	update := regexp.MustCompile(`^(?:#+ |- |\*\*).*\bUpdate to part \d+`)
	entry := regexp.MustCompile(`^(?:#+ |\*\*)`)
	counts, n, updating := "", 0, false
	for _, l := range strings.Split(block, "\n") {
		if update.MatchString(l) {
			updating = true
		} else if entry.MatchString(l) {
			updating = false
		}
		m := glpOutcomeLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if !updating {
			n++
		} else if n == 0 {
			return "", fmt.Errorf("an update rewrites an outcome line that is not above it: %q", l)
		}
		counts = m[1]
	}
	if n != 1 {
		return "", fmt.Errorf("Main repairs has %d outcome lines, want one", n)
	}
	return counts, nil
}

func (w *glpWorld) readOutcome() error {
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	if w.outcome, err = glpOutcome(b); err != nil {
		return err
	}
	return w.listChanged()
}

// glpDecision is what the outcome line is judged by.
type glpDecision struct {
	outcome, lanes string // the line, and the section of the final E in the block "Lanes"
	evidence       string
	files          []string // those of the final E, by name
	read           func(string) (string, error)
}

// glpDue is the alone runs P-254 (7) asks for: for a complete record one for each gate in which
// one of the two tests failed, for an interruption the test run of both.
func glpDue(run string) (due []string, err error) {
	both := []string{"TestNoSpawnOutsideSubprocess", "TestCatalogueAndBody"}
	if !strings.Contains(run, "ran 14 of 14 gates") {
		return []string{"test " + both[0], "test " + both[1]}, nil
	}
	for _, g := range regexp.MustCompile(`(?m)^harness-gate: FAIL (\S+) \(`).FindAllStringSubmatch(run, -1) {
		text, _, err := glpGateText(run, g[1])
		if err != nil {
			return nil, err
		}
		for _, test := range both {
			if strings.Contains("\n"+text, "\n--- FAIL: "+test+" (") {
				due = append(due, g[1]+" "+test)
			}
		}
	}
	return due, nil
}

func glpWhen(text, word string) (time.Time, error) {
	m := regexp.MustCompile(`(?m)^`+word+`: (\S+)`).FindAllStringSubmatch(strings.ReplaceAll(text, "\r\n", "\n"), -1)
	if len(m) == 0 {
		return time.Time{}, fmt.Errorf("no %s: line", word)
	}
	return time.Parse(time.RFC3339, m[len(m)-1][1])
}

// judge holds the outcome line to the end or the alone runs that it reports.
func (d glpDecision) judge() (kind string, err error) {
	m := regexp.MustCompile(`^(tries ended|R254 needed|R254 not needed), by (\S.*?)\s*$`).FindStringSubmatch(d.outcome)
	if m == nil {
		return "", fmt.Errorf("the outcome is %q, none of P-254 (7)'s three", d.outcome)
	}
	kind, by := m[1], m[2]
	end := regexp.MustCompile(`tries ended \(P-157 \(4a\) \((?:i|ii|iii|iv|v|vi)\)\)`)
	var ends []string
	for _, e := range glpEntries(d.lanes) {
		if end.MatchString(e) {
			ends = append(ends, e)
		}
	}
	if kind == "tries ended" {
		if !slices.ContainsFunc(ends, func(e string) bool { return strings.Contains(e, by) }) {
			return "", fmt.Errorf("the block Lanes gives no end of P-157 (4a) by %q", by)
		}
		if !glpFile.MatchString(by) {
			return kind, nil // a quotation the end's entry holds
		}
		text, err := d.file(by)
		if err != nil || !strings.HasPrefix(by, "alone-") {
			return kind, err
		}
		for _, run := range glpRunOf(text, "run", "\ncommit: "+glpE+"\n") {
			name, _, _ := strings.Cut(run, "\n")
			if strings.Contains(run, "\n--- FAIL: ") && slices.Equal(glpExit.FindAllString(run, -1), []string{"exit: 1"}) {
				fmt.Printf("    | failed alone: %s\n", name)
				return kind, nil
			}
		}
		return "", fmt.Errorf("no test of %s failed alone", by)
	}
	if len(ends) > 0 {
		return "", fmt.Errorf("the outcome is %q, but the tries on the final E have ended", d.outcome)
	}
	run, err := d.file(by)
	if err != nil {
		return "", err
	}
	due, err := glpDue(run)
	if err != nil {
		return "", err
	}
	needed := false
	if len(due) > 0 {
		alone, err := d.file("alone-" + strings.TrimPrefix(by, "lanerun-"))
		if err != nil {
			return "", err
		}
		over, err := glpWhen(run, "ended")
		if err != nil {
			return "", err
		}
		for _, test := range due {
			runs := glpRunOf(alone, "run", test+"\n")
			if len(runs) != 1 || !strings.Contains(d.evidence, "run: "+test) {
				return "", fmt.Errorf("the alone run %q was made %d times, or the PR does not quote it", test, len(runs))
			}
			r := runs[0]
			at, err := glpWhen(r, "started")
			if err != nil || !at.After(over) || !strings.Contains(r, "\ncommit: "+glpE+"\n") || !strings.Contains(r, "count=3") || len(glpExit.FindAllString(r, -1)) != 1 {
				return "", fmt.Errorf("the alone run %q is not one of the final E after %s with a count of 3: %w", test, by, err)
			}
			needed = needed || glpThrice(r, strings.Fields(test)[1]) != nil
		}
	}
	if needed != (kind == "R254 needed") {
		return "", fmt.Errorf("the outcome is %q, but of the runs due %v one failed: %v", d.outcome, due, needed)
	}
	return kind, nil
}

func (d glpDecision) file(name string) (string, error) {
	if !slices.Contains(d.files, name) {
		return "", fmt.Errorf("%s is no committed file of the final E", name)
	}
	return d.read(name)
}

func (w *glpWorld) decision() (string, error) {
	sec, err := w.section("Lanes", "#### E "+glpE[:7])
	if err != nil {
		return "", err
	}
	d := glpDecision{outcome: w.outcome, lanes: sec, evidence: w.evidence(), read: w.read}
	for _, f := range w.files {
		if strings.Contains(f, "-"+glpE[:7]+"-") {
			d.files = append(d.files, f)
		}
	}
	return d.judge()
}

func (w *glpWorld) decided() error {
	kind, err := w.decision()
	fmt.Printf("    | %s\n", kind)
	return err
}

// afterwards is what the outcome asks of the evidence: 50d2e0e4 stays the last E without
// R254, or the P-254 E replaces it.
func (w *glpWorld) afterwards() error {
	kind, err := w.decision()
	if err != nil {
		return err
	}
	if kind == "R254 needed" {
		return w.superseded()
	}
	errs := []error{w.noR254(), w.stillLast()}
	if kind == "R254 not needed" {
		sec, err := w.section("Lanes", "#### E "+glpE[:7])
		errs = append(errs, err, glpNextWSL(sec, w.files))
	}
	return errors.Join(errs...)
}

// glpNextWSL: after a qualifying Windows run of the final E, the next WSL lane file is of the
// final E too, unless the section names the conflict with main that ended it (P-253 (6)).
func glpNextWSL(lanes string, files []string) error {
	m := regexp.MustCompile("(win-" + glpE[:7] + `-\d{8}T\d{4}Z\.txt)[^\n]*\bqualifying\b`).FindStringSubmatch(lanes)
	if m == nil || strings.Contains(lanes, "(P-253 (6))") {
		return nil
	}
	won, err := glpStamp(m[1])
	if err != nil {
		return err
	}
	next, first := "", time.Time{}
	for _, f := range files {
		p := glpFile.FindStringSubmatch(f)
		if p == nil || p[2] != "wsl" && p[2] != "lanerun-wsl" {
			continue
		}
		if t, err := glpStamp(f); err != nil {
			return err
		} else if t.After(won) && (next == "" || t.Before(first)) {
			next, first = f, t
		}
	}
	if next != "" && !strings.Contains(next, "-"+glpE[:7]+"-") {
		return fmt.Errorf("the first WSL file after %s is %s", m[1], next)
	}
	return nil
}

// superseded holds the P-254 append A and the P-254 E G to P-254 (7)'s outcome 2.
func (w *glpWorld) superseded() error {
	b, err := w.block("Main repairs")
	if err != nil {
		return err
	}
	a := regexp.MustCompile("(?m)^\\s*(?:- )?`?P-254 append ([0-9a-f]{40})").FindStringSubmatch(b)
	g := regexp.MustCompile("(?m)^\\s*(?:- )?`?P-254 E ([0-9a-f]{40})").FindStringSubmatch(b)
	if a == nil || g == nil {
		return errors.New("Main repairs has no P-254 append and P-254 E line")
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--state", "merged", "--head",
		"ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-oar-stub-spawn-and-ralph-guide-repair-on-main", "--json", "number,mergeCommit")
	if err != nil {
		return err
	}
	var prs []struct {
		MergeCommit struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := glpJSON(out, &prs); err != nil || len(prs) != 1 || len(prs[0].MergeCommit.OID) != 40 {
		return fmt.Errorf("Stage 22.11 has no one merged PR: %w: %s", err, out)
	}
	r := prs[0].MergeCommit.OID
	readme, err := w.s.git("show", a[1]+":"+glpDoc)
	if err != nil {
		return err
	}
	named := regexp.MustCompile(`R254 ([0-9a-f]{7,40}) \(P-254\)`).FindStringSubmatch(readme)
	if named == nil || !strings.HasPrefix(r, named[1]) {
		return fmt.Errorf("the README at %s names R254 as %v, want %s", a[1], named, r)
	}
	sec, err := w.section("Lanes", "#### E "+glpE[:7])
	if err != nil {
		return err
	}
	_, by, _ := strings.Cut(w.outcome, ", by ")
	refused, err := w.block("Lock refusals")
	if err != nil {
		return err
	}
	table, err := glpTable(refused)
	if err != nil {
		return err
	}
	return errors.Join(w.evidenceCommit(a[1], `"`+named[0]+`"`), w.ancestors(r[:8], a[1]+"^1"), w.ancestors(a[1][:8], g[1]),
		glpSuperseded(sec, strings.TrimSpace(by), w.files), w.launchesTied(g[1][:8]), glpBound(g[1][:7], table[g[1][:7]]))
}

// glpSuperseded: no lane or refusal file of the final E is later than the run that decided,
// and the block marks that run superseded and none as lane proof.
func glpSuperseded(lanes, by string, files []string) error {
	last, err := glpStamp(by)
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		m := glpFile.FindStringSubmatch(f)
		if m == nil || m[3] != glpE[:7] || strings.HasPrefix(m[2], "alone-") || m[2] == "gatetest" {
			continue
		}
		if t, err := glpStamp(f); err != nil || t.After(last) {
			errs = append(errs, fmt.Errorf("%s is later than %s: %v", f, by, err))
		}
	}
	if !regexp.MustCompile(regexp.QuoteMeta(by) + `[^\n]*(?:repair|interruption|qualifying)[^\n]*superseded \(P-254\); not accepted`).MatchString(lanes) {
		errs = append(errs, fmt.Errorf("the block Lanes does not mark %s superseded (P-254); not accepted", by))
	}
	for _, l := range strings.Split(lanes, "\n") {
		if strings.Contains(l, "`qualifying`") && !strings.Contains(l, "superseded (P-254)") {
			errs = append(errs, fmt.Errorf("a run of the final E still qualifies: %q", l))
		}
	}
	if !slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, "lanerun-wsl-"+glpE[:7]) }) && !strings.Contains(lanes, "not run") {
		errs = append(errs, errors.New("the block does not give the WSL lane as not run"))
	}
	return errors.Join(errs...)
}

func (w *glpWorld) noR254() error {
	if m := regexp.MustCompile("(?m)^\\s*(?:- )?`?P-254 (append|E) [0-9a-f]{40}").FindString(w.evidence()); m != "" {
		return fmt.Errorf("the evidence has the line %q", m)
	}
	return w.absent("(P-254)", glpDoc, glpHead)
}

func (w *glpWorld) stillLast() error {
	sec, err := w.section("Lanes", "#### E "+glpE[:7])
	if err != nil {
		return err
	}
	if strings.Contains(sec, "superseded (P-254); not accepted") {
		return errors.New("a run of the final E is marked superseded (P-254)")
	}
	last := time.Time{}
	for _, f := range w.stage("win", "wsl", "lanerun-win", "lanerun-wsl", "gatetest")[glpE[:7]] {
		if t, err := glpStamp(f); err != nil {
			return err
		} else if t.After(last) {
			last = t
		}
	}
	for _, f := range w.added("") {
		if t, err := glpStamp(f); err != nil || t.After(last) {
			return fmt.Errorf("%s is later than every lane file of the final E: %v", f, err)
		}
	}
	return nil
}

// ---- scenario 13 ----

func (w *glpWorld) lengths() error {
	var errs []error
	if n := utf8.RuneCountInString(w.body); n > 60000 {
		errs = append(errs, fmt.Errorf("the body has %d characters", n))
	}
	for _, c := range w.comments {
		if n := utf8.RuneCountInString(c.body); n > 60000 {
			errs = append(errs, fmt.Errorf("evidence comment %s has %d characters", c.id, n))
		}
	}
	return errors.Join(errs...)
}

var glpPart = regexp.MustCompile(`^(.*), part (\d+) of (\d+)$`)

func glpInOrder(cs []glpComment) error {
	var errs []error
	seen, total := map[string]int{}, map[string]int{}
	for _, c := range cs {
		head, _, _ := strings.Cut(c.body, "\n")
		if !strings.HasSuffix(c.url, fmt.Sprintf("/issues/%d", glpPR)) || head != c.pointer {
			errs = append(errs, fmt.Errorf("evidence comment %s on %s has the heading %q, its pointer %q", c.id, c.url, head, c.pointer))
		}
		name, k, n := c.pointer, 1, 1
		if m := glpPart.FindStringSubmatch(c.pointer); m != nil {
			name = m[1]
			k, _ = strconv.Atoi(m[2])
			n, _ = strconv.Atoi(m[3])
		}
		if seen[name]++; k != seen[name] || total[name] != 0 && n != total[name] {
			errs = append(errs, fmt.Errorf("%q is part %d of %d at place %d", name, k, n, seen[name]))
		}
		total[name] = n
	}
	for name, n := range total {
		if seen[name] != n {
			errs = append(errs, fmt.Errorf("%q has %d of %d parts", name, seen[name], n))
		}
	}
	return errors.Join(errs...)
}

// glpRebuild joins the parts of a block again (P-203 (9)): each loses its heading, its
// "continued from part" line and the fence lines a cut added.
func glpRebuild(parts []string) string {
	var out []string
	for i, p := range parts {
		l := strings.Split(strings.TrimRight(p, "\n"), "\n")
		l = l[min(2, len(l)):]
		if i > 0 && len(l) > 0 && strings.HasSuffix(l[0], fmt.Sprintf(", continued from part %d", i)) {
			l = l[1:]
			if n := len(out); len(l) > 0 && n > 0 && strings.HasPrefix(strings.TrimSpace(l[0]), "```") && strings.TrimSpace(out[n-1]) == "```" {
				out, l = out[:n-1], l[1:]
			}
		}
		out = append(out, l...)
	}
	return strings.TrimRight(strings.Replace(strings.Join(out, "\n"), "Heading before the split: ", "", 1), "\n")
}

// glpSource: text is the source that P-203 (9) fixes for the split.
func glpSource(text string) error {
	const chars, sum = 121656, "759cd9333f953e8a4a91ae8bdd4d61de6ad34a0b659560ddefa18d744d20f1c8"
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	if n, got := utf8.RuneCountInString(text), hash(text); n != chars || got != sum {
		if r := []rune(text); n > chars && hash(string(r[:chars])) == sum {
			return fmt.Errorf("the text is the source and %d characters more, from %q", n-chars, string(r[chars:min(chars+120, n)]))
		}
		return fmt.Errorf("the text has %d characters and SHA-256 %s, want %d and %s", n, got, chars, sum)
	}
	return nil
}

func (w *glpWorld) lanesParts() (out []string) {
	for _, c := range w.comments {
		if strings.HasPrefix(c.pointer, "### Lanes (") {
			out = append(out, c.body)
		}
	}
	return out
}

func (w *glpWorld) rebuilt() error {
	p := w.lanesParts()
	if len(p) < 4 {
		return fmt.Errorf("the block Lanes has %d parts", len(p))
	}
	if _, err := glpReport(p); err != nil {
		return err
	}
	p[2] = p[2][:strings.Index(p[2], "\n\n"+glpMoved+"\n")] // P-258 (5)
	return glpSource(glpRebuild(p[:3]))
}

// The terminal report of 1c7ce1d stands in part 3, moved there from part 4 (P-258 (5)).
const (
	glpMoved   = "#### E 1c7ce1d (P-194 (6)): terminal report"
	glpMovedBy = "Moved unchanged from part 4 on the turn of 2026-12-25 11:14 PT."
	glpOpens   = "##### Terminal report (P-157 (4d)), turn of 2026-12-24 00:30 PT"
	glpMovedTo = "In part 3 of this block, under *E 1c7ce1d (P-194 (6)): terminal report*, moved there unchanged on the turn of 2026-12-25 11:14 PT for this comment's length limit."
	glpNoLane  = "Every file of E's one lane run. Nothing below is a lane proof."
	glpChecked = "**Record commit c = `62f8c0db4bf76c2fdd7add690e2127463a26ac1a`. Every check passes:**"
)

var glpHeading = regexp.MustCompile(`(?m)^#{1,6} `)

// glpReport is the moved report: its heading stands once in the block, in part 3, and
// nothing but the report follows it there.
func glpReport(parts []string) (string, error) {
	n := 0
	for _, p := range parts {
		n += strings.Count("\n"+p+"\n", "\n"+glpMoved+"\n")
	}
	_, rest, ok := strings.Cut(parts[2], "\n\n"+glpMoved+"\n")
	if n != 1 || !ok {
		return "", fmt.Errorf("the block holds the heading %q %d times, want once, in part 3", glpMoved, n)
	}
	report, ok := strings.CutPrefix(rest, glpMovedBy+"\n\n")
	if !ok || !strings.HasPrefix(report, glpOpens+"\n") {
		return "", errors.New("the heading of the moved report is not followed by its move line and the report")
	}
	if h := regexp.MustCompile(`(?m)^#{1,4} .*$`).FindString(report); h != "" {
		return "", fmt.Errorf("the heading %q follows the moved report in part 3", h)
	}
	return strings.TrimRight(report, "\n"), nil
}

// glpMovedOnce: the block holds the report's text once, and part 4 keeps its first line with
// the one line that says where it went.
func glpMovedOnce(parts []string, report string) error {
	var errs []error
	whole := "\n" + strings.Join(parts, "\n") + "\n"
	_, text, _ := strings.Cut(report, "\n")
	for what, n := range map[string]int{text: 1, "\n" + glpOpens + "\n": 2, "\n" + glpNoLane + "\n": 1, "\n" + glpChecked + "\n": 1} {
		if got := strings.Count(whole, what); got != n {
			errs = append(errs, fmt.Errorf("the block holds %.80q %d times, want %d", what, got, n))
		}
	}
	_, rest, _ := strings.Cut("\n"+parts[3], "\n"+glpOpens+"\n")
	if i := glpHeading.FindStringIndex(rest); i != nil {
		rest = rest[:i[0]]
	}
	if strings.TrimSpace(rest) != glpMovedTo {
		errs = append(errs, fmt.Errorf("under the report's first line part 4 holds %.200q", rest))
	}
	return errors.Join(errs...)
}

func (w *glpWorld) movedReport() (string, []string, error) {
	p := w.lanesParts()
	if len(p) < 4 {
		return "", nil, fmt.Errorf("the block Lanes has %d parts", len(p))
	}
	r, err := glpReport(p)
	return r, p, err
}

func (w *glpWorld) reportMoved() error {
	r, p, err := w.movedReport()
	if err != nil {
		return err
	}
	return glpMovedOnce(p, r)
}

// reportUnchanged: the report is the text part 4 held before the move.
func (w *glpWorld) reportUnchanged() error {
	const chars, sum = 3694, "ac127a84d95c45532bb0ef8863c28fafb7be718d90848657eb96cb7f967b492a"
	r, _, err := w.movedReport()
	if err != nil {
		return err
	}
	if n, got := utf8.RuneCountInString(r), fmt.Sprintf("%x", sha256.Sum256([]byte(r))); n != chars || got != sum {
		return fmt.Errorf("the report has %d characters and SHA-256 %s, want %d and %s", n, got, chars, sum)
	}
	i := slices.IndexFunc(w.comments, func(c glpComment) bool { return c.id == "7999523228" })
	if i < 0 {
		return errors.New("part 4's evidence comment 7999523228 has no pointer")
	}
	es, err := w.edits(w.comments[i].node)
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.EditedAt != "2026-12-25T18:37:55Z" {
			continue
		}
		_, held, _ := strings.Cut("\n"+e.Diff, "\n"+glpOpens+"\n")
		held, _, ok := strings.Cut(held, "\n#### E dbd8188 (P-219)")
		if !ok || glpOpens+"\n"+strings.TrimRight(held, "\n") != r {
			return errors.New("the report is not the text part 4 held on 2026-12-25T18:37:55Z")
		}
		return nil
	}
	return errors.New("part 4's edit history has no version of 2026-12-25T18:37:55Z")
}

// glpWhole is the whole Lanes block of a body, without its E 3 section, or "" when the body
// has none or only parts of it.
func glpWhole(body string) string {
	i := strings.Index("\n"+body, "\n### Lanes (")
	if i < 0 || glpPart.MatchString(strings.SplitN(body[i:], "\n", 2)[0]) {
		return ""
	}
	b := body[i:]
	if j := strings.Index(b, "\n### "); j >= 0 {
		b = b[:j]
	}
	if from := strings.Index(b, "\n#### E 3 "); from >= 0 {
		if n := strings.Index(b[from+1:], "\n#### "); n >= 0 {
			b = b[:from] + b[from+1+n:]
		}
	}
	return strings.TrimRight(b, "\n")
}

type glpEdit struct{ EditedAt, Diff string }

// edits is the edit history of the PR or comment with this node id, every page of it.
func (w *glpWorld) edits(node string) (all []glpEdit, err error) {
	const list = "{userContentEdits(first:50,after:$c){pageInfo{hasNextPage endCursor} nodes{editedAt diff}}}"
	args := []string{"api", "graphql", "-f", "query=query($i:ID!,$c:String){node(id:$i){... on PullRequest" + list + " ... on IssueComment" + list + "}}", "-f", "i=" + node}
	for page := args; ; {
		out, err := w.s.gh(page...)
		if err != nil {
			return nil, err
		}
		var r struct {
			Data struct {
				Node struct {
					Edits struct {
						PageInfo struct {
							HasNextPage bool
							EndCursor   string
						}
						Nodes []glpEdit
					} `json:"userContentEdits"`
				}
			}
		}
		if err := glpJSON(out, &r); err != nil {
			return nil, fmt.Errorf("the edits of %s: %w", node, err)
		}
		e := r.Data.Node.Edits
		for _, n := range e.Nodes {
			all = append(all, glpEdit{n.EditedAt, strings.ReplaceAll(n.Diff, "\r\n", "\n")})
		}
		if !e.PageInfo.HasNextPage {
			return all, nil
		}
		page = append(slices.Clone(args), "-f", "c="+e.PageInfo.EndCursor)
	}
}

func (w *glpWorld) history() error {
	es, err := w.edits(glpLive.node)
	if err != nil {
		return err
	}
	last, block := "", ""
	for _, e := range es {
		if b := glpWhole(e.Diff); b != "" && e.EditedAt > last {
			last, block = e.EditedAt, b
		}
	}
	if last == "" {
		return errors.New("the edit history holds no version with the whole Lanes block")
	}
	fmt.Printf("    | the last version with the whole block is of %s\n", last)
	return glpSource(block)
}

func (w *glpWorld) e3Opens() error {
	p := w.lanesParts()
	first := slices.IndexFunc(p, func(b string) bool { return strings.Contains(b, "\n#### E 3 ") })
	if first != 3 {
		return fmt.Errorf("E 3's section is first in part %d, want 4", first+1)
	}
	if l := strings.SplitN(p[3], "\n", 4); len(l) < 4 || l[1] != "" || !strings.HasPrefix(l[2], "#### E 3 ") {
		return errors.New("E 3's section does not open part 4")
	}
	if n := len(regexp.MustCompile("(?m)^\\s*(?:- )?`?E 3 [0-9a-f]{40} \\(P-186 \\(3\\)\\)").FindAllString(w.evidence(), -1)); n != 1 {
		return fmt.Errorf("the evidence has %d E 3 lines, want one", n)
	}
	return nil
}

// ---- scenario 14 ----

func (w *glpWorld) currentE() error {
	b, err := w.block("Evidence commit E")
	if err == nil && !regexp.MustCompile("(?m)^- \\*\\*E = `"+glpE+"`").MatchString(b) {
		err = errors.New("the block does not name 50d2e0e4 as E")
	}
	return err
}

func (w *glpWorld) refusalsEqual() error {
	sec, err := w.section("Lock refusals", "#### E "+glpE[:7])
	if err != nil {
		return err
	}
	logs := len(w.stage(glpRefusals...)[glpE[:7]])
	rows := len(regexp.MustCompile("(?m)^\\| \\d+ \\| `lock(busy|turn)-").FindAllString(sec, -1))
	m := regexp.MustCompile(`held refusals (\d+) of 6`).FindStringSubmatch(sec)
	if m == nil || m[1] != strconv.Itoa(logs) || rows != logs || logs > 6 {
		return fmt.Errorf("%d refusal logs, %d entries, and the section counts %v", logs, rows, m)
	}
	return nil
}

var (
	glpLook = regexp.MustCompile("(held without a try|no try) \\(P-240\\): (2[^`\n]*)")
	glpSeen = regexp.MustCompile(`^(\S+Z); (?:(queue not read): [^;]+|state (?:gen \d+|held \d+ \w+ \w+ (\d+)|(released) \d+); turn (?:none|(\w+)-(?:win|wsl) until \S+); ticket (\w+)-(?:win|wsl) (?:first (\S+), \d+ live before it|(not live)))` +
		`(?:; holder (\d+)(?:(, )\S+\.txt, created (\S+), --hold \S+, hold end (\S+)|( ended)| not confirmed: \S.*))?$`)
)

// glpLookHolds judges a look line of the commit by P-246 (d) to (f), with the stamps of the
// refusals counted for it. A line with no try has the same parts, but its holder has ended or
// is not confirmed, or it names none because the queue was not read or it was another's turn.
func glpLookHolds(kind, line, sha string, counted []time.Time) error {
	m := glpSeen.FindStringSubmatch(line)
	if m == nil {
		return fmt.Errorf("the look line has not P-240 (3)'s form: %q", line)
	}
	unread, stateOf, released, turn, ticket, first, gone, holder, held, ended := m[2] != "", m[3], m[4] != "", m[5], m[6], m[7], m[8] != "", m[9], m[10] != "", m[13] != ""
	if held != (kind == "held without a try") {
		return fmt.Errorf("a line %q has the holder part of the other kind: %q", kind, line)
	}
	var at [4]time.Time // the look, the ticket's first stamp, the holder's start and its hold end
	for i, s := range []string{m[1], first, m[11], m[12]} {
		if s == "" {
			continue
		}
		var err error
		if at[i], err = time.Parse(time.RFC3339Nano, s); err != nil {
			return err
		}
	}
	look := at[0]
	if held && (look.Before(at[2]) || look.After(at[3].Add(2*time.Minute))) {
		return fmt.Errorf("the look at %s is outside its holder's run: %q", look, line)
	}
	if !unread && ticket != sha {
		return fmt.Errorf("the look names the ticket of %s, want %s", ticket, sha)
	}
	live := !unread && !gone && look.Before(at[1].Add(glpSpan))
	if !held && !ended {
		if holder != "" || unread || live && released && turn != "" && turn != sha {
			return nil // the holder was not confirmed, the queue not read, or it was another's turn
		}
		return fmt.Errorf("the line gives no reason for no try: %q", line)
	}
	var before []time.Time
	for _, t := range counted {
		if !t.After(look.Truncate(time.Minute)) {
			before = append(before, t)
		}
	}
	slices.SortFunc(before, time.Time.Compare)
	switch {
	case released || stateOf != "" && stateOf != holder:
		return fmt.Errorf("the state is released or held by %q, the line names %s", stateOf, holder)
	case unread && len(before) > 0, live, gone && len(before) == 5 && look.Truncate(time.Minute).Sub(before[0]) <= glpSpan:
		return nil
	}
	return fmt.Errorf("P-240 (2) asks for a try at this look: %q", line)
}

func (w *glpWorld) looks() error {
	b, err := w.block("Lock refusals")
	if err != nil {
		return err
	}
	table, err := glpTable(b)
	if err != nil {
		return err
	}
	n := 0
	for _, sha := range []string{glpE[:7], "ed6678f"} {
		sec, err := w.section("Lock refusals", "#### E "+sha)
		if err != nil {
			return err
		}
		var held []time.Time
		for _, r := range table[sha] {
			if r.kind == "held" {
				held = append(held, r.at)
			}
		}
		for _, m := range glpLook.FindAllStringSubmatch(sec, -1) {
			if err := glpLookHolds(m[1], m[2], sha, held); err != nil {
				return err
			}
			if strings.Contains(m[2], "lockbusy-") || strings.Contains(m[2], "lockturn-") {
				return fmt.Errorf("a look line names a refusal log: %q", m[2])
			}
			n++
		}
	}
	fmt.Printf("    | %d look lines\n", n)
	if n == 0 {
		return errors.New("no look line was found")
	}
	return nil
}

// ---- the suite ----

func InitializeScenario_senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, glp.kw)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &glpWorld{s: glp, pts: &ptsWorld{s: glp}}
	holds := func(part string) func(string) bool { return func(f string) bool { return strings.Contains(f, part) } }

	step("PR #752 read live with its evidence comments, and a clean checkout of its head", w.given)
	ctx.Step(`^the block "([^"]+)" holds:$`, w.blockHolds)
	step("the evidence holds:", func(t *godog.Table) error { return glpHolds("the evidence", w.evidence(), glpColumn(t)) })
	ctx.Step(`^([0-9a-f]{8}) is an evidence commit whose README holds (".*")$`, w.evidenceCommit)
	ctx.Step(`^((?:[0-9a-f]{8}|, | and )+) are ancestors of ([0-9a-f]{8}(?:\^1?)?)$`, w.ancestors)
	ctx.Step(`^"([^"]+)" is not in (\S+) at ([0-9a-f]{8})$`, w.absent)
	ctx.Step(`^the files under runs/ that hold "(-[0-9a-f]{7}-)" are:$`, func(sha string, t *godog.Table) error { return w.filesAre(glpColumn(t), holds(sha)) })
	ctx.Step(`^the win-, wsl- and alone- files of ([0-9a-f]{7}) are:$`, func(sha string, t *godog.Table) error { return w.filesAre(glpColumn(t), glpRecordOf(sha)) })
	ctx.Step(`^the win-, wsl- and alone- files of ([0-9a-f]{7}) are those that ([0-9a-f]{8}) added$`, w.recordsAdded)
	ctx.Step(`^the blocks "Lanes" and "Lock refusals" have a section "([^"]+)"$`, w.sections)
	ctx.Step(`^the sections of ([0-9a-f]{7}) in the block "Lanes" give its lane records, and WSL where it never ran, these final marks:$`, w.ended)
	ctx.Step(`^the lane records of ([0-9a-f]{7}) are named there, sealed, and name their commit and their own file$`, w.recordsOf)

	step("PR #752 read live with its evidence comments, and a clean checkout of origin/main", w.givenMain)
	step("the lane files of 50d2e0e in the PR's merge commit 23bb9fd1 are listed, and the diffs of 3c1706b6 and 23bb9fd1 read", func() error { return errors.Join(w.listMerged(), w.readDiffs()) })
	step("those files are exactly these four, and none is a WSL file:", func(t *godog.Table) error { return sabSame("the files", w.merged, glpColumn(t)...) })
	step("the Windows record among them is sealed and has the lines:", w.mergedRecord)
	step(`the block "Lanes" marks that record "tries ended (P-157 (4a) (iv))" and calls no record of 50d2e0e qualifying`, w.noProof)
	step("PR #752 is MERGED as 23bb9fd1, which is an ancestor of origin/main", w.prMerged)
	step("both coverage.go diffs only remove entries, together those of:", w.entriesRemoved)
	step("neither diff adds a t.Skip, removes a func Test or changes a budget constant", func() error { return errors.Join(glpLoosens(w.sDiff), glpLoosens(w.mDiff)) })

	step("the lane files of the stage's commits are read", func() error {
		if len(w.stage("lanerun-win", "lanerun-wsl")) == 0 {
			return errors.New("no lanerun log was found")
		}
		return nil
	})
	step(`each refusal log is one, and the block "Lock refusals" names it`, w.refusals)
	step(`each run's log is named in the block "Lanes"`, w.runsNamed)
	step("each entry of that block has one disposition and its own log, and the tries of each commit end at the sixth held refusal or past 1440 minutes with the mark of that bound; 79a5ac4 has R, F2 and a second span of 4320", w.bounds)
	step("each lane has at most three attempts on each commit", w.attempts)
	step("each acquired log holds the lock for 6h40m on Windows, 4h in WSL and 3h55m in its inner log, and 4h in the two Windows logs of P-157 (1)", w.holds)
	step("the log of the final E found the lane lock free at its one try", w.finalLog)
	step(`the f6bea7d files are under runs/interrupted/ as d6f3a8d0 committed them, and the block "Lanes" names them`, w.interrupted)
	step(`the block "Lanes" quotes the stage's own lanediag --check with its command, build and exit code, and no failure in it but the one seal Stage 22.13 repairs`, w.quotedCheck)
	step("that checkout is clean and holds the squash commit of Stage 22.13's one merged PR", w.holdsRepair)
	step("lanediag --check, built from that checkout, prints for its runs folder exactly the check lines the evidence expects", w.lanediag)

	step("a clean checkout of origin/main on the Windows lane host", func() error {
		if runtime.GOOS != "windows" {
			return fmt.Errorf("fail (preflight: service:windows-host): this scenario runs on the Windows lane host, this is %s", runtime.GOOS)
		}
		return w.mainCheckout()
	})
	step("this command runs there once:", func(d *godog.DocString) (err error) {
		w.repaired, err = w.pts.run(w.dir, d.Content, "")
		return err
	})
	step("the tests that failed in the test, coverage and budget gates of win-50d2e0e-20261228T0835Z.txt, with their alone runs on 50d2e0e4, are:", w.failedAre)
	step("each repair is on origin/main, each test set aside passed alone every time, and the pending budget failed by its p95 lines alone", w.answered)
	step("the command exits 0 with three passes of each repaired test and no skip in them", w.repairedPass)

	step("the files the PR changes since its merge base with origin/main are listed", w.listChanged)
	step("they are the evidence README, src/go/loader/loader_test.go and added lane files, with no alone-gatetest- file but:", w.onlyAllowed)
	step("the README change is the one Stage 3.13 paragraph", w.oneParagraph)
	step(`these are the gatetest- logs, and the block "Main repairs" has a P-124 (4) entry for each with its SHA-256 and the verdict its lines bear out:`, w.gatetestsClassed)
	step(`each section of an added alone- file is entered where P-78 allows: in "Other failures seen" under its record and gate if its test passed alone, in a plan gap that places the section if it failed`, w.aloneEntered)
	step(`these are its main-repair commits, with exactly these files, and the block "Main repairs" has an entry for each that names them and gives this reason:`, w.repairsEntered)
	step("none of those commits removes a func Test, adds a t.Skip, or adds a line to coverage.go", w.repairsLoosenNothing)

	step(`"GOWORK=off go -C src/go test -count=1 ./loader" runs there`, func() (err error) {
		w.loader, err = w.pts.run(w.dir, "GOWORK=off go -C src/go test -count=1 ./loader", "")
		return err
	})
	step("its race-built test binary runs in 3 rounds of 12 copies at once, each with the two rename tests 40 times", w.renameCopies)
	step("the package passes", func() error {
		if !strings.HasPrefix(w.loader.out, "ok  \t") {
			return fmt.Errorf("%s does not print ok:\n%s", w.loader.line, w.loader.out)
		}
		return ptsZero(w.loader)
	})
	step("each copy prints PASS and neither Windows file error", w.copiesPass)
	step("readFile retries on both Windows errors, at most 100 times", w.retries)
	step(`the commit f6c24320 changes comment, loop and lint lines of loader_test.go alone, and the block "Main repairs" names it`, w.loaderCommit)

	step("the commit 6d9b6ec9 deletes one line of coverage.go and changes no test file", w.onePin)
	step("each launch entry of 50d2e0e shows runner-temp unset and a temp path of at most 63 bytes", w.launches)
	step(`its one gatetest log passes, was started before its first lane file, and is called passing in the block "Evidence commit E"`, w.finalGatetest)
	step(`every first-parent commit of 12109f35..50d2e0e4 is listed in the block "Main repairs" with the mark of its class, and each one Forge gated with the result on it`, w.classified)
	step("the PR's branch changes nothing under tools/harness-gate, and no lane record of 12109f3 exists", func() error {
		return errors.Join(w.unchanged("tools/harness-gate"), w.filesAre(nil, glpRecordOf("12109f3")))
	})

	step("no file of c658001 was added after 9aeabd0c", func() error {
		out, err := w.s.git("log", "--diff-filter=A", "--name-only", "--format=", "9aeabd0c.."+glpHead, "--", "*c658001*")
		if err == nil && strings.TrimSpace(out) != "" {
			err = fmt.Errorf("added later:\n%s", out)
		}
		return err
	})
	step(`no file under runs/ holds "-14412d0-" or "-3431d29-"`, func() error {
		return errors.Join(w.filesAre(nil, holds("-14412d0-")), w.filesAre(nil, holds("-3431d29-")))
	})
	step("no main repair in d923bf1d touches a package that Stages 21.1 to 21.4 repaired", w.noRepairOfOthers)
	ctx.Step(`^the block "Lock refusals" starts the counts of ([0-9a-f]{8}) at zero, and its entries number from 1 and give the held refusals it counts$`, w.fresh)
	ctx.Step(`^the attempts on ([0-9a-f]{8}) count from 1 in launch entries after that commit, each with its ticket, one lanerun log that acquired the lock and at most one record$`, w.launchesTied)
	ctx.Step(`^the first (\d) of the five checks passed on the parent of ([0-9a-f]{8}), before the edit$`, w.preChecked)
	step(`the five checks on da272a7c are quoted in order, each with "exit: 0", and ended before its first lane file`, w.fiveChecks)
	step("50d2e0e4 has main's bytes of testkit/browser and tools/harness-gate, and every merge after ed6678fb is Forge's", w.mainsBytes)

	step(`the "P-254 outcome of 50d2e0e4:" line of the block "Main repairs" is read, as its last "Update to part" entry leaves it`, w.readOutcome)
	step(`it is one of the three outcomes of P-254 (7), and the end or the alone runs it names bear it out`, w.decided)
	step("what that outcome asks holds: 50d2e0e4 is still the last E and nothing of R254 is there, or the P-254 E holds R254 and replaces it", w.afterwards)

	step("the body and each evidence comment have at most 60000 characters", w.lengths)
	step("each evidence comment is on PR #752, starts with the heading of its pointer, and the parts of each block count from 1 to n in order", func() error { return glpInOrder(w.comments) })
	step(`the moved terminal report of 1c7ce1d ends part 3 of the block "Lanes", stands there once, and part 4 keeps only its first line and the line that says where it is`, w.reportMoved)
	step("that report has 3694 characters with the SHA-256 P-258 (5) states, and is what part 4 held on 2026-12-25T18:37:55Z", w.reportUnchanged)
	step(`without that report and its heading, parts 1 to 3 of the block "Lanes" rebuild to the source P-203 (9) fixes, 121656 characters with its SHA-256`, w.rebuilt)
	step("the last version of the body that holds the whole block, without its E 3 section, is the same source", w.history)
	step(`E 3 opens part 4 of the block "Lanes", and one "E 3 <full hash> (P-186 (3))" line exists`, w.e3Opens)

	step(`the block "Evidence commit E" names 50d2e0e4 as the current E`, w.currentE)
	step(`its refusal logs, its refusal entries and the held refusals its section of the block "Lock refusals" counts are the same number, at most six`, w.refusalsEqual)
	step("each look line of 50d2e0e and of ed6678f gives the reason P-246 accepts for its hold or for no try, and names no log", w.looks)
}

func TestE2E_senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main(t *testing.T) {
	kw, err := mcrKeywords(glpName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	// P-251 (1): on Windows a race build finds its libraries only with the compiler's folder first.
	if gcc, err := exec.LookPath("gcc"); err == nil && runtime.GOOS == "windows" {
		t.Setenv("PATH", filepath.Dir(gcc)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	glp = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                glpName,
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"senders_uploads_importer_and_updater_operator_test_gate_lane_proof_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the operator test gate lane proof scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestGlpALookThatCalledForATryIsRefused(t *testing.T) {
	const good = `2026-12-27T08:30:19.862Z; state held 206 6c6435d win 113472; turn none; ticket ed6678f-win first 2026-12-27T06:42:32.915Z, 6 live before it; holder 113472, E:\work\lanes\lanerun-win-6c6435d-20261227T0824Z.txt, created 2026-12-27T08:24:29.8392160Z, --hold 240m, hold end 2026-12-27T12:24:29Z`
	one := []time.Time{time.Date(2026, 12, 27, 6, 42, 0, 0, time.UTC)}
	gone := sabSwap(good, "first 2026-12-27T06:42:32.915Z, 6 live before it", "not live")
	unread := sabSwap(good, "state held 206 6c6435d win 113472; turn none; ticket ed6678f-win first 2026-12-27T06:42:32.915Z, 6 live before it", "queue not read: open queue")
	const hold, none = "held without a try", "no try"
	upTo := func(line string) string { s, _, _ := strings.Cut(line, ", E:"); return s }
	turn := sabSwap(good[:strings.Index(good, "; holder")], "held 206 6c6435d win 113472; turn none", "released 206; turn 6c6435d-win until 2026-12-27T08:31Z")
	type look struct {
		kind, line string
		held       []time.Time
	}
	for name, l := range map[string]look{
		"a live ticket":        {hold, good, one},
		"no ticket after five": {hold, gone, slices.Repeat(one, 5)},
		"no queue after one":   {hold, unread, one},
		"an ended holder":      {none, upTo(good) + " ended", one},
		"an unconfirmed one":   {none, upTo(good) + " not confirmed: no such process", nil},
		"no queue and no try":  {none, unread[:strings.Index(unread, "; holder")], nil},
		"another's turn":       {none, turn, nil},
	} {
		if err := glpLookHolds(l.kind, l.line, "ed6678f", l.held); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, l := range map[string]look{
		"no ticket after one":       {hold, gone, one},
		"no queue and no refusal":   {hold, unread, nil},
		"a ticket a day old":        {hold, sabSwap(good, "first 2026-12-27T06:42", "first 2026-12-26T06:42"), one},
		"another commit's ticket":   {hold, sabSwap(good, "ticket ed6678f", "ticket 50d2e0e"), one},
		"a released lock":           {hold, sabSwap(good, "held 206 6c6435d win 113472", "released 206"), one},
		"another holder":            {hold, sabSwap(good, "holder 113472", "holder 1"), one},
		"a look before its holder":  {hold, sabSwap(good, "2026-12-27T08:30", "2026-12-27T08:20"), one},
		"a look past the hold end":  {hold, sabSwap(good, "2026-12-27T12:24:29Z", "2026-12-27T08:28:00Z"), one},
		"no try with a holder":      {none, good, one},
		"no try and no reason":      {none, good[:strings.Index(good, "; holder")], one},
		"an own turn not taken":     {none, sabSwap(turn, "turn 6c6435d", "turn ed6678f"), one},
		"ended, a try was due":      {none, upTo(gone) + " ended", one},
		"a line with no hold given": {hold, sabSwap(good, " --hold 240m,", ""), one},
	} {
		if glpLookHolds(l.kind, l.line, "ed6678f", l.held) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAnEntryThatIsMissingIsRefused(t *testing.T) {
	list := strings.Split("- Merges: **ungated (P-57)**.\n  - `aaaaaaaa` (`x`)\n- Logs\n  - `bbbbbbbb`: `log commit (P-104 (5))`\n  - `cccccccc`\n    # eeeeeeee01  ungated (P-57), merge of main 11", "\n")
	if !glpMarked(list, "aaaaaaaa", glpMerge) || !glpMarked(list, "bbbbbbbb", glpLog) || !glpMarked(list, "eeeeeeee", glpMerge) {
		t.Error("a mark on the line or its parent is not read")
	}
	if glpMarked(list, "cccccccc", glpLog) || glpMarked(list, "cccccccc", glpMerge) || glpMarked(list, "dddddddd", glpMerge) {
		t.Error("a mark of another bullet is taken")
	}
}

func TestGlpAnAloneRunEnteredElsewhereIsRefused(t *testing.T) {
	const rec = "win-1c7ce1d-20261224T0529Z.txt"
	const file = "alone-" + rec
	run := func(gate, test string, pass bool) string {
		if pass {
			return "run: " + gate + " " + test + "\n" + strings.Repeat("--- PASS: "+test+" (1.00s)\n", 3) + "exit: 0\n"
		}
		return "run: " + gate + " " + test + "\n--- FAIL: " + test + " (1.00s)\nFAIL\nexit: 1\n"
	}
	const verdict = "**set aside: passed alone 3 of 3 (P-194 (2), (8))**"
	const seen = "- **`" + rec + "` (Windows attempt 1): one is set aside.**\n  - **`TestA`** (`test` gate, `a_test.go`): " + verdict + "\n  - **`TestB`** (`test` and `coverage` gate, `b_test.go`): **not set aside: failed alone (P-194 (6))**\n"
	const gap = "### Plan gap (turn of today)\n- **The tests** (`" + file + "`):\n  `TestB` (sections 2 and 3) and `TestC` (lines 14-17).\n"
	pass, fails := run("test", "TestA", true), run("test", "TestB", false)+run("coverage", "TestB", true)+run("test", "TestC", false)
	const status = "TestEveryReasonHasAStatus"
	const repair = "- File: `" + file + "`, section `run: test " + status + "`\n"
	judge := func(file, text, seen, body, repairs string) error {
		out, err := glpUnentered(file, text, glpNotedIn(seen), glpGaps(body), repairs)
		if len(out) != 0 {
			err = errors.Join(err, errors.New(strings.Join(out, "\n")))
		}
		return err
	}
	const self, selfRec = "alone-gatetest-d923bf1-20261223T1654Z.txt", "gatetest-d923bf1-20261223T1654Z.txt"
	const selfSeen = "- **`TestA`** (`self` tests, `a_test.go`), in `" + selfRec + "`: " + glpNotRerun + "\n  - `made before P-208`: `" + self + "`\n"
	// TestC's section is lines 15 to 18 here.
	whole := sabSwap(gap, "14-17", "15-18")
	for name, err := range map[string]error{
		"each where it belongs":      judge(file, pass+fails, seen, whole, ""),
		"a file of one section":      judge(file, run("budget", "TestB", false), seen, "### Settled plan gap: settled\n- `TestB`\n- `"+file+"`\n", ""),
		"a run before P-208":         judge(self, run("self", "TestA", true), selfSeen, "", ""),
		"one of P-219 (5)'s repairs": judge(file, run("test", status, false), "", "", repair),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"another gate":                 judge(file, run("coverage", "TestA", true), seen, whole, ""),
		"another record":               judge(file, pass, strings.ReplaceAll(seen, "T0529Z", "T0530Z"), whole, ""),
		"a pass in the plan gap alone": judge(file, pass, "", "### Plan gap\n- `TestA` (section 1), `"+file+"`\n", ""),
		"a pass in a quotation":        judge(file, pass, "- `TestA` in `"+rec+"`, `test` gate, set aside\n", whole, ""),
		"a pass not set aside":         judge(file, pass, sabSwap(seen, verdict, "**not set aside: failed alone (P-194 (6))**"), whole, ""),
		"a failure seen, in no gap":    judge(file, pass+fails, seen, "", ""),
		"a failure under another head": judge(file, pass+fails, seen, sabSwap(whole, "### Plan gap", "### Lanes"), ""),
		"a gap of another file":        judge(file, pass+fails, seen, sabSwap(whole, file, "alone-win-50d2e0e-20261228T0835Z.txt"), ""),
		"a section the gap leaves out": judge(file, pass+fails, seen, sabSwap(whole, "sections 2 and 3", "section 2"), ""),
		"another test's lines":         judge(file, pass+fails, seen, gap, ""),
		"a failure set aside":          judge(file, pass+fails, sabSwap(seen, "**not set aside: failed alone (P-194 (6))**", verdict), whole, ""),
		"a repair of another test":     judge(file, run("test", "TestB", false), "", "", strings.ReplaceAll(repair, status, "TestB")),
		"a repair of another gate":     judge(file, run("coverage", status, false), "", "", repair),
		"two passes of three":          judge(file, strings.Replace(pass, "--- PASS: TestA (1.00s)\n", "", 1), seen, whole, ""),
		"a run before P-208, unnamed":  judge(self, run("self", "TestA", true), strings.ReplaceAll(selfSeen, self, "x"), "", ""),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpALoosenedTestIsRefused(t *testing.T) {
	const good = "-func TestA(t *testing.T) {\n+func TestA(t *testing.T) { // moved\n+\tif len(cat.Skipped) != 0 {\n"
	if err := glpLoosens(good); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]string{
		"a skip":           good + "+\tt.Skip(\"later\")\n",
		"a removed test":   good + "-func TestB(t *testing.T) {\n",
		"a budget changed": good + "-const readyBudget = 3 * time.Second\n+const readyBudget = 9 * time.Second\n",
	} {
		if glpLoosens(d) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpRefusalsPastTheirBoundAreRefused(t *testing.T) {
	const head = "| # | log | holder pid / binary | lookup / disposition |\n|---|---|---|---|\n"
	judge := func(sha string, rows ...string) error {
		text := head
		for i, r := range rows {
			stamp, end, _ := strings.Cut(r, " ")
			text += fmt.Sprintf("| %d | `lockbusy-win-%s-%s.txt` | `41` x | %s |\n", i+1, sha, stamp, end)
		}
		table, err := glpTable(text)
		return errors.Join(err, glpBound(sha, table[sha]))
	}
	const held, bound = " **held**", " **held**; `bound reached (P-64 (4), P-157 (3))`"
	const r1 = " **held**; `span 1 bound reached (P-64 (4), P-157 (3), P-159 (1))`: R = T1"
	span1 := []string{"20261219T0824Z" + held, "20261219T0953Z" + held, "20261219T1100Z" + held, "20261220T0100Z" + held, "20261220T0800Z" + held}
	const f2 = "20261221T0402Z **held**; `span 2`, `F2 (P-159 (2))`"
	spans := func(more ...string) []string { return append(slices.Clone(span1), more...) }
	span2 := func(last string) []string { return spans("20261221T0258Z"+r1, f2, last+" **held**; `span 2`") }
	for name, err := range map[string]error{
		"a span of 1440 minutes":         judge("da2be04", "20261216T0000Z"+held, "20261217T0000Z"+held),
		"a bound past the span":          judge("d923bf1", "20261216T0000Z"+held, "20261217T0001Z"+bound),
		"a sixth held refusal":           judge("d923bf1", spans("20261220T0801Z"+bound)...),
		"da2be04's older mark":           judge("da2be04", "20261216T0000Z"+held, "20261217T0001Z"+held+"; P-64 (4) bound reached, no further try on E"),
		"the second span at its bound":   judge("79a5ac4", append(span2("20261221T0617Z"), "20261224T0403Z **held**; `span 2`, `bound reached (P-64 (4), P-159 (2))`")...),
		"a second span of 4320 minutes":  judge("79a5ac4", span2("20261224T0402Z")...),
		"a refusal that is not counted":  judge("da2be04", "20261216T0000Z"+held, "20261218T0000Z `not counted (P-64 (3))`"),
		"no holder, and a named retry":   glpBound("da2be04", []glpRow{{n: 1, sha: "da2be04", lane: "win", kind: "no holder", holder: "none", disposition: "lanerun-win-da2be04-20261216T0001Z.txt"}}),
		"the count its entries give":     glpClaimed("`da2be041` is E. **1 held refusal of 6, 0 undeclared 124s", "da2be04", []glpRow{{kind: "held"}}),
		"an undeclared 124 in its count": glpClaimed("`da2be041` is E. **0 held refusals of 6, 1 undeclared 124", "da2be04", []glpRow{{kind: "undeclared"}}),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"1441 minutes with no mark":     judge("da2be04", "20261216T0000Z"+held, "20261217T0001Z"+held),
		"a try after the bound":         judge("d923bf1", spans("20261220T0801Z"+bound, "20261221T0300Z"+held)...),
		"another refusal than R":        judge("79a5ac4", spans("20261221T0259Z"+r1, f2)...),
		"R with another mark":           judge("79a5ac4", spans("20261221T0258Z"+bound, f2)...),
		"R alone":                       judge("79a5ac4", spans("20261221T0258Z"+r1)...),
		"no F2":                         judge("79a5ac4", spans("20261221T0258Z"+r1, "20261221T0402Z **held**; `span 2`")...),
		"another refusal as F2":         judge("79a5ac4", spans("20261221T0258Z"+r1, "20261221T0403Z **held**; `span 2`, `F2 (P-159 (2))`")...),
		"F2 twice":                      judge("79a5ac4", append(span2("20261221T0617Z"), "20261221T0700Z **held**; `span 2`, `F2 (P-159 (2))`")...),
		"a later entry of no span":      judge("79a5ac4", append(span2("20261221T0617Z"), "20261221T0700Z"+held)...),
		"span 1's mark elsewhere":       judge("d923bf1", spans("20261220T0801Z"+r1)...),
		"a mark on an uncounted entry":  judge("d923bf1", spans("20261220T0801Z `queue busy (P-90 (C1) (c))`; `bound reached (P-64 (4), P-157 (3))`")...),
		"a mark before the bound":       judge("d923bf1", "20261216T0000Z"+bound),
		"a second span of 4321 minutes": judge("79a5ac4", span2("20261224T0403Z")...),
		"another commit's second span":  judge("da2be04", span2("20261224T0402Z")...),
		"no disposition":                judge("da2be04", "20261216T0000Z the fifth held refusal of six"),
		"two dispositions":              judge("da2be04", "20261216T0000Z"+held+"; `queue busy (P-90 (C1) (c))`"),
		"no holder, but a pid":          judge("da2be04", "20261216T0000Z `no holder (P-64 (3))`; lanerun-win-da2be04-20261216T0001Z.txt"),
		"held by nobody":                glpBound("da2be04", []glpRow{{n: 1, kind: "held", holder: "none"}}),
		"a first entry numbered 2":      glpBound("da2be04", []glpRow{{n: 2, kind: "held", holder: "41"}}),
		"a count its entries deny":      glpClaimed("`da2be041` is E. **2 held refusals of 6", "da2be04", []glpRow{{kind: "held"}}),
		"no count":                      glpClaimed("`da2be041` is E.", "da2be04", nil),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpALaneRunAfterTheTriesEndedIsRefused(t *testing.T) {
	at := time.Date(2026, 12, 24, 4, 3, 0, 0, time.UTC)
	ended := func(mark string) []glpRow {
		return []glpRow{{log: "first", at: at.Add(-time.Hour)}, {log: "last", at: at, disposition: "**held**; " + mark}}
	}
	first, bound := ended("`bound reached (P-64 (4), P-157 (3))`"), ended(glpBoundMark("79a5ac4", true))
	for name, err := range map[string]error{
		"runs up to the bound":     glpNoneAfter(first, []string{"lanerun-win-d923bf1-20261224T0300Z.txt", "win-d923bf1-20261224T0403Z.txt"}),
		"a run after R":            glpNoneAfter(ended(glpBoundMark("79a5ac4", false)), []string{"lanerun-win-79a5ac4-20261224T0404Z.txt"}),
		"a run after no bound":     glpNoneAfter(ended("no mark"), []string{"win-d923bf1-20261224T0404Z.txt"}),
		"a run without a refusal":  glpNoneAfter(nil, []string{"win-d923bf1-20261224T0404Z.txt"}),
		"a bound that ran no lane": glpNoneAfter(first, nil),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"a run a minute after the bound":  glpNoneAfter(first, []string{"win-d923bf1-20261224T0300Z.txt", "lanerun-win-d923bf1-20261224T0404Z.txt"}),
		"an interrupted run after it":     glpNoneAfter(first, []string{"interrupted/win-d923bf1-20261224T0404Z.txt"}),
		"a WSL run after da2be04's bound": glpNoneAfter(ended(glpBoundMark("da2be04", false)), []string{"wsl-da2be04-20261224T0404Z.txt"}),
		"a run after the second span":     glpNoneAfter(bound, []string{"lanerun-wsl-79a5ac4-20261224T0404Z-inner.txt"}),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpACheckLineNobodyExpectsIsRefused(t *testing.T) {
	const rec, fine, open = "win-50d2e0e-20261228T0835Z.txt", "lanediag: check: 37 records, every class recomputes\n", glpCheck + "win-50d2e0e-20261228T0835Z.txt: 2 package timeouts and no class file\n"
	read := func(string) (string, error) { return strings.Repeat("panic: test timed out after 10m0s\n", 2), nil }
	want, err := glpExpected("- `"+rec+"`: `diagnosis continues (a1)`", nil, read)
	if err := errors.Join(err, glpCheckLines(fine, 0, nil), glpCheckLines(open, 1, want)); err != nil {
		t.Error(err)
	}
	const run = "win-50d2e0e-20261228T0835Z"
	const none = glpCheck + rec + ": 2 package timeouts and no class file"
	const goes, orphan = "- `" + rec + "`: `diagnosis continues (a2)`", glpCheck + "diag-" + run + "-a2-1.txt diag-" + run + "-a2-2.txt: attempt 2 has no class file"
	class, diag2 := []string{"class-" + run + "-a1.txt"}, []string{"diag-" + run + "-a2-2.txt", "diag-" + run + "-a2-1.txt"}
	sealed := func(body string) string { return fmt.Sprintf("%ssha256: %x\n", body, sha256.Sum256([]byte(body))) }
	texts := func(m map[string]string) func(string) (string, error) {
		return func(f string) (string, error) {
			if t, ok := m[f]; ok {
				return t, nil
			}
			return read(f)
		}
	}
	busy := texts(map[string]string{"class-" + run + "-a1.txt": "attempt: 1\nrun queue-busy\nsha256: x\n", "class-" + run + "-a2.txt": "attempt: 2\nrun queue-busy\nsha256: x\n"})
	const inner = "interrupted/lanerun-wsl-50d2e0e-20261228T0835Z"
	moved := texts(map[string]string{inner + ".txt": sealed("lanerun: acquired after 0s\n"), inner + "-inner.txt": sealed("lanerun: exit 1\n")})
	const wsl = "- `wsl-50d2e0e-20261228T0835Z.txt` is left undiagnosed"
	for name, c := range map[string]struct {
		lanes string
		files []string
		read  func(string) (string, error)
		want  []string
	}{
		"no open diagnosis":           {"- `" + rec + "`: `qualifying`\n- no record is left undiagnosed", diag2, read, nil},
		"a class file, no diag yet":   {goes, class, read, nil},
		"diag files after a class":    {goes, append(diag2, class...), read, []string{orphan}},
		"diag files and no class":     {goes, diag2, read, []string{none, orphan}},
		"a pending filing":            {"`" + rec + "`\n  - Diagnosis filing (a1): pending, 0 of 21 files", nil, read, []string{none}},
		"a part of a filing":          {"`" + rec + "`\n  - Diagnosis filing (a2): 2 of 21 files", append(diag2, class...), read, []string{orphan}},
		"a filing that is done":       {"`" + rec + "`\n  - Diagnosis filing (a1): 21 of 21 files", class, read, nil},
		"a stopped filing":            {"`" + rec + "`\n  - Diagnosis filing (a1): stopped, 0 of 21 files (P-157 (4g))", nil, read, []string{none}},
		"left undiagnosed":            {"- left undiagnosed: `" + rec + "`", nil, read, []string{none}},
		"the queue fault":             {"- `" + rec + "`: P-90 (C3) (d)'s queue fault", append(class, "class-"+run+"-a2.txt"), busy, []string{glpCheck + "class-" + run + "-a2.txt: a second consecutive run queue-busy"}},
		"its second class not placed": {"- `" + rec + "`: P-90 (C3) (d)'s queue fault", class, busy, nil},
		"a moved run that is whole":   {wsl, []string{inner + ".txt", inner + "-inner.txt"}, moved, []string{glpCheck + "interrupted/wsl-50d2e0e-20261228T0835Z: every file is sealed and paired"}},
		"a moved run with a gap":      {wsl, []string{inner + ".txt"}, moved, nil},
	} {
		if got, err := glpExpected(c.lanes, c.files, c.read); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v, want %q", name, got, err, c.want)
		}
	}
	if _, err := glpExpected("#### E\n`diagnosis continues (a1)`", nil, read); err == nil {
		t.Error("an open diagnosis of no record: accepted")
	}
	for name, err := range map[string]error{
		"a line nobody expects":  glpCheckLines(glpCheck+"win-c9a00a2-20261225T1255Z.txt: the sha256: line does not match\n", 1, nil),
		"an expected line twice": glpCheckLines(open+open, 1, want),
		"an expected line gone":  glpCheckLines(fine, 0, want),
		"no record checked":      glpCheckLines("lanediag: check: 0 records, every class recomputes\n", 0, nil),
		"a warning, none due":    glpCheckLines(fine+"warning: 1 file skipped\n", 0, nil),
		"a warning, one due":     glpCheckLines(open+"warning: 1 file skipped\n", 1, want),
		"a blank line":           glpCheckLines(fine+"\n", 0, nil),
		"nothing printed":        glpCheckLines("", 0, nil),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpALaunchWithoutItsFilesIsRefused(t *testing.T) {
	const sha, log = "da272a7c", "lanerun-win-da272a7-20261226T0914Z.txt"
	const good = "##### Windows attempt 1 on `da272a7c`: launched 2026-12-26T09:13:40Z, ended\n  invocation: C:\\t\\harness-gate.exe lanerun --ticket da272a7-win --wait 0s --hold 400m --log E:\\work\\lanes\\lanerun-win-da272a7-20261226T0913Z.txt -- pwsh\n"
	made := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	files := []string{log, "win-da272a7-20261226T0914Z.txt"}
	if err := glpLaunches(good, sha, made, files); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"a count not from 1":      glpLaunches(sabSwap(good, "attempt 1", "attempt 2"), sha, made, files),
		"another commit's ticket": glpLaunches(sabSwap(good, "--ticket da272a7", "--ticket 9d29921"), sha, made, files),
		"another commit's log":    glpLaunches(sabSwap(good, "lanerun-win-da272a7", "lanerun-win-9d29921"), sha, made, files),
		"a launch before it":      glpLaunches(good, sha, made.AddDate(0, 0, 2), files),
		"a log before the launch": glpLaunches(good, sha, made, append(files, "lanerun-win-da272a7-20261226T0100Z.txt")),
		"two logs of one launch":  glpLaunches(good, sha, made, append(files, "lanerun-win-da272a7-20261226T1000Z.txt")),
		"no log":                  glpLaunches(good, sha, made, files[1:]),
		"a WSL log, no launch":    glpLaunches(good, sha, made, append(files, "lanerun-wsl-da272a7-20261226T1000Z.txt")),
		"no launch entry":         glpLaunches("", sha, made, nil),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAForgeResultNobodyStatedIsRefused(t *testing.T) {
	from := time.Unix((639338372218439473-621355968000000000)/10_000_000-3, 0)
	c := glpCommit{sha: "da272a7c4c5522fde4afb14fdafa0f1c55e44156", iter: "24", from: from, to: from.Add(time.Hour)}
	const good = "- **Forge's build gate, iteration 24: passed.** `build-24-639338372218439473.log`\n- **Test gate: PASS, scoped.**\n  - first `test-24-639338380066956121.log`"
	judge := func(text string, c glpCommit, carries bool) error {
		r, err := glpForge(strings.Split(text, "\n"), c)
		return errors.Join(err, glpGreen(c, r, carries, map[string]string{"9afce2e4": "build passed, test passed", "f73d6957": "build pass, test red"}))
	}
	const carried = "candidate G = `da272a7c4c55`, `gates: carried from 9afce2e (P-147)`"
	red := c
	red.sha = "f73d6957f3b6"
	for name, err := range map[string]error{
		"both logs passed": judge(good, c, false), "carried gates": judge(carried, c, true), "the red append of P-196": judge(sabSwap(good, "PASS", "FAIL"), red, false),
		"a stated iteration": judge("- `da272a7c`: Forge's result (iteration 24): gates passed.", c, false),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	late := c
	late.to = from.Add(time.Minute)
	for name, err := range map[string]error{
		"the word Forge alone":     judge("- `da272a7c`: Forge's commit, its Forge result is below", c, false),
		"a failed test gate":       judge(sabSwap(good, "PASS", "FAIL"), c, false),
		"a log without a verdict":  judge(sabSwap(good, "PASS", "see"), c, false),
		"another iteration's logs": judge(strings.ReplaceAll(good, "-24-", "-25-"), c, false),
		"a log after the next one": judge(good, late, false),
		"gates carried by code":    judge(carried, c, false),
		"gates carried from red":   judge(sabSwap(carried, "9afce2e", "f73d695"), c, true),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAPreCheckOfAnotherHeadIsRefused(t *testing.T) {
	const parent = "3551add4aaaa"
	good := "- The starting head `3551add4` holds it\n- **Pre-check on that head, before the edit**:\n\n  ```text\n  > " + strings.Join(glpCmds[:3], "\n  ok\n  exit: 0\n  > ") + "\n  ok\n  exit: 0\n  ```\n"
	named := sabSwap(strings.ReplaceAll(good, "> ", "run: "), "text\n", "text\n  commit: "+parent+"\n")
	if err := errors.Join(glpPreCheck(good, parent, 3), glpPreCheck(named, parent, 3)); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"another head":         glpPreCheck(good, "aaaaaaaaaaaa", 3),
		"another named commit": glpPreCheck(sabSwap(named, "commit: 3551add4", "commit: aaaaaaaa"), parent, 3),
		"a run too few":        glpPreCheck(good, parent, 4),
		"a failed run":         glpPreCheck(strings.Replace(good, "exit: 0", "exit: 1", 1), parent, 3),
		"no fence":             glpPreCheck("starting head `3551add4`\n**Pre-check on that head** passed\n", parent, 3),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAnAnswerItsRunsDenyIsRefused(t *testing.T) {
	gate := func(n int, name, text, end string) string {
		return fmt.Sprintf("harness-gate: gate %d/14 %s -- go test\n%sharness-gate: %s %s (1s)\n", n, name, text, end, name)
	}
	const p95 = "        budget_test.go:117: p95 = 4.16s over 6 searches, over the budget of 3s\n"
	rec := gate(5, "test", "--- FAIL: TestA (1s)\n", "FAIL") + gate(6, "coverage", "--- FAIL: TestA (1s)\n--- FAIL: TestB (1s)\n", "FAIL") + gate(10, "budget", "--- FAIL: TestC (1s)\n"+p95, "FAIL")
	run := func(gate, test, end string, results ...string) string {
		s := "run: " + gate + " " + test + "\ncommand: go test -count=3\ncommit: " + glpE + "\n"
		for _, r := range results {
			s += "--- " + r + ": " + test + " (1s)\n"
		}
		return s + "exit: " + end + "\n"
	}
	inTest := run("test", "TestA", "1", "FAIL")
	alone := inTest + run("coverage", "TestA", "1", "FAIL", "FAIL", "FAIL") + run("coverage", "TestB", "0", "PASS", "PASS", "PASS")
	want := []string{"TestA | test coverage | exited 1 | failed 3 of 3", "TestB | coverage | none | passed 3 of 3", "TestC | budget | none | none"}
	if got, err := glpFailures(rec, alone); err != nil || !slices.Equal(got, want) {
		t.Fatalf("%q, %v", got, err)
	}
	for name, in := range map[string][2]string{
		"a gate that passed":    {sabSwap(rec, "FAIL coverage", "PASS coverage"), alone},
		"a fourth failed gate":  {rec + gate(12, "cross-compile", "", "FAIL"), alone},
		"no alone run":          {rec, sabSwap(alone, inTest, "")},
		"two alone runs":        {rec, alone + inTest},
		"a run nobody owed":     {rec, alone + run("test", "TestB", "0", "PASS", "PASS", "PASS")},
		"a run of another test": {rec, alone + run("test", "TestD", "0", "PASS", "PASS", "PASS")},
		"a run for the budget":  {rec, alone + run("budget", "TestC", "0", "PASS", "PASS", "PASS")},
		"two passes of three":   {rec, sabSwap(alone, run("coverage", "TestB", "0", "PASS", "PASS", "PASS"), run("coverage", "TestB", "0", "PASS", "PASS"))},
		"a run on another E":    {rec, strings.ReplaceAll(alone, glpE, glpS)},
	} {
		if got, err := glpFailures(in[0], in[1]); err == nil && slices.Equal(got, want) {
			t.Errorf("%s: accepted", name)
		}
	}

	const part = "    --- FAIL: TestC/x (1s)\n"
	pend, pass := "--- FAIL: TestC (1s)\n    corpus_test.go:51: tree read once in 2.2s\n"+part+"        budget_test.go:114: n=6 p50=1.1s p95=4.16s max=4.16s lines=250 (budget 3s)\n"+p95+"FAIL\n", "--- PASS: TestA (1s)\n"
	budget := []string{"TestC", "budget", "none", "none", "pending"}
	if err := errors.Join(glpAnswer([]string{"TestB", "coverage", "none", "passed 3 of 3", "set aside"}, pend), glpAnswer(budget, pend), glpPassed(strings.Repeat(pass, 3), "TestA")); err != nil {
		t.Error(err)
	}
	for name, err := range map[string]error{
		"set aside with a failed run": glpAnswer([]string{"TestB", "test coverage", "failed 3 of 3", "passed 3 of 3", "set aside"}, pend),
		"set aside with no run":       glpAnswer([]string{"TestC", "budget", "none", "none", "set aside"}, pend),
		"pending outside the budget":  glpAnswer([]string{"TestB", "coverage", "none", "none", "pending"}, pend),
		"pending with another error":  glpAnswer(budget, sabSwap(pend, p95, p95+"        budget_test.go:90: no result\n")),
		"pending with no p95 line":    glpAnswer(budget, sabSwap(pend, p95, "")),
		"a part with no p95 line":     glpAnswer(budget, sabSwap(pend, part, part+part)),
		"a p95 line of no part":       glpAnswer(budget, sabSwap(pend, part, "")),
		"an answer nobody defined":    glpAnswer([]string{"TestB", "coverage", "none", "passed 3 of 3", "accepted"}, pend),
		"two passes of the repair":    glpPassed(strings.Repeat(pass, 2), "TestA"),
		"a skipped part":              glpPassed(strings.Repeat(pass, 3)+"    --- SKIP: TestA/x (0s)\n", "TestA"),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAProofNobodyHasIsRefused(t *testing.T) {
	const good = "#### E 50d2e0e (P-253)\n| `" + glpWin + "` | record | `" + glpEnded + "` |"
	if err := glpNoProof("| `win-9d29921-20261225T0158Z.txt` | `qualifying` |\n"+good, good); err != nil {
		t.Error(err)
	}
	const claim = "| `wsl-50d2e0e-20261229T0000Z.txt` | `qualifying` |"
	for name, err := range map[string]error{
		"no mark":                glpNoProof(good, sabSwap(good, glpEnded, "repair")),
		"a claim":                glpNoProof(good, good+"\n"+claim),
		"a claim somewhere else": glpNoProof(claim+"\n"+good, good),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpASealNobodyRepairedIsRefused(t *testing.T) {
	const oid = "0123456789012345678901234567890123456789"
	if got, err := glpMerged(`[{"number":1,"mergeCommit":{"oid":"` + oid + `"}}]`); err != nil || got != oid {
		t.Errorf("a merged repair gives %q, %v", got, err)
	}
	if _, err := glpMerged("[]"); err == nil {
		t.Error("no merged repair: accepted")
	}
	const quote = "**`lanediag --check`, launcher built from `origin/main` `" + oid + "`.**\n\n```text\n1. The whole runs/\n   E:\\x-hg.exe lanediag --check --out E:\\wt\\evidence\\runs\n   " + glpCheck + glpBadSeal + "\n   exit 1\n2. Another\n```\n"
	fine := sabSwap(sabSwap(quote, glpCheck+glpBadSeal, "lanediag: check: 37 records, every class recomputes"), "exit 1", "exit 0")
	if err := errors.Join(glpQuotedCheck(quote), glpQuotedCheck(fine)); err != nil {
		t.Error(err)
	}
	for name, q := range map[string]string{
		"another seal":        sabSwap(quote, "win-c9a00a2", "win-50d2e0e"),
		"a second line":       sabSwap(quote, "   exit 1", "   "+glpCheck+"another line\n   exit 1"),
		"no exit code":        sabSwap(quote, "   exit 1\n", ""),
		"no commit of main":   sabSwap(quote, "`"+oid+"`", ""),
		"the seal and exit 0": sabSwap(quote, "exit 1", "exit 0"),
	} {
		if glpQuotedCheck(q) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAReportThatDidNotMoveWholeIsRefused(t *testing.T) {
	const report = glpOpens + "\n\n" + glpNoLane + "\n\n" + glpChecked + "\n- one"
	good := []string{"p1", "p2", "p3\n\n" + glpMoved + "\n" + glpMovedBy + "\n\n" + report + "\n", "p4\n\n" + glpOpens + "\n" + glpMovedTo + "\n\n#### E dbd8188 (P-219)\n"}
	judge := func(p []string) error {
		r, err := glpReport(p)
		if err != nil {
			return err
		}
		if r != report {
			return fmt.Errorf("the report is %q", r)
		}
		return glpMovedOnce(p, r)
	}
	if err := judge(good); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func([]string){
		"a section after it":     func(p []string) { p[2] += "\n#### E x\n" },
		"no move line":           func(p []string) { p[2] = sabSwap(p[2], glpMovedBy, "Moved.") },
		"its heading twice":      func(p []string) { p[0] += "\n" + glpMoved + "\n" },
		"its text left behind":   func(p []string) { p[3] += report + "\n" },
		"a line of it elsewhere": func(p []string) { p[1] += "\n" + glpNoLane + "\n" },
		"no pointer in part 4":   func(p []string) { p[3] = sabSwap(p[3], glpMovedTo, "") },
		"more than the pointer":  func(p []string) { p[3] = sabSwap(p[3], glpMovedTo, glpMovedTo+"\n- one") },
	} {
		p := slices.Clone(good)
		edit(p)
		if judge(p) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAnOutcomeItsRunsDenyIsRefused(t *testing.T) {
	const rec, spawn, guide = "win-50d2e0e-20261228T0835Z.txt", "TestNoSpawnOutsideSubprocess", "TestCatalogueAndBody"
	const line = "- `P-254 outcome of 50d2e0e4: "
	if got, err := glpOutcome(line + "R254 needed, by a`\n**Update to part 2**\n  " + line[2:] + "tries ended, by b` (x)\n"); err != nil || got != "tries ended, by b" {
		t.Errorf("the update does not count: %q, %v", got, err)
	}
	for name, text := range map[string]string{"no line": "", "two lines": line + "a`\n" + line + "b`\n", "an update with no line above": "**Update to part 1**\n" + line + "a`\n"} {
		if _, err := glpOutcome(text); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	full := "harness-gate: gate 5/14 test -- what\n--- FAIL: " + spawn + " (1s)\nharness-gate: FAIL test (1s)\nharness-gate: --keep-going: ran 14 of 14 gates, failed 1: test\nended: 2026-12-28T14:00:00Z\n"
	alone := func(test, end string) string {
		return "run: test " + test + "\ncommand: go test -v -count=3 -run '^" + test + "$' ./x\ncommit: " + glpE + "\nstarted: 2026-12-28T14:38:32Z\n" + end
	}
	failed, passed := "--- FAIL: x (1s)\nFAIL\nexit: 1\n", "ok  \t"+glpMod+"x\t3s\nexit: 0\n"
	judge := func(outcome, lanes, record, runs string) error {
		d := glpDecision{outcome: outcome, lanes: lanes, evidence: runs, files: []string{rec}, read: func(f string) (string, error) {
			return map[string]string{rec: record, "alone-" + rec: runs}[f], nil
		}}
		if runs != "" {
			d.files = append(d.files, "alone-"+rec)
		}
		_, err := d.judge()
		return err
	}
	const need, not, over = "R254 needed, by " + rec, "R254 not needed, by " + rec, "tries ended, by alone-" + rec
	const end = "- `win-50d2e0e`: `tries ended (P-157 (4a) (iv))`, by alone-" + rec
	for name, err := range map[string]error{
		"the tries ended":                  judge(over, end, full, alone(spawn, failed)),
		"they ended by a record":           judge("tries ended, by "+rec, sabSwap(end, "alone-"+rec, rec), full, ""),
		"they ended by a quotation":        judge("tries ended, by launcher error 5", "- tries ended (P-157 (4a) (iii)), by launcher error 5", full, ""),
		"a run due failed":                 judge(need, "", full, alone(spawn, failed)),
		"each run due passed":              judge(not, "", full, alone(spawn, passed)),
		"none was due":                     judge(not, "", strings.ReplaceAll(full, spawn, "TestOther"), ""),
		"an interruption, one of two fell": judge(need, "", "ended: 2026-12-28T14:00:00Z\n", alone(spawn, passed)+alone(guide, failed)),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"no end in Lanes":               judge(over, "", full, alone(spawn, failed)),
		"an end by another file":        judge(over, sabSwap(end, rec, "x.txt"), full, alone(spawn, failed)),
		"an end by a run that passed":   judge(over, end, full, alone(spawn, passed)),
		"needed after the tries ended":  judge(need, end, full, alone(spawn, failed)),
		"needed, but each run passed":   judge(need, "", full, alone(spawn, passed)),
		"not needed, but one failed":    judge(not, "", full, alone(spawn, failed)),
		"no alone file":                 judge(need, "", full, ""),
		"a run of an interruption gone": judge(need, "", "ended: 2026-12-28T14:00:00Z\n", alone(guide, failed)),
		"a run before the record's end": judge(need, "", sabSwap(full, "T14:00", "T15:00"), alone(spawn, failed)),
		"a run on another commit":       judge(need, "", full, sabSwap(alone(spawn, failed), glpE, glpHead)),
		"a file nobody committed":       judge("R254 needed, by win-50d2e0e-20261229T0000Z.txt", "", full, ""),
		"a fourth outcome":              judge("R254 maybe, by "+rec, "", full, ""),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpARunLeftStandingAfterR254IsRefused(t *testing.T) {
	const run = "win-50d2e0e-20261228T0835Z.txt"
	const marked = "- `" + run + "`: interruption, attempt 1; superseded (P-254); not accepted\n- WSL: not run\n"
	files := []string{run, "alone-win-50d2e0e-20261229T0000Z.txt", "lanerun-win-6b7ea6b-20261230T0000Z.txt"}
	if err := errors.Join(glpSuperseded(marked, run, files), glpNextWSL("- `"+run+"`: `qualifying`", append(files, "wsl-50d2e0e-20261228T2000Z.txt"))); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"a later run":             glpSuperseded(marked, run, append(files, "lanerun-win-50d2e0e-20261229T0000Z.txt")),
		"no mark":                 glpSuperseded(sabSwap(marked, "superseded (P-254)", "kept"), run, files),
		"a WSL lane left out":     glpSuperseded(sabSwap(marked, "- WSL: not run\n", ""), run, files),
		"a run that still counts": glpSuperseded(marked+"- `win-50d2e0e-20261228T0100Z.txt`: `qualifying`\n", run, files),
		"a WSL run of another E":  glpNextWSL("- `"+run+"`: `qualifying`", append(files, "wsl-6b7ea6b-20261228T2000Z.txt")),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAnotherRecordsMarkIsRefused(t *testing.T) {
	const win, wsl, ended = "win-1c7ce1d-20261224T0529Z.txt", "wsl-1c7ce1d-20261224T0929Z.txt", "`tries ended (P-157 (4a) (iv))`; not accepted"
	const head = "| File in `runs/` | Kind | Lane | Attempt | Added by | Final mark |\n|---|---|---|---|---|---|\n"
	row := func(f, lane, mark string) string {
		return "| `" + f + "` | record | " + lane + " | 1 of 3 | `62f8c0db` | " + mark + " |\n"
	}
	const idle = "WSL 0 of 3: `not run`.\n\n"
	rows, both := [][2]string{{win, ended}, {"WSL", "`not run`"}}, [][2]string{{win, ended}, {wsl, ended}}
	for name, err := range map[string]error{
		"its own row":        glpFinal(idle+head+row(win, "Windows", ended), "1c7ce1d", []string{win}, rows),
		"both lanes":         glpFinal(head+row(win, "Windows", ended)+row(wsl, "WSL", ended), "1c7ce1d", []string{win, wsl}, both),
		"a status, no table": glpFinal("Windows `"+win+"`: "+ended+"; WSL: `not run`. WSL 0 of 3.", "1c7ce1d", []string{win}, rows),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"the mark of another record": glpFinal(idle+head+row(win, "Windows", "`qualifying`")+row(wsl, "WSL", ended), "1c7ce1d", []string{win}, rows),
		"the mark in prose":          glpFinal(idle+"`"+win+"` ended. Its mark: "+ended, "1c7ce1d", []string{win}, rows),
		"a table of another kind":    glpFinal(idle+strings.ReplaceAll(head, "Final mark", "Note")+row(win, "Windows", ended), "1c7ce1d", []string{win}, rows),
		"two marks":                  glpFinal(idle+head+row(win, "Windows", ended)+row(win, "Windows", "`qualifying`"), "1c7ce1d", []string{win}, rows),
		"another lane":               glpFinal(idle+head+row(win, "WSL", ended), "1c7ce1d", []string{win}, rows),
		"no WSL status":              glpFinal(head+row(win, "Windows", ended), "1c7ce1d", []string{win}, rows),
		"a WSL attempt":              glpFinal(idle+"WSL 1 of 3\n"+head+row(win, "Windows", ended), "1c7ce1d", []string{win}, rows),
		"a WSL log":                  glpFinal(idle+head+row(win, "Windows", ended), "1c7ce1d", []string{win, "lanerun-wsl-1c7ce1d-20261224T0929Z.txt"}, rows),
		"a record nobody marks":      glpFinal(idle+head+row(win, "Windows", ended), "1c7ce1d", []string{win, wsl}, rows[:1]),
		"a record that is not there": glpFinal(idle+head+row(win, "Windows", ended), "1c7ce1d", nil, rows),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpARepairWithoutItsReasonIsRefused(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	files := []string{"x/browser_test.go", "x/preflight.go"}
	good := "**Main repair: the start.**\n- **Reason.** The start takes 12 s.\n- **Files.** `browser_test.go`, `preflight.go`.\n- **Repair commit.** `" + a + "`\n---\n"
	bullet := "- **Fix (P-104 (3)): `" + a + "`**\n  - *Cause.* The start takes 12 s.\n  - `browser_test.go` and `preflight.go`\n"
	const why = "The start takes 12 s"
	for name, err := range map[string]error{
		"a paragraph":           glpRepairEntered(good, a, why, files),
		"a bullet":              glpRepairEntered(bullet, a, why, files),
		"its result entry also": glpRepairEntered("**Repair commit and its result: `"+a+"`.**\n"+good, a, why, files),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"no entry":                  glpRepairEntered(good, b, why, files),
		"the hash in prose":         glpRepairEntered(strings.ReplaceAll(good, "**Repair commit.**", "After"), a, why, files),
		"another reason":            glpRepairEntered(good, a, "The host was slow", files),
		"the text, but no reason":   glpRepairEntered(strings.ReplaceAll(good, "**Reason.**", "Seen:"), a, why, files),
		"a file it does not name":   glpRepairEntered(good, a, why, append(files, "x/doc.go")),
		"the reason of a neighbour": glpRepairEntered("- **Fix: `"+a+"`** `browser_test.go`, `preflight.go`\n"+strings.ReplaceAll(bullet, a, b), a, why, files),
		"a correction of it":        glpRepairEntered("- **`correction of "+a+"`: `"+b+"`** Reason: "+why+" `browser_test.go` `preflight.go`\n", a, why, files),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGlpAGatetestCalledWhatItIsNotIsRefused(t *testing.T) {
	sha := "50d2e0e" + strings.Repeat("0", 33)
	const log = "gatetest-50d2e0e-20261228T0727Z.txt"
	head := "command: " + glpP52 + "\ncommit: " + sha + "\ntree: clean\nstarted: 2026-12-28T07:27:00Z\n"
	const end = "ended: 2026-12-28T07:40:00Z\n"
	pass := head + "ok  \t" + mcrGateMod + "\t9s\n" + end + "exit: 0\n"
	const probe, other = "--- FAIL: TestAckProbe (1.00s)\n", "FAIL\t" + mcrGateMod + "/other\t2s\n"
	fail := head + probe + "FAIL\nFAIL\t" + mcrGateMod + "\t9s\nok  \t" + mcrGateMod + "/closure\t1s\nFAIL\n" + end + "exit: 1\n"
	seen := func(log, verdict string) []glpNoted {
		return glpNotedIn("- **`TestAckProbe`** (`self` tests, `a_test.go`), in `" + log + "`: " + verdict + "\n    5: " + probe)
	}
	noted := seen(log, glpNotRerun)
	entry := func(text, verdict string) string {
		return fmt.Sprintf("G is `%s`.\n- **P-124 (4) entry, `%s`.** SHA-256 `%X`\n  - Verdict: `%s`.\n%s", sha, log, sha256.Sum256([]byte(text)), verdict, text)
	}
	own := func(in ...string) func([]string) ([]string, error) {
		return func([]string) ([]string, error) { return in, nil }
	}
	for name, err := range map[string]error{
		"a pass":            glpClassed(log, pass, entry(pass, glpPassing), glpPassing, noted, own()),
		"a failure":         glpClassed(log, fail, entry(fail, glpFailing), glpFailing, noted, own("TestAckProbe")),
		"a failure outside": glpClassed(log, fail, entry(fail, glpOutside), glpOutside, noted, own()),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	panics := strings.Replace(fail, "FAIL\n", "panic: test timed out after 10m0s\nFAIL\n", 1)
	outside := func(text string, seen []glpNoted) error {
		return glpClassed(log, text, entry(text, glpOutside), glpOutside, seen, own())
	}
	for name, err := range map[string]error{
		"a failure called a pass":     glpClassed(log, fail, entry(fail, glpPassing), glpPassing, noted, own()),
		"a pass called a failure":     glpClassed(log, pass, entry(pass, glpFailing), glpFailing, noted, own()),
		"another verdict":             glpClassed(log, fail, entry(fail, glpOutside), glpFailing, noted, own()),
		"a failure of its own diff":   glpClassed(log, fail, entry(fail, glpOutside), glpOutside, noted, own("TestAckProbe")),
		"a panic outside":             glpClassed(log, panics, entry(panics, glpOutside), glpOutside, noted, own()),
		"another log's bytes":         glpClassed(log, pass, entry(fail, glpPassing), glpPassing, noted, own()),
		"a pass of another command":   glpGatetest(sabSwap(pass, "-count=1 ", ""), sha),
		"a pass of fewer packages":    glpGatetest(sabSwap(pass, "' ./...", "' ./closure"), sha),
		"outside, another command":    outside(sabSwap(fail, "-timeout 30m", "-timeout 60m"), noted),
		"outside, another exit":       outside(sabSwap(fail, "exit: 1", "exit: 2"), noted),
		"outside, lines after exit":   outside(fail+"late\n", noted),
		"outside, no exit":            outside(sabSwap(fail, "exit: 1\n", ""), noted),
		"outside, no end":             outside(sabSwap(fail, end, ""), noted),
		"outside, a package unnamed":  outside(sabSwap(fail, "ok  \t", other+"ok  \t"), noted),
		"outside, no failed package":  outside(sabSwap(fail, "FAIL\t"+mcrGateMod+"\t9s\n", ""), noted),
		"outside, not recorded":       outside(fail, nil),
		"outside, another log's":      outside(fail, seen("gatetest-50d2e0e-20261228T0728Z.txt", glpNotRerun)),
		"outside, set aside":          outside(fail, seen(log, "**set aside: passed alone 3 of 3 (P-194 (2), (8))**")),
		"outside, the exit unquoted":  glpClassed(log, fail, sabSwap(entry(fail, glpOutside), "exit: 1", ""), glpOutside, noted, own()),
		"outside, the test unquoted":  glpClassed(log, fail, sabSwap(entry(fail, glpOutside), probe, ""), glpOutside, noted, own()),
		"no entry":                    glpClassed(log, pass, sha, glpPassing, noted, own()),
		"the entry of another log":    glpClassed(log, pass, strings.ReplaceAll(entry(pass, glpPassing), "T0727Z", "T0728Z"), glpPassing, noted, own()),
		"a commit nobody names":       glpClassed(log, pass, strings.ReplaceAll(entry(pass, glpPassing), sha, "50d2e0e4"), glpPassing, noted, own()),
		"another commit than its own": glpClassed("gatetest-1c7ce1d-20261228T0727Z.txt", pass, strings.ReplaceAll(entry(pass, glpPassing), "gatetest-50d2e0e", "gatetest-1c7ce1d"), glpPassing, noted, own()),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
