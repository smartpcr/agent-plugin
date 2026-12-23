//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Readers and judges of Stage 17.1's evidence. The judges are pure functions of the text
// they are given, so TestClp* can hand them broken evidence.

const (
	clpMod       = "github.com/smartpcr/agent-plugin/"
	clpAsideText = ", set aside, see *Other failures seen (P-194)*"
)

// clpPR is one PR read live, its description rebuilt by P-87 (3) (a) to (c).
type clpPR struct {
	n, head, body string
	md            *plpMD
}

var clpPointerRE = regexp.MustCompile(`^Evidence comment (\d+): (.*)$`)

// clpPointer is P-87 (3) (b)'s check of one pointer line's comment.
func clpPointer(pr, id, heading string, c clpComment) error {
	switch {
	case strconv.FormatInt(c.ID, 10) != id:
		return fmt.Errorf("evidence comment %s: GitHub returned comment %d", id, c.ID)
	case !strings.HasSuffix(c.IssueURL, "/issues/"+pr):
		return fmt.Errorf("evidence comment %s: it belongs to %s, not to PR #%s", id, c.IssueURL, pr)
	case heading == "" || !strings.HasPrefix(m5bvLF(c.Body), heading):
		return fmt.Errorf("evidence comment %s: its body does not begin %q", id, heading)
	}
	return nil
}

type clpComment struct {
	ID       int64  `json:"id"`
	IssueURL string `json:"issue_url"`
	Body     string `json:"body"`
}

func clpDescribe(n string) (*clpPR, error) {
	out, err := m5bvGh("pr", "view", n, "--repo", m5bvRepo, "--json", "body,headRefOid")
	if err != nil {
		return nil, err
	}
	var v struct{ Body, HeadRefOid string }
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, err
	}
	lines := plpLines(m5bvLF(v.Body))
	errs := make([]error, len(lines))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, l := range lines {
		m := clpPointerRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			o, err := m5bvGh("api", "repos/"+m5bvRepo+"/issues/comments/"+m[1])
			var c clpComment
			if err == nil {
				err = json.Unmarshal([]byte(o), &c)
			}
			if err == nil {
				err = clpPointer(n, m[1], m[2], c)
			}
			if err != nil {
				errs[i] = fmt.Errorf("PR #%s line %d: %w", n, i+1, err)
				return
			}
			lines[i] = strings.TrimRight(m5bvLF(c.Body), "\n")
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	body := strings.Join(lines, "\n")
	return &clpPR{n: n, head: v.HeadRefOid, body: body, md: plpParseMD(body)}, nil
}

// block is the text of the "### <name>" section, runs of blanks and tabs made one space:
// the PR quotes a record's tabs as spaces.
func (p *clpPR) block(name string) (string, error) {
	from, to, err := p.md.block(name)
	if err != nil {
		return "", fmt.Errorf("PR #%s: %w", p.n, err)
	}
	return clpFlat(strings.Join(p.md.lines[from:to], "\n")), nil
}

func clpFlat(s string) string { return regexp.MustCompile(`[ \t]+`).ReplaceAllString(s, " ") }

// The gate record.

type clpGate struct {
	from, to int // line indexes of the gate's header and result lines
	pass     bool
}

type clpRec struct {
	name, lane, commit string
	lines              []string
	clean, sealed      bool
	exit               string
	ran                int
	gates              map[string]*clpGate
}

var (
	clpGateRE   = regexp.MustCompile(`^harness-gate: gate (\d+)/(\d+) (\S+) -- `)
	clpResultRE = regexp.MustCompile(`^harness-gate: (PASS|FAIL) (\S+) \(`)
	clpFailRE   = regexp.MustCompile(`^--- FAIL: (\S+) \(`)
	clpPkgRE    = regexp.MustCompile(`^FAIL\t(\S+)`)
	clpBinRE    = regexp.MustCompile(`^FAIL \S+: (\S+)\.test$`)
	clpP95RE    = regexp.MustCompile(`^\s+budget_test\.go:\d+: p95 = \S+ over \d+ searches, over the budget of 3s$`)
	clpBrokenRE = regexp.MustCompile(`^panic:|^fatal error:|WARNING: DATA RACE|\[build failed\]|\[setup failed\]|remove its CoverageDebt entry$`)
)

