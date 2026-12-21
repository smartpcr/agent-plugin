//go:build e2e

package e2e

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// The queue rollout (P-90 (C6), (C7)) and the records E 26ce9971's lanes end
// on (P-141): read from H's runs/, git and the PR description.

const tqrLock = `lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`

// tqrHolds is P-90 (C6)'s list: the six refusal stamps of 3fd5586 and the
// holder pids they report, oldest first.
var tqrHolds = [][2]string{
	{"20261215T1904Z", "81836"}, {"20261215T2306Z", "55960"}, {"20261216T0036Z", "43112"},
	{"20261216T0358Z", "78932"}, {"20261216T0514Z", "77696"}, {"20261216T1256Z", "44144"},
}

var (
	tqrLaunch   = regexp.MustCompile(`^(?:lanerun-)?(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(?:-inner|-rehearse)?\.txt$`)
	tqrRefusal  = regexp.MustCompile("^`(lock(?:busy|turn)-(?:win|wsl)-([0-9a-f]{7})-(\\d{8}T\\d{4}Z)\\.txt)`$")
	tqrBuild    = regexp.MustCompile(`(?m)^lanerun: build ([0-9a-f]{40})$`)
	tqrAcquired = regexp.MustCompile(`(?m)^lanerun: acquired after ([0-9.]+) s$`)
	tqrCounts   = regexp.MustCompile(`^- Counts: Windows (\d) of 3, WSL (\d) of 3, held refusals (\d) of 6\.$`)
)

// tqrAttempts counts each lane's attempts per commit from runs/ paths (runs/
// and runs/interrupted/): one per stamp, however many files carry it. A
// fourth attempt on one lane and commit is an error (P-44 (7)).
func tqrAttempts(paths []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, p := range paths {
		m := tqrLaunch.FindStringSubmatch(path.Base(p))
		if m == nil {
			continue
		}
		k := m[1] + " " + m[2]
		if !slices.Contains(out[k], m[3]) {
			out[k] = append(out[k], m[3])
			slices.Sort(out[k])
		}
		if len(out[k]) > 3 {
			return nil, fmt.Errorf("%s has a fourth attempt, %s", k, m[3])
		}
	}
	return out, nil
}

type tqrRow struct{ name, sha7, stamp, pid, lane, cause string }

// tqrRefusals reads the refusal table: rows numbered 1 to n, each naming one
// lockbusy- or lockturn- log, a holder pid, its lane and a case.
func tqrRefusals(block string) ([]tqrRow, error) {
	var rows []tqrRow
	for _, l := range tlpLines(block) {
		c := tlpCells(l)
		if len(c) != 9 || c[0] == "#" || strings.HasPrefix(c[0], "---") {
			continue
		}
		m := tqrRefusal.FindStringSubmatch(c[1])
		if n, err := strconv.Atoi(c[0]); err != nil || n != len(rows)+1 || m == nil {
			return nil, fmt.Errorf("refusal row %q is not numbered %d with one log name", l, len(rows)+1)
		}
		if _, err := strconv.Atoi(c[2]); err != nil || c[3] == "" || c[8] == "" {
			return nil, fmt.Errorf("refusal row %d lacks its holder pid, lane or case", len(rows)+1)
		}
		rows = append(rows, tqrRow{m[1], m[2], m[3], c[2], c[3], c[8]})
	}
	return rows, nil
}

// tqrHeld: the rows of sha7 are exactly want's stamps and pids, in order, each held.
func tqrHeld(rows []tqrRow, sha7 string, want [][2]string) error {
	var got [][2]string
	for _, r := range rows {
		if r.sha7 != sha7 {
			continue
		}
		if !strings.HasPrefix(r.cause, "held") {
			return fmt.Errorf("%s's case is %q, not held", r.name, r.cause)
		}
		got = append(got, [2]string{r.stamp, r.pid})
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the refusals of %s are %v; P-90 (C6) lists %v", sha7, got, want)
	}
	return nil
}

