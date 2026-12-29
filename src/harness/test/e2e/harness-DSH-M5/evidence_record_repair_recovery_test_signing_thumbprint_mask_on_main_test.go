//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/yamlx"
)

// Stage 22.8 (P-252 (7), P-257, P-260): the e2e suite of the thumbprint mask in
// harness-testsign.yml. Scenario 1 reads git. Scenario 2 reads the signing run
// and its log from GitHub. Scenario 3 holds the PR's two gate blocks to git.
// No message prints a line of the log: it could hold a thumbprint.

const (
	ttmName       = "evidence_record_repair_recovery_test_signing_thumbprint_mask_on_main"
	ttmFeature    = ttmName + ".feature"
	ttmBranch     = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-test-signing-thumbprint-mask-on-main"
	ttmBranch2214 = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-sandbox-start-limits-in-tests-on-main"
	ttmWorkflow   = ".github/workflows/harness-testsign.yml"
	ttmNotes      = "docs/stories/harness-DSH-M5/evidence/runs/gatebase-"
	ttmFirstNote  = ttmNotes + "94c3dc9.txt"

	// The PR is merged, so its head is fixed. Scenarios 2 and 3 hold it to gh's.
	ttmPR     = 993
	ttmHead   = "b7813ac25eb413c0a650d1b3fb52aa7b50753965"
	ttmSquash = "3af59bafc4df055d814577c6b8eba384986bdf71"
	ttmN      = "79e09489010d33b50a057bdcf316fff7aedd788c"

	ttmMask  = "::add-mask::$($cert.Thumbprint)"
	ttmWrite = "DSH_TEST_SIGN_THUMBPRINT="
	ttmEnv   = "DSH_TEST_SIGN_THUMBPRINT: "

	ttmDispatches = "### Dispatches"
	ttmMaskBlock  = "### Thumbprint mask (P-252)"
	ttmGate1      = "### Gate on the repaired head (P-257)"
	ttmGate2      = "### Gate on the second repaired head (P-260)"
)

// ttmRepairs is what #948, #996 and #1001 put on main. R260 is the fourth.
var ttmRepairs = []string{
	"668fd4db1f0bfcac405234bfb2be89db2f985974",
	"f3e13d505911c45f4b5e59fdfd664136eca336a8",
	"1993ab8c4a30fc4c4ea71098e574a2c1cf4dd38a",
}

// ---- scenario 1: the change ----

var ttmNoteRE = regexp.MustCompile(`^` + regexp.QuoteMeta(ttmNotes) + `([0-9a-f]{7})\.txt$`)

func ttmNumstat(out string) error {
	got := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{"1\t0\t" + ttmWorkflow, "1\t0\t" + ttmFirstNote}
	for _, l := range got {
		if p, ok := strings.CutPrefix(l, "1\t0\t"); ok && p != ttmFirstNote && ttmNoteRE.MatchString(p) {
			return sabSame("the changed paths", got, append(want, l)...)
		}
	}
	return fmt.Errorf("no second gate note with 1 added and 0 removed lines among:\n%s", out)
}

func ttmParse(text string) (yamlx.Value, error) {
	doc, err := yamlx.Parse(ttmWorkflow, []byte(text))
	if err != nil {
		return yamlx.Value{}, err
	}
	return doc.Value(), nil
}

// ttmMasked: the one step of the testsign job that makes the certificate masks
// the thumbprint on the line before the one that writes it.
func ttmMasked(wf yamlx.Value) error {
	jobs, _ := wf.Get("jobs")
	job, _ := jobs.Get("testsign")
	steps, _ := job.Get("steps")
	var runs []string
	for _, st := range steps.Items {
		if r, _ := st.Get("run"); strings.Contains(r.Text, "New-SelfSignedCertificate") {
			runs = append(runs, r.Text)
		}
	}
	if len(runs) != 1 {
		return fmt.Errorf("%d steps of the testsign job make a certificate, want one", len(runs))
	}
	var masks, writes []int
	for i, l := range strings.Split(runs[0], "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		if strings.Contains(l, ttmMask) {
			masks = append(masks, i)
		}
		if strings.Contains(l, ttmWrite) {
			writes = append(writes, i)
		}
	}
	if len(masks) != 1 || len(writes) != 1 || masks[0]+1 != writes[0] {
		return fmt.Errorf("the certificate step masks on lines %v and writes on lines %v, want one of each, the mask directly first", masks, writes)
	}
	return nil
}

func ttmReadOnlyDispatch(wf yamlx.Value) error {
	on, _ := wf.Get("on")
	perms, _ := wf.Get("permissions")
	contents, _ := perms.Get("contents")
	return errors.Join(
		sabSame("the keys of on:", dtsKeys(on), "workflow_dispatch"),
		sabSame("the keys of permissions:", dtsKeys(perms), "contents"),
		sabSame("the contents permission", []string{contents.Text}, "read"),
	)
}

// ---- the PR's blocks ----

