//go:build e2e

package e2e

// Stage 10.2's scenario "E's gate evidence meets P-125" on its green branch
// (P-129 (A2b)), which is E 26ce9971's: its entry carries no "cover read
// under P-133" line and its green run quotes no Forge kill message, so the
// scenario "E's gate cover read under P-133 holds" has nothing to read on E.

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

var (
	tpcLog       = regexp.MustCompile(`\btest(?:-retry)?-(\d+)-\d+\.log\b`)
	tpcInfo      = regexp.MustCompile(`^(\s*)- information only: (test-(\d+)-\d+\.log) \(P-129 \(A2b\)\)$`)
	tpcNoSection = regexp.MustCompile("holds no `?(?:==== module )?tools/harness-gate`? section")
	tpcRow       = regexp.MustCompile("^\\s*\\| \\d+ \\| `(Test[A-Za-z0-9_]+)` \\|")
)

const tpcGreenLine = "- green under P-125 (1) (P-129 (A2))"

type tpcState struct {
	s     *tlpState
	entry []string
	block string
	names []string          // base names under runs/ at H
	logs  map[string]string // E's gatetest- logs by base name
}

func (c *tpcState) read(repairs string) error {
	b, err := c.s.block(repairs)
	if err != nil {
		return err
	}
	if c.block, c.entry = b, tlaEntry(b, c.s.e); c.entry == nil {
		return fmt.Errorf("the %q block has no entry for E %s", repairs, c.s.e[:12])
	}
	ps, err := c.s.runsAt(c.s.head)
	if err != nil {
		return err
	}
	c.logs = map[string]string{}
	for _, p := range ps {
		n := path.Base(p)
		c.names = append(c.names, n)
		if strings.HasPrefix(n, "gatetest-"+c.s.e[:7]+"-") {
			if c.logs[n], err = tlpGit("show", c.s.head+":"+p); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *tpcState) green() error { return tpcGreen(c.entry, c.s.e, c.names) }

func (c *tpcState) p52() error { return tpcP52(c.entry, c.s.e, c.logs) }

func (c *tpcState) coveredOnce() error { return tpcCoveredOnce(c.block) }

// tpcGreen is P-129 (A2b)'s branch read on E's entry e: no "cover read under
// P-133" line, no covered (P-125) claim, no quoted --- FAIL: line and no
// p125-<sha7>- log among names; exactly one raw test log named outside
// "information only:" lines, as a bullet of its own with the attestation as
// its sub-bullet; at most one such line, only for a test-retry-<n> run and
// naming test-<n> with nothing under it; and no Forge kill message quoted.
func tpcGreen(e []string, sha string, names []string) error {
	for _, n := range names {
		if strings.HasPrefix(n, "p125-"+sha[:7]+"-") {
			return fmt.Errorf("a cover log %s of E is committed", n)
		}
	}
	type info struct {
		name, n string
		at      int
	}
	var infos []info
	run := map[string]bool{}
	for i, l := range e {
		t := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- ")), "`")
		switch {
		case t == "cover read under P-133":
			return fmt.Errorf("E's entry carries the line cover read under P-133")
		case strings.Contains(l, "src/harness") && tlpAffirms(l, "covered (P-125)"):
			return fmt.Errorf("E's entry lists its src/harness gate covered: %q", tlpTail(l))
		case strings.Contains(l, "`--- FAIL: Test"):
			return fmt.Errorf("E's entry names a failing test: %q", tlpTail(l))
		case strings.Contains(l, "==== Forge: this command was killed"):
			return fmt.Errorf("E's entry quotes a Forge kill message, so P-133 (5a) reads it: %q", tlpTail(l))
		}
		if m := tpcInfo.FindStringSubmatch(l); m != nil {
			infos = append(infos, info{m[2], m[3], i})
			continue
		}
		for _, m := range tpcLog.FindAllString(l, -1) {
			run[m] = true
		}
	}
	if len(run) != 1 || len(infos) > 1 {
		return fmt.Errorf("E's entry names raw test logs %v as runs and %d information only lines, want one and at most one", slices.Sorted(maps.Keys(run)), len(infos))
	}
	r := slices.Sorted(maps.Keys(run))[0]
	if len(infos) == 1 {
		f := infos[0]
		if !strings.HasPrefix(r, "test-retry-"+f.n+"-") || f.name == r {
			return fmt.Errorf("the information only line names %s, not the first run of the green retry %s", f.name, r)
		}
		if f.at+1 < len(e) && tpcIndent(e[f.at+1]) > tpcIndent(e[f.at]) {
			return fmt.Errorf("the information only line has %q under it", tlpTail(e[f.at+1]))
		}
	}
	for i, l := range e {
		if m := tlaTest.FindStringSubmatch(l); m != nil && m[2] == r {
			if i+1 < len(e) && strings.TrimSpace(e[i+1]) == tpcGreenLine && tpcIndent(e[i+1]) > len(m[1]) {
				return nil
			}
		}
	}
	return fmt.Errorf("the green run %s is not a bullet of its own with %q under it", r, tpcGreenLine)
}

// tpcP52: where E's entry records that Forge's test log holds no
// tools/harness-gate section, at most two gatetest-<sha7>- logs are committed
// and the newest passes P-124 (3); otherwise the green run's sub-bullets quote
// the root ok line.
func tpcP52(e []string, sha string, logs map[string]string) error {
	for _, l := range e {
		if tpcNoSection.MatchString(l) && tlpAffirms(l, "holds no") {
			ns := slices.Sorted(maps.Keys(logs))
			if len(ns) == 0 || len(ns) > 2 {
				return fmt.Errorf("E's log holds no tools/harness-gate section and %d gatetest- logs are committed", len(ns))
			}
			return tlaGatetest(logs[ns[len(ns)-1]], sha)
		}
	}
	for i, l := range e {
		if m := tlaTest.FindStringSubmatch(l); m != nil {
			for _, n := range e[i+1:] {
				if tpcIndent(n) <= len(m[1]) {
					break
				}
				if tlaRoot.MatchString(n) {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("no root ok line of tools/harness-gate is quoted under E's green run")
}

// tpcCoveredOnce: no test is in the cover tables of two candidates whose
// entries affirm their src/harness gate covered (P-125).
func tpcCoveredOnce(block string) error {
	seen := map[string]string{}
	for _, c := range tlaCandidates(block) {
		e := tlaEntry(block, c.hash)
		if !slices.ContainsFunc(e, func(l string) bool { return strings.Contains(l, "src/harness") && tlpAffirms(l, "covered (P-125)") }) {
			continue
		}
		own := map[string]bool{}
		for _, l := range e {
			if m := tpcRow.FindStringSubmatch(l); m != nil {
				own[m[1]] = true
			}
		}
		for t := range own {
			if o, ok := seen[t]; ok {
				return fmt.Errorf("%s is listed as covered on %s and %s", t, o, c.label)
			}
			seen[t] = c.label
		}
	}
	return nil
}

// mbDiff: the description names <mb> = git merge-base E origin/main in full, and
// from <mb> to E nothing under tools/harness-gate changes but cov, which adds
// no line and deletes only lines holding one of the keys.
func (c *tpcState) mbDiff(cov, k1, k2 string) error {
	mb, err := tlpGit("merge-base", c.s.e, "origin/main")
	if err != nil {
		return err
	}
	if mb = strings.TrimSpace(mb); !strings.Contains(c.s.body, "`"+mb+"`") {
		return fmt.Errorf("the description does not name <mb> %s", mb)
	}
	ns, err := tlpGit("diff", "--name-only", mb, c.s.e, "--", "tools/harness-gate")
	if err != nil {
		return err
	}
	for _, n := range tlpLines(ns) {
		if n != cov {
			return fmt.Errorf("from <mb> to E, %s changes", n)
		}
	}
	adds, dels, err := tlpU0(mb, c.s.e, cov)
	if err != nil {
		return err
	}
	for _, d := range dels {
		if !strings.Contains(d, k1) && !strings.Contains(d, k2) {
			return fmt.Errorf("from <mb> to E, %s loses %q", cov, d)
		}
	}
	if len(adds) > 0 {
		return fmt.Errorf("from <mb> to E, %s adds %q", cov, adds)
	}
	return nil
}

func tpcIndent(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }

func tpcSteps(ctx *godog.ScenarioContext, s *tlpState) {
	c := &tpcState{s: s}
	ctx.Step(`^E's entry in the "([^"]*)" block and H's committed p125- and gatetest- logs of E are read$`, c.read)
	ctx.Step(`^E's src/harness test gate is green under P-129 \(A2b\): no cover read under P-133 line, covered \(P-125\) claim, quoted --- FAIL: line, Forge kill message or p125- log of E, and one raw test log named as the run with "green under P-125 \(1\) \(P-129 \(A2\)\)" under it, beside at most one information only line naming the first run of a retry$`, c.green)
	ctx.Step(`^P-52 holds by the root ok line quoted under the green run, or, where the entry says Forge's log holds no tools/harness-gate section, by the newest of at most two committed gatetest- logs of E passing P-124 \(3\)$`, c.p52)
	ctx.Step(`^no test is in the cover tables of two candidates the block lists as covered \(P-125\)$`, c.coveredOnce)
	ctx.Step(`^the description names <mb>, E's merge base with origin/main, and from <mb> to E only "([^"]*)" changes under tools/harness-gate, adding no line and deleting only lines holding "([^"]*)" or "([^"]*)"$`, c.mbDiff)
}

func TestTpcGreenReadsR3sEntry(t *testing.T) {
	e := tlaR3Entry()
	if err := tpcGreen(e, tlaR3, []string{"gatetest-ff8ac42-x.txt"}); err != nil {
		t.Fatalf("R3's real entry: %v", err)
	}
	for name, bad := range map[string][]string{
		"a cover read under P-133 line": append(slices.Clone(e), "        - cover read under P-133"),
		"a covered claim":               append(slices.Clone(e), "        - `src/harness` test gate covered (P-125)"),
		"a quoted failing test":         append(slices.Clone(e), "          - `--- FAIL: TestX (1.00s)`"),
		"a kill message":                append(slices.Clone(e), "          - Line 9: `==== Forge: this command was killed at its 40-minute limit`"),
		"a second run log":              append(slices.Clone(e), "        - `test-36-1.log`"),
		"a second info line":            slices.Insert(slices.Clone(e), 3, "        - information only: test-35-2.log (P-129 (A2b))"),
		"an info line of another n":     append(append(slices.Clone(e[:3]), "        - information only: test-34-1.log (P-129 (A2b))"), e[4:]...),
		"an info line with a sub-line":  slices.Insert(slices.Clone(e), 4, "          - green under P-125 (1) (P-129 (A2))"),
		"no attestation":                append(slices.Clone(e[:5]), e[6]),
	} {
		if err := tpcGreen(bad, tlaR3, nil); err == nil {
			t.Errorf("an entry with %s passed", name)
		}
	}
	if err := tpcGreen(e, tlaR3, []string{"p125-26ce997-x.txt"}); err == nil {
		t.Error("a committed p125- log of a green E passed")
	}
	first := append(append(slices.Clone(e[:3]), "        - `test-35-1.log`"), e[5:]...)
	if err := tpcGreen(first, tlaR3, nil); err != nil {
		t.Errorf("a green first run with no retry: %v", err)
	}
}

func TestTpcP52NeedsTheRootLineUnderTheRunOrAGatetestLog(t *testing.T) {
	e := tlaR3Entry()
	if err := tpcP52(e, tlaR3, nil); err != nil {
		t.Fatalf("R3's real entry: %v", err)
	}
	if err := tpcP52(append(slices.Clone(e[:6]), "        "+e[6][10:]), tlaR3, nil); err == nil {
		t.Error("a root line beside the run, not under it, passed")
	}
	none := append(slices.Clone(e[:6]), "          - Forge's log holds no `tools/harness-gate` section.")
	gt := "command: GOWORK=off go -C tools/harness-gate test -count=1 ./...\ncommit: " + tlaR3 + "\ntree: clean\nstarted: a\nok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t1s\nended: b\nexit: 0\n"
	if err := tpcP52(none, tlaR3, map[string]string{"gatetest-26ce997-1.txt": "exit: 1\n", "gatetest-26ce997-2.txt": gt}); err != nil {
		t.Errorf("a passing newest gatetest- log: %v", err)
	}
	if err := tpcP52(none, tlaR3, map[string]string{"gatetest-26ce997-1.txt": gt, "gatetest-26ce997-2.txt": "exit: 1\n"}); err == nil {
		t.Error("a failing newest gatetest- log passed")
	}
	three := map[string]string{"gatetest-26ce997-1.txt": gt, "gatetest-26ce997-2.txt": gt, "gatetest-26ce997-3.txt": gt}
	if err := tpcP52(none, tlaR3, three); err == nil {
		t.Error("three gatetest- logs passed")
	}
}

func TestTpcCoveredOnceRejectsATestOnTwoCandidates(t *testing.T) {
	r, r2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	entry := func(l, h string) string {
		return "- **" + l + " `" + h + "`**, kind `repair (P-108 (5b))`\n  - `src/harness` test gate covered (P-125)\n  | 1 | `TestA` | x |\n"
	}
	if err := tpcCoveredOnce(entry("R", r) + "- **R2 `" + r2 + "`**, kind `repair (P-108 (5b))`\n  | 1 | `TestA` | x |\n"); err != nil {
		t.Fatalf("a test on one covered candidate: %v", err)
	}
	if err := tpcCoveredOnce(entry("R", r) + entry("R2", r2)); err == nil {
		t.Fatal("a test covered on two candidates passed")
	}
}
