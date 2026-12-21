//go:build e2e

package e2e

// Stage 10.2's P-73 scenario, read under P-141 (4): the clauses on S, M and E
// hold as written; the clauses from "every commit of git rev-list
// --first-parent E..HEAD" on are replaced by the lanes-end scenario.

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

var (
	tlaBuild  = regexp.MustCompile("`build-\\d+-\\d+\\.log`.*harness-gate: PASSED all \\d+ gates")
	tlaTest   = regexp.MustCompile("^(\\s*)- `(test(?:-retry)?-\\d+-\\d+\\.log)`$")
	tlaCand   = regexp.MustCompile("(?:\\*\\*)?\\b([A-Z][0-9]?)(?:\\*\\*)?:? `([0-9a-f]{40})`(?:\\*\\*)?(?: \\([^)]*\\))?, kind `([^`]*)`")
	tlaRoot   = regexp.MustCompile("`ok  \\tgithub\\.com/smartpcr/agent-plugin/tools/harness-gate\\t[0-9.]+s`")
	tlaClause = regexp.MustCompile(`[.;:](\s|$)`)
)

const (
	tlaBase   = "base note (P-108)"
	tlaMerger = "forge-merger@local"
)

// tlaRepairKinds are the kinds P-108 (5b) and P-136 give an R.
var tlaRepairKinds = []string{"repair (P-108 (5b))", "repair (P-108 (5b), P-136)"}

type tlaState struct {
	s           *tlpState
	sc, m, s9   string
	g, lanebase string
	base        string // the candidate of kind base note (P-108)
}

// tlaCandidate is a G or R the repairs block names with its kind.
type tlaCandidate struct{ label, hash, kind string }

func tlaCandidates(block string) []tlaCandidate {
	var cs []tlaCandidate
	for _, m := range tlaCand.FindAllStringSubmatch(block, -1) {
		cs = append(cs, tlaCandidate{m[1], m[2], m[3]})
	}
	return cs
}

// tlaSuperseded: a clause of the block affirms c superseded: one naming c
// (its label as a word, or a backticked hash c starts with) and then the word
// "superseded" with no negation, or "supersedes [<label> ]`<c's prefix>" with
// no negation before it.
func tlaSuperseded(block string, c tlaCandidate) bool {
	name := regexp.MustCompile(`(?:\b` + regexp.QuoteMeta(c.label) + `\b|` + "`" + c.hash[:7] + "[0-9a-f]*`)")
	by := regexp.MustCompile(`(?i)\bsupersedes (?:[A-Z][0-9]? )?` + "`" + c.hash[:7])
	for _, l := range tlpLines(block) {
		for _, loc := range by.FindAllStringIndex(l, -1) {
			if !tlpNegated.MatchString(strings.ToLower(strings.NewReplacer("`", "", "**", "").Replace(l[:loc[0]]))) {
				return true
			}
		}
		for _, loc := range name.FindAllStringIndex(l, -1) {
			rest := l[loc[1]:]
			if end := tlaClause.FindStringIndex(rest); end != nil {
				rest = rest[:end[0]]
			}
			if tlpAffirms(tlaWord.ReplaceAllString(rest, " "), "superseded") {
				return true
			}
		}
	}
	return false
}

// tlaWord drops words that hold "superseded" inside them ("unsuperseded").
var tlaWord = regexp.MustCompile(`(?i)[a-z]+superseded|superseded[a-z]+`)

// tlaSelect is P-108 (5c) on the block's candidates: every "kind `" of the
// block is a parsed candidate, hashes and labels are unique, each is on H's
// first-parent chain, their labels oldest first are want (G, then R, R2, ...),
// G has the base-note kind and each R a repair kind, E is the newest, every
// older one is stated superseded and E is not.
func tlaSelect(cs []tlaCandidate, block, e string, chain []string, want []string) (string, error) {
	at := map[string]int{}
	for i, c := range chain {
		at[c] = i
	}
	if len(cs) == 0 {
		return "", fmt.Errorf("the block names no G or R with its kind")
	}
	if n := strings.Count(block, "kind `"); n != len(cs) {
		return "", fmt.Errorf("the block gives %d kinds but %d parse as a G or R with its full hash", n, len(cs))
	}
	seen := map[string]bool{}
	for _, c := range cs {
		if seen[c.hash] || seen[c.label] {
			return "", fmt.Errorf("candidate %s %s is named twice", c.label, c.hash[:12])
		}
		seen[c.hash], seen[c.label] = true, true
		if _, on := at[c.hash]; !on {
			return "", fmt.Errorf("candidate %s %s is not on H's first-parent chain", c.label, c.hash[:12])
		}
		if c.label == "G" && c.kind != tlaBase || c.label != "G" && !slices.Contains(tlaRepairKinds, c.kind) {
			return "", fmt.Errorf("candidate %s has kind %q", c.label, c.kind)
		}
	}
	old := slices.Clone(cs)
	slices.SortFunc(old, func(x, y tlaCandidate) int { return at[y.hash] - at[x.hash] })
	var labels []string
	for _, c := range old {
		labels = append(labels, c.label)
	}
	if !slices.Equal(labels, want) {
		return "", fmt.Errorf("the candidates oldest first are %q, want %q", labels, want)
	}
	if old[0].label != "G" {
		return "", fmt.Errorf("the oldest candidate is %s, not the base note G", old[0].label)
	}
	if newest := old[len(old)-1]; newest.hash != e {
		return "", fmt.Errorf("the newest candidate is %s %s, not E %s", newest.label, newest.hash[:12], e[:12])
	}
	for _, c := range cs {
		if said := tlaSuperseded(block, c); said != (c.hash != e) {
			return "", fmt.Errorf("candidate %s %s: stated superseded %v", c.label, c.hash[:12], said)
		}
	}
	return old[0].hash, nil
}

