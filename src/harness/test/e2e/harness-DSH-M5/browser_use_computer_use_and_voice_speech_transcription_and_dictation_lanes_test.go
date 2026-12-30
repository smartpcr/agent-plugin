//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The scenarios that hold #913's lane records, its standing launches and its
// pointers to git (P-237, P-241, P-275). P-241's rules for a launch that never
// started, was refused or lost its log are not needed: the judges here refuse a
// launch that is anything but a whole run.

const (
	spdFirstE  = "6e014af82367a23629d322f17613211c4ad555e9"
	spdFlakeE  = "2e5d37d2ba7a71ce1958b86287920ae24b414636"
	spdHoldE   = "38869fa0c3cb8f1fa0b9200b77e4aee616117516"
	spdR254    = "f3e13d505911c45f4b5e59fdfd664136eca336a8"
	spdR261    = "f2c159e612e34ab9e4a2fcf786c05f5df78fb03d"
	spdR268    = "b5da924af4829336eec2efb0ec40c3db55163862"
	spdBad     = "b8c4ec9d111ec0fb26c713c8ca15f4d016e31f4d"
	spdP241    = "345419232fe59c1a0973b8114cec61e2382047e0"
	spdPlanDoc = "docs/stories/harness-DSH-M5/implementation-plan.md"
	spdMoved   = "8211723112"
	spdMinutes = "20060102T1504Z"
	spdHash    = "`([0-9a-f]{40})`"
)

var (
	spdEs = []string{spdFirstE, spdFlakeE, "db807f252e98bde97d1173c82a34eb4991a2e176", "2db348dfba648d923f0f1953d5ffd4e63a76dfac", spdHoldE, spdE}

	// P-261 (5)'s table.
	spdFlakeFiles = map[string]string{
		spdRecords + "win-2e5d37d-20261228T1438Z.txt":         "d695e71bd7d0f36b1d698c92745e01f3d8ad422148a0db9a812e6186e6ef8149",
		spdRecords + "alone-win-2e5d37d-20261228T1438Z.txt":   "ce2cfe512b95101a47776d1cb6bf097aa975e6f515a6c143bf1bef6b41eb2555",
		spdRecords + "lanerun-win-2e5d37d-20261228T1438Z.txt": "66af7c2a187bd81841a6d8afd577fa67bc458ffb1edcc047c046d62bc009eaf9",
	}

	// P-275's table, and (8)'s: characters and SHA-256.
	spdRedactions = []spdRedaction{
		{"alone-win-8882eef-20261224T1031Z.txt", 3, "cec68aa14a39c1b71a96f3a818b4fe6961c251f2983b0b9109ce5aebf862fb56", "c051dfe27783bb5327553b2d513a49b2197deb7e2ad040457e0a924cba02bae2", "", ""},
		{"interrupted/win-14a219e-20261224T0057Z.txt", 1, "67f7d2c77b149479bd2ed84dd1871e15b5607a862b8b240703738442d823018d", "db65e25eff0e2942fdb9c4274d08863538b969a5ec0955d6a3b0c7ea69b11fbc", "", ""},
		{"win-8882eef-20261224T1031Z.txt", 1, "a52d08a6e460a30f23dd71482752d7932830d8e2118be826a2d7288593f0b5f5", "d1d8445a83a8700183226285c6c310f52cf2ea98742251710f624bb602de2f6f",
			"09e087ccb3912fb5b247b0b23c51783a63ba15e34305ae93d83b2c2b0730ad7a", "9d84746c820f842f8c0a02c7c4a039e2931e5d54e68c892fb952f4d84482cca7"},
	}
	spdFrozen = map[string]string{
		"8079666205": "62730 80c98e49be27202d279d78152f5029934a838da748cceb7fde725696a98fba11",
		"8190848757": "64954 b60616f1c4db333027a0d6539396e2b993948b9ec831e12e950028105d24eb7a",
		spdMoved:     "18510 0fa433f6b517f520b73cadfeaa2c3443fbc4a27c4cb5b01fe7f4659b35d9f3b8",
	}

	spdToken = regexp.MustCompile(`\?token=([^\s"&<>]+)`)
	// spdLive does not match the marker of a redacted token.
	spdLive = regexp.MustCompile(`([?&]token=)[^\s"&<>\[]+`)
	spdSeal = regexp.MustCompile(`(?:^|\n)sha256: ([0-9a-f]{64})\n?$`)

	spdConflict = regexp.MustCompile("(?s)M: " + spdHash + ".*?W: " + spdHash + ".*?Forge's merge: " + spdHash + ".*?commit that put lines back: `([0-9a-f]{40}|none)`")
	spdStepE    = regexp.MustCompile("(?m)^\\d+\\. \\*\\*(?:Ended by ([^;\\n]+); evidence commit|Final evidence commit)[^`\\n]*: " + spdHash)
	spdRepair   = regexp.MustCompile(`(?m)^(\d+)\. \*\*(?:Source repair |Script budget repair \(P-237 \(3\)\), [\d-]+:\*\* )` + spdHash)
	spdEntry    = regexp.MustCompile("(?m)^\\d+\\. (?:Windows|WSL)[^\\n]*, stamp `\\d{8}T\\d{4}Z`[^\\n]*\\n(?:[ \\t]+[^\\n]*\\n)*")
	spdEntryID  = regexp.MustCompile("(?m)^(\\d+)\\. (Windows|WSL)[^\\n]*?, stamp `(\\d{8}T\\d{4}Z)`")
	// A heading names the lane and the evidence commit; the first two launches were
	// written when 6e014af8 was the only one, and name none.
	spdHeading = regexp.MustCompile("^\\d+\\. (Windows|WSL)(?: on (?:the ended )?" + spdHash + ")?, ")
	spdFiled   = regexp.MustCompile("(?i)(?:`run log filed in [0-9a-f]{40}`|run logs?, to be filed as `)[^\\n]*")
	spdLogName = regexp.MustCompile(`lanerun-((?:win|wsl)-[0-9a-f]{7})-(\d{8}T\d{4}Z)(-inner)?\.txt`)
	// What P-241 (2) writes on a launch that is no whole run.
	spdSpecial = regexp.MustCompile(`no (?:stand|build) line:|outer log (?:lost|not)|no launcher started|no further try|either way|plan gap \(P-(?:241|44)|declared at 60 s|queue not read|first look without|no log file`)
)

type spdLanes struct {
	section   string              // *Lanes and records*
	added     map[string][]string // each own lane file, and the commits that added it
	commits   []spdCommit         // the stage's own, up to the head
	firstRun  time.Time           // the start of E's first record
	launches  []spdLaunch
	logs      map[string]string // each launcher log filed after P-241, by its file name
	old, want [3]string         // P-275's files at the parent, and redacted
}

type spdCommit struct {
	id    string
	at    time.Time
	files []string // added under the runs directory
}

// raw keeps a file's own line ends, which its hash and its seal cover.
func (s *spdState) raw(commit, file string) string {
	out, err := s.git.out("show", commit+":"+file)
	s.must(err)
	return out
}

