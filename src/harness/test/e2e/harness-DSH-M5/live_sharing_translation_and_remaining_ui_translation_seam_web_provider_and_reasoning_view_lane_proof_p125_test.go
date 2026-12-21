//go:build e2e

package e2e

// Stage 10.2's scenario "E's gate evidence meets P-125" on its green branch
// (P-129 (A2b)), which is E 26ce9971's: its entry carries no "cover read
// under P-133" line, so the scenario "E's gate cover read under P-133 holds"
// reads E as its P-133 (5a) green candidate (tpc5a); a Forge kill message its
// green run quotes is tpcGreen's to place under the run and tpc5a's to judge.

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

var (
	tpcLog       = regexp.MustCompile(`\btest(?:-retry)?-(\d+)-\d+\.log\b`)
	tpcInfo      = regexp.MustCompile(`^(\s*)- information only: (test-(\d+)-\d+\.log) \(P-129 \(A2b\)\)$`)
	tpcNoSection = regexp.MustCompile("holds no `?(?:==== module )?tools/harness-gate`? section")
	tpcRow       = regexp.MustCompile("^\\s*\\| \\d+ \\| `(Test[A-Za-z0-9_]+)` \\| `([a-z0-9_/]+)` \\|")
	tpcHead      = regexp.MustCompile(`^\s*\| # \| Test \| Package \|`)
	// tpcQuote is a quoted failure line with its text: "`--- FAIL: TestX (1s)`",
	// "`FAIL\tgithub.com/...`" or "`panic: ...`"; a bare "`--- FAIL:`" or
	// "`FAIL`" naming the kind of line is not a quote.
	tpcQuote = regexp.MustCompile("`(?:--- FAIL: \\S|FAIL\\s+\\S|panic: \\S)[^`]*`")
	tpcStamp = regexp.MustCompile(`^(?:win|wsl)-[0-9a-f]{7}-(\d{8}T\d{4}Z)\.txt$`)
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

func (c *tpcState) p52() error { return tpcP52(c.entry, c.s.e, c.logs, c.names) }

func (c *tpcState) coveredOnce() error { return tpcCoveredOnce(c.block) }

func (c *tpcState) green5a(notGreen string) error { return tpc5a(c.entry, c.s.e, notGreen, c.names) }

// tpcGreen is P-129 (A2b)'s branch read on E's entry e: no "cover read under
// P-133" line, no covered (P-125) claim, no quoted --- FAIL: line and no
// p125-<sha7>- log among names; exactly one raw test log named outside
// "information only:" lines, as a bullet of its own with the attestation as
// its sub-bullet; at most one such line, only for a test-retry-<n> run and
// naming test-<n> with nothing under it; and any Forge kill message quoted
// only among the green run's own lines, where P-133 (5a) (tpc5a) reads it.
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
	var kills []int
	run, bullets := map[string]bool{}, 0
	for i, l := range e {
		t := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- ")), "`")
		switch {
		case t == "cover read under P-133":
			return fmt.Errorf("E's entry carries the line cover read under P-133")
		case strings.Contains(l, "src/harness") && tpcClaimed(l, "covered (P-125)"):
			return fmt.Errorf("E's entry lists its src/harness gate covered: %q", tlpTail(l))
		case tpcQuote.MatchString(l):
			return fmt.Errorf("E's entry quotes a failure line: %q", tlpTail(l))
		case strings.Contains(l, tpcKillText):
			kills = append(kills, i)
		}
		if m := tpcInfo.FindStringSubmatch(l); m != nil {
			infos = append(infos, info{m[2], m[3], i})
			continue
		}
		for _, m := range tpcLog.FindAllString(l, -1) {
			run[m] = true
		}
		if tlaTest.MatchString(l) {
			bullets++
		}
	}
	if len(run) != 1 || bullets != 1 || len(infos) > 1 {
		return fmt.Errorf("E's entry names raw test logs %v as runs in %d bullets and %d information only lines, want one log in one bullet and at most one such line", slices.Sorted(maps.Keys(run)), bullets, len(infos))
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
				end := i + 1
				for end < len(e) && tpcIndent(e[end]) > len(m[1]) {
					end++
				}
				for _, k := range kills {
					if k <= i || k >= end {
						return fmt.Errorf("a Forge kill message stands outside the green run %s's lines: %q", r, tlpTail(e[k]))
					}
				}
				return nil
			}
		}
	}
	return fmt.Errorf("the green run %s is not a bullet of its own with %q under it", r, tpcGreenLine)
}

// tpcP52: where E's entry records that Forge's test log holds no
// tools/harness-gate section, at most two gatetest-<sha7>- logs are committed,
// the newest passes P-124 (3) and every lane record of E among names has a
// <UTC> stamp later than its ended: line; otherwise the green run's
// sub-bullets quote the root ok line.
func tpcP52(e []string, sha string, logs map[string]string, names []string) error {
	for _, l := range e {
		if tpcNoSection.MatchString(l) && tlpAffirms(l, "holds no") {
			ns := slices.Sorted(maps.Keys(logs))
			if len(ns) == 0 || len(ns) > 2 {
				return fmt.Errorf("E's log holds no tools/harness-gate section and %d gatetest- logs are committed", len(ns))
			}
			newest := logs[ns[len(ns)-1]]
			if err := tlaGatetest(newest, sha); err != nil {
				return err
			}
			return tpcAfter(newest, sha, names)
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

// tpcAfter: each win- or wsl- record of E among names is stamped later
// than the gatetest- log's ended: line.
func tpcAfter(log, sha string, names []string) error {
	var ended time.Time
	for _, l := range tlpLines(log) {
		if v, ok := strings.CutPrefix(l, "ended: "); ok {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
			if err != nil {
				return fmt.Errorf("the gatetest- log's ended: line %q: %v", l, err)
			}
			ended = t
		}
	}
	if ended.IsZero() {
		return fmt.Errorf("the gatetest- log has no ended: line")
	}
	for _, n := range names {
		m := tpcStamp.FindStringSubmatch(n)
		if m == nil || !strings.Contains(n, "-"+sha[:7]+"-") {
			continue
		}
		t, err := time.Parse("20060102T1504Z", m[1])
		if err != nil || !t.After(ended.Truncate(time.Minute)) {
			return fmt.Errorf("lane record %s is not stamped after the gatetest- log ended %s (%v)", n, ended.Format(time.RFC3339), err)
		}
	}
	return nil
}

// tpcCovers is the candidate's cover table: the rows of the "| # | Test |
// Package |" table under its "- **Cover (P-125 ..." heading that reads
// **`covered (P-125)`**, as "<package> <test>". Every line's claim is checked
// first, table or not: an entry that affirms covered (P-125) with no such
// heading and table, a src/harness line that both claims and denies it, or one
// that denies it beside a cover table is an error.
func tpcCovers(e []string) ([]string, error) {
	var rows []string
	found := false
	for i, l := range e {
		t := strings.TrimSpace(l)
		if found || !strings.HasPrefix(t, "- **Cover (P-125") || !strings.Contains(t, "**`covered (P-125)`**") {
			continue
		}
		found = true
		in := false
		for _, n := range e[i+1:] {
			if tpcIndent(n) <= tpcIndent(l) {
				break
			}
			if tpcHead.MatchString(n) {
				in = len(rows) == 0
				continue
			}
			if m := tpcRow.FindStringSubmatch(n); in && m != nil {
				rows = append(rows, m[2]+" "+m[1])
			} else if in && len(rows) > 0 {
				break
			}
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("the cover heading %q has no | # | Test | Package | table under it", tlpTail(l))
		}
	}
	for _, l := range e {
		yes, no := tlpClaims(l, "covered (P-125)")
		if !found && yes && !no {
			return nil, fmt.Errorf("the entry affirms covered (P-125) with no cover heading: %q", tlpTail(l))
		}
		if no && (yes || found) && strings.Contains(l, "src/harness") {
			return nil, fmt.Errorf("the entry both claims and denies covered (P-125): %q", tlpTail(l))
		}
	}
	return rows, nil
}

// tpcCoveredOnce: no test of a package is in the cover tables of two
// candidates.
func tpcCoveredOnce(block string) error {
	seen := map[string]string{}
	for _, c := range tlaCandidates(block) {
		rows, err := tpcCovers(tlaEntry(block, c.hash))
		if err != nil {
			return fmt.Errorf("%s: %w", c.label, err)
		}
		for _, t := range rows {
			if o, ok := seen[t]; ok && o != c.label {
				return fmt.Errorf("%s is listed as covered on %s and %s", t, o, c.label)
			}
			seen[t] = c.label
		}
	}
	return nil
}

// Forge's in-log kill-and-rerun message, its (5a) record under the green run
// ("line <n>: `<message>`", the message verbatim from its opening to its
// closing words), and (5a)'s two attestation lines.
const (
	tpcKillText = "==== Forge: this command was killed"
	tpcCounted  = "- counted part: no panic, build or setup failure, or kill message (P-133 (1))"
	tpcKilled   = "- killed part: no failure (P-133 (5a))"
)

var tpcKillLine = regexp.MustCompile("^\\s*- [Ll]ine [1-9]\\d*: `==== Forge: this command was killed at its [^`]*the result below is the one that counts\\. ====`$")

// tpcClaimed: l claims phrase at least once, even if it also denies it.
func tpcClaimed(l, phrase string) bool {
	yes, _ := tlpClaims(l, phrase)
	return yes
}

// tpc5a is P-133 (5a)'s green candidate on E's entry e: E is not notGreen
// (R, which (5a) says is not green), carries no "cover read under P-133"
// line and has no p125- log. Where its green run (the last raw test log
// bullet) quotes a Forge kill message, the lines under that run's name hold
// exactly one record of it, "line <n>: `<message>`" with the message whole,
// the counted-part attestation of (1c) and "killed part: no failure (P-133
// (5a))"; no kill message, attestation or killed-part line stands elsewhere,
// and with no kill message neither (5a) line appears.
func tpc5a(e []string, sha, notGreen string, names []string) error {
	if strings.HasPrefix(sha, notGreen) {
		return fmt.Errorf("E is %s, which P-133 (5a) says is not green", notGreen)
	}
	for _, n := range names {
		if strings.HasPrefix(n, "p125-"+sha[:7]+"-") {
			return fmt.Errorf("a cover log %s of E is committed", n)
		}
	}
	run := -1
	for i, l := range e {
		if strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- ")), "`") == "cover read under P-133" {
			return fmt.Errorf("E's entry carries cover read under P-133")
		}
		if tlaTest.MatchString(l) {
			run = i
		}
	}
	end := run + 1
	for run >= 0 && end < len(e) && tpcIndent(e[end]) > tpcIndent(e[run]) {
		end++
	}
	count := map[string]int{}
	for i, l := range e {
		t := strings.TrimSpace(l)
		kind := ""
		switch {
		case strings.Contains(l, tpcKillText):
			kind = "kill"
			if !tpcKillLine.MatchString(l) {
				return fmt.Errorf("the kill message is not recorded as line <n>: with its text whole: %q", tlpTail(l))
			}
		case t == tpcCounted:
			kind = "counted"
		case t == tpcKilled:
			kind = "killed"
		case strings.Contains(l, "counted part:") || strings.Contains(l, "killed part:"):
			return fmt.Errorf("a part line is not (5a)'s exact attestation: %q", tlpTail(l))
		default:
			continue
		}
		if run < 0 || i <= run || i >= end {
			return fmt.Errorf("%q stands outside the green run's lines", tlpTail(l))
		}
		count[kind]++
	}
	if count["kill"] == 0 && (count["counted"] > 0 || count["killed"] > 0) {
		return fmt.Errorf("the green run carries (5a)'s attestations with no kill message")
	}
	if count["kill"] > 0 && (count["kill"] != 1 || count["counted"] != 1 || count["killed"] != 1) {
		return fmt.Errorf("the green run's kill message has %d records, %d (1c) attestations and %d killed-part lines, want one each", count["kill"], count["counted"], count["killed"])
	}
	return nil
}

// mbDiff: the description names <mb> = git merge-base E origin/main in full, and
// from <mb> to E nothing under tools/harness-gate changes but cov, which adds
// no line and deletes at most its soffice and key entry lines, each once.
func (c *tpcState) mbDiff(cov, soffice, key string) error {
	mb, err := tlpGit("merge-base", c.s.e, "origin/main")
	if err != nil {
		return err
	}
	if mb = strings.TrimSpace(mb); !strings.Contains(c.s.body, "`"+mb+"`") {
		return fmt.Errorf("the description does not name <mb> %s", mb)
	}
	if _, err := tlpGateRange(mb, c.s.e, cov, soffice, key); err != nil {
		return fmt.Errorf("<mb>..E: %w", err)
	}
	return nil
}

func tpcIndent(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }

func tpcSteps(ctx *godog.ScenarioContext, s *tlpState) {
	c := &tpcState{s: s}
	ctx.Step(`^E's entry in the "([^"]*)" block and H's committed p125- and gatetest- logs of E are read$`, c.read)
	ctx.Step(`^E's src/harness test gate is green under P-129 \(A2b\): no cover read under P-133 line, covered \(P-125\) claim, quoted --- FAIL: line, Forge kill message outside the green run's lines or p125- log of E, and one raw test log named as the run with "green under P-125 \(1\) \(P-129 \(A2\)\)" under it, beside at most one information only line naming the first run of a retry$`, c.green)
	ctx.Step(`^P-52 holds by the root ok line quoted under the green run, or, where the entry says Forge's log holds no tools/harness-gate section, by the newest of at most two committed gatetest- logs of E passing P-124 \(3\)$`, c.p52)
	ctx.Step(`^no test is in the cover tables of two candidates the block lists as covered \(P-125\)$`, c.coveredOnce)
	ctx.Step(`^the description names <mb>, E's merge base with origin/main, and from <mb> to E only "([^"]*)" changes under tools/harness-gate, adding no line and deleting at most its "([^"]*)" line and its "([^"]*)" entry line, each once$`, c.mbDiff)
	ctx.Step(`^E is green as P-133 \(5a\) defines it: not "([0-9a-f]+)", no cover read under P-133 line or p125- log, and any kill message its green run quotes stands under that run's name with its line, the \(1c\) attestation and "killed part: no failure \(P-133 \(5a\)\)"$`, c.green5a)
}

func TestTpcGreenReadsR3sEntry(t *testing.T) {
	e := tlaR3Entry()
	if err := tpcGreen(e, tlaR3, []string{"gatetest-ff8ac42-x.txt"}); err != nil {
		t.Fatalf("R3's real entry: %v", err)
	}
	for name, bad := range map[string][]string{
		"a cover read under P-133 line":  append(slices.Clone(e), "        - cover read under P-133"),
		"a covered claim":                append(slices.Clone(e), "        - `src/harness` test gate covered (P-125)"),
		"a quoted failing test":          append(slices.Clone(e), "          - `--- FAIL: TestX (1.00s)`"),
		"a kill message outside the run": slices.Insert(slices.Clone(e), 3, "          - line 9: `"+tpcKill+"`"),
		"a second run log":               append(slices.Clone(e), "        - `test-36-1.log`"),
		"a second info line":             slices.Insert(slices.Clone(e), 3, "        - information only: test-35-2.log (P-129 (A2b))"),
		"an info line of another n":      append(append(slices.Clone(e[:3]), "        - information only: test-34-1.log (P-129 (A2b))"), e[4:]...),
		"an info line with a sub-line":   slices.Insert(slices.Clone(e), 4, "          - green under P-125 (1) (P-129 (A2))"),
		"no attestation":                 append(slices.Clone(e[:5]), e[6]),
		"the run named in two bullets":   append(slices.Clone(e), "        - `test-retry-35-639333129522149397.log`"),
		"a quoted FAIL package line":     append(slices.Clone(e), "          - `FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/x 1.0s`"),
		"a quoted panic":                 append(slices.Clone(e), "          - `panic: boom`"),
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
	if err := tpcP52(e, tlaR3, nil, nil); err != nil {
		t.Fatalf("R3's real entry: %v", err)
	}
	if err := tpcP52(append(slices.Clone(e[:6]), "        "+e[6][10:]), tlaR3, nil, nil); err == nil {
		t.Error("a root line beside the run, not under it, passed")
	}
	none := append(slices.Clone(e[:6]), "          - Forge's log holds no `tools/harness-gate` section.")
	gt := "command: GOWORK=off go -C tools/harness-gate test -count=1 ./...\ncommit: " + tlaR3 + "\ntree: clean\nstarted: 2026-12-19T18:00:07Z\nok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t1s\nended: 2026-12-19T18:07:27Z\nexit: 0\n"
	if err := tpcP52(none, tlaR3, map[string]string{"gatetest-26ce997-1.txt": "exit: 1\n", "gatetest-26ce997-2.txt": gt}, nil); err != nil {
		t.Errorf("a passing newest gatetest- log: %v", err)
	}
	if err := tpcP52(none, tlaR3, map[string]string{"gatetest-26ce997-1.txt": gt, "gatetest-26ce997-2.txt": "exit: 1\n"}, nil); err == nil {
		t.Error("a failing newest gatetest- log passed")
	}
	three := map[string]string{"gatetest-26ce997-1.txt": gt, "gatetest-26ce997-2.txt": gt, "gatetest-26ce997-3.txt": gt}
	if err := tpcP52(none, tlaR3, three, nil); err == nil {
		t.Error("three gatetest- logs passed")
	}
	one := map[string]string{"gatetest-26ce997-1.txt": gt}
	if err := tpcP52(none, tlaR3, one, []string{"win-26ce997-20261219T1811Z.txt", "wsl-7a96e67-20261219T1700Z.txt"}); err != nil {
		t.Errorf("a lane record after the gatetest- log: %v", err)
	}
	if err := tpcP52(none, tlaR3, one, []string{"win-26ce997-20261219T1807Z.txt"}); err == nil {
		t.Error("a lane record stamped before the gatetest- log ended passed")
	}
}

func TestTpcCoveredOnceReadsTheCoverTableUnderItsHeading(t *testing.T) {
	r, r2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	entry := func(l, h, row string) string {
		return "  - **" + l + " `" + h + "`**, kind `repair (P-108 (5b))`. It is **`covered (P-125)`**.\n" +
			"    - **Cover (P-125 (2) as P-133 (1) to (3) read it), run from iteration 28**: **`covered (P-125)`**, `cover read under P-133`.\n" +
			"      - (e) holds.\n" +
			"        | # | Test | Package | Part failed in | Class | `-count` |\n        |---|---|---|---|---|---|\n" + row +
			"      - Result: all pass.\n        | # | Test | `-count` |\n        |---|---|---|\n        | 1 | `TestB` | 6 |\n"
	}
	rowA := "        | 1 | `TestA` | `agent/driver` | killed part | (d3) | 6 |\n"
	if err := tpcCoveredOnce(entry("R", r, rowA) + entry("R2", r2, "        | 1 | `TestA` | `ui/msg` | retry | (d2) | 3 |\n")); err != nil {
		t.Fatalf("one test name in two packages: %v", err)
	}
	if rows, err := tpcCovers(tlpLines(entry("R", r, rowA))); err != nil || !slices.Equal(rows, []string{"agent/driver TestA"}) {
		t.Fatalf("R's cover rows read as %q (%v)", rows, err)
	}
	if err := tpcCoveredOnce(entry("R", r, rowA) + entry("R2", r2, rowA)); err == nil {
		t.Fatal("a test covered on two candidates passed")
	}
	for name, e := range map[string]string{
		"a claim with no cover heading":  "  - **R `" + r + "`**: `src/harness` test gate **`covered (P-125)`**\n        | 1 | `TestA` | `agent/driver` |\n",
		"a table with no Package column": strings.Replace(entry("R", r, "        | 1 | `TestA` | 6 |\n"), "| Package ", "", 1),
		"a heading with no table":        "  - **R `" + r + "`**\n    - **Cover (P-125 (2))**: **`covered (P-125)`**\n      - no table\n",
		"a table and a denial after it":  entry("R", r, rowA) + "    - `src/harness` test gate: not `covered (P-125)`; green under P-125 (1)\n",
		"a table and a denial before it": strings.Replace(entry("R", r, rowA), "It is **`covered (P-125)`**.", "Its `src/harness` test gate is never `covered (P-125)`.", 1),
	} {
		if _, err := tpcCovers(tlpLines(e)); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	if rows, err := tpcCovers([]string{"- **G**: G is never `covered (P-125)` (P-129 (A1))"}); err != nil || rows != nil {
		t.Errorf("a negated claim read as %q (%v)", rows, err)
	}
}

func TestTpc5aChecksTheGreenCandidate(t *testing.T) {
	e := tlaR3Entry()
	if err := tpc5a(e, tlaR3, "7a96e675", nil); err != nil {
		t.Fatalf("R3's real entry: %v", err)
	}
	if err := tpc5a(e, "7a96e67525d305c586f088d59a9113020236f0c0", "7a96e675", nil); err == nil {
		t.Error("R 7a96e675 passed as green")
	}
	if err := tpc5a(e, tlaR3, "7a96e675", []string{"p125-26ce997-x.txt"}); err == nil {
		t.Error("a green E with a p125- log passed")
	}
}

// tpcKill is Forge's in-log kill-and-rerun message, whole.
const tpcKill = "==== Forge: this command was killed at its 40-minute limit and run again; the result below is the one that counts. ===="

// A green run whose log holds a kill message passes tpcGreen and tpc5a
// together only with (5a)'s three lines under its name; each departure fails
// at least one of the two steps the feature runs on E.
func TestTpcGreenAnd5aReadAKilledGreenRunTogether(t *testing.T) {
	e := tlaR3Entry()
	kill := "          - line 9: `" + tpcKill + "`"
	att := "          - counted part: no panic, build or setup failure, or kill message (P-133 (1))"
	killed := "          - killed part: no failure (P-133 (5a))"
	both := func(e []string, sha string) error {
		if err := tpcGreen(e, sha, nil); err != nil {
			return err
		}
		return tpc5a(e, sha, "7a96e675", nil)
	}
	ok := append(slices.Clone(e[:6]), kill, att, killed, e[6])
	if err := both(ok, tlaR3); err != nil {
		t.Fatalf("a killed green run with (5a)'s lines under it: %v", err)
	}
	if err := both(e, tlaR3); err != nil {
		t.Fatalf("R3's real entry: %v", err)
	}
	for name, bad := range map[string][]string{
		"no killed-part line":            append(slices.Clone(e[:6]), kill, att, e[6]),
		"no (1c) attestation":            append(slices.Clone(e[:6]), kill, killed, e[6]),
		"a failure in the killed part":   append(slices.Clone(e[:6]), kill, att, killed, "          - `--- FAIL: TestX (1.00s)`", e[6]),
		"a reworded killed-part line":    append(slices.Clone(e[:6]), kill, att, "          - killed part: no failures (P-133 (5a))", e[6]),
		"a truncated kill message":       append(slices.Clone(e[:6]), "          - line 9: `==== Forge: this command was killed at its 40-minute limit`", att, killed, e[6]),
		"a kill message with no line":    append(slices.Clone(e[:6]), "          - `"+tpcKill+"`", att, killed, e[6]),
		"two kill records":               append(slices.Clone(e[:6]), kill, kill, att, killed, e[6]),
		"(5a)'s lines with no kill":      append(slices.Clone(e[:6]), att, killed, e[6]),
		"the kill under the info line":   append(slices.Insert(slices.Clone(e), 4, kill), att, killed),
		"the kill under the build line":  append(slices.Insert(slices.Clone(e), 3, kill), att, killed),
		"the attestation under the info": append(slices.Insert(slices.Clone(e[:6]), 4, att), kill, killed, e[6]),
	} {
		if err := both(bad, tlaR3); err == nil {
			t.Errorf("an entry with %s passed both steps", name)
		}
	}
	if err := both(ok, "7a96e67525d305c586f088d59a9113020236f0c0"); err == nil {
		t.Error("R 7a96e675 passed as a killed green run")
	}
}

func TestTlpDeletesOnceRejectsRepeatsAndOthers(t *testing.T) {
	const so, key = "testkit/fakesoffice/cmd/soffice", "src/harness/internal/ui/transcript"
	pin := "\t\"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript\": 84,"
	sof := "\t\"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice/cmd/soffice\": 44,"
	if err := tlpDeletesOnce(nil, []string{pin, sof}, so, key); err != nil {
		t.Fatalf("each line once: %v", err)
	}
	for name, d := range map[string][]string{
		"the pin twice":             {pin, pin},
		"the soffice twice":         {sof, sof},
		"another line":              {"\t\"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg\": 80,"},
		"a comment holding the key": {"// src/harness/internal/ui/transcript is pinned"},
	} {
		if tlpDeletesOnce(nil, d, so, key) == nil {
			t.Errorf("%s passed", name)
		}
	}
	if tlpDeletesOnce([]string{pin}, nil, so, key) == nil {
		t.Error("an added line passed")
	}
}
