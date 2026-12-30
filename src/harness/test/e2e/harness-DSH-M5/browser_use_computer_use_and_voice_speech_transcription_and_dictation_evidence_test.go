//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
)

// The scenarios that read what PR #913 left behind: its security review, its
// lane records and its evidence blocks, and the runs on E, its final evidence
// commit, that the plan asks to repeat.

const (
	spdPR     = 913
	spdHead   = "2a043670a9c35ad8175fa3e5365a7b9a34e046de"
	spdSquash = "a5633650a05410e97ee1c4b64e1dc5952a68f20b"
	spdE      = "b54c8a7cca8253e29fb47a20ca763073923cfa12"

	spdAfterMerge = "Security review after the merge (P-202)"
	spdRecords    = "docs/stories/harness-DSH-M1/evidence/runs/"
	spdCoverage   = "tools/harness-gate/coverage.go"
	spdCatalogue  = "src/harness/internal/boot/builtin/release_catalogue_test.go"
	spdStatus     = "src/harness/internal/cli/output/status.go"
	spdOptional   = "src/harness/internal/boot/profile/bundles/optional.yml"
	spdAuditTest  = "TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit"
	spdAuditBase  = "src/harness/test/e2e/harness-DSH-M3/dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit"
	spdDictation  = "GOWORK=off go -C src/harness test -tags scenario -count=1 -v -run '^TestLaneDictationIntoTheComposer$' ./internal/testkit/web/"
)

var (
	// P-202 (9)'s files, under src/harness/internal/.
	spdReviewed = []string{"x/speech", "archtest/secrets.go", "archtest/testdata/egress/census.golden", "boot/profile/bundles/x.speech.yml",
		"boot/profile/bundles/optional.yml", "host/access/policy.go", "host/web/features.go", "host/web/headers.go", "host/web/web.go"}
	spdAuditFiles = []string{spdAuditBase + "_test.go", spdAuditBase + ".feature", "src/harness/internal/ui/assets/files/voice.js"}

	// #913's description is read once, each pointer line replaced by its evidence
	// comment. A pointer that does not fit its comment stays as it is, so that a
	// scenario reading that block finds none, and no other (P-87 (3) (b)).
	spdDescription = sync.OnceValues(func() (spdPRText, error) {
		var pr spdPRText
		if _, err := spd.gh("auth", "status"); err != nil {
			return pr, err
		}
		raw, err := spd.gh("pr", "view", fmt.Sprint(spdPR), "--repo", mcrSlug, "--json", "body,state,mergeCommit")
		if err == nil {
			err = spdJSON(raw, &pr)
		}
		pr.Body = strings.ReplaceAll(pr.Body, "\r\n", "\n")
		lines := strings.Split(pr.Body, "\n")
		for i, l := range lines {
			m := mcrPointer.FindStringSubmatch(l)
			if m == nil || err != nil {
				continue
			}
			c := spdComment{id: m[1], pointer: l}
			if raw, err = spd.gh("api", "repos/"+mcrSlug+"/issues/comments/"+c.id); err == nil {
				err = spdJSON(raw, &c)
			}
			c.Body = strings.ReplaceAll(c.Body, "\r\n", "\n")
			if c.fits() {
				lines[i] = c.Body
			} else {
				fmt.Printf("    | broken pointer, its block counts as missing: %s\n", l)
			}
			pr.comments = append(pr.comments, c)
		}
		pr.built = strings.Join(lines, "\n")
		return pr, err
	})
	// Another worktree of this clone may be fetching too.
	spdFetched = sync.OnceValue(func() (err error) {
		for range 3 {
			if _, err = spd.git("-c", "core.filesRefLockTimeout=5000", "fetch", "--no-tags", "--quiet", "origin",
				"+refs/heads/main:refs/remotes/origin/main", fmt.Sprintf("refs/pull/%d/head", spdPR)); err == nil {
				return nil
			}
		}
		return fmt.Errorf("fail (preflight: service:repo-files): %w", err)
	})
)

// spdJSON reads the one value gh prints; a notice of gh's may follow it.
func spdJSON(raw string, v any) error { return json.NewDecoder(strings.NewReader(raw)).Decode(v) }

