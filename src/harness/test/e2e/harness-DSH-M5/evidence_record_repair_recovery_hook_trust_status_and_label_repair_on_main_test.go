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
)

// Stage 22.3 (P-223): the e2e suite of the hook trust status and label repair on
// main. Scenario 1 runs the three proof commands in a clean worktree of the stage's
// PR head, from git alone. Scenario 2 reads the PR live (P-87 (3)) and checks the
// repair's commit C against git, P-223 (1) and the PR's Hook trust repair (P-223)
// block. The command runner, the gh reads and the step trace are Stage 22.1's (mcr).

const (
	htrFeature = "evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main.feature"
	htrBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-hook-trust-status-and-label-repair-on-main"
	htrE2E     = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main"
	htrHeading = "### Hook trust repair (P-223)"
	htrPkg     = "github.com/smartpcr/agent-plugin/src/harness/"

	// The PR is merged, so its head is fixed. Scenario 2 holds htrHead to what gh
	// reports. htrSquash is its commit on main and has the head's tree.
	htrHead   = "fc266b036c80b1802d5ea951721d7ee8e58b0e2f"
	htrSquash = "c6b506fdd50a46def4b40f59c2b20100c0cdfd2f"
	htrTree   = "4b4356318e492a8a2db7bfb15c173167928108c9"

	htrStatus = "src/harness/internal/cli/output/status.go"
	htrMsg    = "src/harness/internal/ui/msg/msg.go"
	htrEn     = "src/harness/internal/ui/msg/catalogue/en.json"
	htrZh     = "src/harness/internal/ui/msg/catalogue/zh.json"

	htrReason  = "hooks/trust-refused"
	htrKey     = "settings.field.x.hooks.config.trusted"
	htrRow     = `"` + htrReason + `": Denied,`
	htrPreset  = `  "settings.field.permission.presets.config.defaultPreset.help":`
	htrEnLabel = "Approved project hook files"
	htrEnHelp  = "Each project hook file an owner approved, with the SHA-256 of its bytes; a changed file does not run until it is approved again."
	// As P-223 (1) writes them.
	htrZhLabel = "\u5df2\u6279\u51c6\u7684\u9879\u76ee\u94a9\u5b50\u6587\u4ef6"
	htrZhHelp  = "\u6240\u6709\u8005\u6279\u51c6\u7684\u6bcf\u4e2a\u9879\u76ee\u94a9\u5b50\u6587\u4ef6\u53ca\u5176\u5185\u5bb9\u7684 SHA-256\uff1b\u6587\u4ef6\u66f4\u6539\u540e\uff0c\u91cd\u65b0\u6279\u51c6\u524d\u4e0d\u4f1a\u8fd0\u884c\u3002"

	htrNumstat = "2\t0\t" + htrStatus + "\n2\t0\t" + htrEn + "\n2\t0\t" + htrZh + "\n3\t0\t" + htrMsg + "\n"
)

// htrRuns are the three commands of scenario 1 and the packages each tests. The
// block quotes them as P-223 (2) writes them, without -v.
var htrRuns = []struct {
	line string
	pkgs []string
}{
	{"GOWORK=off go -C src/harness test -count=1 -v -run '^TestEveryReasonHasAStatus$' ./internal/cli/output", []string{"internal/cli/output"}},
	{"GOWORK=off go -C src/harness test -count=1 -v ./internal/ui/msg/ ./internal/ui/settings/", []string{"internal/ui/msg", "internal/ui/settings"}},
	{"GOWORK=off go -C src/harness test -count=1 -run '^(TestCataloguesEqualCommittedFiles|TestRunWritesTheCataloguesIntoOut)$' ./tools/catalog", []string{"tools/catalog"}},
}