func clpParseRec(name, text string) *clpRec {
	r := &clpRec{name: name, lines: plpLines(text), sealed: plpSealed([]byte(text)), gates: map[string]*clpGate{}}
	r.lane, _, _ = strings.Cut(name, "-")
	open := -1
	for i, l := range r.lines {
		switch {
		case i < 10 && strings.HasPrefix(l, "commit: "):
			r.commit = l[len("commit: "):]
		case i < 10 && strings.HasPrefix(l, "tree: clean"):
			r.clean = true
		case strings.HasPrefix(l, "exit: "):
			r.exit = l[len("exit: "):]
		case clpGateRE.MatchString(l):
			open = i
			r.ran++
		case open >= 0:
			if m := clpResultRE.FindStringSubmatch(l); m != nil && clpGateRE.FindStringSubmatch(r.lines[open])[3] == m[2] {
				r.gates[m[2]] = &clpGate{from: open, to: i, pass: m[1] == "PASS"}
				open = -1
			}
		}
	}
	return r
}

// whole checks what a complete record of E shows whatever its gates did.
func (r *clpRec) whole(e string) []string {
	c := &m5bvChk{}
	c.must(r.commit == e, "%s: commit %s, want E %s", r.name, r.commit, e)
	c.must(r.clean, "%s: no `tree: clean` line", r.name)
	c.must(r.sealed, "%s: its sha256 line is not the hash of the lines before it", r.name)
	c.must(r.ran == 14 && len(r.gates) == 14, "%s: %d gates started and %d ended, want 14 of each", r.name, r.ran, len(r.gates))
	return c.bad
}

// line is the index and text of the only line of the gate's section re matches.
func (r *clpRec) line(gate, re string) (int, string) {
	g := r.gates[gate]
	if g == nil {
		return -1, ""
	}
	x := regexp.MustCompile(re)
	at := -1
	for i := g.from; i < g.to; i++ {
		if x.MatchString(r.lines[i]) {
			if at >= 0 {
				return -1, ""
			}
			at = i
		}
	}
	if at < 0 {
		return -1, ""
	}
	return at, r.lines[at]
}

// quote is how a block quotes line i of the record.
func (r *clpRec) quote(i int) string { return clpFlat(fmt.Sprintf("%d `%s`", i+1, r.lines[i])) }

// clpFailure is one top-level failing test of a gate of a record.
type clpFailure struct {
	gate, test, pkg string
	at              int
}

func (f clpFailure) dir() string { return strings.TrimPrefix(f.pkg, clpMod) }

// failures lists the failing tests of the record's failed gates. bad holds each failure
// no failing test explains, which P-194 can never set aside.
func (r *clpRec) failures() (fs []clpFailure, bad []string) {
	for name, g := range r.gates {
		if g.pass {
			continue
		}
		var here []clpFailure
		claimed, bin := map[string]bool{}, ""
		for i := g.from + 1; i < g.to; i++ {
			l := r.lines[i]
			if m := clpBinRE.FindStringSubmatch(l); m != nil {
				bin = m[1]
				claimed[bin] = claimed[bin] || false
			} else if m := clpFailRE.FindStringSubmatch(l); m != nil {
				pkg := bin
				for j := i + 1; pkg == "" && j < g.to; j++ {
					if p := clpPkgRE.FindStringSubmatch(r.lines[j]); p != nil {
						pkg = p[1]
					}
				}
				here = append(here, clpFailure{gate: name, test: m[1], pkg: pkg, at: i})
				claimed[pkg] = true
			} else if m := clpPkgRE.FindStringSubmatch(l); m != nil {
				claimed[m[1]] = claimed[m[1]] || false
			}
			if clpBrokenRE.MatchString(l) {
				bad = append(bad, fmt.Sprintf("%s:%d: %q is no failing test, so P-194 cannot set it aside", r.name, i+1, l))
			}
		}
		for pkg, ok := range claimed {
			if !ok || pkg == "" {
				bad = append(bad, fmt.Sprintf("%s: gate %s failed in package %q with no failing test named", r.name, name, pkg))
			}
		}
		// The gate's own summary: anything it adds beyond failing tests, such as a package
		// under its coverage floor, is a failure of its own.
		n := 0
		for i := g.to + 1; i < len(r.lines) && !strings.HasPrefix(r.lines[i], "harness-gate: "); i++ {
			_, list, ok := strings.Cut(r.lines[i], "failing tests: ")
			if !ok {
				bad = append(bad, fmt.Sprintf("%s:%d: gate %s also failed by %q", r.name, i+1, name, r.lines[i]))
				continue
			}
			n++
			for _, t := range strings.Split(list, ", ") {
				top, _, _ := strings.Cut(t, "/")
				if !slices.ContainsFunc(here, func(f clpFailure) bool { return f.test == top }) {
					bad = append(bad, fmt.Sprintf("%s:%d: failing test %s has no `--- FAIL` line", r.name, i+1, t))
				}
			}
		}
		if len(here) == 0 || n == 0 {
			bad = append(bad, fmt.Sprintf("%s: gate %s failed and names no failing test", r.name, name))
		}
		fs = append(fs, here...)
	}
	slices.SortFunc(fs, func(a, b clpFailure) int { return a.at - b.at })
	return fs, bad
}