type spdPRText struct {
	Body, State string
	Merge       struct{ OID string } `json:"mergeCommit"` // the commit GitHub merged it as
	built       string
	comments    []spdComment
}

type spdComment struct {
	id, pointer string
	Issue       string `json:"issue_url"`
	Body        string
}

// fits says whether the pointer line names the comment's first line, on #913.
func (c spdComment) fits() bool {
	first, _, _ := strings.Cut(c.Body, "\n")
	return c.pointer == "Evidence comment "+c.id+": "+first && strings.HasSuffix(c.Issue, fmt.Sprintf("/issues/%d", spdPR))
}

// block is the block under heading, when one evidence comment holds it alone,
// starts with it and is named by its pointer line. A block written anywhere
// else on the PR counts for nothing.
func (pr spdPRText) block(heading string) (string, error) {
	line := "### " + heading
	if strings.Contains("\n"+pr.Body, "\n"+line) {
		return "", fmt.Errorf("the description itself holds a *%s* block, outside its evidence comment", heading)
	}
	var from []spdComment
	for _, c := range pr.comments {
		if strings.Contains("\n"+c.Body, "\n"+line) {
			from = append(from, c)
		}
	}
	if len(from) != 1 {
		return "", fmt.Errorf("%d evidence comments hold a *%s* block, want 1", len(from), heading)
	}
	c := from[0]
	if first, _, _ := strings.Cut(c.Body, "\n"); first != line || !c.fits() || strings.Count("\n"+c.Body, "\n### ") != 1 {
		return "", fmt.Errorf("comment %s is not the evidence comment of the *%s* block alone, as its pointer line says", c.id, heading)
	}
	fmt.Printf("    | the *%s* block is comment %s\n", heading, c.id)
	return c.Body, nil
}

type spdEvidence struct {
	git     alrGit
	pr      spdPRText
	desc    string      // the description with its evidence comments in place
	reviews []pcgReview // of #913
	review  pcgReview   // the passing one
	ids     [2]string   // of the reviewed files: at the review's commit, and at the head or the merge commit
	merge   string      // the commit GitHub gives as #913's merge commit
	landed  string      // R223 or R230
	audit   string
	blobs   []string

	spdLanes
}

func (s *spdState) repo() {
	s.must(spdFetched())
	s.git = alrGit{dir: s.s.root}
	for _, c := range []string{spdHead, spdE, spdSquash} {
		s.gitOut("cat-file", "-e", c+"^{commit}")
	}
}

func (s *spdState) gitOut(args ...string) string {
	out, err := s.git.out(args...)
	s.must(err)
	return strings.ReplaceAll(out, "\r\n", "\n")
}

func (s *spdState) gitLine(args ...string) string { return strings.TrimSpace(s.gitOut(args...)) }

func (s *spdState) ancestor(a, b string) bool {
	ok, err := s.git.yes("merge-base", "--is-ancestor", a, b)
	s.must(err)
	return ok
}

func (s *spdState) base(commit string) string { return s.gitLine("merge-base", "origin/main", commit) }

func (s *spdState) at(commit string) func() {
	return func() {
		s.repo()
		d, err := s.pts.checkout(commit)
		s.must(err)
		s.dir = d
	}
}

func (s *spdState) onWindows() {
	if runtime.GOOS != "windows" {
		s.tb.Fatal("fail (preflight: service:windows-host): this scenario runs on the Windows lane host")
	}
}

func (s *spdState) described() {
	var err error
	s.pr, err = spdDescription()
	s.must(err)
	s.desc = s.pr.built
	s.need(regexp.MustCompile("(?i)the final evidence commit E is `"+spdE+"`").MatchString(s.desc), "#%d does not name %s as E", spdPR, spdE)
}

func (s *spdState) zero() { s.must(ptsZero(s.runs...)) }

// changed is what the PR up to E adds to and removes from paths.
func (s *spdState) changed(paths ...string) (added, removed []string) {
	for _, l := range strings.Split(s.gitOut(append([]string{"diff", "-U0", s.base(spdE), spdE, "--"}, paths...)...), "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "--- "):
		case strings.HasPrefix(l, "+"):
			added = append(added, l[1:])
		case strings.HasPrefix(l, "-"):
			removed = append(removed, l[1:])
		}
	}
	return added, removed
}