var htrFailures = []struct{ line, test, message string }{
	{"GOWORK=off go -C src/harness test -count=1 -run '^TestEveryReasonHasAStatus$' ./internal/cli/output",
		"TestEveryReasonHasAStatus", htrReason + " has no exit status in output.codes"},
	{"GOWORK=off go -C src/harness test -count=1 -run '^TestShippedLiveFieldsAreLabelled$' ./internal/ui/settings",
		"TestShippedLiveFieldsAreLabelled", "live field " + htrKey + " has no label or help in every language"},
}

var htr *mcrSuite

// ---- the block ----

const (
	htrAtParent = "**Failures at `C^`**"
	htrAtC      = "**Results at C**"
	htrDiff     = "**Diff:**"
)

type htrQuote struct {
	section, cmd string
	exit         int // -1 when the block states none
	out          []string
}

type htrBlock struct {
	c, parent, text string
	quotes          []htrQuote
}

var (
	htrCLine = regexp.MustCompile("^\\*\\*C:\\*\\* `([0-9a-f]{40})`$")
	htrPLine = regexp.MustCompile("^" + regexp.QuoteMeta(htrAtParent) + " \\(`([0-9a-f]{40})`\\)")
	htrExit  = regexp.MustCompile(`^exit code (\d+)$`)
)

// htrParse reads the one Hook trust repair (P-223) block of a PR description: the
// hashes it names, and each "$ command" of its fences with the lines that follow.
func htrParse(desc string) (htrBlock, error) {
	var b htrBlock
	in, fence, section, found, cs := false, false, "", 0, 0
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			fence = !fence
			continue
		case !fence && mcrHeadRe.MatchString(l):
			if in = l == htrHeading; in {
				found++
			}
			continue
		case !in:
			continue
		}
		if !fence {
			b.text += l + "\n"
			if m := htrCLine.FindStringSubmatch(l); m != nil {
				b.c = m[1]
				cs++
			}
			if m := htrPLine.FindStringSubmatch(l); m != nil {
				b.parent = m[1]
			}
			for _, s := range []string{htrAtParent, htrAtC, htrDiff} {
				if strings.HasPrefix(l, s) {
					section = s
				}
			}
			continue
		}
		if cmd, ok := strings.CutPrefix(l, "$ "); ok {
			b.quotes = append(b.quotes, htrQuote{section: section, cmd: cmd, exit: -1})
			continue
		}
		if l == "" {
			continue
		}
		if len(b.quotes) == 0 || b.quotes[len(b.quotes)-1].exit != -1 {
			return b, fmt.Errorf("the block's line %q follows no command", l)
		}
		q := &b.quotes[len(b.quotes)-1]
		if m := htrExit.FindStringSubmatch(l); m != nil {
			q.exit, _ = strconv.Atoi(m[1])
		} else {
			q.out = append(q.out, l)
		}
	}
	switch {
	case found != 1:
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", found, htrHeading)
	case fence:
		return b, fmt.Errorf("the PR description has an unclosed fence")
	case cs != 1 || b.parent == "":
		return b, fmt.Errorf("the block names C %d times and C^ %q, want one full hash each", cs, b.parent)
	}
	return b, nil
}

// quoted returns the lines quoted for cmd in section; the block must quote it
// there once, with that exit code.
func (b htrBlock) quoted(section, cmd string, exit int) ([]string, error) {
	var got []htrQuote
	for _, q := range b.quotes {
		if q.section == section && q.cmd == cmd {
			got = append(got, q)
		}
	}
	if len(got) != 1 || got[0].exit != exit {
		return nil, fmt.Errorf("under %s the block quotes %q as %+v, want once with exit code %d", section, cmd, got, exit)
	}
	return got[0].out, nil
}

func htrNumstatQuoted(b htrBlock, numstat string) error {
	out, err := b.quoted(htrDiff, "git diff --numstat origin/main..."+b.c, -1)
	if err == nil && strings.Join(out, "\n")+"\n" != numstat {
		err = fmt.Errorf("the block quotes the numstat output:\n%s\nit prints here:\n%s", strings.Join(out, "\n"), numstat)
	}
	return err
}