// ttmSection is the one block of desc under heading, up to the next heading of
// level 1 to 3 outside a fence.
func ttmSection(desc, heading string) (string, error) {
	var b []string
	found, in, fence := 0, false, false
	for _, l := range strings.Split(desc, "\n") {
		if strings.HasPrefix(l, "```") {
			fence = !fence
		} else if !fence && mcrHeadRe.MatchString(l) {
			if in = l == heading; in {
				found++
			}
			continue
		}
		if in {
			b = append(b, l)
		}
	}
	if found != 1 {
		return "", fmt.Errorf("the PR description has %d %q blocks, want one", found, heading)
	}
	return strings.Join(b, "\n"), nil
}

const (
	ttmHash = `[0-9a-f]{40}`
	ttmID   = `[0-9]+`
)

// ttmField is the value of the one bullet "- <name>: `<value>`" of a block.
func ttmField(block, name, value string) (string, error) {
	re := regexp.MustCompile("(?m)^- " + regexp.QuoteMeta(name) + ": `?(" + value + ")`?(?: \\(.*\\))?$")
	ms := re.FindAllStringSubmatch(block, -1)
	if len(ms) != 1 {
		return "", fmt.Errorf("the block has %d lines %q with a value of the form %s, want one", len(ms), "- "+name+":", value)
	}
	return ms[0][1], nil
}

var (
	ttmRowRE = regexp.MustCompile(`^\|\s*[0-9]+\s*\|`)
	ttmIDRE  = regexp.MustCompile(ttmID)
	ttmRunRE = regexp.MustCompile("^(?:\\[([0-9]+)\\]\\(https://github\\.com/" + mcrSlug + "/actions/runs/([0-9]+)\\)|`?([0-9]+)`?)$")
)

// ttmDispatched: one row of the Dispatches table made run id, and neither it nor
// an earlier row had seen the id before its dispatch.
func ttmDispatched(table, id string) error {
	made, rows := 0, 0
	for _, l := range strings.Split(table, "\n") {
		if !ttmRowRE.MatchString(l) {
			continue
		}
		rows++
		cells := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
		if len(cells) != 6 {
			return fmt.Errorf("row %d of the Dispatches table has %d cells, want 6", rows, len(cells))
		}
		before, run := strings.TrimSpace(cells[3]), strings.TrimSpace(cells[4])
		ids := ttmIDRE.FindAllString(before, -1)
		if len(ids) == 0 && before != "none" {
			return fmt.Errorf("row %d gives %q as the run ids before its dispatch, want ids or none", rows, before)
		}
		if made == 0 && slices.Contains(ids, id) {
			return fmt.Errorf("row %d lists run %s from before its dispatch", rows, id)
		}
		m := ttmRunRE.FindStringSubmatch(run)
		if m == nil {
			return fmt.Errorf("row %d has the run %q, want one run id", rows, run)
		}
		if m[1] != m[2] {
			return fmt.Errorf("row %d names run %s and links run %s", rows, m[1], m[2])
		}
		if m[1]+m[3] == id {
			made++
		}
	}
	if made != 1 {
		return fmt.Errorf("%d of %d rows of the Dispatches table have the run %s, want one", made, rows, id)
	}
	return nil
}

// ---- scenario 2: the log ----

var (
	ttmColour = regexp.MustCompile("\x1b\\[[0-9;]*m")
	ttmBare   = regexp.MustCompile(regexp.QuoteMeta(ttmEnv) + `[0-9A-Fa-f]{40}`)
	ttmWord   = regexp.MustCompile(`\b[0-9A-F]{40}\b`)
)

// ttmHidden names the lines of the log that show a thumbprint by number. Colour
// codes go first: their last letter would hide the start of a word.
func ttmHidden(log string) error {
	var at []int
	for i, l := range strings.Split(log, "\n") {
		l = ttmColour.ReplaceAllString(l, "")
		if ttmBare.MatchString(l) || slices.ContainsFunc(ttmWord.FindAllString(l, -1), func(w string) bool { return strings.ContainsAny(w, "ABCDEF") }) {
			at = append(at, i+1)
		}
	}
	if len(at) > 0 {
		return fmt.Errorf("lines %v of the log show a thumbprint", at)
	}
	return nil
}

func ttmStars(log string) error {
	if !strings.Contains(log, ttmEnv+"***") {
		return fmt.Errorf("none of the log's %d lines holds %q", strings.Count(log, "\n"), ttmEnv+"***")
	}
	return nil
}

// ---- scenario 3: the gate blocks ----

type ttmGate struct{ h2, n2, iter, r260, text string }

func ttmGateBlock(desc string) (g ttmGate, err error) {
	if g.text, err = ttmSection(desc, ttmGate2); err != nil {
		return g, err
	}
	var errs [4]error
	g.h2, errs[0] = ttmField(g.text, "H2", ttmHash)
	g.n2, errs[1] = ttmField(g.text, "N2", ttmHash)
	g.iter, errs[2] = ttmField(g.text, "Iteration", ttmID)
	g.r260, errs[3] = ttmField(g.text, "R260", ttmHash)
	return g, errors.Join(errs[:]...)
}