// tlaOne is the one commit git log origin/main --fixed-strings --grep prints.
func (a *tlaState) tlaOne(subject string) (string, error) {
	out, err := tlpGit("log", a.s.main, "--format=%H", "--fixed-strings", "--grep", subject)
	if err != nil {
		return "", err
	}
	if ls := tlpLines(out); len(ls) == 1 {
		return ls[0], nil
	} else {
		return "", fmt.Errorf("git log origin/main --grep %q prints %d commits", subject, len(ls))
	}
}

// tlaNamed is the first full hash of the block's "- **<name>**" line.
func tlaNamed(b, name string) string {
	for _, l := range tlpLines(b) {
		if strings.HasPrefix(l, "- **"+name+"**") {
			return tlpHash40.FindString(l)
		}
	}
	return ""
}

func (a *tlaState) read(sSubject, lanes string) error {
	var err error
	if a.sc, err = a.tlaOne(sSubject); err != nil {
		return err
	}
	b, err := a.s.block(lanes)
	if err != nil {
		return err
	}
	if got := tlaNamed(b, "S"); got != a.sc {
		return fmt.Errorf("the %q block names S %q; git names %s", lanes, got, a.sc)
	}
	if a.m = tlaNamed(b, "M"); a.m == "" {
		return fmt.Errorf("the %q block names no M", lanes)
	}
	fmt.Printf("    | S %s, M %s\n", a.sc[:12], a.m[:12])
	return nil
}

func (a *tlaState) mAfterS() error {
	if a.m == a.sc || !tlpAncestor(a.sc, a.m) || tlpAncestor(a.sc, a.m+"^1") {
		return fmt.Errorf("M %s: differs from S %v, S its ancestor %v, S an ancestor of M^1 %v", a.m[:12], a.m != a.sc, tlpAncestor(a.sc, a.m), tlpAncestor(a.sc, a.m+"^1"))
	}
	return nil
}

// mMerge is P-73's case (a), or case (b) against the agent-merge block.
func (a *tlaState) mMerge(agent string) error {
	if len(tlpParents(a.m)) != 2 {
		return fmt.Errorf("M %s is not a merge", a.m[:12])
	}
	out, code, err := tlpGitExit("merge-tree", "--write-tree", a.m+"^1", a.m+"^2")
	if err != nil {
		return err
	}
	tree, _ := tlpRev(a.m + "^{tree}")
	first := ""
	if ls := tlpLines(out); len(ls) > 0 {
		first = ls[0]
	}
	var names []string
	block, berr := "", error(nil)
	if code == 1 {
		out, err := tlpGit("diff", "--name-only", first, a.m)
		if err != nil {
			return err
		}
		names = tlpLines(out)
		block, berr = a.s.block(agent)
	}
	return tlaMergeCase(code, first, tree, tlpAuthor(a.m), tlpAncestor(a.m+"^2", a.s.main), names, block, berr)
}

var tlaPath = regexp.MustCompile("`([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+\\.[A-Za-z0-9]+)`")

// tlaMergeCase: (a) merge-tree exits 0 with M's tree, M is Forge's merge and
// its second parent is on origin/main; (b) it exits 1 and the files M changes
// from its result are exactly the files the agent-merge block lists.
func tlaMergeCase(code int, first, tree, author string, p2OnMain bool, names []string, block string, berr error) error {
	switch code {
	case 0:
		if first != tree || author != tlaMerger || !p2OnMain {
			return fmt.Errorf("case (a): merge-tree prints %q for M's tree %s, author %q, M^2 on origin/main %v", first, tree, author, p2OnMain)
		}
		return nil
	case 1:
		if berr != nil {
			return fmt.Errorf("merge-tree of M's parents conflicts and %v", berr)
		}
		listed := map[string]bool{}
		for _, m := range tlaPath.FindAllStringSubmatch(block, -1) {
			listed[m[1]] = true
		}
		got := map[string]bool{}
		for _, n := range names {
			got[n] = true
		}
		if len(got) == 0 || !maps.Equal(got, listed) {
			return fmt.Errorf("case (b): M changes %q from the merge-tree result; the block lists %q", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(listed)))
		}
		return nil
	}
	return fmt.Errorf("merge-tree of M's parents exits %d", code)
}

