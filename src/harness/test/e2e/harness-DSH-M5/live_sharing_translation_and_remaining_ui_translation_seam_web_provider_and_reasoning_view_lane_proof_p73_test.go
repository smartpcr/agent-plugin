//go:build e2e

package e2e

// Stage 10.2's P-73 scenario, read under P-141 (4): the clauses on S, M and E
// hold as written; the clauses from "every commit of git rev-list
// --first-parent E..HEAD" on are replaced by the lanes-end scenario.

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

var (
	tlaBuild = regexp.MustCompile("`build-\\d+-\\d+\\.log`.*harness-gate: PASSED all \\d+ gates")
	tlaTest  = regexp.MustCompile("^(\\s*)- `(test(?:-retry)?-\\d+-\\d+\\.log)`$")
	tlaKind  = regexp.MustCompile("kind `(repair \\(P-108 \\(5b\\)[^`]*|base note \\(P-108\\))`")
)

type tlaState struct {
	s           *tlpState
	sc, m, s9   string
	g, lanebase string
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
	switch code {
	case 0:
		if first != tree {
			return fmt.Errorf("merge-tree of M's parents prints %q; M's tree is %s", first, tree)
		}
		return nil
	case 1:
		b, err := a.s.block(agent)
		if err != nil {
			return fmt.Errorf("merge-tree of M's parents conflicts and %v", err)
		}
		names, err := tlpGit("diff", "--name-only", first, a.m)
		if err != nil {
			return err
		}
		for _, p := range tlpLines(names) {
			if !strings.Contains(b, "`"+p+"`") {
				return fmt.Errorf("M changes %s from the merge-tree result; the %q block does not list it", p, agent)
			}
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

func (a *tlaState) eKind(repairs, b, mm string) error {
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
	e := tlaEntry(rb, a.s.e)
	if len(e) == 0 || !tlaKind.MatchString(e[0]) {
		return fmt.Errorf("the %q block has no entry for E %s with kind G or R: %q", repairs, a.s.e[:12], e)
	}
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
	return tlaGates(tlaEntry(rb, a.s.e))
}

// tlaGates: the entry names Forge's build log ending PASSED, and its
// src/harness test gate green (a test log with the P-129 (A2) attestation
// under its name) or covered (P-125).
func tlaGates(e []string) error {
	build, green := false, false
	for i, l := range e {
		build = build || tlaBuild.MatchString(l)
		if m := tlaTest.FindStringSubmatch(l); m != nil && i+1 < len(e) {
			next := e[i+1]
			indent := len(next) - len(strings.TrimLeft(next, " "))
			green = green || strings.TrimSpace(next) == "- green under P-125 (1) (P-129 (A2))" && indent > len(m[1])
		}
		if strings.Contains(l, "src/harness") && strings.Contains(l, "covered (P-125)") && !strings.Contains(l, "never `covered (P-125)`") {
			green = true
		}
	}
	if !build || !green {
		return fmt.Errorf("E's entry names a passing build log %v and a green or covered test gate %v", build, green)
	}
	return nil
}

func tlaSteps(ctx *godog.ScenarioContext, s *tlpState) {
	a := &tlaState{s: s}
	ctx.Step(`^S is the one commit git log origin/main --fixed-strings --grep "([^"]*)" prints, and the "([^"]*)" block names it and M$`, a.read)
	ctx.Step(`^M differs from S, S is an ancestor of M and not of M\^1$`, a.mAfterS)
	ctx.Step(`^git merge-tree --write-tree M\^1 M\^2 exits 0 and prints M's tree, or exits 1 and M differs from its result only in the files the "([^"]*)" block lists$`, a.mMerge)
	ctx.Step(`^M, "([0-9a-f]+)", "([0-9a-f]+)" and S9, the one commit git log origin/main --fixed-strings --grep "([^"]*)" prints, are ancestors of E$`, a.eHolds)
	ctx.Step(`^the "([^"]*)" block names E with kind G or R, E is neither "([0-9a-f]+)" nor "([0-9a-f]+)" and has one parent$`, a.eKind)
	ctx.Step(`^exactly one first-parent non-merge commit of "([0-9a-f]+)"\.\.H adds a lanebase- file under runs/: G, with one parent, authored "([^"]*)", whose name-status is only that add$`, a.lanebaseOnce)
	ctx.Step(`^that file is at H the single line "lane base \(P-108\): S9 <S9>, \(m\) <([0-9a-f]+)>, B <([0-9a-f]+)>" and unchanged since G$`, a.lanebaseLine)
	ctx.Step(`^E is G, or G is an ancestor of E and E has one parent, is authored "([^"]*)" and changes only own-diff paths$`, a.eAfterG)
	ctx.Step(`^E's "([^"]*)" does not hold "([^"]*)"$`, a.noSoffice)
	ctx.Step(`^E is authored "([^"]*)"$`, a.eAuthor)
	ctx.Step(`^the "([^"]*)" block names Forge's passing build log on E and its src/harness test gate green under P-129 \(A2\) or covered \(P-125\)$`, a.eGates)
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

func TestTlaGatesNeedsBuildAndGreenTestUnderTheLogName(t *testing.T) {
	e := []string{
		"  - **R3 `" + tlpFixHash + "`**, kind `repair (P-108 (5b))`",
		"      - Forge's gates on R3:",
		"        - build `build-35-639333115195032800.log`: line 36 `harness-gate: PASSED all 3 gates`.",
		"        - information only: test-35-639333122498418720.log (P-129 (A2b))",
		"        - `test-retry-35-639333129522149397.log`",
		"          - green under P-125 (1) (P-129 (A2))",
	}
	if err := tlaGates(e); err != nil {
		t.Fatalf("R3's real gate lines: %v", err)
	}
	if err := tlaGates(e[:5]); err == nil {
		t.Fatal("a test log with no attestation passed")
	}
	flat := append(append([]string{}, e[:4]...), "        - `test-retry-35-639333129522149397.log`", "        - green under P-125 (1) (P-129 (A2))")
	if err := tlaGates(flat); err == nil {
		t.Fatal("an attestation beside the log, not under it, passed")
	}
	if err := tlaGates(append([]string{e[0]}, e[4:]...)); err == nil {
		t.Fatal("an entry with no passing build log passed")
	}
	never := append(e[:3:3], "  - G `src/harness` test gate: never `covered (P-125)` (P-129 (A1))")
	if err := tlaGates(never); err == nil {
		t.Fatal("\"never covered (P-125)\" counted as covered")
	}
}

func TestTlaEntryStopsAtItsSibling(t *testing.T) {
	r2 := strings.Repeat("c", 40)
	b := "  - **R2 `" + r2 + "`**\n    - `build-34-1.log`: harness-gate: PASSED all 3 gates\n  - **R3 `" + tlpFixHash + "`**\n    - x\n"
	if e := tlaEntry(b, r2); len(e) != 2 || tlaGates(append(e, "    - `test-34-1.log`", "      - green under P-125 (1) (P-129 (A2))")) != nil {
		t.Fatalf("R2's entry read as %q", e)
	}
	if e := tlaEntry(b, tlpFixHash); len(e) != 2 || strings.Contains(strings.Join(e, "\n"), "build-34") {
		t.Fatalf("R3's entry read as %q", e)
	}
}