func (g ttmGate) repairs() []string { return append(slices.Clone(ttmRepairs), g.r260) }

func (g ttmGate) note() string { return ttmNotes + g.h2[:7] + ".txt" }

// line is the second note's text (P-260 (3)).
func (g ttmGate) line(c, run string) string {
	return fmt.Sprintf("second gate base (P-260): %s; holds %s; mask %s; signing run %s\n", g.h2, strings.Join(g.repairs(), ", "), c, run)
}

var (
	ttmResultRE = regexp.MustCompile("`((?:build|test): [^`]*)`")
	// ttmSaidRE reads lower-case text without markup: any value after "test:" or
	// "test gate:", and a verdict after the bare words, as prose and tables have it.
	ttmSaidRE   = regexp.MustCompile(`\b(build|test)(?: gate)?(?:\s*[:=]\s*(not run|[^\s.,;|)]+)|[\s|–—-]+(?:(?:result|has|is|was|did|still|then)\s+)*(passe[sd]|pass|green|fail(?:ed|s)?|red|not run|skipped)\b)`)
	ttmSourceRE = regexp.MustCompile("^\\*\\*(Build|Test) gate(?:, final result)?\\*\\*, from `\\.forge/logs/(build|test|test-retry)-([0-9]+)-[0-9]+\\.log`")
	ttmIterRE   = regexp.MustCompile(`^forge\[FL\] iter ([0-9]+): `)
	ttmFailRE   = regexp.MustCompile(`(?m)^\s*(?:--- FAIL|FAIL|panic:)|FAILED`)
	ttmPassedRE = regexp.MustCompile(`(?m)^harness-gate: PASSED all [0-9]+ gates$`)
	ttmOKRE     = regexp.MustCompile(`(?m)^ok  \tgithub\.com/smartpcr/agent-plugin/src/harness/(\S+)\t`)
	ttmOtherRE  = regexp.MustCompile("(?i)actions/runs/|\\bgithub ci\\b|`ci`|\\bci (?:run|job)\\b|\\bagent's own\\b|\\bown (?:full )?run\\b|\\bdiagnostic run")
	ttmGreenRE  = regexp.MustCompile(`(?i)\bis green\b|\bmeets the gate condition\b`)
)

// ttmStates: block gives the results want, build before test, in the form
// `test: passed`, once each, and in no other form says anything else.
func ttmStates(block string, want ...string) error {
	var formal, said []string
	for _, m := range ttmResultRE.FindAllStringSubmatch(block, -1) {
		formal = append(formal, m[1])
	}
	plain := strings.ToLower(strings.NewReplacer("`", "", "*", "", "_", "").Replace(block))
	for _, m := range ttmSaidRE.FindAllStringSubmatch(plain, -1) {
		v := m[2]
		switch {
		case m[3] == "green" || strings.HasPrefix(m[3], "pass"):
			v = "passed"
		case m[3] == "red" || strings.HasPrefix(m[3], "fail"):
			v = "failed"
		case m[3] != "":
			v = m[3]
		}
		said = append(said, m[1]+": "+v)
	}
	slices.Sort(said)
	return errors.Join(sabSame("the results the block gives", formal, want...),
		sabSame("the results it states in any form", slices.Compact(said), want...))
}

// ttmQuoted is the iteration of the one Forge log that the block names for its
// Build or Test gate, and the text of the fences after that name.
func ttmQuoted(block, kind string) (iter, quote string, err error) {
	var in, fence bool
	var b strings.Builder
	n, low := 0, strings.ToLower(kind)
	for _, l := range strings.Split(block, "\n") {
		if m := ttmSourceRE.FindStringSubmatch(l); m != nil && !fence {
			if in = m[1] == kind; in {
				n, iter = n+1, m[3]
				if !strings.HasPrefix(m[2], low) {
					return "", "", fmt.Errorf("the block gives a %s log as the source of its %s gate", m[2], low)
				}
			}
			continue
		}
		if strings.HasPrefix(l, "```") {
			fence = !fence
		} else if in && fence {
			b.WriteString(l + "\n")
		}
	}
	if n != 1 || b.Len() == 0 {
		return "", "", fmt.Errorf("the block names %d of Forge's logs for its %s gate and quotes %d bytes, want one log and a quote", n, low, b.Len())
	}
	return iter, b.String(), nil
}

// ttmRed is the packages of the tests that were red on N.
var ttmRed = []string{"internal/world/sandbox/local", "internal/world/shellexec", "internal/world/shellexec/bash"}