func (s *spdState) deletesNothing(paths ...string) {
	_, gone := s.changed(paths...)
	s.need(len(gone) == 0, "%s: the diff up to E deletes %q", strings.Join(paths, " "), gone)
}

// ---- The census -------------------------------------------------------------

func (s *spdState) supplies(entry string, judge func(string) bool) func() {
	return func() {
		for _, c := range []string{spdHead, spdSquash} {
			es, err := archtest.ParseCensus(strings.NewReader(s.gitOut("show", c+":src/harness/internal/archtest/testdata/egress/census.golden")))
			s.must(err)
			i := slices.IndexFunc(es, func(e archtest.CensusEntry) bool { return strings.HasSuffix(e.Package, entry) })
			if i < 0 {
				s.tb.Fatalf("the census at %s has no entry %s", c, entry)
			}
			s.need(judge(es[i].Supply), "the supply of %s at %s is %q", entry, c, es[i].Supply)
		}
	}
}

// ---- The security review ----------------------------------------------------

func (s *spdState) reviewsOf(pr int) (rs []pcgReview) {
	raw, err := s.s.gh("api", fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", mcrSlug, pr))
	s.must(err)
	s.must(spdJSON(raw, &rs))
	return rs
}

// spdAs214 lets the judge of P-214's review read a P-202 one: the lines differ
// in the decision they name only.
func spdAs214(rs ...pcgReview) []pcgReview {
	out := slices.Clone(rs)
	for i := range out {
		out[i].Body = strings.ReplaceAll(strings.ReplaceAll(out[i].Body, "\r\n", "\n"), "P-202 item (", "P-214 item (")
	}
	return out
}

func (s *spdState) reviewed() {
	s.repo()
	s.described()
	s.reviews = s.reviewsOf(spdPR)
	for _, r := range s.reviews {
		if spdAs214(r)[0].passes() && r.At.After(s.review.At) {
			s.review = r
		}
	}
	if s.review.ID == 0 {
		s.tb.Fatalf("none of the %d reviews of #%d passes all six items", len(s.reviews), spdPR)
	}
}

// reviewID is P-202 (9)'s id of the reviewed files' diff.
func (s *spdState) reviewID(base, commit string) string {
	args := []string{"diff", "-U0", base, commit, "--"}
	for _, f := range spdReviewed {
		args = append(args, "src/harness/internal/"+f)
	}
	diff, err := s.git.out(args...)
	s.must(err)
	id, err := alrGit{dir: s.s.root, in: diff}.line("patch-id", "--verbatim")
	s.must(err)
	id, _, _ = strings.Cut(id, " ")
	fmt.Printf("    | review id of %s: %s\n", commit, id)
	return id
}

func (s *spdState) headIDs() {
	// P-202 (12): the last commit before the fix of Forge's review crew.
	head := spdHead
	for s.gitLine("log", "-1", "--format=%ae", head) == "forge-architect@local" {
		head = s.gitLine("rev-parse", head+"^")
	}
	s.ids = [2]string{s.reviewID(s.base(s.review.Commit), s.review.Commit), s.reviewID(s.base(head), head)}
}

func (s *spdState) squashIDs() {
	s.merge = s.pr.Merge.OID
	s.must(spdMergedAs(s.pr))
	fmt.Printf("    | GitHub merged #%d as %s\n", spdPR, s.merge)
	s.need(s.ancestor(s.merge, "origin/main"), "%s is not on main", s.merge)
	s.need(len(strings.Fields(s.gitLine("show", "-s", "--format=%P", s.merge))) == 1, "%s is not a squash: it has not one parent", s.merge)
	s.ids = [2]string{s.reviewID(s.base(s.review.Commit), s.review.Commit), s.reviewID(s.merge+"^", s.merge)}
}

// spdMergedAs holds the commit this suite's other scenarios read to GitHub's own answer.
func spdMergedAs(pr spdPRText) error {
	if pr.State != "MERGED" || pr.Merge.OID != spdSquash {
		return fmt.Errorf("GitHub gives #%d as %s with the merge commit %q, and this suite reads %s", spdPR, pr.State, pr.Merge.OID, spdSquash)
	}
	return nil
}

func (s *spdState) reviewSound() {
	s.must((&pcgState{git: s.git}).sound(spdAs214(s.review)[0], spdAs214(s.reviews...), s.review.Commit))
}

func (s *spdState) noLaterFail() {
	for _, r := range spdAs214(s.reviews...) {
		s.need(!r.At.After(s.review.At) || len(r.items("fail")) == 0, "the later review %d fails items %q", r.ID, r.items("fail"))
	}
}

func (s *spdState) idsEqual() {
	s.need(s.ids[0] != "" && s.ids[0] == s.ids[1], "the review ids are %q", s.ids)
}

func (s *spdState) reviewBlock() {
	s.must(spdReviewBlock(pcgSection(s.desc, "Security review (P-202)")))
}

func spdReviewBlock(b string) error {
	var files []string
	for _, m := range regexp.MustCompile("(?m)^- `([a-z.]+/[^` ]+)`$").FindAllStringSubmatch(b, -1) {
		files = append(files, m[1])
	}
	if !slices.Equal(files, spdReviewed) {
		return fmt.Errorf("the block names the files %q, want %q", files, spdReviewed)
	}
	_, items, _ := strings.Cut(b, "\nItems, ")
	for i := 1; i <= 6; i++ {
		if !regexp.MustCompile(fmt.Sprintf(`(?m)^%d\. \w`, i)).MatchString(items) {
			return fmt.Errorf("the block does not give item (%d)", i)
		}
	}
	const none = "No human sign-off is asked for."
	if !strings.Contains(b, "Forge's review crew") || !strings.Contains(b, none) {
		return errors.New("the block lacks Forge's review crew or asks for a human sign-off")
	}
	if m := regexp.MustCompile(`(?i)sign-?off`).FindString(strings.Replace(b, none, "", 1)); m != "" {
		return fmt.Errorf("the block speaks of a second %s", m)
	}
	return nil
}

// afterMerge is P-275 (7): the block is in its own evidence comment on #913,
// whose review covers the commit GitHub merged.
func (s *spdState) afterMerge() {
	block, err := s.pr.block(spdAfterMerge)
	s.must(err)
	s.must(spdCovers(block, fmt.Sprintf("covered by review %d", s.review.ID), s.merge, s.ids))
}

// spdCovers is why block does not say want, and only that, of the merge commit and both ids.
func spdCovers(block, want, merge string, ids [2]string) error {
	said := regexp.MustCompile(`(?:covered|replaced) by review \d+|not approved`).FindAllString(block, -1)
	// Equal ids are in the block twice, once for each commit.
	rest := strings.Replace(block, ids[0], "", 1)
	if ids[0] == "" || ids[1] == "" || !slices.Equal(said, []string{want}) || merge == "" || !strings.Contains(block, "`"+merge+"`") || rest == block || !strings.Contains(rest, ids[1]) {
		return fmt.Errorf("the *%s* block says %q; want %q with %s and the ids %q:\n%s", spdAfterMerge, said, want, merge, ids, block)
	}
	return nil
}

// ---- E's records and files --------------------------------------------------

func (s *spdState) records() (out []string) {
	for _, n := range []string{"win-b54c8a7-20261230T0405Z.txt", "wsl-b54c8a7-20261230T0721Z.txt"} {
		out = append(out, s.gitOut("show", spdSquash+":"+spdRecords+n))
	}
	return out
}

func (s *spdState) qualifying() {
	s.at(spdE)()
	s.described()
	lanes := pcgSection(s.desc, "Lanes and records")
	s.need(regexp.MustCompile("Windows has one `qualifying` record on the evidence commit in force, `win-b54c8a7-20261230T0405Z.txt`").MatchString(lanes) &&
		strings.Contains(lanes, "WSL has one too, `wsl-b54c8a7-20261230T0721Z.txt`"), "the *Lanes and records* block does not call both records qualifying")
	for i, r := range s.records() {
		s.need(strings.Contains(r, "\ncommit: "+spdE+"\n") && strings.Contains(r, "\nharness-gate: ") && strings.Contains(r, "coverage"), "record %d is not of E, or shows no coverage gate", i+1)
	}
}

func (s *spdState) noEntry() {
	src := s.gitOut("show", spdE+":"+spdCoverage)
	s.need(strings.Contains(src, "CoverageDebt") && !strings.Contains(src, `internal/ui/modelpicker"`), "coverage.go at E names internal/ui/modelpicker, or holds no debt list")
}

func (s *spdState) oneEntryGone() {
	added, gone := s.changed(spdCoverage)
	s.need(len(added) == 0 && (len(gone) == 0 || len(gone) == 1 && strings.Contains(gone[0], `internal/ui/modelpicker"`)), "coverage.go up to E loses %q and gains %q", gone, added)
}

func (s *spdState) noRemoveLine() {
	for i, r := range s.records() {
		s.need(!strings.Contains(r, "remove its CoverageDebt entry"), "record %d asks to remove a CoverageDebt entry", i+1)
	}
}

func (s *spdState) heldHomeQuoted() {
	s.must(spdHeldHome(pcgSection(s.desc, "Other failures seen (P-194)")))
}

func spdHeldHome(block string) error {
	if !regexp.MustCompile("(?m)^\\s*- \\*Without it:\\* `TestRemoveHomeWaitsForAHeldDatabase`.*`removeHome` call left out.*\n\n\\s+```\n\\s+\\S+\\.go:\\d+: temphome: removing .*\n\\s+--- FAIL: TestRemoveHomeWaitsForAHeldDatabase \\(").MatchString(block) {
		return errors.New("the block does not quote TestRemoveHomeWaitsForAHeldDatabase failing with \"temphome: removing\" without its removeHome call")
	}
	return nil
}

func (s *spdState) homeRemovedFirst() {
	_, body, ok := strings.Cut(s.gitOut("show", spdE+":"+spdCatalogue), "\nfunc TestReleaseWebServesTheCatalogue(")
	body, _, _ = strings.Cut(body, "\n}\n")
	home, remove, spawn := strings.Index(body, "temphome.New("), strings.Index(body, "removeHome(t, h.Root())"), strings.Index(body, "launcher.Spawn(")
	s.need(ok && home >= 0 && home < remove && remove < spawn, "temphome.New, removeHome and launcher.Spawn are at %d, %d and %d of the test", home, remove, spawn)
}

// repairedBy is the later of the two commits of main's first-parent line that
// last changed how often a file holds a text (P-223 (3), P-230 (3)).
func (s *spdState) repairedBy(text1, file1, text2, file2 string) func() {
	return func() {
		s.at(spdE)()
		find := func(text, file string) string {
			c := s.gitLine("log", "-1", "--first-parent", "--format=%H", "-S", text, "origin/main", "--", file)
			if c == "" {
				s.tb.Fatalf("no commit of main brings %q to %s", text, file)
			}
			return c
		}
		a, b := find(text1, file1), find(text2, file2)
		if s.landed = a; s.ancestor(a, b) {
			s.landed = b
		}
		fmt.Printf("    | the repair is on main at %s\n", s.landed)
	}
}

func (s *spdState) holdsRepair() {
	s.need(s.ancestor(s.landed, spdE), "E does not hold %s", s.landed)
}

func (s *spdState) refusedRowOnce() {
	n := strings.Count(s.gitOut("show", spdE+":"+spdStatus), `"hooks/trust-refused"`)
	s.need(n == 1 && !strings.HasPrefix(spdE, "d25d7c52"), "status.go at E holds the hooks/trust-refused row %d times", n)
}

func (s *spdState) optionalOnce() {
	src := s.gitOut("show", spdE+":"+spdOptional)
	for _, e := range []string{"x.speech", "x.speech.command", "x.speech.remote", "x.voice-input"} {
		n := len(regexp.MustCompile(`(?m)^- name: `+regexp.QuoteMeta(e)+`$`).FindAllString(src, -1))
		s.need(n == 1, "optional.yml at E holds the entry %s %d times", e, n)
	}
}

func (s *spdState) blobAtE() {
	got := s.gitLine("rev-parse", spdE+":src/harness/internal/testkit/browser/preflight_reread_test.go")
	s.need(got == "276fc8cbd44a83ff668cc6fc774938842ebef0cf", "preflight_reread_test.go at E is %s", got)
	for _, ended := range []string{"06b4aa3f", "5521e8e0", "91584a77"} {
		s.need(!strings.HasPrefix(spdE, ended), "E is the ended %s", ended)
	}
}

// ---- The recorded audit -----------------------------------------------------

func (s *spdState) auditBlock() {
	s.repo()
	s.described()
	s.need(strings.Contains(pcgSection(s.desc, "Lanes and records"), spdE), "the *Lanes and records* block does not name E")
	s.audit = pcgSection(s.desc, "Audit run (P-237)")
}

func (s *spdState) readBlobs() {
	for _, f := range spdAuditFiles {
		s.blobs = append(s.blobs, s.gitLine("rev-parse", spdE+":"+f))
	}
}

// spdAuditStart is why block is no transcript of the audit command on a clean
// checkout of E whose three files have the ids blobs.
func spdAuditStart(block string, blobs []string) error {
	_, run, ok := strings.Cut(block, "```\n")
	want := "$ git rev-parse HEAD\n" + spdE + "\n$ git status --porcelain\n"
	for i, f := range spdAuditFiles {
		want += "$ git rev-parse HEAD:" + f + "\n" + blobs[i] + "\n"
	}
	rest, same := strings.CutPrefix(run, want)
	cmd := regexp.MustCompile(`(?m)^\$ .*$`).FindAllString(rest, -1)
	line := "$ GOWORK=off go -C src/harness test '-tags=e2e' -count=1 -v -run '^" + spdAuditTest + "$' ./test/e2e/harness-DSH-M3/"
	if !ok || !same || !slices.Equal(cmd, []string{line}) {
		return fmt.Errorf("the audit block does not begin\n%s, or runs %q, want %q", want, cmd, line)
	}
	return nil
}

func spdAuditPassed(block string) error {
	count := func(re string) int { return len(regexp.MustCompile(`(?m)`+re).FindAllString(block, -1)) }
	switch {
	case count(`^2 scenarios \(2 passed\)$`) != 1 || count(`^--- PASS: `+spdAuditTest+` \(`) != 1 || count(`^ok\s+\S*test/e2e/harness-DSH-M3\s`) != 1:
		return errors.New("the audit's output does not pass both scenarios, its test and its package once each")
	case count(`--- SKIP|--- FAIL|panic:|voice\.js is embedded`) != 0:
		return errors.New("the audit's output holds a skip, a failure, a panic or \"voice.js is embedded\"")
	case !strings.HasSuffix(strings.TrimRight(block, "\n"), "\nexit: 0"):
		return errors.New("the audit block does not end \"exit: 0\"")
	}
	return nil
}

func (s *spdState) auditHoldsIsland() {
	s.need(strings.Contains(s.gitOut("show", spdE+":"+spdAuditFiles[0]), "voiceinput.Island()"), "the audit test at E does not hold voiceinput.Island()")
	s.deletesNothing("src/harness/test/e2e/harness-DSH-M3/")
}

// ---- The dictation test on both hosts ---------------------------------------

const spdLeft = "lane directories left: "

// dictateBoth runs the command on this host and in the WSL distribution, where
// the script also lists the lane's directories that the run left.
func (s *spdState) dictateBoth() {
	s.commandIn(&s.dir, spdDictation)()
	w, missing := &sabWorld{s: s.s}, "fail (preflight: service:linux-wsl): %v"
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		s.tb.Fatalf(missing, err)
	}
	r, err := w.wsl(sabSetup, s.gitLine("rev-parse", "--path-format=absolute", "--git-common-dir"), spdE)
	if err = errors.Join(err, ptsZero(r)); err != nil {
		s.tb.Fatalf(missing, err)
	}
	m := regexp.MustCompile(`(?m)^dir=(\S+/\.cache/dsh-e2e/sab\.\w+)\ngo=(\S+)$`).FindStringSubmatch(r.out)
	if m == nil {
		s.tb.Fatalf(missing, "the checkout printed no directory:\n"+r.out)
	}
	defer func() { _ = exec.Command("wsl.exe", "-d", dbcDistro, "-e", "rm", "-rf", m[1]).Run() }()
	list := `ls -d "${XDG_CACHE_HOME:-$HOME/.cache}"/dsh-lane-speech-* 2>/dev/null | sort`
	r, err = w.wsl(sabBudgetEnv+"export GOMAXPROCS=16 DSH_BROWSER="+pnfChrome+"\nbefore=$("+list+")\n"+spdDictation+"\ncode=$?\n"+
		`echo "`+spdLeft+`$(comm -13 <(echo "$before") <(`+list+`) | xargs)"`+"\nexit $code", m[1]+"/r", "-p=16", m[2])
	s.must(err)
	s.runs = append(s.runs, r)
}