// clpAgain ends the key of a section whose `run: ` line another section has too.
const clpAgain = " (again)"

// clpSections splits an `alone-` file or a fence of quoted runs by its `run: ` lines.
func clpSections(lines []string) map[string][]string {
	m, cur := map[string][]string{}, ""
	for _, l := range lines {
		if strings.HasPrefix(l, "run: ") {
			cur = l[len("run: "):]
			if m[cur] != nil {
				cur += clpAgain
			}
		}
		if cur != "" {
			m[cur] = append(m[cur], l)
		}
	}
	return m
}

// clpAlone is P-194 (8): the test passed alone 3 of 3 on E.
func clpAlone(f clpFailure, sec []string, e string) error {
	if sec == nil {
		return fmt.Errorf("%s %s: no alone run", f.gate, f.test)
	}
	pass, ended := 0, false
	ok := false
	for _, l := range sec {
		pass += strings.Count(l, "--- PASS: "+f.test+" (")
		if f.gate == "coverage" {
			ok = ok || l == "PASS"
		} else {
			ok = ok || strings.HasPrefix(l, "ok  \t"+f.pkg+"\t")
		}
		ended = ended || l == "exit: 0"
		if regexp.MustCompile(`^\s*--- (FAIL|SKIP)|^FAIL|^panic:`).MatchString(l) {
			return fmt.Errorf("%s %s: its alone run holds %q", f.gate, f.test, l)
		}
	}
	cmds := strings.Join(sec, "\n")
	switch {
	case !slices.Contains(sec, "commit: "+e) || !slices.Contains(sec, "tree: clean"):
		return fmt.Errorf("%s %s: its alone run is not on a clean tree of E", f.gate, f.test)
	case !strings.Contains(cmds, "count=3") || !strings.Contains(cmds, "^"+f.test+"$"):
		return fmt.Errorf("%s %s: its alone run is not three runs of that one test", f.gate, f.test)
	case pass != 3 || !ok || !ended:
		return fmt.Errorf("%s %s: alone it passed %d of 3 (package ok %v, exit 0 %v)", f.gate, f.test, pass, ok, ended)
	}
	return nil
}

// clpAside judges every failure of r by P-194 (2), (3) and (11). file gives the test
// file that declares a failure's test at E, and owned is E's own diff.
func clpAside(r *clpRec, alone map[string][]string, e string, owned map[string]bool, file func(clpFailure) (string, error), block string) ([]clpFailure, []string) {
	fs, bad := r.failures()
	for k := range alone {
		if strings.HasSuffix(k, clpAgain) {
			bad = append(bad, fmt.Sprintf("alone-%s: %s: more than one section", r.name, strings.TrimSuffix(k, clpAgain)))
		}
	}
	for _, f := range fs {
		src, err := file(f)
		if err != nil {
			bad = append(bad, err.Error())
			continue
		}
		if owned[src] {
			bad = append(bad, fmt.Sprintf("%s: %s is in E's own diff, so %s is owned", r.name, src, f.test))
		}
		head := fmt.Sprintf("- **`%s`: `%s`** (`%s`)", f.gate, f.test, src)
		_, entry, ok := strings.Cut(block, head)
		entry, _, _ = strings.Cut(entry, "\n- **")
		if !ok || !strings.Contains(entry, r.quote(f.at)) {
			bad = append(bad, fmt.Sprintf("the P-194 block has no entry %q quoting line %d of %s", head, f.at+1, r.name))
		}
		if f.gate == "budget" && f.test == "TestBudgetDirSourceFirstMatches" && clpPending(r, f) {
			if !strings.Contains(entry, "pending (P-153 (2))") {
				bad = append(bad, "the P-194 block does not mark the search budget pending (P-153 (2))")
			}
			continue
		}
		if err := clpAlone(f, alone[f.gate+" "+f.test], e); err != nil {
			bad = append(bad, r.name+": "+err.Error())
		}
	}
	return fs, bad
}