func (s *spdState) stageCommits(from string) (out []spdCommit) {
	for _, e := range strings.Split(s.gitOut("log", "--first-parent", "--no-merges", "--format=@%H %ct", from+".."+spdHead), "@")[1:] {
		id, at, _ := strings.Cut(strings.TrimSpace(e), " ")
		sec, err := strconv.ParseInt(at, 10, 64)
		s.must(err)
		files := s.gitOut("show", "--no-renames", "--diff-filter=A", "--name-only", "--format=", id, "--", spdRecords)
		out = append(out, spdCommit{id, time.Unix(sec, 0), strings.Fields(files)})
	}
	return out
}

func (s *spdState) laneFacts() {
	s.repo()
	s.described()
	s.section = pcgSection(s.desc, "Lanes and records")
	s.need(strings.Contains(s.section, "**Final evidence commit E, in force (P-268 (5)): `"+spdE+"`"), "the *Lanes and records* block does not name E")
}

func (s *spdState) laneHistory() {
	base := s.base(spdHead)
	s.commits, s.added = s.stageCommits(base), map[string][]string{}
	for _, f := range strings.Fields(s.gitOut("diff", "--no-renames", "--name-only", "--diff-filter=A", base, spdHead, "--", spdRecords)) {
		s.added[f] = nil
	}
	for _, c := range s.commits {
		for _, f := range c.files {
			if _, own := s.added[f]; own {
				s.added[f] = append(s.added[f], c.id)
			}
		}
	}
	for f, by := range s.added {
		s.need(len(by) == 1, "%s was added by the commits %q", f, by)
	}
	for _, r := range s.records() {
		at, err := time.Parse(time.RFC3339, spdLine(r, "started: "))
		s.must(err)
		if s.firstRun.IsZero() || at.Before(s.firstRun) {
			s.firstRun = at
		}
	}
	fmt.Printf("    | %d own lane files, %d own commits\n", len(s.added), len(s.commits))
}

// spdLine is the rest of text's first line that starts with key.
func spdLine(text, key string) string {
	_, rest, _ := strings.Cut("\n"+text, "\n"+key)
	line, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(line)
}

// ---- Every lane record (P-237) ------------------------------------------------

func (s *spdState) heldByE() {
	for _, c := range []string{spdFirstE, spdFlakeE, "c6b506fdd50a46def4b40f59c2b20100c0cdfd2f", "1d2c98a5c0c0c4a1475e9f23e6d63dad846afb46",
		spdR254, spdR261, spdR268, "617aa399b9800409ed90ef123d9bbbb405e7a7ac", "2b0c8a45017cccc7f4942eaf9dc46b8552b41689"} {
		s.need(s.ancestor(c, spdE), "%s is no ancestor of E", c)
	}
	// The commands of P-254 (1), P-261 (2) and P-268 (1).
	for branch, want := range map[string]string{"oar-stub-spawn-and-ralph-guide-repair-on-main": spdR254,
		"concurrent-ssh-child-coverage-repair-on-main": spdR261, "architecture-surface-reader-time-repair-on-main": spdR268} {
		raw, err := s.s.gh("pr", "list", "--repo", mcrSlug, "--state", "merged", "--json", "mergeCommit",
			"--head", "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-"+branch)
		s.must(err)
		var prs []struct{ MergeCommit struct{ OID string } }
		s.must(spdJSON(raw, &prs))
		s.need(len(prs) == 1 && prs[0].MergeCommit.OID == want, "the merge of %s is %+v, want %s", branch, prs, want)
	}
}

func (s *spdState) onlyRunsAfterE() {
	n := 0
	for _, c := range s.stageCommits(spdE) {
		if s.gitLine("log", "-1", "--format=%ae", c.id) == "forge-architect@local" {
			continue // the fix of Forge's review crew
		}
		n++
		for _, f := range strings.Fields(s.gitOut("show", "--no-renames", "--name-only", "--format=", c.id)) {
			s.need(strings.HasPrefix(f, spdRecords), "%s, made after E, changes %s", c.id, f)
		}
	}
	s.need(n > 0, "no agent commit follows E, so none files its records")
}

func (s *spdState) ownRecords() {
	name, qualifying := regexp.MustCompile(`^(?:win|wsl)-([0-9a-f]{7})-\d{8}T\d{4}Z\.txt$`), ""
	for f := range s.added {
		m := name.FindStringSubmatch(path.Base(f))
		if m == nil {
			continue
		}
		commit := spdLine(s.raw(spdHead, f), "commit: ")
		s.need(len(commit) == 40 && strings.HasPrefix(commit, m[1]), "%s is of commit %q", f, commit)
		s.need(!s.ancestor(spdBad, commit) || s.ancestor(spdR254, commit), "%s is of %s, which holds %s without R254", f, commit, spdBad)
		s.need(!slices.Contains([]string{"5521e8e", "91584a7", "50d2e0e"}, m[1]), "%s is no record this stage may own", f)
		s.need(spdListed(s.section, path.Base(f), s.added[f]), "the block does not list %s", f)
		if commit == spdE {
			line := regexp.MustCompile("(?m)^.*`" + regexp.QuoteMeta(path.Base(f)) + "`, attempt \\d of 3,.* The record is `qualifying` \\(P-194 \\(1\\)\\).*$").FindString(s.section)
			s.need(line != "", "the block does not call %s qualifying", f)
			qualifying += path.Base(f)[:3]
		}
	}
	s.need(len(qualifying) == 6 && strings.Contains(qualifying, "win") && strings.Contains(qualifying, "wsl"), "E's qualifying records are of the lanes %q", qualifying)
	s.must(spdProof(s.section))
}

// spdListed is whether the block lists a record: by its file name, or in one
// line that gives its commit, the minute it started and the commit that filed it.
func spdListed(block, name string, by []string) bool {
	if strings.Contains(block, name) {
		return true
	}
	at, err := time.Parse(spdMinutes, name[12:26])
	if err != nil || len(by) != 1 {
		return false
	}
	for _, l := range strings.Split(block, "\n") {
		if strings.Contains(l, " of "+name[4:11]) && strings.Contains(l, "`started "+at.Format("2006-01-02T15:04:")) && strings.Contains(l, by[0]) {
			return true
		}
	}
	return false
}

// spdProof is why block names lane proof other than the two records on E.
func spdProof(block string) error {
	const proof = "Both `qualifying` records on the evidence commit in force are the lane proof"
	rest := strings.NewReplacer("not lane proof", "", "no lane proof", "").Replace(block)
	if n := strings.Count(rest, "lane proof"); n != 1 || !strings.Contains(rest, proof) {
		return fmt.Errorf("the block names lane proof %d times, want once, for E's two records", n)
	}
	return nil
}