// green: the block states a passed build and test, each with quoted lines of
// Forge's log of the iteration that N2's own commit subject names.
func (g ttmGate) green(subject string) error {
	if m := ttmIterRE.FindStringSubmatch(subject); m == nil || m[1] != g.iter {
		return fmt.Errorf("the block gives iteration %s for N2, its commit says %q", g.iter, subject)
	}
	if err := ttmStates(g.text, "build: passed", "test: passed"); err != nil {
		return fmt.Errorf("the P-260 block: %w", err)
	}
	bi, build, err := ttmQuoted(g.text, "Build")
	if err != nil {
		return err
	}
	ti, test, err := ttmQuoted(g.text, "Test")
	if err != nil {
		return err
	}
	switch {
	case bi != g.iter || ti != g.iter:
		return fmt.Errorf("the block quotes the logs of iterations %s and %s, N2 is iteration %s", bi, ti, g.iter)
	case !ttmPassedRE.MatchString(build) || ttmFailRE.MatchString(build):
		return fmt.Errorf("the quoted build log does not pass:\n%s", build)
	case ttmFailRE.MatchString(test):
		return fmt.Errorf("the quoted test log has a failure:\n%s", test)
	}
	var oks []string
	for _, m := range ttmOKRE.FindAllStringSubmatch(test, -1) {
		oks = append(oks, m[1])
	}
	for _, p := range ttmRed {
		if !slices.Contains(oks, p) {
			return fmt.Errorf("the quoted test log has no ok line of %s, which was red on N", p)
		}
	}
	return nil
}

func (g ttmGate) forgesOwn() error {
	if m := ttmOtherRE.FindString(g.text); m != "" {
		return fmt.Errorf("the P-260 block speaks of %q, its result must be Forge's alone", m)
	}
	return nil
}

// ttmStillRed: the P-257 block keeps N's red result, and the P-260 block is about
// another commit.
func ttmStillRed(old string, g ttmGate) error {
	n, err := ttmField(old, "N", ttmHash)
	switch {
	case err != nil:
		return err
	case n != ttmN || g.n2 == ttmN:
		return fmt.Errorf("the P-257 block is about %s and the P-260 block about %s, want %s and another commit", n, g.n2, ttmN)
	case ttmGreenRE.MatchString(old):
		return fmt.Errorf("the P-257 block is given as a green result")
	}
	if err := ttmStates(old, "build: passed", "test: failed"); err != nil {
		return fmt.Errorf("the P-257 block: %w", err)
	}
	return nil
}

// ---- the steps ----

type ttmWorld struct {
	*mcrSuite
	numstat, base, at string // base and at are the workflow at the merge base and at X
	wf                yamlx.Value

	desc, c, id              string
	headSha, conclusion, log string

	gate                                        ttmGate
	old                                         string
	ancestry                                    []mcrRun
	author, subject, change, note, blobs, first string
}

func (w *ttmWorld) headHere() error {
	r, err := w.run(w.root, nil, "git", "cat-file", "-e", ttmHead+"^{commit}")
	if err == nil && r.code != 0 {
		_, err = w.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", ttmPR))
	}
	if err != nil {
		return err
	}
	w.pr, w.head = ttmPR, ttmHead
	return (&mcrRepair{s: w.mcrSuite}).fetched()
}

func (w *ttmWorld) readChange() (err error) {
	if w.numstat, err = w.git("diff", "--numstat", "origin/main..."+ttmHead, "--", ".", ":(exclude,glob)src/harness/test/e2e/harness-DSH-M5/"+ttmName+"*"); err != nil {
		return err
	}
	fmt.Printf("    | %s\n", strings.ReplaceAll(strings.TrimSpace(w.numstat), "\n", "\n    | "))
	b, err := w.git("merge-base", "origin/main", ttmHead)
	if err != nil {
		return err
	}
	if w.base, err = w.git("show", strings.TrimSpace(b)+":"+ttmWorkflow); err != nil {
		return err
	}
	if w.at, err = w.git("show", ttmHead+":"+ttmWorkflow); err != nil {
		return err
	}
	w.wf, err = ttmParse(w.at)
	return err
}

func (w *ttmWorld) secondNote() error {
	for _, l := range strings.Split(w.numstat, "\n") {
		p := l[strings.LastIndex(l, "\t")+1:]
		m := ttmNoteRE.FindStringSubmatch(p)
		if m == nil || p == ttmFirstNote {
			continue
		}
		out, err := w.git("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%P", "origin/main.."+ttmHead, "--", p)
		if err != nil {
			return err
		}
		if h2 := strings.TrimSpace(out); len(h2) != 40 || !strings.HasPrefix(h2, m[1]) {
			return fmt.Errorf("%s was added on %q, want one parent that starts with %s", p, h2, m[1])
		}
		return nil
	}
	return errors.New("the change has no second note")
}

// masked: the step's lines are in order, and the mask line is what the PR added.
func (w *ttmWorld) masked() error {
	if err := ttmMasked(w.wf); err != nil {
		return err
	}
	kept := slices.DeleteFunc(strings.SplitAfter(w.at, "\n"), func(l string) bool { return strings.Contains(l, ttmMask) })
	if strings.Join(kept, "") != w.base {
		return errors.New("the workflow without its mask line is not the one at the merge base")
	}
	return nil
}