func (a *tlaState) eHolds(b, mm, s9Subject string) error {
	var err error
	if a.s9, err = a.tlaOne(s9Subject); err != nil {
		return err
	}
	for _, c := range []string{a.m, b, mm, a.s9} {
		if !tlpAncestor(c, a.s.e) {
			return fmt.Errorf("%s is not an ancestor of E %s", c, a.s.e[:12])
		}
	}
	return nil
}

// tlaEntry is the bullet whose first full hash is c, with its sub-bullets.
func tlaEntry(block, c string) []string {
	ls := tlpLines(block)
	for i, l := range ls {
		m := tlpBullet.FindStringSubmatch(l)
		if m == nil || tlpHash40.FindString(l) != c {
			continue
		}
		out := []string{l}
		for _, n := range ls[i+1:] {
			if nm := tlpBullet.FindStringSubmatch(n); (nm != nil && len(nm[1]) <= len(m[1])) || strings.HasPrefix(n, "#") {
				break
			}
			out = append(out, n)
		}
		return out
	}
	return nil
}

func (a *tlaState) eKind(repairs, labels, want, b, mm string) error {
	if !strings.HasPrefix(a.s.e, want) {
		return fmt.Errorf("E is %s, not %s", a.s.e[:12], want)
	}
	for _, c := range []string{b, mm} {
		if full, _ := tlpRev(c + "^{commit}"); full == a.s.e {
			return fmt.Errorf("E is %s", c)
		}
	}
	if len(tlpParents(a.s.e)) != 1 {
		return fmt.Errorf("E %s is a merge", a.s.e[:12])
	}
	rb, err := a.s.block(repairs)
	if err != nil {
		return err
	}
	out, err := tlpGit("rev-list", "--first-parent", a.s.head)
	if err != nil {
		return err
	}
	if a.base, err = tlaSelect(tlaCandidates(rb), rb, a.s.e, tlpLines(out), strings.Fields(strings.ReplaceAll(labels, ",", " "))); err != nil {
		return fmt.Errorf("the %q block: %v", repairs, err)
	}
	if tlpAuthor(a.s.e) == tlaMerger {
		return fmt.Errorf("E %s is a Forge merge", a.s.e[:12])
	}
	fmt.Printf("    | E %s is the newest of %d candidates; G %s\n", a.s.e[:12], len(tlaCandidates(rb)), a.base[:12])
	return nil
}

// lanebaseOnce: of the first-parent non-merge commits of B..H, exactly one
// adds a lanebase- file under runs/: G, one parent, the author, only that add.
func (a *tlaState) lanebaseOnce(b, author string) error {
	out, err := tlpGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--name-only", "--format=%H", b+".."+a.s.head, "--", tlpRuns+"/")
	if err != nil {
		return err
	}
	g, adds := tlaLanebaseAdders(tlpLines(out))
	if len(adds) != 1 {
		return fmt.Errorf("%d commits of %s..H add a lanebase- file: %q", len(adds), b, adds)
	}
	a.g, a.lanebase = g, adds[0]
	if len(tlpParents(g)) != 1 || tlpAuthor(g) != author {
		return fmt.Errorf("G %s has %d parents, author %q", g[:12], len(tlpParents(g)), tlpAuthor(g))
	}
	ns, err := tlpGit("diff", "--name-status", g+"^1", g)
	if err != nil {
		return err
	}
	if got := strings.Join(strings.Fields(ns), " "); got != "A "+a.lanebase {
		return fmt.Errorf("G %s's name-status is %q", g[:12], got)
	}
	fmt.Printf("    | G %s adds %s\n", g[:12], path.Base(a.lanebase))
	return nil
}

// tlaLanebaseAdders reads log --format=%H --name-only output: the last commit
// adding a lanebase- file, and each such commit and path.
func tlaLanebaseAdders(ls []string) (string, []string) {
	var g, c string
	var adds []string
	for _, l := range ls {
		if tlpHash40.MatchString(l) && len(l) == 40 {
			c = l
			continue
		}
		if strings.HasPrefix(path.Base(l), "lanebase-") {
			g, adds = c, append(adds, l)
		}
	}
	return g, adds
}