func (s *spdState) dictatedBoth() {
	for _, r := range s.runs {
		s.must(osgPasses(r, 1, "TestLaneDictationIntoTheComposer"))
		s.need(!strings.Contains(r.out, "sandbox/exec-failed"), "%s prints sandbox/exec-failed:\n%s", r.line, r.out)
	}
}

func (s *spdState) nothingLeft() {
	s.need(slices.Contains(ptsLines(s.runs[1]), spdLeft), "the WSL run left a directory:\n%s", s.runs[1].out)
}

func (s *spdState) evidenceSteps(step func(string, func())) {
	for _, line := range []string{
		"GOWORK=off go -C src/harness test -count=1 -run 'Census|Sender' ./internal/archtest",
		"GOWORK=off go -C tools/harness-gate test -count=1 -run 'Coverage|Debt|Changed' .",
		"GOWORK=off go -C src/harness test '-tags=' -race -v -count=3 -timeout 30m -run '^(TestReleaseWebServesTheCatalogue|TestRemoveHomeWaitsForAHeldDatabase)$' ./internal/boot/builtin",
		"GOWORK=off go -C src/harness test -count=1 -run '^TestEveryReasonHasAStatus$' ./internal/cli/output",
		"GOWORK=off go -C src/harness test -count=1 ./internal/ui/msg/ ./internal/ui/settings/",
		"DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestS17InputsValueShapes$' .",
		"GOWORK=off go -C src/harness test '-tags=' -count=1 ./internal/boot/catalog/ ./tools/catalog/",
		"GOWORK=off go -C src/harness test '-tags=' -v -count=3 -timeout 30m -run '^TestServerThatStopsReadingCannotHoldTheClient$' ./internal/connect/lsp/stdio",
	} {
		where := "E"
		if strings.Contains(line, "Census") {
			where = "the PR head"
		}
		step(`"`+line+`" runs on `+where, s.commandIn(&s.dir, line))
	}
	step("it exits 0", s.zero)

	step("a clean checkout of the stage's PR head, and its squash commit on main", s.at(spdHead))
	step(`at both commits the supply of "internal/x/speech/remote" holds "permit:speech-audio"`,
		s.supplies("internal/x/speech/remote", func(v string) bool { return strings.Contains(v, "permit:speech-audio") }))
	step(`at both commits the supply of "internal/x/speech/core" starts with "never dials:" and names "x/speech/remote" and "permit:speech-audio"`,
		s.supplies("internal/x/speech/core", func(v string) bool {
			return strings.HasPrefix(v, "never dials:") && strings.Contains(v, "x/speech/remote") && strings.Contains(v, "permit:speech-audio")
		}))

	step("PR #913, its reviews and its completion head", s.reviewed)
	step("the P-202 review id is computed for the passing review's commit and for the completion head", s.headIDs)
	step("the P-202 review id is computed for the passing review's commit and for the merge commit GitHub gives for the PR", s.squashIDs)
	step("one COMMENT review by an independent reviewer agent passes items (1) to (6), each with a path and line or a test name at its commit", s.reviewSound)
	step("no later review holds a fail line", s.noLaterFail)
	step("both ids are equal and not empty", s.idsEqual)
	step(`the PR's "Security review (P-202)" block names the files, the six items and Forge's review crew, and asks for no human sign-off`, s.reviewBlock)
	step(`the one "Security review after the merge (P-202)" block of PR #913, in the evidence comment its pointer line names, gives that merge commit, both ids and "covered by review" with that review's id`, s.afterMerge)

	step("E and its two qualifying lane records", s.qualifying)
	step("no entry of coverage.go at E names internal/ui/modelpicker", s.noEntry)
	step("the diff of coverage.go up to E deletes that one entry line and adds none, or is empty", s.oneEntryGone)
	step(`neither record holds a "remove its CoverageDebt entry" line`, s.noRemoveLine)

	step("E checked out on the Windows lane host, and PR #913's description", func() { s.onWindows(); s.at(spdE)(); s.described() })
	step("it exits 0 with three passes of each test", func() {
		s.must(osgPasses(s.runs[0], 3, "TestReleaseWebServesTheCatalogue", "TestRemoveHomeWaitsForAHeldDatabase"))
	})
	step(`the "Other failures seen (P-194)" block quotes the second test failing with "temphome: removing" without its removeHome call`, s.heldHomeQuoted)
	step("at E the catalogue test calls removeHome between temphome.New and launcher.Spawn", s.homeRemovedFirst)
	step("the diff of release_catalogue_test.go up to E removes no line", func() { s.deletesNothing(spdCatalogue) })

	step("E, and R223 found on origin/main as P-223 (3) finds it", s.repairedBy(
		`"settings.field.x.hooks.config.trusted.help"`, "src/harness/internal/ui/msg/msg.go", `"hooks/trust-refused"`, spdStatus))
	step("both exit 0 and R223 is an ancestor of E", func() { s.zero(); s.holdsRepair() })
	step(`status.go at E holds the "hooks/trust-refused" row once, and E is not d25d7c52`, s.refusedRowOnce)

	step("E, and R230 found on origin/main as P-230 (3) finds it", s.repairedBy(
		`layerT := need(t, "DSH_SCENARIO_PREFLIGHT_LAYER"`, "src/harness/internal/testkit/scenarios/xhooks_hook_scripts_scenario_test.go",
		"ended := make(chan error, 1)", "src/harness/internal/connect/lsp/stdio/stdio_test.go"))
	step("all three exit 0 with one pass of the shapes test and three of the last, and R230 is an ancestor of E", func() {
		s.zero()
		s.must(osgPasses(s.runs[0], 1, "TestS17InputsValueShapes"))
		s.must(osgPasses(s.runs[2], 3, "TestServerThatStopsReadingCannotHoldTheClient"))
		s.holdsRepair()
	})
	step("the numstat up to E shows no deleted line in the four generated files", func() {
		s.deletesNothing("docs/reference/configuration.md", "docs/reference/services.md", "src/harness/internal/boot/catalog/testdata/catalog.golden", spdOptional)
	})
	step("optional.yml at E holds each of the four x.speech and x.voice-input entries exactly once", s.optionalOnce)
	step("preflight_reread_test.go at E is blob 276fc8cbd44a83ff668cc6fc774938842ebef0cf, and E is none of 06b4aa3f, 5521e8e0 and 91584a77", s.blobAtE)

	step(`E, which PR #913's "Lanes and records" block names, and the "Audit run (P-237)" block`, s.auditBlock)
	step("the recorded audit is read against E's audit test, its feature file and voice.js", s.readBlobs)
	step("the block runs P-237 (2)'s audit command on a clean checkout of E with those three file ids", func() { s.must(spdAuditStart(s.audit, s.blobs)) })
	step(`its output passes both scenarios without a skip, a failure, a panic or "voice.js is embedded", and ends "exit: 0"`, func() { s.must(spdAuditPassed(s.audit)) })
	step(`the audit test at E holds "voiceinput.Island()" and the diff of harness-DSH-M3 up to E deletes no line`, s.auditHoldsIsland)

	step("clean checkouts of E on the Windows lane host and, on ext4, in the lane's WSL distribution", func() { s.onWindows(); s.at(spdE)() })
	step("P-237 (2)'s dictation command runs once on each host", s.dictateBoth)
	step(`each run exits 0 with one "--- PASS: TestLaneDictationIntoTheComposer" line, no skip and no "sandbox/exec-failed"`, s.dictatedBoth)
	step(`the run left no "dsh-lane-speech-" directory in the WSL user cache`, s.nothingLeft)

	s.recordSteps(step)
}