func (w *ttmWorld) squashed() error {
	if _, err := w.git("merge-base", "--is-ancestor", ttmSquash, "origin/main"); err != nil {
		return err
	}
	n, err := w.git("diff", "--numstat", ttmSquash+"^", ttmSquash)
	if err != nil {
		return err
	}
	at, err := w.git("show", ttmSquash+":"+ttmWorkflow)
	if err == nil && at != w.at {
		err = fmt.Errorf("the workflow at %s is not the one at X", ttmSquash)
	}
	return errors.Join(err, sabSame("the paths of the squash commit", strings.Split(n, "\n"), strings.Split(w.numstat, "\n")...))
}

func (w *ttmWorld) live() error {
	if _, err := w.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.gh("pr", "list", "--repo", mcrSlug, "--head", ttmBranch, "--state", "all", "--json", "number,headRefOid", "-q", `.[] | "\(.number) \(.headRefOid)"`)
	if err != nil {
		return err
	}
	if err := sabSame("the PRs of this stage's branch", strings.Fields(out), strconv.Itoa(ttmPR), ttmHead); err != nil {
		return err
	}
	if err := w.headHere(); err != nil {
		return err
	}
	c, err := w.git("log", "-1", "--first-parent", "--no-merges", "--format=%H", "origin/main.."+ttmHead, "--", ttmWorkflow)
	if err != nil {
		return err
	}
	if w.c = strings.TrimSpace(c); w.c == "" {
		return fmt.Errorf("no commit of the branch edits %s", ttmWorkflow)
	}
	w.desc, err = w.description()
	return err
}

func (w *ttmWorld) readMaskBlock() error {
	b, err := ttmSection(w.desc, ttmMaskBlock)
	if err != nil {
		return err
	}
	if w.id, err = ttmField(b, "Run id", ttmID); err != nil {
		return err
	}
	c, err := ttmField(b, "C, the commit of the edit", ttmHash)
	fmt.Printf("    | run %s, C %s\n", w.id, w.c)
	if err == nil && c != w.c {
		err = fmt.Errorf("the block names C %s, git %s", c, w.c)
	}
	return err
}

func (w *ttmWorld) dispatched() error {
	t, err := ttmSection(w.desc, ttmDispatches)
	if err != nil {
		return err
	}
	return ttmDispatched(t, w.id)
}

func (w *ttmWorld) readRun() error {
	out, err := w.gh("run", "view", w.id, "--repo", mcrSlug, "--json", "headSha,conclusion")
	if err != nil {
		return err
	}
	var r struct{ HeadSha, Conclusion string }
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return fmt.Errorf("gh run view: %w", err)
	}
	w.headSha, w.conclusion = r.HeadSha, r.Conclusion
	// Not w.gh: its error would quote what was read of the log.
	l, err := w.run(w.root, nil, "gh", "run", "view", w.id, "--repo", mcrSlug, "--log")
	if err != nil || l.code != 0 {
		return fmt.Errorf("%s: %s gives no whole log (exit %d); GitHub deletes a log when its retention ends", mcrGH, l.line, l.code)
	}
	w.log = l.out
	fmt.Printf("    | headSha %s, conclusion %s, %d lines of log\n", w.headSha, w.conclusion, strings.Count(w.log, "\n"))
	return nil
}

func (w *ttmWorld) succeeded() error {
	out, err := w.gh("run", "view", w.id, "--repo", mcrSlug, "--json", "event,headBranch,attempt,workflowName", "-q", `"\(.event) \(.headBranch) \(.attempt) \(.workflowName)"`)
	if err != nil {
		return err
	}
	return sabSame("the run's conclusion, event, branch, attempt and workflow", append([]string{w.conclusion}, strings.Fields(out)...),
		"success", "workflow_dispatch", ttmBranch, "1", "harness-testsign")
}

// ttmTwice: out is what git rev-parse prints for two paths with the same bytes.
func ttmTwice(what, out string) error {
	if b := strings.Fields(out); len(b) != 2 || b[0] != b[1] {
		return fmt.Errorf("%s: git rev-parse prints %q, want one blob twice", what, b)
	}
	return nil
}

func (w *ttmWorld) sameWorkflow() error {
	out, err := w.git("rev-parse", w.headSha+":"+ttmWorkflow, w.c+":"+ttmWorkflow)
	if err != nil {
		return err
	}
	return ttmTwice("the workflow at headSha and at C", out)
}

func (w *ttmWorld) readGates() (err error) {
	if w.gate, err = ttmGateBlock(w.desc); err != nil {
		return err
	}
	fmt.Printf("    | H2 %s, N2 %s, R260 %s\n", w.gate.h2, w.gate.n2, w.gate.r260)
	if w.old, err = ttmSection(w.desc, ttmGate1); err != nil {
		return err
	}
	return w.readMaskBlock()
}