// clpPending is P-194 (3): every failing subtest of the budget is over its p95 budget.
func clpPending(r *clpRec, f clpFailure) bool {
	subs, p95 := 0, 0
	for i := f.at + 1; i < len(r.lines) && !strings.HasPrefix(r.lines[i], "FAIL"); i++ {
		if strings.Contains(r.lines[i], "--- FAIL: ") {
			subs++
		}
		if clpP95RE.MatchString(r.lines[i]) {
			p95++
		}
	}
	return p95 > 0 && p95 == max(subs, 1)
}

// The launcher log and the tagged-provider transcript.

// clpLaunch checks an outer launcher log: sealed, one lock line for the lane lock, one
// acquisition, and exactly the hold line and exit given.
func clpLaunch(name, text, hold, exit string) []string {
	c := &m5bvChk{}
	ls := plpLines(text)
	with := func(p string) (out []string) {
		for _, l := range ls {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
			}
		}
		return out
	}
	c.must(plpSealed([]byte(text)), "%s: not sealed", name)
	c.must(slices.Equal(with("lanerun: lock "), []string{`lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`}), "%s: lock lines %q", name, with("lanerun: lock "))
	a := with("lanerun: acquired after ")
	c.must(len(a) == 1 && strings.HasSuffix(a[0], " s"), "%s: acquired lines %q, want one", name, a)
	c.must(slices.Equal(with("lanerun: hold "), []string{"lanerun: hold " + hold}), "%s: hold lines %q, want one, %q", name, with("lanerun: hold "), hold)
	c.must(slices.Equal(with("lanerun: exit "), []string{"lanerun: exit " + exit}), "%s: exit lines %q, want one, exit %s", name, with("lanerun: exit "), exit)
	q := regexp.MustCompile(`(?m)^lanerun: queue \S+ head \S+$`).FindAllString(text, -1)
	c.must(len(q) == 1, "%s: queue lines %q, want one", name, q)
	return c.bad
}

var clpTested = []string{"internal/llm/provider/bedrock", "internal/llm/provider/vertex", "internal/llm/provider/azureentra", "internal/testkit/cloudcred", "internal/boot/builtin"}