func (s *spdState) replacements() {
	reasons := []string{"P-237 (3)", "P-261", "the fifth conflict (P-237 (3a))", "the repair of step 20 (P-237 (3))", "P-268", ""}
	var got, want []string
	for _, m := range spdStepE.FindAllStringSubmatch(s.section, -1) {
		got = append(got, m[1]+": "+m[2])
	}
	for i, e := range spdEs {
		want = append(want, reasons[i]+": "+e)
		s.need(i == 0 || s.ancestor(spdEs[i-1], e), "%s does not hold the E before it", e)
	}
	s.need(slices.Equal(got, want), "the block replaces\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
}

func (s *spdState) repairs() {
	var got []string
	for _, m := range spdRepair.FindAllStringSubmatchIndex(s.section, -1) {
		n, err := strconv.Atoi(s.section[m[2]:m[3]])
		s.must(err)
		item, _, _ := strings.Cut(s.section[m[1]:], fmt.Sprintf("\n%d. ", n+1))
		c := s.section[m[4]:m[5]]
		got = append(got, c)
		s.need(s.ancestor(c, spdE), "E does not hold the repair %s", c)
		s.need(strings.Contains(item, "- *Failure:* ") && strings.Contains(item, "- *Cause:* "), "the repair %s lacks its failure or its cause", c)
	}
	want := []string{"b4d30f8151b7806c7d74ccaf295cd3f684dd70cf", "98c00826cafee9e02d3a884410b672e1691c5d6c", spdHoldE}
	s.need(slices.Equal(got, want), "the block's source repairs are %q, want %q", got, want)
}

func (s *spdState) conflicts() {
	want := []string{
		"b5cc43a2db97ec4dff15dd5fbb85a63516c4b68b 617aa399b9800409ed90ef123d9bbbb405e7a7ac a46d25eaba6160582c5e1c5ecb6dcd7b4179a1d1 2b0c8a45017cccc7f4942eaf9dc46b8552b41689",
		"a6f9bc4e8f1b4208e7b5a4492f734686b1c9d32c cb2698f1bc3d63c08b363ec40f09ef53dad10c5c d74085834bfbe8bc09c92305c3a61ec6975ada58 bee88a9b31d6c91bbf7489db0c5c6fe56485c8bc",
		"1b0596b331d47da0ccf61d5c44fa11ca52a4dbab 1c8b6987f42da6445462ae49ac07b42d5b65670e 953fc9c32091c48ca7a9d2d403f26370aa9dc414 none",
	}
	var got []string
	end := regexp.MustCompile("(?m)^(?:#### |`P-234 \\(3\\)`|Tries on )")
	for i, at := range spdConflict.FindAllStringIndex(s.section, -1) {
		ids := spdConflict.FindStringSubmatch(s.section[at[0]:])[1:]
		got = append(got, strings.Join(ids, " "))
		for _, c := range ids {
			s.need(c == "none" || s.ancestor(c, spdE), "E does not hold %s", c)
		}
		parents := strings.Fields(s.gitLine("show", "-s", "--format=%P", ids[2]))
		s.need(len(parents) == 2 && parents[0] == ids[1], "%s is no merge into %s: its parents are %q", ids[2], ids[1], parents)
		text := s.section[at[0]:]
		if e := end.FindStringIndex(text); e != nil {
			text = text[:e[0]]
		}
		code, out, err := s.git.run("merge-tree", "--write-tree", "--name-only", ids[0], ids[1]+"^")
		if code != 1 {
			s.tb.Fatalf("git merge-tree on conflict %d exits %d, want 1: %v", i+1, code, err)
		}
		files := strings.Fields(s.gitOut("show", "--name-only", "--format=", ids[1]))
		s.must(spdMerged(out, files))
		for _, f := range files {
			// Once in the quoted command, and once where the block says what was done.
			s.need(strings.Count(text, path.Base(f)) >= 2, "conflict %d does not say what was done in %s", i+1, f)
		}
		fmt.Printf("    | conflict of %s: %d files\n", ids[1], len(files))
	}
	s.need(slices.Equal(got, want), "the block's conflicts are %q, want %q", got, want)
}

// spdMerged is why git merge-tree's output does not list files as in conflict:
// its first line is the tree, and a blank line ends the names.
func spdMerged(out string, files []string) error {
	names, _, _ := strings.Cut(strings.ReplaceAll(out, "\r\n", "\n"), "\n\n")
	listed := strings.Split(strings.TrimSpace(names), "\n")[1:]
	for _, f := range files {
		if !slices.Contains(listed, f) {
			return fmt.Errorf("git merge-tree lists %q, without %s", listed, f)
		}
	}
	if len(files) == 0 {
		return errors.New("the commit changed no file")
	}
	return nil
}

func (s *spdState) flakeRule() {
	var by []string
	for f, sum := range spdFlakeFiles {
		s.need(cccSum(s.raw(spdHead, f)) == sum, "%s has another SHA-256 than P-261 gives", f)
		by = append(by, s.added[f]...)
	}
	if by = slices.Compact(slices.Sorted(slices.Values(by))); len(by) != 1 {
		s.tb.Fatalf("the three files of 2e5d37d2 were added by %q", by)
	}
	s.need(s.addsOnly(by[0]) == len(spdFlakeFiles), "%s does not add just the three files of 2e5d37d2", by[0])
	at, err := time.Parse(time.RFC3339, s.gitLine("show", "-s", "--format=%cI", by[0]))
	s.must(err)
	s.need(at.Before(s.firstRun), "%s was made at %s, after E's first record started", by[0], at)
	first, rest, _ := strings.Cut(s.raw(spdHead, spdRecords+"alone-win-2e5d37d-20261228T1438Z.txt"), "\nexit: ")
	s.need(strings.Contains(first, "--- FAIL: TestThreeConcurrentStreams") && strings.Contains(first, "coverage meta-data emit failed") && strings.HasPrefix(rest, "1\n"),
		"section 1 of the alone-run file does not show the failure and exit 1")
	s.says("`failed, 1 of 3 attempts of 2e5d37d2, accepts nothing (P-261)`", "`not set aside: failed alone (P-194 (6))`", "No other launch was made on `2e5d37d2`, on either lane.")
	s.need(len(s.launchesOn(spdFlakeE)) == 1, "2e5d37d2 has the launches %q", s.launchesOn(spdFlakeE))
}

// addsOnly is how many files a commit adds, all of them lane files; -1 when it
// does anything else.
func (s *spdState) addsOnly(commit string) int {
	lines := strings.Split(s.gitLine("show", "--no-renames", "--name-status", "--format=", commit), "\n")
	for _, l := range lines {
		if !strings.HasPrefix(l, "A\t"+spdRecords) {
			return -1
		}
	}
	return len(lines)
}

func (s *spdState) says(texts ...string) {
	for _, t := range texts {
		s.need(strings.Contains(s.section, t), "the *Lanes and records* block does not say %q", t)
	}
}

// launchesOn is the own launcher logs of one E, without the inner WSL ones.
func (s *spdState) launchesOn(e string) (out []string) {
	for f := range s.added {
		if strings.HasPrefix(path.Base(f), "lanerun-") && strings.Contains(f, "-"+e[:7]+"-") && !strings.HasSuffix(f, "-inner.txt") {
			out = append(out, f)
		}
	}
	return out
}

func (s *spdState) holdRule() {
	var files []string
	sealed := 0
	for f, by := range s.added {
		if !strings.Contains(f, "-"+spdHoldE[:7]+"-") {
			continue
		}
		files = append(files, f)
		if spdSealed(s.raw(spdHead, f)) != "" {
			sealed++
		}
		s.need(path.Dir(f)+"/" == spdRecords+"interrupted/", "%s is not in the interrupted folder", f)
		s.need(len(by) == 1 && s.ancestor(by[0], spdE) && s.addsOnly(by[0]) > 0, "%s was added by %q", f, by)
	}
	// P-62 (B6): the interrupted folder is right because one of the two has no seal.
	s.need(len(files) == 2 && sealed == 1 && len(s.launchesOn(spdHoldE)) == 1, "38869fa0 has the files %q, %d sealed", files, sealed)
	s.says("`interrupted, 1 of 3 attempts of 38869fa0, accepts nothing (P-268)`", "No other launch was made on that commit.")
}

func (s *spdState) checksOnE() {
	_, step, _ := strings.Cut(s.section, "**Final evidence commit E, in force")
	step, _, _ = strings.Cut(step, "\n`P-234 (3)`")
	s.must(spdChecks(step, s.firstRun))
}

// spdChecks is why step does not give P-237 (2)'s checks on E, passed before first.
func spdChecks(step string, first time.Time) error {
	for _, want := range []string{"each exits 0.", "(r1): `TestSpawns`", "`TestNoSpawnOutsideSubprocess`", "(r3): `TestCatalogueAndBody`", "`internal/boot/catalog ", "`tools/catalog ",
		"`internal/cli/output ", "`internal/ui/msg ", "`internal/ui/settings ", "`TestServerThatStopsReadingCannotHoldTheClient`", "three `--- PASS:` lines", "`2 scenarios (2 passed)`",
		"Windows `--- PASS: TestLaneDictationIntoTheComposer", "WSL, clean ext4 checkout, `--- PASS: TestLaneDictationIntoTheComposer", "`TestPreflightReadsASlowVersionAgain`"} {
		if !strings.Contains(step, want) {
			return fmt.Errorf("the step of E does not give %q", want)
		}
	}
	_, log, _ := strings.Cut(step, "```text\n")
	log, _, closed := strings.Cut(log, "```")
	log = regexp.MustCompile(`(?m)^ +`).ReplaceAllString(log, "")
	if !closed || !strings.Contains(spdLine(log, "run: "), "'^TestS17InputsValueShapes$'") || !strings.Contains(log, "\n--- PASS: TestS17InputsValueShapes") {
		return errors.New("the step of E holds no shapes log that passed")
	}
	commit, tree, exit := spdLine(log, "commit: "), spdLine(log, "tree: "), spdLine(log, "exit: ")
	ended, err := time.Parse(time.RFC3339, spdLine(log, "ended: "))
	if err != nil || commit != spdE || tree != "clean" || exit != "0" || !ended.Before(first) {
		return fmt.Errorf("the shapes log gives commit %s, tree %s, exit %s, ended %s; want E, clean, 0 and before %s", commit, tree, exit, ended, first)
	}
	return nil
}

func (s *spdState) countsAndGaps() {
	s.says("Counts from zero: Windows 0 of 3 attempts and 0 of 3 full stands, WSL 0 of 3 and 0 of 3.",
		"**Ended by P-237 (1), two refusals, no attempt used: `5521e8e04f5d926f37b3780aff822ec39d1f82a5`", "**Ended by P-237 (1), no try made: `91584a7759c7be2eeafa286da85bc69106a6ecf8`")
	for _, h := range []string{"### Settled plan gap (iteration 46): settled by P-237", "### Settled plan gap (2026-12-28): settled by P-261"} {
		s.need(strings.Contains("\n"+s.desc, "\n"+h), "the description has no heading %q", h)
	}
}

// ---- The standing launches (P-241) ----------------------------------------------

type spdLaunch struct {
	key, stamp, seal     string // E's seven digits and the lane; the launch stamp; the log's seal
	head, build, command string // the heading; the launcher's commit; what the launcher ran
	file                 string // the name its launcher log is filed under
	started, ended       time.Time
}

// spdLaunchOf reads one entry of *Standing launches (P-241)*; the error says why
// it is no whole run, attempt 1 of its lane on its E.
func spdLaunchOf(entry string) (l spdLaunch, err error) {
	bad := func(f string, a ...any) { err = errors.Join(err, fmt.Errorf(f, a...)) }
	one := func(re string) string {
		m := regexp.MustCompile(re).FindAllStringSubmatch(entry, -1)
		if len(m) != 1 {
			bad("%d matches of %s, want 1", len(m), re)
			return ""
		}
		return m[0][1]
	}
	at := func(re string) time.Time {
		t, terr := time.Parse(time.RFC3339, one(re))
		if terr != nil {
			bad("%w", terr)
		}
		return t
	}
	call, command, _ := strings.Cut(one("`invocation: ([^`\\n]+)`"), " -- ")
	l.command = command
	if strings.Count(call, " --stand ") != 1 || !strings.Contains(call+" ", " --stand 1440m ") || strings.Contains(call, "--wait") {
		bad("it is started by %q", call)
	}
	if m := regexp.MustCompile(` --ticket ([0-9a-f]{7}-(?:win|wsl)) `).FindStringSubmatch(call); m != nil {
		l.key = m[1]
	}
	l.started, l.ended = at("`started (\\S+Z)`"), at("`ended (\\S+Z) \\(seal\\)`")
	if m := spdEntryID.FindStringSubmatch(entry); m != nil {
		l.stamp = m[3]
	}
	if l.key == "" || !l.ended.After(l.started) || l.started.Format(spdMinutes) != l.stamp {
		bad("its ticket is %q, its stamp %s, its times %s and %s", l.key, l.stamp, l.started, l.ended)
	}
	if m := regexp.MustCompile("lanerun: (?:exit 1`|killed at hold deadline 6h40m0s`[^;\\n]*); `sha256: ([0-9a-f]{64})`, seal valid").FindStringSubmatch(entry); m != nil {
		l.seal = m[1]
	} else {
		bad("it does not give its log's outcome and valid seal")
	}
	l.head, _, _ = strings.Cut(entry, "\n")
	if !regexp.MustCompile(`\*\*A run.*(?:attempt 1 of 3|1 of 3 attempts)`).MatchString(l.head) {
		bad("it is not called a run and attempt 1 of 3")
	}
	err = errors.Join(err, l.agrees(call, spdFiled.FindString(entry)))
	if m := spdSpecial.FindString(entry); m != "" {
		bad("it has the mark %q", m)
	}
	return l, err
}

// agrees is why the launch is not one lane on one evidence commit all through:
// its heading is held to the ticket, the log path and the checkout of its
// invocation, call, and to the names its logs are filed under. It sets l.file.
func (l *spdLaunch) agrees(call, filed string) (err error) {
	bad := func(f string, a ...any) { err = errors.Join(err, fmt.Errorf(f, a...)) }
	m := spdHeading.FindStringSubmatch(l.head)
	if m == nil {
		return fmt.Errorf("its heading names no lane and commit: %q", l.head)
	}
	lane, runner, script := "win", `\pwsh.exe `, `\tools\harness-gate\lanes\win.ps1`
	if m[1] == "WSL" {
		lane, runner, script = "wsl", `\wsl.exe `, "/lanes/wsl.sh"
	}
	commit := m[2]
	if commit == "" {
		commit = spdFirstE
	}
	sha := commit[:7]
	if !slices.Contains(spdEs, commit) {
		bad("its heading names %s, which was never the evidence commit", commit)
	}
	if l.key != sha+"-"+lane {
		bad("its heading says %s on %s, and its ticket %q", lane, commit, l.key)
	}
	if name := "lanerun-" + lane + "-" + sha + "-" + l.stamp + ".txt"; !strings.HasSuffix(call, `\`+name) {
		bad("its launcher does not log to %s: %q", name, call)
	}
	if !strings.Contains(l.command, runner) || !strings.Contains(l.command, script) {
		bad("its heading says %s, and it runs %q", lane, l.command)
	}
	trees := regexp.MustCompile(`[\\/]s65-([0-9a-f]{7})-(w[a-z]*)`).FindAllStringSubmatch(l.command, -1)
	if len(trees) == 0 {
		bad("it runs in no checkout of its own: %q", l.command)
	}
	for _, t := range trees {
		if t[1] != sha || (t[2] == "wsl") != (lane == "wsl") {
			bad("its heading says %s on %s, and it runs in %s", lane, commit, t[0])
		}
	}
	if b := regexp.MustCompile(`\\s65-launcher-([0-9a-f]{8})-`).FindStringSubmatch(call); b != nil {
		l.build = b[1]
	}
	if b := regexp.MustCompile("from `main` `([0-9a-f]{8})`").FindStringSubmatch(l.head); l.build == "" || b != nil && b[1] != l.build {
		bad("its heading and its invocation name the launchers %q and %q", b, l.build)
	}
	for _, f := range spdLogName.FindAllStringSubmatch(filed, -1) {
		if f[1] != lane+"-"+sha || f[2] < l.stamp || f[2] > l.ended.Format(spdMinutes) {
			bad("its heading says %s on %s, and its log is filed as %s", lane, commit, f[0])
		}
		// A renamed file's last name is the one at the head.
		if f[3] == "" {
			l.file = f[0]
		}
	}
	if l.file == "" {
		bad("it does not say where its log is filed")
	}
	return err
}

// ranAs is why log, the file l names, is not the log of l's own invocation.
func (l spdLaunch) ranAs(log string) error {
	// The log quotes each argument that needs it.
	plain := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, `"`, ""), `\\`, `\`) }
	if got := spdLine(log, "lanerun: command "); got == "" || plain(got) != plain(l.command) {
		return fmt.Errorf("launch %s ran %q, and its filed log %s gives %q", l.key, l.command, l.file, got)
	}
	if got := spdLine(log, "lanerun: build "); !strings.HasPrefix(got, l.build) {
		return fmt.Errorf("launch %s used the launcher %s, and its filed log %s gives %q", l.key, l.build, l.file, got)
	}
	if l.seal == "" || l.seal != spdSealed(log) {
		return fmt.Errorf("launch %s quotes another seal than its filed log %s has", l.key, l.file)
	}
	return nil
}

// spdSameHead says whether a shortened entry's heading is that of the full one,
// up to the end of its verdict.
func spdSameHead(short, full string) bool {
	head, _, ok := strings.Cut(full, ".**")
	return ok && strings.HasPrefix(short, head+".**")
}

// spdStood is why a launcher log is not that of a whole run after a standing start.
func spdStood(log string) error {
	lines := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n")
	at := slices.Index(lines, `lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`)
	body := strings.TrimRight(spdSeal.ReplaceAllString(log, ""), "\r\n")
	last := body[strings.LastIndex(body, "\n")+1:]
	switch {
	case spdSealed(log) == "":
		return errors.New("its seal is missing or wrong")
	case at < 1 || !regexp.MustCompile(`^lanerun: build [0-9a-f]{40}$`).MatchString(lines[0]) || lines[at+1] != "lanerun: stand 24h0m0s":
		return errors.New("its build, lock and stand lines are not as P-241 (2) asks")
	case !strings.Contains(log, "\nlanerun: acquired after "):
		return errors.New("it never took the lock")
	case last != "lanerun: exit 1" && last != "lanerun: killed at hold deadline 6h40m0s":
		return fmt.Errorf("it ends %q", last)
	}
	if m := regexp.MustCompile(`(?m)^lanerun: (?:lock error|set-up error|tree not emptied|stood |stand interrupted).*$`).FindString(log); m != "" {
		return fmt.Errorf("it holds %q", m)
	}
	return nil
}

// spdSealed is the seal of raw: the digits of its last line when they are the
// SHA-256 of every byte before that line, else empty.
func spdSealed(raw string) string {
	m := spdSeal.FindStringSubmatchIndex(raw)
	if m == nil || cccSum(raw[:m[2]-len("sha256: ")]) != raw[m[2]:m[3]] {
		return ""
	}
	return raw[m[2]:m[3]]
}

func (s *spdState) launchFacts() {
	s.laneFacts()
	s.laneHistory()
	const decision = "**P-241"
	s.need(s.ancestor(spdP241, "origin/main") && strings.Contains(s.raw(spdP241, spdPlanDoc), decision) && !strings.Contains(s.raw(spdP241+"^", spdPlanDoc), decision),
		"%s is not the commit of main that adds P-241", spdP241)
}

// bound is P-241's own minute, m0.
func (s *spdState) bound() string {
	at, err := time.Parse(time.RFC3339, s.gitLine("show", "-s", "--format=%cI", spdP241))
	s.must(err)
	return at.UTC().Format(spdMinutes)
}

// readLaunches takes the full text of each entry: the description keeps a short
// one for those whose text was moved to a comment.
func (s *spdState) readLaunches() {
	full := map[string]string{}
	for _, e := range spdEntry.FindAllString(s.desc, -1) {
		if id := strings.Join(spdEntryID.FindStringSubmatch(e)[1:], " "); strings.Contains(e, "`invocation: ") {
			s.need(full[id] == "", "launch %s is given twice in full", id)
			full[id] = e
		}
	}
	section := pcgSection(s.desc, "Standing launches (P-241)")
	list, at := spdEntryID.FindAllStringSubmatch(section, -1), spdEntryID.FindAllStringIndex(section, -1)
	s.need(len(list) == len(full) && len(list) > 0, "%d launches are listed, and %d given in full", len(list), len(full))
	for i, m := range list {
		id := strings.Join(m[1:], " ")
		l, err := spdLaunchOf(full[id])
		if err != nil || m[1] != fmt.Sprint(i+1) {
			s.tb.Fatalf("launch %s, number %d of the list: %v", id, i+1, err)
		}
		short, _, _ := strings.Cut(section[at[i][0]:], "\n")
		s.need(spdSameHead(short, l.head), "launch %s is listed as %q, and given in full as %q", id, short, l.head)
		fmt.Printf("    | launch %d: %s, %s to %s\n", i+1, l.key, l.started.Format(time.RFC3339), l.ended.Format(time.RFC3339))
		s.launches = append(s.launches, l)
	}
}

func (s *spdState) refusalLogs() {
	want := strings.Fields("lockbusy-0012 lockbusy-0149 lockbusy-0644 lockbusy-0935 lockbusy-1214 lockturn-0415 lockturn-0631 lockturn-0637 lockturn-0639 lockturn-0906 lockturn-1208")
	var got []string
	for f := range s.added {
		if m := regexp.MustCompile(`/(lock[a-z]+)-win-6e014af-20261226T(\d{4})Z\.txt$`).FindStringSubmatch(f); m != nil {
			got = append(got, m[1]+"-"+m[2])
			s.need(s.gitLine("rev-parse", spdHead+":"+f) == s.gitLine("rev-parse", "b56e26f1:"+f), "%s changed since b56e26f1", f)
		}
	}
	slices.Sort(got)
	s.need(slices.Equal(got, want), "the refusal logs of 6e014af are %q, want %q", got, want)
	number := regexp.MustCompile(`\(#\d+\)$`).FindString(s.gitLine("show", "-s", "--format=%s", spdP241))
	sixth := spdLine(pcgSection(s.desc, "Lock refusals (P-64)"), "- `lockbusy-win-6e014af-20261226T1214Z.txt`")
	s.need(number != "" && strings.HasSuffix(sixth, "Settled by P-241 "+number+"."), "the sixth held refusal's entry ends %q", sixth[max(0, len(sixth)-60):])
}

func (s *spdState) stampsOutsideBound() {
	text, bound, n := s.desc, s.bound(), 0
	for f := range s.added {
		text += "\n" + f
	}
	for _, m := range regexp.MustCompile(`6e014af-(\d{8}T\d{4}Z)|6e014af, [^;\n]*; (?:win|wsl) (\d{8}T\d{4}Z)`).FindAllStringSubmatch(text, -1) {
		n++
		at := m[1] + m[2]
		s.need(at <= "20261226T1214Z" || at > bound, "a stamp of 6e014af is %s, between the bound and P-241's %s", at, bound)
	}
	s.need(n > 0, "#%d has no stamp of 6e014af", spdPR)
}

func (s *spdState) launchesRise() {
	last := map[string]string{}
	for _, l := range s.launches {
		s.need(l.stamp > s.bound() && l.stamp > last[l.key], "the launch %s %s comes after %q", l.key, l.stamp, last[l.key])
		last[l.key] = l.stamp
	}
}

func (s *spdState) launcherLogs() {
	bound := s.bound()
	s.logs = map[string]string{}
	for f := range s.added {
		name := path.Base(f)
		m := spdLogName.FindStringSubmatch(name)
		if m == nil || m[0] != name || m[3] != "" || m[2] <= bound {
			continue
		}
		s.need(s.logs[name] == "", "%s is filed twice", name)
		s.logs[name] = s.raw(spdHead, f)
		if err := spdStood(s.logs[name]); err != nil {
			s.tb.Errorf("%s: %v", f, err)
		}
	}
	s.need(len(s.logs) == len(s.launches), "%d launcher logs are filed for %d launches", len(s.logs), len(s.launches))
}

// headingsHold closes what agrees found in each entry with the log it names, so
// that a heading cannot say another lane or commit than the one that ran.
func (s *spdState) headingsHold() {
	for _, l := range s.launches {
		if err := l.ranAs(s.logs[l.file]); err != nil {
			s.tb.Error(err)
			continue
		}
		fmt.Printf("    | %s: heading, ticket, checkout and %s agree\n", l.key, l.file)
	}
}

// oneRunEach closes what spdLaunchOf and spdStood found for each launch: every
// one says attempt 1, so no lane was launched twice on one E.
func (s *spdState) oneRunEach() {
	seen := map[string]bool{}
	for _, l := range s.launches {
		s.need(!seen[l.key], "%s was launched twice, and both say attempt 1", l.key)
		seen[l.key] = true
	}
	s.need(len(seen) > 0, "no launch was read")
}

func (s *spdState) noRefusalAndGates() {
	bound, clean := s.bound(), 0
	for f := range s.added {
		m := regexp.MustCompile(`/lock[a-z]+-.*-(\d{8}T\d{4}Z)\.txt$`).FindStringSubmatch(f)
		s.need(m == nil || m[1] <= bound, "%s is a refusal after P-241", f)
	}
	for _, l := range s.launches {
		sha, lane, _ := strings.Cut(l.key, "-")
		// Only a Forge merge has a gates line; 38869fa and b54c8a7 are iteration commits.
		if len(strings.Fields(s.gitLine("show", "-s", "--format=%P", sha))) != 2 {
			continue
		}
		clean++
		found := regexp.MustCompile(`gates \(P-227\): `+sha+`, a clean Forge merge; [^\n]*; try `+lane+" "+l.stamp+`; ([^\n]*)`).FindAllStringSubmatch(s.desc, -1)
		s.need(len(found) > 0, "%s %s has no gates line", l.key, l.stamp)
		for _, m := range found {
			s.need(strings.HasPrefix(m[1], "record "+lane+"-"+sha+"-"), "the gates line of %s ends %q", l.key, m[1])
		}
	}
	s.need(clean > 0, "no launch ran on a clean merge")
}

func (s *spdState) filing() {
	_, list, _ := strings.Cut(s.section, "`Filing ("+spdE[:7]+")` (P-227")
	list, _, _ = strings.Cut(list, "`lanediag --check`")
	s.need(strings.Contains(list, "folder `"+spdRecords+"` for each"), "the Filing list of E names no folder")
	var got, want []string
	for _, m := range regexp.MustCompile("(?m)^\\s*\\| \\d+ \\| `([^`]+)` \\| `([0-9a-f]{64})` \\| 1 \\|$").FindAllStringSubmatch(list, -1) {
		f := spdRecords + m[1]
		got = append(got, f)
		s.need(len(s.added[f]) == 1 && cccSum(s.raw(spdHead, f)) == m[2], "%s is not at the head with its listed hash and one adding commit", f)
	}
	for f := range s.added {
		if strings.Contains(f, "-"+spdE[:7]+"-") {
			want = append(want, f)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	s.need(len(got) > 0 && slices.Equal(got, want), "the Filing list of E has %q, want %q", got, want)
	for _, c := range s.commits {
		s.need(len(c.files) <= 20, "%s adds %d files", c.id, len(c.files))
	}
}

func (s *spdState) noCommitInALaunch() {
	for _, c := range s.stageCommits(spdFirstE) {
		for _, l := range s.launches {
			s.need(!c.at.After(l.started) || !c.at.Before(l.ended), "%s was made at %s, while %s ran", c.id, c.at.UTC(), l.key)
		}
	}
}

// ---- The pointers and the redacted records (P-275) --------------------------------

type spdRedaction struct {
	file             string
	tokens           int
	before, after    string // SHA-256 of the file
	oldSeal, newSeal string
}

// redacted is old with its tokens replaced and, when it is sealed, a new seal;
// the error says why landed is not that. It never quotes the files.
func (r spdRedaction) redacted(old, landed string) (string, error) {
	out := spdToken.ReplaceAllLiteralString(old, "?token="+spdRedacted)
	if spdSealed(old) != "" {
		i := spdSeal.FindStringSubmatchIndex(out)
		out = out[:i[2]] + cccSum(out[:i[2]-len("sha256: ")]) + out[i[3]:]
	}
	switch n := len(spdToken.FindAllString(old, -1)); {
	case n != r.tokens:
		return out, fmt.Errorf("%s: %d tokens, want %d", r.file, n, r.tokens)
	case out != landed:
		return out, fmt.Errorf("%s: more than the tokens and the seal changed", r.file)
	case cccSum(old) != r.before || cccSum(landed) != r.after:
		return out, fmt.Errorf("%s: a file's hash is not the table's", r.file)
	case spdSealed(old) != r.oldSeal || spdSealed(landed) != r.newSeal:
		return out, fmt.Errorf("%s: the seals are %q and %q", r.file, spdSealed(old), spdSealed(landed))
	}
	return out, nil
}

func (s *spdState) redactAgain() {
	for i, r := range spdRedactions {
		s.old[i] = s.raw(spdHead+"^", spdRecords+r.file)
		s.want[i], _ = r.redacted(s.old[i], "")
	}
}

func (s *spdState) pointersFit() {
	for _, c := range s.pr.comments {
		s.need(c.fits(), "the pointer to comment %s does not fit its first line", c.id)
	}
	s.need(strings.Contains(s.pr.Body, "\nEvidence comment "+spdMoved+": #### Entries 3, 4 and 5 of *Standing launches (P-241)*, moved from the description on 2026-12-30, unchanged\n"),
		"the pointer to comment %s is not the line of P-275 (1)", spdMoved)
}

func (s *spdState) corrected() {
	for _, h := range []string{"#### Entries 3, 4 and 5 of *Standing launches (P-241)*, moved from the description on 2026-12-30, unchanged",
		"#### The record block of `win-2e5d37d-20261228T1438Z.txt` in *Other failures seen (P-194)*, moved on 2026-12-30, unchanged"} {
		s.need(strings.Contains("\n"+s.desc, "\n"+h+"\n"), "the built description has no heading %q", h)
	}
	want := []string{`"The filed log stays byte for byte as evidence."`, "\"Filed byte for byte in `" + spdRecords + "`\"", "\"Files, byte for byte, in `" + spdRecords + "interrupted/`\""}
	for _, r := range spdRedactions {
		want = append(want, "`"+r.file+"`", r.before, r.after, r.oldSeal, r.newSeal)
	}
	block := pcgSection(s.desc, "Corrections after the merge (P-275)")
	for _, w := range want {
		s.need(strings.Contains(block, w), "the corrections do not name %q", w)
	}
}

func (s *spdState) sizes() {
	n := utf8.RuneCountInString(s.pr.Body)
	s.need(n <= 62000, "the description has %d characters", n)
	frozen := 0
	for _, c := range s.pr.comments {
		n := utf8.RuneCountInString(c.Body)
		if want, ok := spdFrozen[c.id]; ok {
			frozen++
			s.need(fmt.Sprintf("%d %s", n, cccSum(c.Body)) == want, "comment %s changed: it has %d characters", c.id, n)
			continue
		}
		s.need(n <= 60000, "comment %s has %d characters", c.id, n)
	}
	s.need(frozen == len(spdFrozen), "%d of the %d frozen comments have a pointer", frozen, len(spdFrozen))
}

func (s *spdState) threeFiles() {
	var want []string
	for _, r := range spdRedactions {
		want = append(want, spdRecords+r.file)
	}
	got := strings.Fields(s.gitOut("diff", "--no-renames", "--name-only", spdHead+"^", spdHead))
	s.need(slices.Equal(got, want), "%s changes %q, want %q", spdHead, got, want)
}

func (s *spdState) redactedOnly() {
	for i, r := range spdRedactions {
		for _, c := range []string{spdHead, "origin/main"} {
			_, err := r.redacted(s.old[i], s.raw(c, spdRecords+r.file))
			s.must(err)
		}
	}
}

func (s *spdState) oneSeal() {
	for i, r := range spdRedactions {
		landed := s.raw(spdHead, spdRecords+r.file)
		s.need(spdSealed(landed) == r.newSeal && landed == s.want[i], "%s has the seal %q", r.file, spdSealed(landed))
		s.need(strings.Contains(landed, "\nsha256: ") == (r.newSeal != ""), "%s has a seal line, or lacks its own", r.file)
	}
}

func (s *spdState) oneByteMore() {
	for i, r := range spdRedactions {
		b := []byte(s.want[i])
		b[len(b)/2] ^= 1
		// The copy's own hash is put in the table, so that only the comparison can find it.
		r.after = cccSum(string(b))
		_, err := r.redacted(s.old[i], string(b))
		s.need(err != nil, "%s: a changed byte passes", r.file)
	}
}

func (s *spdState) noToken() {
	tokens, err := spdTokens()
	s.must(err)
	held, listed := spdNoToken(fmt.Sprintf("the description of #%d", spdPR), s.pr.Body, tokens), []string{}
	for _, of := range []string{"issues/%d/comments", "pulls/%d/reviews", "pulls/%d/comments"} {
		of = fmt.Sprintf(of, spdPR)
		raw, err := s.s.gh("api", "--paginate", "--slurp", "repos/"+mcrSlug+"/"+of+"?per_page=100")
		s.must(err)
		ids, err := spdPostsHold(of, raw, tokens)
		held = errors.Join(held, err)
		fmt.Printf("    | %d of %s searched\n", len(ids), of)
		if strings.HasPrefix(of, "issues/") {
			listed = ids
		}
	}
	s.must(held)
	for _, c := range s.pr.comments {
		s.need(slices.Contains(listed, c.id), "the evidence comment %s is not among the %d comments searched", c.id, len(listed))
	}
}

// spdPostsHold searches the pages gh lists of one kind of post, and names a post
// that holds a token by its id.
func spdPostsHold(of, raw string, tokens []string) (ids []string, err error) {
	var pages [][]struct {
		ID   int64
		Body string
	}
	if err := spdJSON(raw, &pages); err != nil {
		return nil, fmt.Errorf("the list of %s: %w", of, err)
	}
	for _, p := range slices.Concat(pages...) {
		ids = append(ids, fmt.Sprint(p.ID))
		err = errors.Join(err, spdNoToken(fmt.Sprintf("%s: %d", of, p.ID), p.Body, tokens))
	}
	return ids, err
}

// nonePrinted reads what this run has printed up to here; the test reads the
// whole output again once the last scenario has ended.
func (s *spdState) nonePrinted() {
	tokens, err := spdTokens()
	s.must(err)
	printed, err := spdPrinted.sofar()
	s.must(err)
	s.need(spdOwnTitle(printed), "this run's output was not captured: %d bytes", len(printed))
	s.must(spdSilent(printed, tokens))
	fmt.Printf("    | %d tokens and the form of any other looked for in the %d bytes this run has printed\n", len(tokens), len(printed))
}

// spdOwnTitle reports whether printed has the title of nonePrinted's scenario at
// the start of a line. It is the first text of all when the scenario runs alone.
func spdOwnTitle(printed string) bool {
	const title = "Scenario: Every pointer on the PR fits"
	return strings.HasPrefix(printed, title) || strings.Contains(printed, "\n"+title)
}

// spdTokens are the launch tokens the three files held before they were redacted.
var spdTokens = sync.OnceValues(func() (tokens []string, err error) {
	if err := spdFetched(); err != nil {
		return nil, err
	}
	for _, r := range spdRedactions {
		old, err := (alrGit{dir: spd.root}).out("show", spdHead+"^:"+spdRecords+r.file)
		if err != nil {
			return nil, err
		}
		for _, m := range spdToken.FindAllStringSubmatch(old, -1) {
			tokens = append(tokens, m[1])
		}
	}
	if len(tokens) != 5 {
		return nil, fmt.Errorf("%d tokens to look for, want 5", len(tokens))
	}
	return tokens, nil
})

// spdNoToken names a token that text holds by its number, never by its value.
func spdNoToken(what, text string, tokens []string) (err error) {
	for i, t := range tokens {
		if strings.Contains(text, t) {
			err = errors.Join(err, fmt.Errorf("%s holds launch token %d of the redacted files", what, i+1))
		}
	}
	return err
}

// spdSilent refuses a run's output that holds one of tokens, or a token of any
// other host: a failed command's own output shows the hosts it started.
func spdSilent(printed string, tokens []string) error {
	err := spdNoToken("this run's output", printed, tokens)
	if n := len(spdLive.FindAllString(printed, -1)); n > 0 {
		err = errors.Join(err, fmt.Errorf("this run's output shows %d launch tokens that are not redacted", n))
	}
	return err
}

const spdRedacted = "[launch token redacted, P-250 (4) (6)]"

func spdRedact(text string) string { return spdLive.ReplaceAllString(text, "${1}"+spdRedacted) }

// spdQuiet redacts a step's error, which godog prints past spdPrinted.
func spdQuiet(err error) error {
	if err == nil || !spdLive.MatchString(err.Error()) {
		return err
	}
	return errors.New(spdRedact(err.Error()))
}

func (s *spdState) recordSteps(step func(string, func())) {
	step(`PR #913's head and description, and E, which its "Lanes and records" block names`, s.laneFacts)
	step("git reads the commits after E, this stage's own lane files and the lines of history the block quotes", s.laneHistory)
	step("6e014af8, 2e5d37d2, R223, R230, R254, R261, R268 and both commits of the first conflict are ancestors of E", s.heldByE)
	step("no agent commit after E changes a file outside the runs directory", s.onlyRunsAfterE)
	step("no own record is on a commit that holds b8c4ec9d without R254, or on 5521e8e0 or 91584a77, and the block lists each one and names only E's two qualifying records as lane proof", s.ownRecords)
	step("the block replaces 6e014af8, 2e5d37d2, db807f25, 2db348df and 38869fa0 in that order, up to E", s.replacements)
	step("each source repair of rule (a) has its failure and its cause, and is an ancestor of E", s.repairs)
	step("each conflict of rule (c) has its two commits, Forge's merge and what was put back, and git merge-tree lists every file it changed", s.conflicts)
	step("rule (d) holds for 2e5d37d2: its three files have P-261's hashes, one commit added only them before E's first record, and TestThreeConcurrentStreams failed alone", s.flakeRule)
	step("rule (e) holds for 38869fa0: one interrupted run, its files alone in the interrupted folder, added by an ancestor of E", s.holdRule)
	step("the block gives every check of P-237 (2) on E, with the shapes log of a clean E that ended before E's first record", s.checksOnE)
	step("E counts from zero, 5521e8e0 and 91584a77 are ended, and the plan gaps settled by P-237 and P-261 are named", s.countsAndGaps)

	step("PR #913's head and description, and the commit of main that added P-241", s.launchFacts)
	step(`the launches of "Standing launches (P-241)" are read with their launcher logs at the head`, s.readLaunches)
	step(`the eleven refusal logs of 6e014af are unchanged since b56e26f1, and the sixth held refusal's entry ends "Settled by P-241 (#970)."`, s.refusalLogs)
	step("every stamp of 6e014af is 20261226T1214Z or earlier, or later than P-241's own minute", s.stampsOutsideBound)
	step(`each launch has one invocation with "--stand 1440m" and no "--wait", and the stamps of one lane and E rise`, s.launchesRise)
	step("each launcher log has a valid seal, stands 24 hours right after its lock line, took the lock, and ended in its command's exit or at its hold", s.launcherLogs)
	step("the lane and the evidence commit in each launch's heading are those of its ticket, its checkout, its log's name and the command its filed log gives", s.headingsHold)
	step("so each launch is one run, attempt 1 of 3, with its sealed end and its filed log, and nothing is lost, refused or a plan gap", s.oneRunEach)
	step("no refusal log is stamped after the bound, and each run on a clean merge has one gates line with its record", s.noRefusalAndGates)
	step(`E's "Filing" list is exactly E's lane files, each with its hash and one adding commit, and no commit adds more than 20 files`, s.filing)
	step("no commit of the stage was made while a launch was running", s.noCommitInALaunch)

	step("PR #913's description and evidence comments, and commit 2a043670 with its parent", func() { s.repo(); s.described() })
	step("the three files of P-275 are redacted again in memory from the parent's bytes", s.redactAgain)
	step("every pointer fits its comment, and the one for comment 8211723112 is P-275 (1)'s", s.pointersFit)
	step("the built description holds both headings of that comment, and the corrections with the three files, the hashes, the seals and the outdated sentences", s.corrected)
	step("the description has at most 62000 characters, the three frozen comments are P-275 (8)'s, and every other one has at most 60000", s.sizes)
	step("commit 2a043670 changes exactly those three files", s.threeFiles)
	step("3, 1 and 1 tokens are replaced, and each result is byte for byte the file at 2a043670 and on origin/main, with the table's hashes", s.redactedOnly)
	step("only the last file has a seal, valid and new", s.oneSeal)
	step("with one more byte changed the check fails for each file", s.oneByteMore)
	step("no text on #913, the quoted output of this suite included, holds one of the tokens", s.noToken)
	step("nothing this run has printed holds one of the tokens or a launch token of any other host", s.nonePrinted)
}