func (w *ttmWorld) askGit() (err error) {
	g := w.gate
	pairs := [][2]string{{g.n2, ttmHead}}
	for _, r := range g.repairs() {
		pairs = append(pairs, [2]string{r, g.n2})
	}
	for _, p := range pairs {
		r, err := w.run(w.root, nil, "git", "merge-base", "--is-ancestor", p[0], p[1])
		if err != nil {
			return err
		}
		w.ancestry = append(w.ancestry, r)
	}
	for _, q := range []struct {
		to   *string
		args []string
	}{
		{&w.author, []string{"log", "-1", "--format=%ae %P", g.n2}},
		{&w.subject, []string{"log", "-1", "--format=%s", g.n2}},
		{&w.change, []string{"diff", "--name-status", g.n2 + "^", g.n2}},
		{&w.note, []string{"show", g.n2 + ":" + g.note()}},
		{&w.blobs, []string{"rev-parse", g.n2 + ":" + ttmWorkflow, w.c + ":" + ttmWorkflow}},
		{&w.first, []string{"rev-parse", ttmN + ":" + ttmFirstNote, ttmHead + ":" + ttmFirstNote}},
	} {
		if *q.to, err = w.git(q.args...); err != nil {
			return err
		}
	}
	return nil
}

func (w *ttmWorld) stage2214() error {
	out, err := w.gh("pr", "list", "--repo", mcrSlug, "--state", "merged", "--head", ttmBranch2214, "--json", "mergeCommit", "-q", ".[].mergeCommit.oid")
	if err != nil {
		return err
	}
	return sabSame("the merge commits of Stage 22.14's PRs", strings.Fields(out), w.gate.r260)
}

var ttm *mcrSuite

func InitializeScenario_evidence_record_repair_recovery_test_signing_thumbprint_mask_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, ttm.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &ttmWorld{mcrSuite: ttm}

	step("this stage's PR head X, with origin/main fetched", w.headHere)
	step(`"git diff --numstat origin/main...<X>" runs, leaving out this stage's e2e files, and the workflow is parsed as YAML`, w.readChange)
	step("the only paths are the workflow, the first note and the second note, each with 1 added and 0 removed lines", func() error { return ttmNumstat(w.numstat) })
	step("the second note is named after the first 7 digits of H2, the parent of the commit that adds it", w.secondNote)
	step(`in the testsign job's certificate step the line with "`+ttmMask+`" comes directly before the one with "`+ttmWrite+`"`, w.masked)
	step("the on: map has only workflow_dispatch, and permissions is contents: read", func() error { return ttmReadOnlyDispatch(w.wf) })
	step("the squash commit on origin/main makes the same change to its parent", w.squashed)

	step("this stage's PR, read live, whose head is X, with origin/main fetched", w.live)
	step("the run that its Thumbprint mask (P-252) block names by its run id", w.readMaskBlock)
	step("exactly one row of its Dispatches table has that run, and neither that row nor an earlier one lists it from before its dispatch", w.dispatched)
	step(`"gh run view <run id> --json headSha,conclusion" and "gh run view <run id> --log" run`, w.readRun)
	step("the conclusion is success, of the first attempt of a dispatch on this stage's branch", w.succeeded)
	step("the workflow file at headSha is byte-identical to the one at C", w.sameWorkflow)
	step(`the log holds "`+ttmEnv+`***"`, func() error { return ttmStars(w.log) })
	step("no line of the log holds that name followed by 40 hexadecimal digits, or a word of 40 characters from 0-9A-F that has a letter", func() error { return ttmHidden(w.log) })

	step("its Gate on the second repaired head (P-260) block, which names H2, N2, R260 and a result, and its older Gate on the repaired head (P-257) block", w.readGates)
	step("git is asked for the ancestry, author, parent and change of N2, for the second note, and for the workflow and the first note as blobs", w.askGit)
	step("N2 is an ancestor of X, and #948, #996, #1001 and R260 are ancestors of N2", func() error { return ptsZero(w.ancestry...) })
	step("N2's author is forge-engineer@local and its one parent is H2", func() error {
		return sabSame("N2's author and parents", strings.Fields(w.author), "forge-engineer@local", w.gate.h2)
	})
	step("N2's change is the one added second note, whose text is P-260 (3)'s line with H2 and the four hashes", func() error {
		return errors.Join(sabSame("N2's changes", strings.Split(w.change, "\n"), "A\t"+w.gate.note(), ""),
			sabSame("the second note's lines", []string{w.note}, w.gate.line(w.c, w.id)))
	})
	step("the workflow at N2 is the one at C, and the first note at X is the one at 79e09489", func() error {
		return errors.Join(ttmTwice("the workflow at N2 and at C", w.blobs), ttmTwice("the first note at 79e09489 and at X", w.first))
	})
	step("R260 is the merge commit of Stage 22.14's PR", w.stage2214)
	step(`the P-260 block says "build: passed" and "test: passed", and quotes Forge's own logs of N2's iteration for both`, func() error { return w.gate.green(strings.TrimSpace(w.subject)) })
	step("it gives no run of the agent's own and no GitHub ci run as the result", func() error { return w.gate.forgesOwn() })
	step(`the P-257 block still says "test: failed" for 79e09489 and is not given as the green result`, func() error { return ttmStillRed(w.old, w.gate) })
}