// clpTagged checks a tagged-provider transcript on its own text: P-121 (2)'s result
// conditions and P-163 (6) (c') (iv)'s pass. pkgs is the go list output.
func clpTagged(lane, name, text, e string, pkgs []string) (log string, bad []string) {
	c := &m5bvChk{}
	ls := plpLines(text)
	at := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "invocation: ") })
	if at < 0 {
		return "", []string{name + ": no invocation line"}
	}
	inv, run := ls[at], ls[at+1:] // the script above it only echoes these lines' text
	for _, w := range []string{" lanerun ", ` --lock C:\ProgramData\dsh-lanes\lanes.lock `, " --ticket " + e[:7] + "-" + lane + " ", " --wait 0s ", " --hold 30m "} {
		c.must(strings.Contains(inv, w), "%s: the invocation line lacks %q", name, w)
	}
	if m := regexp.MustCompile(` --log \S*\\([^\\ ]+\.txt) `).FindStringSubmatch(inv); m != nil {
		log = m[1]
	} else {
		c.failf("%s: the invocation line names no --log", name)
	}
	for _, w := range []string{"commit: " + e, "tree: clean", "launcher exit: 0", "launcher log present: True"} {
		c.must(slices.Contains(run, w), "%s: no line %q", name, w)
	}
	step := slices.IndexFunc(run, func(l string) bool { return strings.HasPrefix(l, "step 5: ") })
	if step < 0 {
		c.failf("%s: no step 5 line, so no test ran", name)
	} else {
		c.must(strings.Contains(run[step], "-tags=dsh_bedrock,dsh_vertex,dsh_azure "), "%s: step 5 lacks the three tags", name)
		for _, p := range clpTested {
			c.must(strings.Contains(run[step], " ./"+p+"/..."), "%s: step 5 lacks ./%s/...", name, p)
		}
	}
	for _, l := range ls {
		if regexp.MustCompile(`^(FAIL|--- FAIL|panic:)`).MatchString(l) || regexp.MustCompile(`^harness-gate lanerun: log: .*\(the run's exit was \d+\)$`).MatchString(l) {
			c.failf("%s: holds %q", name, l)
		}
	}
	for _, p := range pkgs {
		ok := slices.ContainsFunc(run, func(l string) bool {
			return strings.HasPrefix(l, "ok  \t"+p+"\t") && !strings.HasSuffix(l, "[no tests to run]")
		})
		if !ok && !slices.Contains(clpTested, strings.TrimPrefix(p, clpMod+"src/harness/")) {
			ok = slices.ContainsFunc(run, func(l string) bool {
				return strings.Contains(l, "\t"+p+"\t") && strings.HasSuffix(l, "[no test files]")
			})
		}
		c.must(ok, "%s: no ok line with tests run for %s", name, p)
	}
	return log, c.bad
}

// clpSupervisor checks the WSL transcript's tail: the supervisor's own sealed log, then
// the tree-state check.
func clpSupervisor(name, text string) []string {
	ls := plpLines(text)
	from := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "lanerun: command ") })
	n := len(ls) - 1
	if from < 0 || n <= from {
		return []string{name + ": holds no supervisor log"}
	}
	c := &m5bvChk{}
	sup := ls[from:n]
	c.must(plpSealedLines(sup), "%s: the supervisor log does not end in its sha256 line", name)
	c.must(slices.Contains(sup, "lanerun: exit 0"), "%s: the supervisor log has no exit 0", name)
	for _, l := range sup {
		c.must(!regexp.MustCompile(`killed|tree not emptied|sweep error|tree-state error|stop`).MatchString(l), "%s: the supervisor log holds %q", name, l)
	}
	c.must(ls[n] == "0", "%s: the tree-state check prints %q, want 0", name, ls[n])
	return c.bad
}

// The PR's commits, launch numbers and notes.

// clpEvidence checks that the commits changing only DH-S-51.md, newest first, are exactly
// E 3, E 2 and E 1, and that `git log -S` picks each for its own line. picks is keyed by
// the line's number.
func clpEvidence(commits []clpCommit, picks map[string][]string, e3, e2, e1 string) []string {
	c := &m5bvChk{}
	var got []string
	for _, x := range commits {
		if slices.Equal(x.status, []string{"M\t" + m5bvDHS51}) {
			got = append(got, x.hash)
		}
	}
	c.must(slices.Equal(got, []string{e3, e2, e1}), "the commits that change only DH-S-51.md are %v, want E 3 %s, E 2 %s, E 1 %s", got, e3, e2, e1)
	for n, want := range map[string]string{"3": e3, "2": e2, "1": e1} {
		c.must(slices.Equal(picks[n], []string{want}), "the E %s line is added or removed by %v, want only %s", n, picks[n], want)
	}
	return c.bad
}

const clpStampRE = `(\d{8}T\d{4}Z)`