func (a *tlaState) lanebaseLine(bm, b string) error {
	body, err := tlpGit("show", a.s.head+":"+a.lanebase)
	if err != nil {
		return err
	}
	mFull, _ := tlpRev(bm + "^{commit}")
	bFull, _ := tlpRev(b + "^{commit}")
	want := fmt.Sprintf("lane base (P-108): S9 %s, (m) %s, B %s\n", a.s9, mFull, bFull)
	if body != want {
		return fmt.Errorf("%s at H is %q, want %q", a.lanebase, body, want)
	}
	if out, code, err := tlpGitExit("diff", "--exit-code", a.g, a.s.head, "--", a.lanebase); err != nil || code != 0 {
		return fmt.Errorf("%s differs between G and H: %v %s", a.lanebase, err, out)
	}
	return nil
}

func (a *tlaState) eAfterG(author string) error {
	if a.g != a.base {
		return fmt.Errorf("the lanebase adder %s is not the block's base note G %s", a.g[:12], a.base[:12])
	}
	if a.s.e == a.g {
		return nil
	}
	if !tlpAncestor(a.g, a.s.e) {
		return fmt.Errorf("G %s is not an ancestor of E", a.g[:12])
	}
	return a.s.ownCommit(a.s.e, author, false)
}

func (a *tlaState) noSoffice(cov, soffice string) error {
	out, code, err := tlpGitExit("grep", "-F", soffice, a.s.e, "--", cov)
	if err != nil || code != 1 {
		return fmt.Errorf("git grep -F %s E -- %s exits %d: %v %s", soffice, cov, code, err, out)
	}
	return nil
}

func (a *tlaState) eAuthor(author string) error {
	if got := tlpAuthor(a.s.e); got != author {
		return fmt.Errorf("E is authored %q", got)
	}
	return nil
}

func (a *tlaState) eGates(repairs string) error {
	rb, err := a.s.block(repairs)
	if err != nil {
		return err
	}
	logs := map[string]string{}
	ls, err := tlpGit("ls-tree", "--name-only", a.s.head, tlpRuns+"/")
	if err != nil {
		return err
	}
	for _, p := range tlpLines(ls) {
		if n := path.Base(p); strings.HasPrefix(n, "gatetest-"+a.s.e[:7]+"-") || strings.HasPrefix(n, "p125-"+a.s.e[:7]+"-") {
			if logs[n], err = tlpGit("show", a.s.head+":"+p); err != nil {
				return err
			}
		}
	}
	return tlaGates(tlaEntry(rb, a.s.e), a.s.e, logs)
}

// tlaGates: the entry names Forge's build log ending PASSED; its src/harness
// test gate is green (a test log with the P-129 (A2) attestation under its
// name) or affirmed covered (P-125) with exactly one committed p125-<sha7>-
// log of e; and P-52 holds: the entry quotes the tools/harness-gate root ok
// line, or names a committed gatetest-<sha7>- log of e that passed. logs
// holds e's committed gatetest- and p125- logs by base name.
func tlaGates(e []string, sha string, logs map[string]string) error {
	build, green, covered, p52 := false, false, false, false
	for i, l := range e {
		if yes, no := tlpClaims(l, "covered (P-125)"); yes && no && strings.Contains(l, "src/harness") {
			return fmt.Errorf("a line both claims and denies covered (P-125): %q", tlpTail(l))
		}
		build = build || tlaBuild.MatchString(l)
		if m := tlaTest.FindStringSubmatch(l); m != nil && i+1 < len(e) {
			next := e[i+1]
			indent := len(next) - len(strings.TrimLeft(next, " "))
			green = green || strings.TrimSpace(next) == "- green under P-125 (1) (P-129 (A2))" && indent > len(m[1])
		}
		covered = covered || strings.Contains(l, "src/harness") && tlpAffirms(l, "covered (P-125)")
		p52 = p52 || tlaRoot.MatchString(l)
		for n, body := range logs {
			if strings.HasPrefix(n, "gatetest-") && strings.Contains(l, n) && tlaGatetest(body, sha) == nil {
				p52 = true
			}
		}
	}
	if green && covered {
		return fmt.Errorf("the entry lists its src/harness test gate both green (P-129 (A2)) and covered (P-125)")
	}
	if covered {
		var p125 []string
		for n, body := range logs {
			if strings.HasPrefix(n, "p125-") {
				p125 = append(p125, n)
				_, cerr := tlaCoverLog(body, sha)
				covered = covered && cerr == nil
			}
		}
		covered = covered && len(p125) == 1
	}
	if !build || !(green || covered) || !p52 {
		return fmt.Errorf("E's entry names a passing build log %v, a green test gate %v or a covered one with its one passing p125- log %v, and P-52's harness-gate result %v", build, green, covered, p52)
	}
	return nil
}