func TestE2E_evidence_record_repair_recovery_test_signing_thumbprint_mask_on_main(t *testing.T) {
	kw, err := mcrKeywords(ttmFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	ttm = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                ttmName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_test_signing_thumbprint_mask_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ttmFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the feature has a scenario that did not pass")
	}
}

// ---- what the judges refuse ----

type ttmCase struct {
	name string
	err  error
}

// ttmRefused: the first case is the true one and passes, every other fails.
func ttmRefused(t *testing.T, cases []ttmCase) {
	t.Helper()
	for i, c := range cases {
		if (c.err == nil) != (i == 0) {
			t.Errorf("%s: got error %v", c.name, c.err)
		}
	}
}

const (
	ttmDraftMask  = "          Write-Output \"" + ttmMask + "\"\n"
	ttmDraftWrite = "          Add-Content $env:GITHUB_ENV \"" + ttmWrite + "$($cert.Thumbprint)\"\n"
	ttmDraftFlow  = "on:\n  workflow_dispatch:\npermissions:\n  contents: read\njobs:\n  testsign:\n    steps:\n      - run: |\n" +
		"          $cert = New-SelfSignedCertificate\n" + ttmDraftMask + ttmDraftWrite
)

func TestTtmAWorkflowThatLeaksOrOpensUpIsRefused(t *testing.T) {
	judge := func(pairs ...string) error {
		wf, err := ttmParse(sabSwap(ttmDraftFlow, pairs...))
		if err != nil {
			t.Fatal(err)
		}
		return errors.Join(ttmMasked(wf), ttmReadOnlyDispatch(wf))
	}
	ttmRefused(t, []ttmCase{
		{"the true workflow", judge()},
		{"no mask", judge(ttmDraftMask, "")},
		{"the mask after the write", judge(ttmDraftMask+ttmDraftWrite, ttmDraftWrite+ttmDraftMask)},
		{"a line between them", judge(ttmDraftMask, ttmDraftMask+"          Get-Date\n")},
		{"a mask in a comment", judge("Write-Output \"::add", "# Write-Output \"::add")},
		{"a second write", judge(ttmDraftWrite, ttmDraftWrite+ttmDraftWrite)},
		{"a push trigger", judge("  workflow_dispatch:\n", "  workflow_dispatch:\n  push:\n")},
		{"write permission", judge("contents: read", "contents: write")},
		{"one more permission", judge("contents: read\n", "contents: read\n  actions: read\n")},
	})
}

func TestTtmALargerChangeIsRefused(t *testing.T) {
	two := "1\t0\t" + ttmWorkflow + "\n1\t0\t" + ttmFirstNote + "\n"
	three := two + "1\t0\t" + ttmNotes + "e418266.txt\n"
	ttmRefused(t, []ttmCase{
		{"the true change", ttmNumstat(three)},
		{"no second note", ttmNumstat(two)},
		{"a third note", ttmNumstat(three + "1\t0\t" + ttmNotes + "0f88bd9.txt\n")},
		{"another file", ttmNumstat(three + "1\t0\tREADME.md\n")},
		{"a removed line", ttmNumstat(strings.Replace(three, "1\t0", "1\t1", 1))},
	})
}

func TestTtmALogThatShowsAThumbprintIsRefused(t *testing.T) {
	judge := func(line string) error {
		log := "job\tstep\t  " + ttmEnv + "***\n" + line + "\n"
		return errors.Join(ttmStars(log), ttmHidden(log))
	}
	upper := strings.Repeat("0A1B", 10)
	ttmRefused(t, []ttmCase{
		{"a git hash and a longer digest", judge("checkout " + strings.ToLower(upper) + " sha256 " + strings.Repeat("0A1B", 16))},
		{"the name and a thumbprint", judge(ttmEnv + strings.ToLower(upper))},
		{"the name and 40 digits", judge(ttmEnv + strings.Repeat("7", 40))},
		{"a thumbprint alone", judge("cert " + upper + ".")},
		{"a thumbprint after a colour code", judge("\x1b[36;1m" + upper + "\x1b[0m")},
		{"no masked line at all", ttmStars("job\tstep\tdone\n")},
	})
}