// clpNumbers lists the tagged-provider launches of a host the PR names, by number. Both
// the launch numbers l<k> and the capture numbers p<j> must run 1, 2, ... in stamp order
// with no number on two stamps. A same-minute retry may share a stamp, never a number.
// Each launch is quoted once.
func clpNumbers(lane, sha, body string) (names []string, bad []string) {
	c := &m5bvChk{}
	id := "tagged-" + lane + "-" + sha + "-"
	for _, k := range []struct{ re, letter string }{{`(?m)(?:^|[^-\w])` + id, "l"}, {`pre-` + id, "p"}} {
		stamps := map[int][]string{}
		for _, m := range regexp.MustCompile(k.re+clpStampRE+`-`+k.letter+`(\d+)`).FindAllStringSubmatch(body, -1) {
			n, _ := strconv.Atoi(m[2])
			if !slices.Contains(stamps[n], m[1]) {
				stamps[n] = append(stamps[n], m[1])
			}
		}
		prev := ""
		for n := 1; n <= len(stamps); n++ {
			at := stamps[n]
			if len(at) != 1 {
				c.failf("%s: number %s%d has the stamps %v, want one", lane, k.letter, n, at)
				continue
			}
			c.must(at[0] >= prev, "%s: %s%d is stamped %s, before the number below it", lane, k.letter, n, at[0])
			prev = at[0]
			if k.letter == "l" {
				names = append(names, fmt.Sprintf("%s%s-l%d.txt", id, at[0], n))
			}
		}
	}
	for _, n := range names {
		q := strings.Count(body, "Transcript `"+n+"`:\n")
		c.must(q == 1, "%s is quoted %d times, want once", n, q)
	}
	return names, c.bad
}

// clpCaptures checks that each pre-launch capture the PR names is quoted once, beside the
// launch whose number and stamp it has, and that each WSL launch has one. Windows has none.
func clpCaptures(lane, sha, body string) []string {
	c := &m5bvChk{}
	id := "tagged-" + lane + "-" + sha + "-"
	quoted, of := map[string]int{}, map[string]int{}
	head := regexp.MustCompile("(?m)The pre-launch capture `p(\\d+)` of `l(\\d+)`, `(pre-" + id + clpStampRE + "-p(\\d+)\\.txt)`, quoted whole and not committed:\n\n```\n")
	for _, m := range head.FindAllStringSubmatchIndex(body, -1) {
		g := func(i int) string { return body[m[2*i]:m[2*i+1]] }
		quoted[g(3)]++
		c.must(g(1) == g(5), "%s is headed p%s", g(3), g(1))
		launch := id + g(4) + "-l" + g(2) + ".txt"
		of[launch]++
		next := regexp.MustCompile("Transcript `([^`]+)`:\n").FindStringSubmatch(body[m[1]:])
		c.must(next != nil && next[1] == launch, "%s names %s, and the transcript below it is %q", g(3), launch, next)
	}
	for _, f := range regexp.MustCompile(`pre-`+id+clpStampRE+`-p\d+\.txt`).FindAllString(body, -1) {
		c.must(quoted[f] == 1, "%s is quoted %d times beside a launch, want once", f, quoted[f])
	}
	names, _ := clpNumbers(lane, sha, body)
	for _, n := range names {
		if lane == "wsl" {
			c.must(of[n] == 1, "%s has %d pre-launch captures, want one", n, of[n])
		}
	}
	c.must(lane == "wsl" || len(quoted) == 0, "%s: a pre-launch capture %v", lane, quoted)
	return c.bad
}

// The files of E.

// clpTaggedSet checks that the tagged-provider files among files are exactly each host's
// one transcript of sha and the launcher log of the same launch, all directly in runs/.
func clpTaggedSet(files []string, sha string) (ts map[string]string, bad []string) {
	c := &m5bvChk{}
	ts = map[string]string{}
	var got, want []string
	for _, f := range files {
		if !regexp.MustCompile(`^(lanerun-|pre-)?tagged-`).MatchString(path.Base(f)) {
			continue
		}
		got = append(got, f)
		if m := regexp.MustCompile(`^tagged-(win|wsl)-` + sha + `-` + clpStampRE + `-l\d+\.txt$`).FindStringSubmatch(f); m != nil {
			c.must(ts[m[1]] == "", "two %s transcripts: %s and %s", m[1], ts[m[1]], f)
			ts[m[1]] = f
		}
	}
	for _, lane := range []string{"win", "wsl"} {
		c.must(ts[lane] != "", "no %s transcript", lane)
		want = append(want, ts[lane], "lanerun-"+ts[lane])
	}
	slices.Sort(got)
	slices.Sort(want)
	c.must(slices.Equal(got, want), "the tagged-provider files are %v, want exactly %v", got, want)
	return ts, c.bad
}

// clpRun is one run of a lane: a launch, a record group, or both (P-88 (3) (i)).
type clpRun struct{ launch, group string } // stamps