// tlaGatetest is P-124 (3)'s test of a committed gatetest- log of sha: the
// header lines command:, commit: <sha>, tree: clean and started: in order, the
// root package's ok line, no line starting FAIL or panic:, an ended: line and
// exit: 0 last.
func tlaGatetest(body, sha string) error {
	ls := tlpLines(body)
	if len(ls) < 7 || !strings.HasPrefix(ls[0], "command: GOWORK=off go -C tools/harness-gate test ") || ls[1] != "commit: "+sha || ls[2] != "tree: clean" || !strings.HasPrefix(ls[3], "started: ") {
		return fmt.Errorf("the header is not command:, commit: %s, tree: clean, started:", sha[:12])
	}
	if ls[len(ls)-1] != "exit: 0" || !strings.HasPrefix(ls[len(ls)-2], "ended: ") {
		return fmt.Errorf("the log does not end with ended: and exit: 0")
	}
	root := false
	for _, l := range ls[4 : len(ls)-2] {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") {
			return fmt.Errorf("the log holds %q", l)
		}
		root = root || strings.HasPrefix(l, "ok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t")
	}
	if !root {
		return fmt.Errorf("the log holds no root ok line")
	}
	return nil
}

// tlaCover is one command of a p125- cover log.
type tlaCover struct {
	test, dir string
	count     int
	v         bool
}

var tlaCoverCmd = regexp.MustCompile(`^command: GOWORK=off go -C src/harness test -tags= -race (-v )?-count=([36]) (?:-timeout 60m )?-run '\^(Test[A-Za-z0-9_]+)\$' \./internal/([a-z0-9_/]+)$`)

// tlaCoverLog is the shared reading of a p125- cover log of sha (P-125 (2),
// P-133): "commit: <sha>" and "tree: clean", then one or more commands of
// P-45 (2) (d)'s form, each followed by its package's ok line and exit: 0 as
// its last two lines, with no --- FAIL:, FAIL or panic: line; a -v command
// prints exactly count "--- PASS: <Test> (" lines at column 0 and no SKIP.
func tlaCoverLog(body, sha string) ([]tlaCover, error) {
	ls := tlpLines(body)
	if len(ls) < 2 || ls[0] != "commit: "+sha || ls[1] != "tree: clean" {
		return nil, fmt.Errorf("the cover log does not begin commit: %s, tree: clean", sha[:12])
	}
	var cs []tlaCover
	var sect [][]string
	for _, l := range ls[2:] {
		if strings.HasPrefix(l, "--- FAIL:") || strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") {
			return nil, fmt.Errorf("the cover log holds %q", l)
		}
		if m := tlaCoverCmd.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[2])
			cs, sect = append(cs, tlaCover{m[3], m[4], n, m[1] != ""}), append(sect, nil)
			continue
		}
		if len(sect) == 0 {
			return nil, fmt.Errorf("the cover log has %q before its first command of P-45 (2) (d)'s form", l)
		}
		sect[len(sect)-1] = append(sect[len(sect)-1], l)
	}
	if len(cs) == 0 {
		return nil, fmt.Errorf("the cover log holds no command")
	}
	for i, c := range cs {
		out := sect[i]
		ok := "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/" + c.dir + "\t"
		if len(out) < 2 || out[len(out)-1] != "exit: 0" || !strings.HasPrefix(out[len(out)-2], ok) {
			return nil, fmt.Errorf("%s's command does not end with its package's ok line and exit: 0", c.test)
		}
		passes := 0
		for _, l := range out {
			passes += tlaBool(strings.HasPrefix(l, "--- PASS: "+c.test+" ("))
			if strings.HasPrefix(l, "--- SKIP: "+c.test) {
				return nil, fmt.Errorf("%s was skipped", c.test)
			}
		}
		if c.v && passes != c.count {
			return nil, fmt.Errorf("%s printed %d top-level PASS lines for -count=%d", c.test, passes, c.count)
		}
	}
	return cs, nil
}

func tlaBool(b bool) int {
	if b {
		return 1
	}
	return 0
}