func htrRunsQuoted(b htrBlock) error {
	var errs []error
	for _, f := range htrFailures {
		out, err := b.quoted(htrAtParent, f.line, 1)
		if err == nil && (htrCount(out, "--- FAIL: "+f.test+" (") != 1 ||
			!slices.ContainsFunc(out, func(l string) bool { return strings.HasSuffix(l, ": "+f.message) })) {
			err = fmt.Errorf("the block's failure of %s does not say %q:\n%s", f.test, f.message, strings.Join(out, "\n"))
		}
		errs = append(errs, err)
	}
	for _, r := range htrRuns {
		out, err := b.quoted(htrAtC, strings.Replace(r.line, " -v", "", 1), 0)
		if err == nil {
			err = htrPackagesOK(out, r.pkgs)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ---- judges ----

func htrCount(lines []string, prefix string) (n int) {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// htrPackagesOK: out has one ok line for each of pkgs, no other, and each ran tests.
func htrPackagesOK(out, pkgs []string) error {
	var got []string
	for _, l := range out {
		if f := strings.Split(l, "\t"); strings.TrimSpace(f[0]) == "ok" && len(f) > 2 && !strings.Contains(l, "[no tests to run]") {
			got = append(got, strings.TrimPrefix(f[1], htrPkg))
		}
	}
	if !slices.Equal(got, pkgs) {
		return fmt.Errorf("the packages that ran tests and passed are %q, want %q:\n%s", got, pkgs, strings.Join(out, "\n"))
	}
	return nil
}

func htrPassed(r mcrRun, tests ...string) error {
	for _, name := range tests {
		if n := htrCount(strings.Split(r.out, "\n"), "--- PASS: "+name+" ("); n != 1 {
			return fmt.Errorf("%s prints %d PASS lines of %s, want one:\n%s", r.line, n, name, r.out)
		}
	}
	return nil
}

// htrEdits are P-223 (1)'s lines, each after the line that starts with after.
var htrEdits = []struct{ path, after, lines string }{
	{htrStatus, "\t\"goal/state-corrupt\":", "\n\t" + htrRow + "\n"},
	{htrMsg, "\tSettingsFieldDefaultPresetHelp ", "\tSettingsFieldHooksTrusted       Key = \"" + htrKey + "\"\n" +
		"\tSettingsFieldHooksTrustedHelp   Key = \"" + htrKey + ".help\"\n"},
	{htrMsg, "\tSettingsFieldDefaultPreset, SettingsFieldDefaultPresetHelp,", "\tSettingsFieldHooksTrusted, SettingsFieldHooksTrustedHelp,\n"},
	{htrEn, htrPreset, htrEntries(htrEnLabel, htrEnHelp)},
	{htrZh, htrPreset, htrEntries(htrZhLabel, htrZhHelp)},
}

func htrEntries(label, help string) string {
	return fmt.Sprintf("  \"%s\": \"%s\",\n  \"%s.help\": \"%s\",\n", htrKey, label, htrKey, help)
}

// htrOnlyAdds: each file of after is that of before with htrEdits made.
func htrOnlyAdds(before, after map[string]string) error {
	want := map[string]string{}
	for path, text := range before {
		want[path] = text
	}
	for _, e := range htrEdits {
		text := want[e.path]
		if n := strings.Count(text, "\n"+e.after); n != 1 {
			return fmt.Errorf("%s at C^ has %d lines that start with %q, want one", e.path, n, e.after)
		}
		at := strings.Index(text, "\n"+e.after) + 1
		at += strings.Index(text[at:], "\n") + 1
		want[e.path] = text[:at] + e.lines + text[at:]
	}
	for path := range want {
		if after[path] != want[path] {
			return fmt.Errorf("%s at C is not the file at C^ with P-223 (1)'s lines at their place", path)
		}
	}
	return nil
}

// htrNoPart: no file of before holds the reason, the field's key or its constants.
func htrNoPart(before map[string]string) error {
	for path, text := range before {
		for _, part := range []string{htrReason, htrKey, "SettingsFieldHooksTrusted"} {
			if strings.Contains(text, part) {
				return fmt.Errorf("%s at C^ already holds %s", path, part)
			}
		}
	}
	return nil
}

func htrDenied(status string) error {
	var rows []string
	for _, l := range strings.Split(status, "\n") {
		if strings.Contains(l, `"`+htrReason+`"`) {
			rows = append(rows, strings.TrimSpace(l))
		}
	}
	if !slices.Equal(rows, []string{htrRow}) {
		return fmt.Errorf("the rows of %s are %q, want %q", htrReason, rows, htrRow)
	}
	return nil
}

func htrLabelled(path, catalogue, label, help string) error {
	var values map[string]string
	if err := json.Unmarshal([]byte(catalogue), &values); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if values[htrKey] != label || values[htrKey+".help"] != help {
		return fmt.Errorf("%s has the label %q and the help %q, want %q and %q", path, values[htrKey], values[htrKey+".help"], label, help)
	}
	return nil
}

// ---- the steps ----

type htrWorld struct {
	s             *mcrSuite
	dir           string
	runs          []mcrRun
	block         htrBlock
	ancestor      mcrRun
	numstat, diff string
	before, after map[string]string // by path, at C^ and at C
}

// checkout asks git only. Once the PR's branch is gone a clone can lack its head;
// the squash commit on main then stands in for it, with the same tree.
func (w *htrWorld) checkout() error {
	for _, sha := range []string{htrHead, htrSquash} {
		has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", sha+"^{commit}")
		if err != nil {
			return err
		}
		if has.code != 0 {
			continue
		}
		tree, err := w.s.git("rev-parse", "--verify", sha+"^{tree}")
		if err != nil {
			return err
		}
		if strings.TrimSpace(tree) != htrTree {
			return fmt.Errorf("%s has tree %s, the PR head %s", sha, strings.TrimSpace(tree), htrTree)
		}
		w.dir, err = w.s.checkout(sha)
		return err
	}
	return fmt.Errorf("fail (preflight: service:repo-files): the clone holds neither %s nor %s", htrHead, htrSquash)
}

func (w *htrWorld) runThere(line string) func() error {
	return func() error {
		line := strings.ReplaceAll(strings.TrimPrefix(line, "GOWORK=off "), "'", "")
		r, err := w.s.goRun(w.dir, line)
		w.runs = append(w.runs, r)
		for _, l := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(l, "ok") || strings.HasPrefix(l, "FAIL") {
				fmt.Printf("    | %s\n", l)
			}
		}
		return err
	}
}

func (w *htrWorld) eachPassed() error {
	for i, r := range w.runs {
		if r.code != 0 {
			return fmt.Errorf("%s exits %d:\n%s", r.line, r.code, r.out)
		}
		if err := htrPackagesOK(strings.Split(r.out, "\n"), htrRuns[i].pkgs); err != nil {
			return fmt.Errorf("%s: %w", r.line, err)
		}
	}
	return nil
}

// fetched finds the stage's one PR, has its head in this clone and fetches
// origin/main.
func (w *htrWorld) fetched() error {
	s := w.s
	if _, err := s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := s.gh("pr", "list", "--repo", mcrSlug, "--head", htrBranch, "--state", "all", "--json", "number,headRefOid")
	if err != nil {
		return err
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return fmt.Errorf("gh pr list: %w", err)
	}
	if len(prs) != 1 || prs[0].HeadRefOid != htrHead {
		return fmt.Errorf("the PRs of %s are %+v, want one with the head %s that scenario 1 checks out", htrBranch, prs, htrHead)
	}
	has, err := s.run(s.root, nil, "git", "cat-file", "-e", htrHead+"^{commit}")
	if err != nil {
		return err
	}
	if has.code != 0 {
		if _, err := s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", prs[0].Number)); err != nil {
			return err
		}
	}
	s.pr, s.head = prs[0].Number, htrHead
	fmt.Printf("    | PR #%d, head %s\n", s.pr, s.head)
	// With s.head set, Stage 22.1's step only fetches origin/main.
	return (&mcrRepair{s: s}).fetched()
}

func (w *htrWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = htrParse(desc); err != nil {
		return err
	}
	p, err := w.s.git("rev-parse", "--verify", w.block.c+"^")
	if err != nil {
		return err
	}
	if strings.TrimSpace(p) != w.block.parent {
		return fmt.Errorf("the block names C^ %s, git %s", w.block.parent, strings.TrimSpace(p))
	}
	fmt.Printf("    | C %s, C^ %s\n", w.block.c, w.block.parent)
	return nil
}

func (w *htrWorld) runAncestor() (err error) {
	w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, w.s.head)
	return err
}

func (w *htrWorld) runDiffs() (err error) {
	rest := []string{"--no-ext-diff", "--no-color", "origin/main..." + w.block.c, "--", ".", ":(exclude)" + htrE2E + "*"}
	if w.numstat, err = w.s.git(append([]string{"diff", "--numstat"}, rest...)...); err != nil {
		return err
	}
	w.diff, err = w.s.git(append([]string{"diff"}, rest...)...)
	return err
}

func (w *htrWorld) readFiles() error {
	w.before, w.after = map[string]string{}, map[string]string{}
	for _, path := range []string{htrStatus, htrMsg, htrEn, htrZh} {
		var err error
		if w.before[path], err = w.s.git("show", w.block.c+"^:"+path); err != nil {
			return err
		}
		if w.after[path], err = w.s.git("show", w.block.c+":"+path); err != nil {
			return err
		}
	}
	return nil
}

func (w *htrWorld) ancestorOK() error {
	if w.ancestor.code != 0 {
		return fmt.Errorf("%s exits %d: the PR head does not hold C", w.ancestor.line, w.ancestor.code)
	}
	return nil
}

func (w *htrWorld) fourPaths() error {
	if w.numstat != htrNumstat {
		return fmt.Errorf("the numstat output is:\n%s\nwant:\n%s", w.numstat, htrNumstat)
	}
	return nil
}

func (w *htrWorld) mainHeldNone() error {
	if !strings.Contains(w.block.text, "`main` held no part of the repair.") {
		return fmt.Errorf("the block does not say that main held no part of the repair:\n%s", w.block.text)
	}
	return htrNoPart(w.before)
}

func (w *htrWorld) onlyAdds() error {
	var want string
	for _, e := range htrEdits {
		want += e.lines
	}
	del, add := mcrDiffLines(w.diff)
	added := strings.Split(strings.TrimSuffix(want, "\n"), "\n")
	slices.Sort(add)
	slices.Sort(added)
	if len(del) != 0 || !slices.Equal(add, added) {
		return fmt.Errorf("the diff deletes %q and adds %q, want only %q added", del, add, added)
	}
	return htrOnlyAdds(w.before, w.after)
}

func InitializeScenario_evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, htr.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &htrWorld{s: htr}

	step("a clean checkout of this stage's PR head", w.checkout)
	for _, r := range htrRuns {
		step(`"`+r.line+`" runs there`, w.runThere(r.line))
	}
	step(`each exits 0 with an "ok" line for each of its packages, none of them "[no tests to run]"`, w.eachPassed)
	step(`the first prints "--- PASS: TestEveryReasonHasAStatus"`, func() error {
		return htrPassed(w.runs[0], "TestEveryReasonHasAStatus")
	})
	step(`the second prints "--- PASS: TestShippedLiveFieldsAreLabelled" and "--- PASS: TestEveryKeyHasBothLanguages"`, func() error {
		return htrPassed(w.runs[1], "TestShippedLiveFieldsAreLabelled", "TestEveryKeyHasBothLanguages")
	})

	step("this stage's PR head with origin/main fetched", w.fetched)
	step("the PR's Hook trust repair (P-223) block, which names C", w.readBlock)
	step(`"git merge-base --is-ancestor <C> <PR head>" is run`, w.runAncestor)
	step(`"git diff --numstat origin/main...<C>" and "git diff origin/main...<C>" are run, leaving out this stage's e2e files`, w.runDiffs)
	step(`the four files are read at C^ and at C with "git show", en.json and zh.json with a JSON reader`, w.readFiles)
	step("the first exits 0", w.ancestorOK)
	step("the numstat equals the one the block quotes", func() error { return htrNumstatQuoted(w.block, w.numstat) })
	step("it names only status.go with 2 added lines, msg.go with 3, en.json with 2 and zh.json with 2, and no deleted line", w.fourPaths)
	step("the block says main held no part of the repair, and none of the four files at C^ holds one", w.mainHeldNone)
	step("the diff adds P-223 (1)'s lines, each at the place P-223 (1) gives, and nothing else", w.onlyAdds)
	step(`the row maps "`+htrReason+`" to Denied`, func() error { return htrDenied(w.after[htrStatus]) })
	step(`the label and help of "`+htrKey+`" equal P-223 (1)'s in both languages once its JSON escapes are decoded`, func() error {
		return errors.Join(htrLabelled(htrEn, w.after[htrEn], htrEnLabel, htrEnHelp), htrLabelled(htrZh, w.after[htrZh], htrZhLabel, htrZhHelp))
	})
	step("the block quotes both failures at C^ with exit code 1 and the three commands at C with exit code 0", func() error { return htrRunsQuoted(w.block) })
}