func TestTtmARunFromAnotherDispatchIsRefused(t *testing.T) {
	row := func(n int, before, run string) string {
		return fmt.Sprintf("| %d | time | `head` | %s | %s | `success` |\n", n, before, run)
	}
	link := "[22](https://github.com/" + mcrSlug + "/actions/runs/22)"
	ttmRefused(t, []ttmCase{
		{"the second dispatch's run, listed by a third", ttmDispatched(row(1, "none", "11")+row(2, "11", link)+row(3, "11, 22", "33"), "22")},
		{"no row", ttmDispatched(row(1, "none", "11"), "22")},
		{"two rows", ttmDispatched(row(1, "none", "22")+row(2, "11", "22"), "22")},
		{"seen before its own dispatch", ttmDispatched(row(1, "11, 22", "22"), "22")},
		{"seen before an earlier dispatch", ttmDispatched(row(1, "22", "11")+row(2, "11", "22"), "22")},
		{"no list from before", ttmDispatched(row(1, "", "22"), "22")},
		{"a link to another run", ttmDispatched(row(1, "none", strings.Replace(link, "runs/22", "runs/11", 1)), "22")},
	})
}

var ttmDraftGate = ttmGate2 + "\n\n**`build: passed`, `test: passed`.** Forge's gate on N2 is green.\n\n" +
	"- H2: `" + strings.Repeat("2", 40) + "`\n- N2: `" + strings.Repeat("3", 40) + "`\n- Iteration: 8\n- R260: `" + strings.Repeat("4", 40) + "` (#1011, Stage 22.14)\n\n" +
	"**Build gate**, from `.forge/logs/build-8-1.log`:\n\n```text\nharness-gate: PASSED all 3 gates\n```\n\n" +
	"**Test gate**, from `.forge/logs/test-8-2.log`. No retry.\n\n```text\n" +
	"ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local\t44.4s\n" +
	"ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec\t15.0s\n" +
	"ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash\t10.5s\n```\n\n### Next\n"

func TestTtmAGateThatIsNotForgesGreenOneIsRefused(t *testing.T) {
	judge := func(pairs ...string) error {
		g, err := ttmGateBlock(sabSwap(ttmDraftGate, pairs...))
		if err != nil {
			return err
		}
		return errors.Join(g.green("forge[FL] iter 8: ws-x"), g.forgesOwn())
	}
	ttmRefused(t, []ttmCase{
		{"the true block", judge()},
		{"a red test gate", judge("`test: passed`", "`test: failed`")},
		{"a test gate that did not run", judge("`test: passed`", "`test: not run`")},
		{"a second, other result", judge("No retry.", "Its first run: `test: failed`.")},
		{"an unformatted failed test", judge("No retry.", "Its retry: test: failed.")},
		{"an unformatted build that did not run", judge("No retry.", "Later, build: not run.")},
		{"a failed test in bold", judge("No retry.", "**Test:** FAILED.")},
		{"a test gate with an unknown result", judge("No retry.", "Test gate: `timed out`.")},
		{"a failed test gate in prose", judge("No retry.", "Then the test gate failed.")},
		{"a build gate in prose that did not run", judge("No retry.", "The build gate did not run.")},
		{"a failed test in a table", judge("No retry.", "\n\n| Test | failed |")},
		{"a failed test in the quote", judge("harness-gate: PASSED", "test: failed\nharness-gate: PASSED")},
		{"the passes only without their form", judge("`build: passed`, `test: passed`", "build: passed, test: passed")},
		{"another iteration's test log", judge("test-8-2", "test-6-2")},
		{"another iteration's number", judge("Iteration: 8", "Iteration: 6")},
		{"the build log as the test's source", judge("test-8-2", "build-8-2")},
		{"no test log", judge("**Test gate**, from `.forge/logs/test-8-2.log`", "The tests")},
		{"a failure in the quote", judge("ok  \tgithub", "FAIL\tgithub.com/x\t1s\nok  \tgithub")},
		{"a build without its pass line", judge("PASSED all 3", "ran 3")},
		{"a red package left out", judge("harness/internal/world/shellexec/bash", "harness/internal/x")},
		{"a ci run as the result", judge("No retry.", "See https://github.com/smartpcr/agent-plugin/actions/runs/1.")},
		{"a run of the agent's own", judge("No retry.", "The agent's own run passed.")},
		{"two such blocks", judge("### Next", ttmGate2)},
		{"no N2", judge("- N2: ", "- N: ")},
	})
}

func TestTtmARedGateTurnedGreenIsRefused(t *testing.T) {
	old := "**`build: passed`, `test: failed`.** Forge's gate on N is red.\n\n- N: `" + ttmN + "`\n"
	judge := func(n2 string, pairs ...string) error { return ttmStillRed(sabSwap(old, pairs...), ttmGate{n2: n2}) }
	other := strings.Repeat("3", 40)
	ttmRefused(t, []ttmCase{
		{"the true block", judge(other)},
		{"the result rewritten", judge(other, "test: failed", "test: passed")},
		{"an unformatted pass beside it", judge(other, "is red.", "is red. After a retry, test: passed.")},
		{"a pass in prose beside it", judge(other, "is red.", "is red. Then the test gate passed.")},
		{"called green", judge(other, "is red", "is green")},
		{"another commit", judge(other, ttmN, other)},
		{"N given as N2", judge(ttmN)},
	})
}