func tlaSteps(ctx *godog.ScenarioContext, s *tlpState) {
	a := &tlaState{s: s}
	ctx.Step(`^S is the one commit git log origin/main --fixed-strings --grep "([^"]*)" prints, and the "([^"]*)" block names it and M$`, a.read)
	ctx.Step(`^M differs from S, S is an ancestor of M and not of M\^1$`, a.mAfterS)
	ctx.Step(`^git merge-tree --write-tree M\^1 M\^2 exits 0 and prints M's tree, M is authored "forge-merger@local" and M\^2 is on origin/main, or exits 1 and M differs from its result in exactly the files the "([^"]*)" block lists$`, a.mMerge)
	ctx.Step(`^M, "([0-9a-f]+)", "([0-9a-f]+)" and S9, the one commit git log origin/main --fixed-strings --grep "([^"]*)" prints, are ancestors of E$`, a.eHolds)
	ctx.Step(`^in the "([^"]*)" block every G or R named with its kind is on H's first-parent chain, one base note G is the oldest and the rest are repairs, the candidates oldest first are "([^"]+)", E is "([0-9a-f]+)", the newest, every older one is stated superseded and E is not, and E is neither "([0-9a-f]+)" nor "([0-9a-f]+)", no Forge merge, and has one parent$`, a.eKind)
	ctx.Step(`^exactly one first-parent non-merge commit of "([0-9a-f]+)"\.\.H adds a lanebase- file under runs/: G, with one parent, authored "([^"]*)", whose name-status is only that add$`, a.lanebaseOnce)
	ctx.Step(`^that file is at H the single line "lane base \(P-108\): S9 <S9>, \(m\) <([0-9a-f]+)>, B <([0-9a-f]+)>" and unchanged since G$`, a.lanebaseLine)
	ctx.Step(`^G is that block's base note, and E is G, or G is an ancestor of E and E has one parent, is authored "([^"]*)" and changes only own-diff paths$`, a.eAfterG)
	ctx.Step(`^E's "([^"]*)" does not hold "([^"]*)"$`, a.noSoffice)
	ctx.Step(`^E is authored "([^"]*)"$`, a.eAuthor)
	ctx.Step(`^the "([^"]*)" block names Forge's passing build log on E, its src/harness test gate green under P-129 \(A2\) or covered \(P-125\) by E's one committed passing p125- log, and P-52's tools/harness-gate root ok line or E's committed passing gatetest- log$`, a.eGates)
}

func TestTlaLanebaseAddersCountsEveryAdd(t *testing.T) {
	g, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	ls := []string{other, tlpRuns + "/win-1234567-x.txt", "", g, tlpRuns + "/lanebase-6c3a8cb.txt"}
	if c, adds := tlaLanebaseAdders(ls); c != g || len(adds) != 1 {
		t.Fatalf("one lanebase add read as %s, %q", c, adds)
	}
	if _, adds := tlaLanebaseAdders(append(ls, other, tlpRuns+"/lanebase-0000000.txt")); len(adds) != 2 {
		t.Fatalf("two lanebase adds read as %q", adds)
	}
}

const tlaR3 = "26ce9971145cd11bc8c3612201dcc8346a20c3e8"

func tlaR3Entry() []string {
	return []string{
		"  - **R3 `" + tlaR3 + "`**, kind `repair (P-108 (5b))`",
		"      - Forge's gates on R3:",
		"        - build `build-35-639333115195032800.log`: line 36 `harness-gate: PASSED all 3 gates`.",
		"        - information only: test-35-639333122498418720.log (P-129 (A2b))",
		"        - `test-retry-35-639333129522149397.log`",
		"          - green under P-125 (1) (P-129 (A2))",
		"          - Line 385 is `ok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t307.226s`, so P-52 is met.",
	}
}

func TestTlaGatesNeedsBuildAndGreenTestUnderTheLogName(t *testing.T) {
	e := tlaR3Entry()
	if err := tlaGates(e, tlaR3, nil); err != nil {
		t.Fatalf("R3's real gate lines: %v", err)
	}
	if err := tlaGates(append(e[:5:5], e[6]), tlaR3, nil); err == nil {
		t.Fatal("a test log with no attestation passed")
	}
	flat := append(append([]string{}, e[:4]...), "        - `test-retry-35-639333129522149397.log`", "        - green under P-125 (1) (P-129 (A2))", e[6])
	if err := tlaGates(flat, tlaR3, nil); err == nil {
		t.Fatal("an attestation beside the log, not under it, passed")
	}
	if err := tlaGates(append([]string{e[0]}, e[4:]...), tlaR3, nil); err == nil {
		t.Fatal("an entry with no passing build log passed")
	}
	both := append(slices.Clone(e), "        - `src/harness` test gate: **`covered (P-125)`**")
	if err := tlaGates(both, tlaR3, map[string]string{"p125-26ce997-x.txt": "x"}); err == nil {
		t.Fatal("an entry both green and covered (P-125) passed")
	}
	if err := tlaGates(append(slices.Clone(e), "        - `src/harness` test gate is not covered (P-125); it is covered (P-125)"), tlaR3, nil); err == nil {
		t.Fatal("a line both denying and claiming covered (P-125) passed")
	}
}