func TestE2E_evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(htrFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	htr = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_hook_trust_status_and_label_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{htrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the hook trust status and label repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestHtrABlockThatDoesNotProveCIsRefused(t *testing.T) {
	c := strings.Repeat("c", 40)
	good := "## [impl] x\n\n" + htrHeading + "\n\n**C:** `" + c + "`\n\n" + htrAtParent + " (`" + strings.Repeat("b", 40) + "`), in a worktree:\n\n```\n"
	for _, f := range htrFailures {
		good += "$ " + f.line + "\n--- FAIL: " + f.test + " (1s)\n    x_test.go:1: " + f.message + "\nFAIL\nexit code 1\n\n"
	}
	good += "```\n\n" + htrAtC + ", in a worktree:\n\n```\n"
	for _, r := range htrRuns {
		good += "$ " + strings.Replace(r.line, " -v", "", 1) + "\n"
		for _, p := range r.pkgs {
			good += "ok  \t" + htrPkg + p + "\t1s\n"
		}
		good += "exit code 0\n\n"
	}
	good += "```\n\n" + htrDiff + "\n\n```\n$ git diff --numstat origin/main..." + c + "\n" + htrNumstat + "```\n"
	judge := func(desc string) error {
		b, err := htrParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(htrNumstatQuoted(b, htrNumstat), htrRunsQuoted(b))
	}
	// A later section, such as this suite's own quoted run, is not part of the block.
	if err := judge(good + "\n### Filtered e2e command (P-195)\n\n```\nexit: 1\n```\n"); err != nil {
		t.Fatalf("the block: %v", err)
	}
	for name, swap := range map[string][2]string{
		"no block":                {htrHeading, "### Hook trust repair"},
		"C abbreviated":           {c + "`", "ccccccc`"},
		"another numstat":         {"3\t0\t", "3\t1\t"},
		"a path left out":         {"2\t0\t" + htrZh + "\n", ""},
		"a failure that passed":   {"exit code 1", "exit code 0"},
		"another failure":         {htrReason + " has no", "hooks/other has no"},
		"the failure of C":        {htrAtParent, "**Failures at C**"},
		"a command failed at C":   {"exit code 0", "exit code 1"},
		"a command without exit":  {"exit code 0\n", ""},
		"a command left out at C": {"$ GOWORK=off go -C src/harness test -count=1 ./internal/ui/msg/", "$ x"},
		"a package left out":      {"ok  \t" + htrPkg + "internal/ui/msg\t1s\n", ""},
		"no tests to run":         {"tools/catalog\t1s", "tools/catalog\t1s [no tests to run]"},
		"fence never closed":      {htrZh + "\n3\t0\t" + htrMsg + "\n```\n", htrZh + "\n3\t0\t" + htrMsg + "\n"},
	} {
		if !strings.Contains(good, swap[0]) {
			t.Fatalf("%s: the case changes nothing", name)
		}
		if judge(strings.Replace(good, swap[0], swap[1], 1)) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
	if judge(good+"\n"+good) == nil {
		t.Error("the block twice: read as proof")
	}
}

func TestHtrAnEditThatIsNotTheRepairIsRefused(t *testing.T) {
	before := map[string]string{
		htrStatus: "x\n\t\"goal/state-corrupt\":       Failed,\n\n\t\"identity/not-enabled\": Denied,\n",
		htrMsg:    "x\n\tSettingsFieldDefaultPresetHelp  Key = \"p\"\n)\n\tSettingsFieldDefaultPreset, SettingsFieldDefaultPresetHelp,\n}\n",
		htrEn:     "{\n" + htrPreset + " \"p\",\n  \"z\": \"z\"\n}\n",
		htrZh:     "{\n" + htrPreset + " \"p\",\n  \"z\": \"z\"\n}\n",
	}
	repaired := func() map[string]string {
		return map[string]string{
			htrStatus: "x\n\t\"goal/state-corrupt\":       Failed,\n\n\t" + htrRow + "\n\n\t\"identity/not-enabled\": Denied,\n",
			htrMsg: "x\n\tSettingsFieldDefaultPresetHelp  Key = \"p\"\n" + htrEdits[1].lines +
				")\n\tSettingsFieldDefaultPreset, SettingsFieldDefaultPresetHelp,\n" + htrEdits[2].lines + "}\n",
			htrEn: "{\n" + htrPreset + " \"p\",\n" + htrEntries(htrEnLabel, htrEnHelp) + "  \"z\": \"z\"\n}\n",
			htrZh: "{\n" + htrPreset + " \"p\",\n" + htrEntries(htrZhLabel, htrZhHelp) + "  \"z\": \"z\"\n}\n",
		}
	}
	judge := func(after map[string]string) error {
		return errors.Join(htrOnlyAdds(before, after), htrDenied(after[htrStatus]),
			htrLabelled(htrEn, after[htrEn], htrEnLabel, htrEnHelp), htrLabelled(htrZh, after[htrZh], htrZhLabel, htrZhHelp))
	}
	if err := errors.Join(judge(repaired()), htrNoPart(before)); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	if htrNoPart(repaired()) == nil {
		t.Error("a repaired main: read as holding no part")
	}
	for name, c := range map[string][3]string{
		"another status":           {htrStatus, htrRow, strings.Replace(htrRow, "Denied", "Failed", 1)},
		"the row elsewhere":        {htrStatus, "\n\t" + htrRow + "\n\n\t\"identity/not-enabled\": Denied,\n", "\n\t\"identity/not-enabled\": Denied,\n\n\t" + htrRow + "\n"},
		"the keys line left out":   {htrMsg, htrEdits[2].lines, ""},
		"another label":            {htrEn, htrEnLabel, htrEnLabel + "s"},
		"the label in English":     {htrZh, htrZhLabel, htrEnLabel},
		"escapes in the catalogue": {htrZh, "\u5df2", `\u5df2`},
		"CRLF":                     {htrEn, htrEnLabel + "\",\n", htrEnLabel + "\",\r\n"},
		"another line changed":     {htrEn, "\"z\": \"z\"", "\"z\": \"y\""},
	} {
		after := repaired()
		if !strings.Contains(after[c[0]], c[1]) {
			t.Fatalf("%s: the case changes nothing", name)
		}
		after[c[0]] = strings.Replace(after[c[0]], c[1], c[2], 1)
		if judge(after) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}