// tqrUnder: within the "Lane records of" sections, where attempts are
// counted, every line naming text sits under the section naming owner, and
// at least one does. Other bullets (the commit table, E's own line) only
// list files.
func tqrUnder(block, text, owner string) error {
	top, seen := "", false
	for _, l := range tlpLines(block) {
		if strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "|") {
			top = l
		}
		if strings.HasPrefix(top, "- **Lane records of") && strings.Contains(l, text) {
			if !strings.Contains(top, owner) {
				return fmt.Errorf("%q is named under %q, not %s", text, tlpTail(top), owner)
			}
			seen = true
		}
	}
	if !seen {
		return fmt.Errorf("no line names %q", text)
	}
	return nil
}

type tqrState struct {
	s     *tlpState
	paths []string // H's runs/ paths
	old   []string // the -3fd5586- paths at the rollout commit
	added []string // runs/ paths H's own commits add after the rollout commit
	names []string // H's runs/ names carrying the record's sha7
	rec   string   // the record commit
	roll  string   // the rollout commit
}

func (q *tqrState) at() error {
	var err error
	q.paths, err = q.s.runsAt(q.s.head)
	return err
}

// stage is H's runs/ paths of the commits Stage 10.2 launched lanes on: the
// sha7s of the launch files H's own commits (not on origin/main) add, and e's.
func (q *tqrState) stage(e string) ([]string, error) {
	out, err := tlpGit("log", "--diff-filter=A", "--name-only", "--format=", q.s.head, "^origin/main", "--", tlpRuns+"/")
	if err != nil {
		return nil, err
	}
	mine := map[string]bool{e[:7]: true}
	for _, p := range tlpLines(out) {
		if m := tqrLaunch.FindStringSubmatch(path.Base(p)); m != nil {
			mine[m[2]] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(q.paths), func(p string) bool {
		m := tqrLaunch.FindStringSubmatch(path.Base(p))
		return m == nil || !mine[m[2]]
	}), nil
}

func (q *tqrState) compare(mark, rollout string) error {
	if err := q.at(); err != nil {
		return err
	}
	old, err := q.s.runsAt(rollout)
	if err != nil {
		return err
	}
	q.roll = rollout
	q.old = slices.DeleteFunc(old, func(p string) bool { return !strings.Contains(path.Base(p), mark) })
	out, err := tlpGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--name-only", "--format=", rollout+".."+q.s.head, "^origin/main", "--", tlpRuns+"/")
	q.added = tlpLines(strings.TrimSpace(out))
	q.added = slices.DeleteFunc(q.added, func(p string) bool { return p == "" })
	return err
}

func (q *tqrState) same(n int, mark string) error {
	var now []string
	for _, p := range q.paths {
		if strings.Contains(path.Base(p), mark) {
			now = append(now, p)
		}
	}
	if len(q.old) != n || !slices.Equal(now, q.old) {
		return fmt.Errorf("%d paths carry %s at the rollout commit and %d at H; want %d, the same", len(q.old), mark, len(now), n)
	}
	for _, p := range q.old {
		a, err := tlpRev(q.s.head + ":" + p)
		if err != nil {
			return err
		}
		if b, _ := tlpRev(q.roll + ":" + p); a != b {
			return fmt.Errorf("%s is blob %s at H and %s at %s", p, a, b, q.roll)
		}
	}
	return nil
}

func (q *tqrState) holds(title, sha7, owner string) error {
	b, err := q.s.block(title)
	if err != nil {
		return err
	}
	rows, err := tqrRefusals(b)
	if err != nil {
		return err
	}
	if err := tqrHeld(rows, sha7, tqrHolds); err != nil {
		return err
	}
	for _, h := range tqrHolds {
		p := tlpRuns + "/lockbusy-win-" + sha7 + "-" + h[0] + ".txt"
		out, err := tlpGit("show", q.s.head+":"+p)
		ls := tlpLines(out)
		if err != nil || len(ls) != 3 || ls[0] != tqrLock || ls[1] != "lanerun: not acquired within 0s" || !strings.HasPrefix(ls[2], "sha256: ") {
			return fmt.Errorf("%s is not the three-line refusal (no build line): %q %v", p, ls, err)
		}
	}
	for _, want := range []string{"Historical holds on " + owner, "build: none (pre-rollout)", "exclude them from both P-64 (4) counts"} {
		if !tlpAffirms(b, want) {
			return fmt.Errorf("the %q block does not state %q", title, want)
		}
	}
	return nil
}

func (q *tqrState) interrupted(stamp, old, lanes string) error {
	rec := tlpRuns + "/interrupted/win-" + old[:7] + "-" + stamp + ".txt"
	log := tlpRuns + "/interrupted/lanerun-win-" + old[:7] + "-" + stamp + ".txt"
	r, err := tlpGit("show", q.s.head+":"+rec)
	if err != nil {
		return err
	}
	l, err := tlpGit("show", q.s.head+":"+log)
	if err != nil {
		return err
	}
	rl := tlpLines(r)
	if len(rl) < 2 || rl[1] != "commit: "+old || regexp.MustCompile(`(?m)^(exit|sha256): `).MatchString(r) {
		return fmt.Errorf("%s is not an unsealed record of %s", rec, old)
	}
	if !strings.Contains(l, "\nlanerun: acquired after 0.0 s\n") || regexp.MustCompile(`(?m)^(lanerun: exit|sha256:)`).MatchString(l) {
		return fmt.Errorf("%s is not an unsealed acquired launch", log)
	}
	ps, err := q.stage(old)
	if err != nil {
		return err
	}
	a, err := tqrAttempts(ps)
	if err != nil {
		return err
	}
	if got := a["win "+old[:7]]; !slices.Equal(got, []string{stamp}) {
		return fmt.Errorf("the Windows attempts of %s are %v; want only %s", old[:7], got, stamp)
	}
	b, err := q.s.block(lanes)
	if err != nil {
		return err
	}
	if err := tqrUnder(b, stamp, "`"+old[:8]+"`"); err != nil {
		return err
	}
	if !tlpAffirms(b, "Attempt 1 (interrupted") {
		return fmt.Errorf("the %q block names no interrupted attempt 1", lanes)
	}
	return nil
}

func (q *tqrState) noOldLaunch(mark, old string) error {
	for _, p := range q.added {
		out, err := tlpGit("show", q.s.head+":"+p)
		if err != nil {
			return err
		}
		if strings.Contains(path.Base(p), mark) || strings.Contains(out, "\ncommit: "+old+"\n") {
			return fmt.Errorf("%s, added after the rollout, names %s", p, mark)
		}
	}
	return nil
}

func (q *tqrState) firstAcquired(e, ticket, lanes string) error {
	ps, err := q.stage(e)
	if err != nil {
		return err
	}
	a, err := tqrAttempts(ps)
	if err != nil {
		return err
	}
	win := a["win "+e[:7]]
	if len(win) == 0 {
		return fmt.Errorf("H's runs/ holds no Windows attempt of %s", e[:7])
	}
	first := "win-" + e[:7] + "-" + win[0] + ".txt"
	out, err := tlpGit("show", q.s.head+":"+tlpRuns+"/lanerun-"+first)
	if err != nil {
		return err
	}
	m := tqrAcquired.FindStringSubmatch(out)
	if s, _ := strconv.ParseFloat(tqrAt(m, 1), 64); m == nil || s >= 1 || !strings.Contains(out, tqrLock+"\n") {
		return fmt.Errorf("lanerun-%s does not hold the lock line and an acquired after below 1 s", first)
	}
	b, err := q.s.block(lanes)
	if err != nil {
		return err
	}
	if !tlpListedUnder(b, first, "attempt 1 of 3") || !strings.Contains(b, "--ticket "+ticket) {
		return fmt.Errorf("the %q block does not list %s as attempt 1 of 3 under --ticket %s", lanes, first, ticket)
	}
	return nil
}

func tqrAt(m []string, i int) string {
	if len(m) > i {
		return m[i]
	}
	return ""
}

func (q *tqrState) noWSL(sha7, lanes, text string) error {
	for _, p := range q.paths {
		b := path.Base(p)
		if strings.HasPrefix(b, "wsl-"+sha7+"-") || strings.HasPrefix(b, "lanerun-wsl-"+sha7+"-") {
			return fmt.Errorf("H's runs/ holds %s", p)
		}
	}
	b, err := q.s.block(lanes)
	if err != nil {
		return err
	}
	if !strings.Contains(b, text) {
		return fmt.Errorf("the %q block does not read %q", lanes, text)
	}
	return nil
}

func (q *tqrState) builds(queue, missing string) error {
	base, err := tlpRev(queue + "^{commit}")
	if err != nil {
		return err
	}
	n := 0
	for _, p := range q.added {
		b := path.Base(p)
		if (!strings.HasPrefix(b, "lanerun-") && !strings.HasPrefix(b, "lockturn-")) || strings.HasSuffix(b, "-inner.txt") {
			continue
		}
		out, err := tlpGit("show", q.s.head+":"+p)
		if err != nil {
			return err
		}
		m := tqrBuild.FindStringSubmatch(out)
		if m == nil {
			if !strings.Contains(p, "/interrupted/") || !tlpListedUnder(q.s.body, b, missing) {
				return fmt.Errorf("%s has no build line and is not an interrupted attempt named %q", p, missing)
			}
			continue
		}
		if !strings.Contains(out, tqrLock+"\n") || !tlpAncestor(base, m[1]) || !tlpAncestor(m[1], "origin/main") {
			return fmt.Errorf("%s's build %s is not on origin/main above %s, or the log lacks the lock line", p, m[1][:8], queue)
		}
		fmt.Printf("    | %s: build %s\n", b, m[1][:8])
		n++
	}
	if n == 0 {
		return fmt.Errorf("H's own commits add no outer log after the rollout")
	}
	return nil
}

func (q *tqrState) noNewRefusal(title, e string) error {
	for _, p := range q.added {
		if b := path.Base(p); strings.HasPrefix(b, "lockbusy-") || strings.HasPrefix(b, "lockturn-") {
			return fmt.Errorf("%s was added after the rollout", p)
		}
	}
	b, err := q.s.block(title)
	if err != nil {
		return err
	}
	if !tlpAffirms(b, "Current E (R3 "+e[:8]+"): 0 held refusals") {
		return fmt.Errorf("the %q block does not count 0 held refusals for %s", title, e[:8])
	}
	return nil
}

// P-141's record clauses.

func (q *tqrState) records(sha7, rec string) error {
	if err := q.at(); err != nil {
		return err
	}
	out, err := tlpGit("ls-tree", "--name-only", q.s.head+":"+tlpRuns+"/")
	q.names, q.rec = nil, rec
	for _, n := range tlpLines(out) {
		if strings.Contains(n, "-"+sha7+"-") {
			q.names = append(q.names, n)
		}
	}
	return err
}

func (q *tqrState) exactly(a, b string) error {
	if !slices.Equal(q.names, []string{a, b}) {
		return fmt.Errorf("H's runs/ names %q; want %q and %q", q.names, a, b)
	}
	for _, n := range q.names {
		x, err := tlpRev(q.s.head + ":" + tlpRuns + "/" + n)
		if err != nil {
			return err
		}
		if y, _ := tlpRev(q.rec + ":" + tlpRuns + "/" + n); x != y {
			return fmt.Errorf("%s is blob %s at H and %s at %s", n, x, y, q.rec)
		}
	}
	return nil
}

func (q *tqrState) lines(two, l1418, last string) error {
	if len(q.names) != 2 {
		return fmt.Errorf("the record is not read")
	}
	out, err := tlpGit("show", q.s.head+":"+tlpRuns+"/"+q.names[1])
	ls := tlpLines(out)
	if err != nil || len(ls) < 1418 {
		return fmt.Errorf("the record has %d lines: %v", len(ls), err)
	}
	if ls[1] != two || ls[1417] != l1418 || ls[len(ls)-1] != last {
		return fmt.Errorf("the record's lines 2, 1418 and last are %q, %q and %q", ls[1], ls[1417], ls[len(ls)-1])
	}
	return nil
}

func (q *tqrState) noAdds(rec string) error {
	out, err := tlpGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", rec+".."+q.s.head, "--", tlpRuns+"/")
	if err != nil || strings.TrimSpace(out) != "" {
		return fmt.Errorf("commits after %s add runs/ files: %q %v", rec, out, err)
	}
	return nil
}

// tqrLanesEnd checks the block's E, record, record commit, counts and
// closing sentence, the counts against attempts and refusals.
func tqrLanesEnd(b, e, rec, commit, sentence string, win, wsl, held int) error {
	for _, want := range []string{"E `" + e + "`", "`" + rec + "`", "`" + commit + "`"} {
		if !strings.Contains(b, want) {
			return fmt.Errorf("the block does not name %s", want)
		}
	}
	var counts []string
	for _, l := range tlpLines(b) {
		if m := tqrCounts.FindStringSubmatch(l); m != nil {
			counts = m[1:]
		}
	}
	if want := []string{strconv.Itoa(win), strconv.Itoa(wsl), strconv.Itoa(held)}; !slices.Equal(counts, want) {
		return fmt.Errorf("the block counts %v; H's runs/ gives Windows, WSL and held refusals %v", counts, want)
	}
	if !slices.Contains(tlpLines(b), sentence) {
		return fmt.Errorf("the block lacks the line %q", sentence)
	}
	return nil
}

func (q *tqrState) lanesEnd(title, e, sentence string) error {
	b, err := q.s.block(title)
	if err != nil {
		return err
	}
	ps, err := q.stage(e)
	if err != nil {
		return err
	}
	a, err := tqrAttempts(ps)
	if err != nil {
		return err
	}
	held := 0
	for _, p := range q.paths {
		if strings.HasPrefix(path.Base(p), "lockbusy-") && strings.Contains(p, "-"+e[:7]+"-") {
			held++
		}
	}
	if len(q.names) != 2 {
		return fmt.Errorf("the record is not read")
	}
	return tqrLanesEnd(b, e, q.names[1], q.rec, sentence, len(a["win "+e[:7]]), len(a["wsl "+e[:7]]), held)
}

// tqrPass: the host's newest run is (i) pass on hp, with exit 0, no FAILED:
// line and a floor 85 line at 85 or over for each of the five.
func tqrPass(runs []tmrRun, host, hp string) error {
	var last *tmrRun
	for i := range runs {
		if runs[i].host == host {
			last = &runs[i]
		}
	}
	if last == nil || last.numbered != "(i) pass" || last.head != hp || last.exit != 0 {
		return fmt.Errorf("%s's newest run is not (i) pass with exit 0 on %s", host, hp[:8])
	}
	for _, p := range tmrFive {
		ok := false
		for _, l := range last.lines {
			m := tmrLine.FindStringSubmatch(l)
			if m != nil && m[1] == tlpModule+"/internal/"+p && m[3] == "85" && m[4] == "" {
				x, _ := strconv.ParseFloat(m[2], 64)
				ok = x >= 85
			}
		}
		if !ok {
			return fmt.Errorf("%s's run %d has no floor 85 line at 85 or over for %s", host, last.n, p)
		}
	}
	return nil
}

func (q *tqrState) passes(hosts, title, hp string) error {
	b, err := q.s.block(title)
	if err != nil {
		return err
	}
	runs, err := tmrParse(b)
	if err != nil {
		return err
	}
	if err := tmrCheck(runs); err != nil {
		return err
	}
	full, err := tlpRev(hp + "^{commit}")
	if err != nil {
		return err
	}
	chain, err := tlpGit("rev-list", "--first-parent", q.s.head)
	if err != nil || !slices.Contains(tlpLines(chain), full) {
		return fmt.Errorf("H' %s is not on H's first-parent chain: %v", hp, err)
	}
	for _, h := range strings.Split(hosts, ",") {
		if err := tqrPass(runs, strings.TrimSpace(h), full); err != nil {
			return err
		}
	}
	return nil
}

func tqrSteps(ctx *godog.ScenarioContext, s *tlpState) {
	q := &tqrState{s: s}
	ctx.Step(`^the files carrying "([^"]*)" under runs/ at "([0-9a-f]+)" are compared by blob hash with the same paths at H$`, func(mark, c string) error { return q.compare(mark, c) })
	ctx.Step(`^there are (\d+), each at H with the same blob, and H holds no other "([^"]*)" path$`, q.same)
	ctx.Step(`^the "([^"]*)" block lists the "lockbusy-win-([0-9a-f]{7})-" refusals with P-90 \(C6\)'s stamps and holder pids, each held and each file the three-line refusal with no build line, as historical holds on "([0-9a-f]+)" excluded from both P-64 \(4\) counts$`, q.holds)
	ctx.Step(`^the two "([^"]*)" files in runs/interrupted/ are one unsealed acquired Windows attempt of "([0-9a-f]{40})", its only one, which the "([^"]*)" block lists as its attempt 1 under that E alone$`, q.interrupted)
	ctx.Step(`^no runs/ file H's own commits add after the rollout carries "([^"]*)" in its name or the line "commit: ([0-9a-f]{40})"$`, q.noOldLaunch)
	ctx.Step(`^no lane has a fourth attempt on a commit, and the first Windows attempt of "([0-9a-f]{40})" acquired the lock in under 1 s under ticket "([^"]*)", attempt 1 of 3 in the "([^"]*)" block$`, q.firstAcquired)
	ctx.Step(`^H's runs/ holds no path whose last element starts "wsl-([0-9a-f]{7})-" or "lanerun-wsl-[0-9a-f]{7}-", and the "([^"]*)" block reads "([^"]*)"$`, q.noWSL)
	ctx.Step(`^every outer lanerun- or lockturn- log H's own commits add after the rollout holds the lock line and a build hash on origin/main descending from Stage 3\.15's squash "([0-9a-f]+)", or is an interrupted attempt named "([^"]*)"$`, q.builds)
	ctx.Step(`^H's own commits add no lockbusy- or lockturn- log after the rollout, and the "([^"]*)" block counts 0 held refusals for E "([0-9a-f]{40})"$`, q.noNewRefusal)
	ctx.Step(`^H's runs/ names carrying "-([0-9a-f]{7})-" are read with the record commit "([0-9a-f]+)"$`, q.records)
	ctx.Step(`^they are exactly "([^"]*)" and "([^"]*)", each the same blob at H and at the record commit$`, q.exactly)
	ctx.Step(`^the record's line 2 is "([^"]*)", its line 1418 is "([^"]*)" and its last line is "([^"]*)"$`, q.lines)
	ctx.Step(`^git log --first-parent --no-merges --diff-filter=A "([0-9a-f]+)"\.\.H prints nothing under runs/$`, q.noAdds)
	ctx.Step(`^the "([^"]*)" block names E "([0-9a-f]{40})", the record and the record commit, the counts H's runs/ gives for E, and the line "([^"]*)"$`, q.lanesEnd)
	ctx.Step(`^for each of "([^"]*)" the newest run the "([^"]*)" block lists derives to "\(i\) pass" on H' "([0-9a-f]+)", on H's first-parent chain, with exit 0, no FAILED: line and a floor 85 line at 85 or over for each of the five packages$`, q.passes)
}

// Fixtures.

func TestTqrAttemptsCountAStampOnceAndRejectAFourth(t *testing.T) {
	ps := []string{"runs/interrupted/lanerun-win-3fd5586-20261216T1240Z.txt", "runs/interrupted/win-3fd5586-20261216T1240Z.txt",
		"runs/wsl-9364d1e-20261214T0014Z-rehearse.txt", "runs/wsl-9364d1e-20261214T0014Z.txt", "runs/lockbusy-win-3fd5586-20261215T1904Z.txt"}
	a, err := tqrAttempts(ps)
	if err != nil || len(a["win 3fd5586"]) != 1 || len(a["wsl 9364d1e"]) != 1 || len(a) != 2 {
		t.Fatalf("attempts %v, %v; want one each, refusals not counted", a, err)
	}
	for _, s := range []string{"20261216T1300Z", "20261216T1400Z", "20261216T1500Z"} {
		ps = append(ps, "runs/win-3fd5586-"+s+".txt")
	}
	if _, err := tqrAttempts(ps); err == nil {
		t.Fatal("a fourth Windows attempt on 3fd5586 was accepted")
	}
}

func TestTqrHeldRejectsAMovedStampAPidOrACase(t *testing.T) {
	row := func(n int, st, pid, cause string) string {
		return fmt.Sprintf("| %d | `lockbusy-win-3fd5586-%s.txt` | %s | lane | log | c | 240m | end | %s |", n, st, pid, cause)
	}
	build := func(edit func(i int, st, pid, cause string) (string, string, string)) string {
		ls := []string{"| # | Refusal log | pid | lane | log | created | hold | end | Case |", "|---|---|---|---|---|---|---|---|---|"}
		for i, h := range tqrHolds {
			st, pid, cause := edit(i, h[0], h[1], "held (2)")
			ls = append(ls, row(i+1, st, pid, cause))
		}
		return strings.Join(ls, "\n")
	}
	same := func(_ int, st, pid, c string) (string, string, string) { return st, pid, c }
	rows, err := tqrRefusals(build(same))
	if err != nil || tqrHeld(rows, "3fd5586", tqrHolds) != nil {
		t.Fatalf("P-90 (C6)'s own table was rejected: %v", err)
	}
	for name, edit := range map[string]func(int, string, string, string) (string, string, string){
		"moved stamp": func(i int, st, p, c string) (string, string, string) {
			if i == 2 {
				st = "20261216T0037Z"
			}
			return st, p, c
		},
		"other pid": func(i int, st, p, c string) (string, string, string) {
			if i == 5 {
				p = "44145"
			}
			return st, p, c
		},
		"not held": func(i int, st, p, c string) (string, string, string) {
			if i == 0 {
				c = "unknown holder"
			}
			return st, p, c
		},
	} {
		rows, err := tqrRefusals(build(edit))
		if err == nil && tqrHeld(rows, "3fd5586", tqrHolds) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := tqrRefusals(row(2, "20261215T1904Z", "1", "held (2)")); err == nil {
		t.Error("a table starting at row 2 was accepted")
	}
}

func TestTqrUnderBindsTheStampToItsOwnE(t *testing.T) {
	b := "- **Lane records of E = R3 `26ce9971...`:**\n  - x\n- **Lane records of `3fd55869` (superseded):**\n  - **Attempt 1 (interrupted):** stamp `20261216T1240Z`"
	if err := tqrUnder(b, "20261216T1240Z", "`3fd55869`"); err != nil {
		t.Fatal(err)
	}
	if err := tqrUnder("| `8f52b424` | adds `win-3fd5586-20261216T1240Z.txt` |\n"+b, "20261216T1240Z", "`3fd55869`"); err != nil {
		t.Fatalf("a commit table listing the file counted as an attempt: %v", err)
	}
	if tqrUnder(b+"\n- **Lane records of `26ce9971`:** reuses `20261216T1240Z`", "20261216T1240Z", "`3fd55869`") == nil {
		t.Error("the stamp counted under a second E was accepted")
	}
}

func TestTqrLanesEndCountsComeFromTheFiles(t *testing.T) {
	const e, sent = "26ce9971145cd11bc8c3612201dcc8346a20c3e8", "Stage 10.2's lanes end."
	b := "**Lanes end (P-141).** E `" + e + "`; `win-26ce997-20261219T2208Z.txt` in `122d037d`.\n\n- Counts: Windows 1 of 3, WSL 0 of 3, held refusals 0 of 6.\n\n" + sent
	if err := tqrLanesEnd(b, e, "win-26ce997-20261219T2208Z.txt", "122d037d", sent, 1, 0, 0); err != nil {
		t.Fatal(err)
	}
	if tqrLanesEnd(b, e, "win-26ce997-20261219T2208Z.txt", "122d037d", sent, 1, 1, 0) == nil {
		t.Error("WSL 0 of 3 was accepted beside a WSL attempt")
	}
	if tqrLanesEnd(strings.Replace(b, sent, "", 1), e, "win-26ce997-20261219T2208Z.txt", "122d037d", sent, 1, 0, 0) == nil {
		t.Error("a block without the sentence was accepted")
	}
}

func TestTqrPassNeedsTheNewestRunOfTheHostOnHPrime(t *testing.T) {
	five := func(x string) []string {
		var ls []string
		for _, p := range tmrFive {
			ls = append(ls, "changed-coverage: "+tlpModule+"/internal/"+p+" >= "+x+"% floor 85 complete")
		}
		return ls
	}
	hp, old := strings.Repeat("a", 40), strings.Repeat("b", 40)
	runs := []tmrRun{{n: 1, host: "WSL", head: old, numbered: "(i) pass", lines: five("90.0")}, {n: 2, host: "WSL", head: hp, numbered: "(i) pass", lines: five("85.0")}}
	if err := tqrPass(runs, "WSL", hp); err != nil {
		t.Fatal(err)
	}
	if tqrPass(runs[:1], "WSL", hp) == nil || tqrPass(runs, "Windows", hp) == nil {
		t.Error("a pass on another head or host was accepted")
	}
	runs[1].lines = five("84.9")
	if tqrPass(runs, "WSL", hp) == nil {
		t.Error("84.9% was accepted")
	}
}