func TestTlaGatesNeedsP52Evidence(t *testing.T) {
	e := tlaR3Entry()[:6]
	if err := tlaGates(e, tlaR3, nil); err == nil {
		t.Fatal("an entry with neither the root ok line nor a gatetest- log passed")
	}
	gt := "command: GOWORK=off go -C tools/harness-gate test -count=1 ./...\ncommit: " + tlaR3 + "\ntree: clean\nstarted: 2026-12-19T18:00:07Z\nok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t434.363s\nended: 2026-12-19T18:07:27Z\nexit: 0\n"
	named := append(e, "        - `gatetest-26ce997-20261220T0000Z.txt`: pass")
	if err := tlaGates(named, tlaR3, map[string]string{"gatetest-26ce997-20261220T0000Z.txt": gt}); err != nil {
		t.Fatalf("a named passing gatetest- log: %v", err)
	}
	failed := strings.Replace(gt, "exit: 0", "exit: 1", 1)
	if err := tlaGates(named, tlaR3, map[string]string{"gatetest-26ce997-20261220T0000Z.txt": failed}); err == nil {
		t.Fatal("a gatetest- log ending exit: 1 passed")
	}
	if err := tlaGates(e, tlaR3, map[string]string{"gatetest-26ce997-20261220T0000Z.txt": gt}); err == nil {
		t.Fatal("a gatetest- log the entry does not name passed")
	}
	for name, bad := range map[string]string{
		"no root ok line":  strings.Replace(gt, "ok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t434.363s\n", "", 1),
		"no ended: line":   strings.Replace(gt, "ended: 2026-12-19T18:07:27Z\n", "", 1),
		"no started: line": strings.Replace(gt, "started: 2026-12-19T18:00:07Z\n", "", 1),
		"another commit":   strings.Replace(gt, tlaR3, strings.Repeat("0", 40), 1),
	} {
		if err := tlaGates(named, tlaR3, map[string]string{"gatetest-26ce997-20261220T0000Z.txt": bad}); err == nil {
			t.Fatalf("a gatetest- log with %s passed", name)
		}
	}
}

func TestTlaGatesNeedsTheCoverLogOfACoveredClaim(t *testing.T) {
	e := tlaR3Entry()
	covered := append(append([]string{}, e[:3]...), "        - `src/harness` test gate: **`covered (P-125)`**", e[6])
	cover := "commit: " + tlaR3 + "\ntree: clean\ncommand: GOWORK=off go -C src/harness test -tags= -race -count=3 -run '^TestDirectoryDepth$' ./internal/util/watch\nok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/util/watch\t9.1s\nexit: 0\n"
	if err := tlaGates(covered, tlaR3, map[string]string{"p125-26ce997-a.txt": cover}); err != nil {
		t.Fatalf("a covered claim with its one cover log: %v", err)
	}
	if err := tlaGates(covered, tlaR3, nil); err == nil {
		t.Fatal("a covered claim with no committed p125- log passed")
	}
	if err := tlaGates(covered, tlaR3, map[string]string{"p125-26ce997-a.txt": cover, "p125-26ce997-b.txt": cover}); err == nil {
		t.Fatal("a covered claim with two p125- logs passed")
	}
	if err := tlaGates(covered, tlaR3, map[string]string{"p125-26ce997-a.txt": "commit: " + tlaR3 + "\ntree: clean\nexit: 0\n"}); err == nil {
		t.Fatal("a covered claim whose cover log holds only a header and exit: 0 passed")
	}
	never := append(e[:3:3], "  - `src/harness` test gate: never `covered (P-125)` (P-129 (A1))", "  - `src/harness` test gate is not covered (P-125)", e[6])
	if err := tlaGates(never, tlaR3, map[string]string{"p125-26ce997-a.txt": cover}); err == nil {
		t.Fatal("a negated covered (P-125) counted as covered")
	}
}

func TestTlaMergeCaseChecksAuthorParentAndExactFiles(t *testing.T) {
	tree := strings.Repeat("e", 40)
	if err := tlaMergeCase(0, tree, tree, tlaMerger, true, nil, "", nil); err != nil {
		t.Fatalf("a clean Forge merge: %v", err)
	}
	if err := tlaMergeCase(0, tree, tree, "forge-engineer@local", true, nil, "", nil); err == nil {
		t.Fatal("a clean merge by the engineer passed case (a)")
	}
	if err := tlaMergeCase(0, tree, tree, tlaMerger, false, nil, "", nil); err == nil {
		t.Fatal("a merge whose second parent is not on origin/main passed case (a)")
	}
	block := "- Files: `src/harness/a/a.go`, `src/harness/b/b.go`\n"
	if err := tlaMergeCase(1, tree, tree, "", false, []string{"src/harness/a/a.go", "src/harness/b/b.go"}, block, nil); err != nil {
		t.Fatalf("case (b) with exactly the listed files: %v", err)
	}
	if err := tlaMergeCase(1, tree, tree, "", false, []string{"src/harness/a/a.go"}, block, nil); err == nil {
		t.Fatal("case (b) changing fewer files than the block lists passed")
	}
}