// clpInventory counts the attempts of a lane on sha as P-88 (3) does: its launches, each
// with the record group it made, the record groups no launch made, and each class file
// whose verdict is `run undiagnosed`. It refuses more than three, a run that is not
// complete, and a file of sha that belongs to no run, session or refusal.
func clpInventory(lane, sha string, files []string, read func(string) (string, error)) (runs []clpRun, bad []string) {
	c := &m5bvChk{}
	kinds := map[string]map[string]string{} // kind -> stamp -> file
	var classes, diags [][]string
	name := regexp.MustCompile(`^(lanerun-|alone-|class-|diag-)?` + lane + `-` + sha + `-` + clpStampRE + `(-inner|-rehearse|-a(\d+)(?:-\d+(?:-base)?)?)?\.txt$`)
	other := regexp.MustCompile(`^((lanerun-)?tagged-|lockbusy-|lockturn-)` + lane + `-`) // judged by clpTaggedSet and refusals
	for _, f := range files {
		b := path.Base(f)
		if !strings.Contains(b, lane+"-"+sha+"-") || other.MatchString(b) {
			continue
		}
		c.must(b == f, "%s was interrupted", f)
		m := name.FindStringSubmatch(b)
		kind := ""
		if m != nil {
			kind = m[1] + strings.TrimPrefix(m[3], "-")
		}
		switch {
		case m != nil && m[1] == "class-" && m[4] != "":
			classes = append(classes, []string{f, m[2], m[4]})
		case m != nil && m[1] == "diag-" && m[4] != "":
			diags = append(diags, []string{f, m[2], m[4]})
		case kind == "" && m != nil, kind == "lanerun-", kind == "alone-", lane == "wsl" && (kind == "rehearse" || kind == "lanerun-inner"):
			if kinds[kind] == nil {
				kinds[kind] = map[string]string{}
			}
			c.must(kinds[kind][m[2]] == "", "%s and %s are one file twice", kinds[kind][m[2]], f)
			kinds[kind][m[2]] = f
		default:
			c.failf("%s belongs to no run, session or refusal", f)
		}
	}
	stamps := func(ks ...string) (out []string) {
		for _, k := range ks {
			for s := range kinds[k] {
				out = append(out, s)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	launches, groups := stamps("lanerun-", "lanerun-inner"), stamps("", "rehearse")
	for i, l := range launches { // (g3)
		r := clpRun{launch: l}
		at := slices.IndexFunc(groups, func(g string) bool { return g >= l && (i+1 == len(launches) || g < launches[i+1]) })
		if at >= 0 {
			r.group = groups[at]
			groups = slices.Delete(groups, at, at+1)
		}
		runs = append(runs, r)
	}
	for _, g := range groups { // (g4)
		runs = append(runs, clpRun{group: g})
	}
	text := func(f string) []string {
		t, err := read(f)
		c.must(err == nil && plpSealed([]byte(t)), "%s: not sealed (%v)", f, err)
		return plpLines(t)
	}
	undiagnosed := 0
	for _, x := range classes {
		c.must(kinds[""][x[1]] != "", "%s classes no record", x[0])
		ls := text(x[0])
		verdict := ""
		if len(ls) > 1 {
			verdict = ls[len(ls)-2]
		}
		switch verdict {
		case "run undiagnosed":
			undiagnosed++
		case "run load-interrupted":
			c.failf("%s: its run was interrupted", x[0])
		case "run not-load-interrupted", "run queue-busy":
		default:
			c.failf("%s: no verdict line", x[0])
		}
	}
	for _, x := range diags {
		c.must(slices.ContainsFunc(classes, func(y []string) bool { return y[1] == x[1] && y[2] == x[2] }), "%s is of a diagnosis with no class file", x[0])
	}
	for s, f := range kinds["alone-"] {
		c.must(kinds[""][s] != "", "%s is beside no record", f)
	}
	n := len(runs) + undiagnosed
	c.must(n >= 1 && n <= 3, "%s: %d attempts on E (%d runs, %d undiagnosed), want 1 to 3", lane, n, len(runs), undiagnosed)
	for _, r := range runs {
		log, rec := kinds["lanerun-"][r.launch], kinds[""][r.group]
		c.must(log != "", "%s run %+v: no outer launcher log", lane, r)
		c.must(rec != "", "%s run %+v: no gate record", lane, r)
		if lane != "wsl" {
			continue
		}
		inner, reh := kinds["lanerun-inner"][r.launch], kinds["rehearse"][r.group]
		c.must(inner != "", "wsl run %+v: no inner launcher log", r)
		c.must(reh != "", "wsl run %+v: no rehearsal record", r)
		if inner != "" && log != "" {
			exits := func(f string) (out []string) {
				for _, l := range text(f) {
					if strings.HasPrefix(l, "lanerun: exit ") {
						out = append(out, l)
					}
				}
				return out
			}
			a, b := exits(inner), exits(log)
			c.must(len(a) == 1 && slices.Equal(a, b), "%s shows %q, its outer log %q", inner, a, b)
		}
		if reh != "" && rec != "" {
			ls, commit := text(reh), func(ls []string) string {
				for _, l := range ls {
					if strings.HasPrefix(l, "commit: ") {
						return l
					}
				}
				return ""
			}
			c.must(slices.Contains(ls, "exit: 0"), "%s: no exit 0", reh)
			want := commit(text(rec))
			c.must(want != "" && commit(ls) == want, "%s shows %q, its gate record %q", reh, commit(ls), want)
		}
	}
	return runs, c.bad
}

// clpNotes finds the line of first in at and checks the lines directly below it: those of
// middle in order, each also a line of then, and last. A wanted line is "<event> <a>-><b>",
// with the start of its hash after it when the hash is given.
func clpNotes(at, then []string, first string, middle []string, last string) (ls []string, bad []string) {
	i := slices.IndexFunc(at, func(l string) bool { return strings.HasPrefix(l, first+" ") })
	want := append(slices.Clone(middle), last)
	if i < 0 || i+len(want) >= len(at) {
		return nil, []string{fmt.Sprintf("no %q with %d lines after it", first, len(want))}
	}
	c := &m5bvChk{}
	for k, w := range want {
		n, l := i+k+2, at[i+k+1]
		f := strings.Fields(w)
		if len(f) != 3 {
			return nil, []string{fmt.Sprintf("the wanted line %q names no hash", w)}
		}
		c.must(strings.HasPrefix(l, f[0]+" "+f[1]+" sha256:"+f[2]), "line %d is %q, want %q", n, l, w)
		c.must(k == len(middle) || slices.Contains(then, l), "line %d is not a line of the second commit", n)
	}
	return at[i : i+len(want)+1], c.bad
}

// P-200 (3) (b)'s scan.
func clpScanCommand(root string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M5", "implementation-plan.md"))
	if err != nil {
		return "", err
	}
	m := regexp.MustCompile("`(\\$f = '<file>'; \\$n = Split-Path -Leaf \\$f; [^`]*)`").FindAllStringSubmatch(m5bvLF(string(b)), -1)
	if len(m) != 1 {
		return "", fmt.Errorf("implementation-plan.md holds %d P-200 (3) (b) scan commands, want 1", len(m))
	}
	return m[0][1], nil
}

// clpScan runs the scan on text written to a file outside the checkout. It reports the
// scan's own line, which never holds the text it found.
func clpScan(cmd, dir, name, text string) error {
	f := filepath.Join(dir, name)
	if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
		return err
	}
	out, stderr, code, err := m5arRun(dir, "pwsh", "-NoProfile", "-NonInteractive", "-Command", strings.Replace(cmd, "<file>", f, 1))
	if err != nil || code != 0 {
		return fmt.Errorf("scan of %s: exit %d: %s (%v)", name, code, strings.TrimSpace(stderr), err)
	}
	if got := strings.TrimSpace(out); !regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `: count 0\b`).MatchString(got) {
		return fmt.Errorf("the P-200 scan printed %q, want count 0", got)
	}
	return nil
}

// clpPkgDirs is the set of package directories of the changed files under src and tools.
// A file under testdata belongs to the package that holds the testdata directory.
func clpPkgDirs(files []string) map[string]bool {
	m := map[string]bool{}
	for _, f := range files {
		if !strings.HasPrefix(f, "src/") && !strings.HasPrefix(f, "tools/") {
			continue
		}
		if pkg, _, ok := strings.Cut(f, "/testdata/"); ok {
			m[pkg] = true
		} else {
			m[path.Dir(f)] = true
		}
	}
	return m
}