func TestTlaSelectTakesTheNewestUnsupersededCandidate(t *testing.T) {
	g, r, r2 := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	block := "- G: `" + g + "`, kind `base note (P-108)`\n" +
		"  - G was read as superseded in iteration 27.\n" +
		"  - **R `" + r + "`**, kind `repair (P-108 (5b))`\n" +
		"  - **R2** `" + r2 + "` (iteration 34's commit), kind `repair (P-108 (5b), P-136)`. It supersedes E `" + r[:8] + "`.\n"
	chain := []string{r2, "x", r, g}
	cs := tlaCandidates(block)
	want := []string{"G", "R", "R2"}
	if base, err := tlaSelect(cs, block, r2, chain, want); err != nil || base != g || len(cs) != 3 {
		t.Fatalf("G, R, R2 with R2 newest: %s, %v (%d candidates)", base, err, len(cs))
	}
	if _, err := tlaSelect(cs, block, r, chain, want); err == nil {
		t.Fatal("an older, superseded R passed as E")
	}
	if _, err := tlaSelect(cs, block+"  - **R2 is superseded by R3**\n", r2, chain, want); err == nil {
		t.Fatal("an E the block states superseded passed")
	}
	if _, err := tlaSelect(cs, strings.Replace(block, "G was read as superseded", "G was not read as superseded", 1), r2, chain, want); err == nil {
		t.Fatal("an older G stated not superseded passed")
	}
	if _, err := tlaSelect(cs, block, r2, []string{r2, r, "x"}, want); err == nil {
		t.Fatal("a candidate off H's first-parent chain passed")
	}
	odd := tlaCandidates(strings.Replace(block, "kind `repair (P-108 (5b))`", "kind `base note (P-108)`", 1))
	if _, err := tlaSelect(odd, block, r2, chain, want); err == nil {
		t.Fatal("two base notes passed")
	}
	if _, err := tlaSelect(cs, block, r2, chain, []string{"G", "R", "R2", "R3"}); err == nil {
		t.Fatal("a block omitting the expected R3 passed")
	}
	if _, err := tlaSelect(cs[:2], block, r2, chain, want); err == nil {
		t.Fatal("a kind the parser missed (an omitted candidate) passed")
	}
	for _, kind := range []string{"repair (P-108 (5b)) case (iii)", "repair (P-108 (5b), P-999)", "base note (P-108)"} {
		bad := strings.Replace(block, "kind `repair (P-108 (5b), P-136)`", "kind `"+kind+"`", 1)
		if _, err := tlaSelect(tlaCandidates(bad), bad, r2, chain, want); err == nil {
			t.Fatalf("R2 with kind %q passed", kind)
		}
	}
	dup := block + "  - **R3 `" + r + "`**, kind `repair (P-108 (5b))`\n"
	if _, err := tlaSelect(tlaCandidates(dup), dup, r2, chain, want); err == nil {
		t.Fatal("one hash named as two candidates passed")
	}
}

func TestTlaSupersededRejectsNegationsAndOtherWords(t *testing.T) {
	r, r2 := tlaCandidate{"R", strings.Repeat("2", 40), ""}, tlaCandidate{"R2", strings.Repeat("3", 40), ""}
	if !tlaSuperseded("- R3 supersedes R2 `"+r2.hash[:8]+"`.\n", r2) || !tlaSuperseded("- R2 is superseded by R3.\n", r2) {
		t.Fatal("a direct and a stated supersession were not read")
	}
	for name, b := range map[string]string{
		"does not supersede":       "- R3 does not supersede R2 `" + r2.hash[:8] + "`.\n",
		"no longer supersedes":     "- R3 no longer supersedes R2 `" + r2.hash[:8] + "`.\n",
		"not superseded":           "- R2 is not superseded.\n",
		"R2 inside R23":            "- R23 is superseded.\n",
		"unsuperseded":             "- R2 stays unsuperseded.\n",
		"supersededness":           "- R2's supersededness is open.\n",
		"another clause":           "- R2 is E; R is superseded.\n",
		"another candidate's hash": "- R3 supersedes `" + r.hash[:8] + "`.\n",
	} {
		if tlaSuperseded(b, r2) {
			t.Errorf("%s read R2 as superseded", name)
		}
	}
}

func TestTlaEntryStopsAtItsSibling(t *testing.T) {
	r2 := strings.Repeat("c", 40)
	b := "  - **R2 `" + r2 + "`**\n    - `build-34-1.log`: harness-gate: PASSED all 3 gates\n  - **R3 `" + tlpFixHash + "`**\n    - x\n"
	if e := tlaEntry(b, r2); len(e) != 2 || tlaGates(append(e, "    - `test-34-1.log`", "      - green under P-125 (1) (P-129 (A2))", "    - `ok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t1.0s`"), r2, nil) != nil {
		t.Fatalf("R2's entry read as %q", e)
	}
	if e := tlaEntry(b, tlpFixHash); len(e) != 2 || strings.Contains(strings.Join(e, "\n"), "build-34") {
		t.Fatalf("R3's entry read as %q", e)
	}
}
