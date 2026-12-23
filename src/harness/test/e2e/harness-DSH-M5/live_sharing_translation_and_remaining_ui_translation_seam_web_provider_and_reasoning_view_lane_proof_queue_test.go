//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	tqrStartL   = regexp.MustCompile("^  - (Windows|WSL) \\(`(?:win\\.ps1|wsl\\.sh)` under `harness-gate lanerun ([^`]*)`")
	tqrTicket   = regexp.MustCompile(`(?:^| )--ticket[= ](\S+)`)
	tqrHex40    = regexp.MustCompile(`[0-9a-f]{40}`)
	tqrPids     = regexp.MustCompile("runner pid (\\d+)\\b.*Outer `lanerun` pid \\*\\*(\\d+)\\*\\*")
	tqrTree     = regexp.MustCompile("worktree `(E:\\\\work\\\\lanes\\\\[^`]+)` \\(`git worktree add --detach \\.\\.\\. ([0-9a-f]{40})`, status clean\\)")
	tqrRelease  = regexp.MustCompile(`(?m)^lanerun: queue state released \d+ (\S+) lane lock free$`)
	tqrExit     = regexp.MustCompile(`(?m)^lanerun: exit (\d+)$`)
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

// tqrHeld: the rows of sha7 are exactly want's Windows refusals
// lockbusy-win-<sha7>-<stamp>.txt with its pids, in order, each held.
func tqrHeld(rows []tqrRow, sha7 string, want [][2]string) error {
	var got [][3]string
	for _, r := range rows {
		if r.sha7 != sha7 {
			continue
		}
		if !strings.HasPrefix(r.cause, "held") {
			return fmt.Errorf("%s's case is %q, not held", r.name, r.cause)
		}
		got = append(got, [3]string{r.name, r.stamp, r.pid})
	}
	var exp [][3]string
	for _, h := range want {
		exp = append(exp, [3]string{"lockbusy-win-" + sha7 + "-" + h[0] + ".txt", h[0], h[1]})
	}
	if !slices.Equal(got, exp) {
		return fmt.Errorf("the refusals of %s are %v; P-90 (C6) lists %v", sha7, got, exp)
	}
	return nil
}

// tqrStart is one lane launch a "Lane records of" section lists: the
// section's E, the lane, the --ticket of its lanerun command and its text
// with the nested bullets.
type tqrStart struct{ e, lane, ticket, text string }

func tqrStarts(block string) []tqrStart {
	var out []tqrStart
	e, cur := "", -1
	for _, l := range strings.Split(block, "\n") {
		l = strings.TrimRight(l, "\r")
		switch m := tqrStartL.FindStringSubmatch(l); {
		case strings.HasPrefix(l, "- "):
			e, cur = "", -1
			if strings.HasPrefix(l, "- **Lane records of") {
				e = tqrHex40.FindString(l)
			}
		case m != nil:
			lane := map[string]string{"Windows": "win", "WSL": "wsl"}[m[1]]
			out = append(out, tqrStart{e, lane, tqrOneTicket(m[2]), l})
			cur = len(out) - 1
		case cur >= 0 && strings.HasPrefix(l, "    "):
			out[cur].text += "\n" + l
		default:
			cur = -1
		}
	}
	return out
}

// tqrOneTicket is the launch's one --ticket argument; two or more, even equal
// ones, read as a ticket no check accepts.
func tqrOneTicket(args string) string {
	var ts []string
	for _, m := range tqrTicket.FindAllStringSubmatch(args, -1) {
		ts = append(ts, m[1])
	}
	if len(ts) > 1 {
		return "conflicting --ticket " + strings.Join(ts, ", ")
	}
	return tqrAt(tqrTicket.FindStringSubmatch(args), 1)
}

// tqrNamed is the one start that names the file.
func tqrNamed(starts []tqrStart, name string) (tqrStart, error) {
	var hit []tqrStart
	for _, s := range starts {
		if strings.Contains(s.text, "`"+name+"`") {
			hit = append(hit, s)
		}
	}
	if len(hit) != 1 {
		return tqrStart{}, fmt.Errorf("%d launches of the block name %s; want one", len(hit), name)
	}
	return hit[0], nil
}

// tqrLaunchOK binds the outer log name (log its content, rec its gate
// record's) to its one start: the section's E is the record's commit and the
// ticket is <sha7>-<lane> (P-90 (C7)); the start quotes P-44 (3a)'s detached
// launch (Win32_Process.Create outside the agent session's job, a runner and
// an outer pid, a fresh clean worktree at E), the launcher built from
// origin/main at the log's build, and the log's build, exit and sha256 lines;
// the log's command and the record's --evidence path are absolute under that
// worktree, the log and the record each end with their sha256 seal, the record
// starts within five minutes of the log's stamp and not before the queue
// release the log reports, and the record's exit is the log's. No committed
// file records the outer process's creation time or a --log path: the
// record's started: line is the nearest recorded time and stands in for it.
func tqrLaunchOK(starts []tqrStart, name, log, rec string) error {
	m := tqrLaunch.FindStringSubmatch(name)
	if m == nil || !strings.HasPrefix(name, "lanerun-") {
		return fmt.Errorf("%s is not an outer lanerun log", name)
	}
	lane, sha7, stamp := m[1], m[2], m[3]
	s, err := tqrNamed(starts, name)
	if err != nil {
		return err
	}
	rl := tlpLines(rec)
	if !strings.HasPrefix(s.e, sha7) || len(rl) < 4 || rl[1] != "commit: "+s.e || s.lane != lane {
		return fmt.Errorf("%s is listed under E %q, lane %s; its record's commit line is not that E's", name, s.e, s.lane)
	}
	if s.ticket != sha7+"-"+lane {
		return fmt.Errorf("%s runs under ticket %q, not %s-%s (P-90 (C7))", name, s.ticket, sha7, lane)
	}
	var start, launcher string
	for _, l := range tlpLines(s.text) {
		if strings.Contains(l, "Start (P-44 (3a))") {
			start = l
		}
		if strings.Contains(l, "Launcher (P-90 (C3))") {
			launcher = l
		}
	}
	p, w := tqrPids.FindStringSubmatch(start), tqrTree.FindStringSubmatch(start)
	if !strings.Contains(start, "Win32_Process.Create") || !strings.Contains(start, "outside the agent session's job") || p == nil || p[1] == p[2] || w == nil || w[2] != s.e {
		return fmt.Errorf("%s's start is not P-44 (3a)'s detached launch with runner and outer pids and a fresh worktree at %s", name, s.e[:8])
	}
	b, x := tqrBuild.FindStringSubmatch(log), tqrExit.FindStringSubmatch(log)
	ll := tlpLines(strings.TrimRight(log, "\n"))
	if b == nil || x == nil || !strings.HasPrefix(ll[len(ll)-1], "sha256: ") {
		return fmt.Errorf("%s lacks its build, exit or sha256 line", name)
	}
	if !tqrSealed(log) || !tqrSealed(rec) {
		return fmt.Errorf("%s or its record does not end with the sha256 seal of the bytes before it", name)
	}
	if !strings.Contains(launcher, "`origin/main` `"+b[1]+"`") || !strings.Contains(launcher, "vcs.modified=false") {
		return fmt.Errorf("%s's launcher is not built clean from origin/main %s", name, b[1][:8])
	}
	for _, l := range []string{b[0], x[0], ll[len(ll)-1]} {
		if !strings.Contains(s.text, "`"+l+"`") {
			return fmt.Errorf("the launch of %s does not quote %q", name, l)
		}
	}
	ev := "--evidence " + w[1] + `\docs\stories\harness-DSH-M1\evidence\runs\` + strings.TrimPrefix(name, "lanerun-")
	if !strings.Contains(log, " -File "+w[1]+`\tools\harness-gate\lanes\`) || !strings.HasPrefix(rl[3], "command: ") || !strings.Contains(rl[3], ev) {
		return fmt.Errorf("%s's command or its record's %q is not under the worktree %s", name, ev, w[1])
	}
	if !regexp.MustCompile(`(?m)^exit: `+x[1]+`$`).MatchString(rec) || (x[1] != "0") != strings.Contains(strings.SplitN(s.text, "\n", 2)[0], "failed") {
		return fmt.Errorf("%s's exit %s is not its record's or its launch's result", name, x[1])
	}
	at, _ := time.Parse("20060102T1504Z", stamp)
	st, err := time.Parse(time.RFC3339, tqrAt(regexp.MustCompile(`(?m)^started: (\S+)$`).FindStringSubmatch(rec), 1))
	if err != nil || st.Before(at) || st.Sub(at) >= 5*time.Minute {
		return fmt.Errorf("%s's record started %v, not within five minutes of its stamp %s", name, st, stamp)
	}
	if r := tqrRelease.FindStringSubmatch(log); r != nil {
		if rt, err := time.Parse(time.RFC3339Nano, r[1]); err != nil || st.Before(rt) {
			return fmt.Errorf("%s's record started before the queue release %s", name, r[1])
		}
	}
	return nil
}

// tqrSealed: text ends with one "sha256: <hex>" line over every byte before
// it, as lanerun's laneLog.close and the gate record seal them.
func tqrSealed(text string) bool {
	i := strings.LastIndex(text, "\nsha256: ")
	sum := sha256.Sum256([]byte(text[:i+1]))
	return i >= 0 && text[i+1:] == "sha256: "+hex.EncodeToString(sum[:])+"\n"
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

// tqrTickets: no launch runs under a ticket of old, and every ticketed
// launch runs under its own E's (P-90 (C7)).
func tqrTickets(starts []tqrStart, old string) error {
	for _, s := range starts {
		if strings.HasPrefix(s.ticket, old+"-") || (s.ticket != "" && (len(s.e) < 7 || s.ticket != s.e[:7]+"-"+s.lane)) {
			return fmt.Errorf("a %s launch under E %q runs under ticket %q", s.lane, s.e, s.ticket)
		}
	}
	return nil
}

func (q *tqrState) noOldLaunch(mark, old, lanes string) error {
	b, err := q.s.block(lanes)
	if err != nil {
		return err
	}
	if err := tqrTickets(tqrStarts(b), old[:7]); err != nil {
		return err
	}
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
	s, err := tqrNamed(tqrStarts(b), first)
	if err != nil {
		return err
	}
	if s.ticket != ticket || s.e != e || !strings.Contains(strings.SplitN(s.text, "\n", 2)[0], "attempt 1 of 3") {
		return fmt.Errorf("the %q block lists %s under E %q, ticket %q, not as attempt 1 of 3 of %s under %s", lanes, first, s.e, s.ticket, e[:8], ticket)
	}
	return nil
}

// launches binds every outer lanerun- log H's own commits add after the
// rollout, outside runs/interrupted/, to its one launch (tqrLaunchOK).
func (q *tqrState) launches(lanes string) error {
	b, err := q.s.block(lanes)
	if err != nil {
		return err
	}
	starts, n := tqrStarts(b), 0
	for _, p := range q.added {
		name := path.Base(p)
		if !strings.HasPrefix(name, "lanerun-") || strings.HasSuffix(name, "-inner.txt") || strings.Contains(p, "/interrupted/") {
			continue
		}
		log, err := tlpGit("show", q.s.head+":"+p)
		if err != nil {
			return err
		}
		rec, err := tlpGit("show", q.s.head+":"+path.Dir(p)+"/"+strings.TrimPrefix(name, "lanerun-"))
		if err != nil {
			return err
		}
		if err := tqrLaunchOK(starts, name, log, rec); err != nil {
			return err
		}
		fmt.Printf("    | %s: its launch\n", name)
		n++
	}
	if n == 0 {
		return fmt.Errorf("H's own commits add no outer lanerun log after the rollout")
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
	ctx.Step(`^no runs/ file H's own commits add after the rollout carries "([^"]*)" in its name or the line "commit: ([0-9a-f]{40})", and every launch the "([^"]*)" block lists runs under a ticket of its own E, none naming it$`, q.noOldLaunch)
	ctx.Step(`^each outer lanerun- log H's own commits add after the rollout is the one launch the "([^"]*)" block lists for it, under its E and ticket "<sha7>-<lane>", with P-44 \(3a\)'s detached start, runner and outer pids, worktree, launcher build, absolute -File and --evidence paths, sealed log and record, and result, its record's started: line standing in for the process creation time no file records$`, q.launches)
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

func TestTqrHeldNeedsTheWindowsRefusalNames(t *testing.T) {
	var ls []string
	for i, h := range tqrHolds {
		ls = append(ls, fmt.Sprintf("| %d | `lockbusy-win-3fd5586-%s.txt` | %s | l | g | c | 240m | e | held (2) |", i+1, h[0], h[1]))
	}
	tbl := strings.Join(ls, "\n")
	for name, bad := range map[string]string{
		"a WSL refusal":  strings.Replace(tbl, "lockbusy-win-3fd5586-20261216T0036Z", "lockbusy-wsl-3fd5586-20261216T0036Z", 1),
		"a lockturn log": strings.Replace(tbl, "lockbusy-win-3fd5586-20261216T0358Z", "lockturn-win-3fd5586-20261216T0358Z", 1),
	} {
		rows, err := tqrRefusals(bad)
		if err != nil || tqrHeld(rows, "3fd5586", tqrHolds) == nil {
			t.Errorf("%s with P-90 (C6)'s stamp and pid was accepted (%v)", name, err)
		}
	}
}

// tqrSeal ends body with its sha256 seal.
func tqrSeal(body string) string {
	sum := sha256.Sum256([]byte(body))
	return body + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
}

// tqrLaunchCase seals a log and record body and quotes the log's seal where
// the block holds {seal}.
func tqrLaunchCase(block, logBody, recBody string) [3]string {
	log := tqrSeal(logBody)
	seal := strings.TrimSuffix(log[strings.LastIndex(log, "sha256: "):], "\n")
	return [3]string{strings.Replace(block, "{seal}", seal, 1), log, tqrSeal(recBody)}
}

// tqrLaunchFixture is a launch shaped like H's 26ce997 entry, its outer log
// body and its record's header, before their seals.
func tqrLaunchFixture() (block, log, rec string) {
	const e, wt = "26ce9971145cd11bc8c3612201dcc8346a20c3e8", `E:\work\lanes\s102-26ce997-win`
	build := strings.Repeat("c", 40)
	block = strings.Join([]string{
		"- **Lane records of E = R3 `" + e + "`:** tickets `26ce997-win` and `26ce997-wsl`.",
		"  - Windows (`win.ps1` under `harness-gate lanerun --lock C:\\ProgramData\\dsh-lanes\\lanes.lock --ticket 26ce997-win --wait 0s --hold 240m`, P-90 (C7)): **attempt 1 of 3: complete, failed**: `win-26ce997-20261219T2208Z.txt`",
		"    - Launcher (P-90 (C3)): built from a fresh worktree of `origin/main` `" + build + "` (`vcs.modified=false`).",
		"    - Start (P-44 (3a)): runner `r.ps1`, started outside the agent session's job through `Win32_Process.Create` (runner pid 119568, affinity `0xFFFF`). Fresh worktree `" + wt + "` (`git worktree add --detach ... " + e + "`, status clean). Outer `lanerun` pid **95356**, declared.",
		"    - Outer log `lanerun-win-26ce997-20261219T2208Z.txt` (complete): `lanerun: build " + build + "`, `lanerun: exit 1`, `{seal}`.",
		"  - WSL: not run (lanes end, P-141).",
		"- **Lane records of `3fd55869`:**",
		"  - Windows (`win.ps1` under `harness-gate lanerun --lock C:\\ProgramData\\dsh-lanes\\lanes.lock --wait 0s --hold 240m`): **no complete run**.",
	}, "\n")
	log = "lanerun: build " + build + "\n" + tqrLock + "\nlanerun: queue state released 47 2026-12-19T22:08:17.364Z lane lock free\nlanerun: acquired after 0.0 s\n" +
		"lanerun: command \"pwsh.exe\" -NoProfile -File " + wt + `\tools\harness-gate\lanes\win.ps1` + "\nlanerun: exit 1\n"
	rec = "harness-gate evidence record\ncommit: " + e + "\ntree: clean\ncommand: harness-gate --root ../.. --keep-going --evidence " + wt +
		`\docs\stories\harness-DSH-M1\evidence\runs\win-26ce997-20261219T2208Z.txt` + "\nstarted: 2026-12-19T22:08:36Z\nexit: 1\n"
	return
}

func TestTqrLaunchBindsTheLogToItsOwnTicketAndStart(t *testing.T) {
	const name = "lanerun-win-26ce997-20261219T2208Z.txt"
	b, log, rec := tqrLaunchFixture()
	good := tqrLaunchCase(b, log, rec)
	if err := tqrLaunchOK(tqrStarts(good[0]), name, good[1], good[2]); err != nil {
		t.Fatal(err)
	}
	if err := tqrTickets(tqrStarts(good[0]), "3fd5586"); err != nil {
		t.Fatal(err)
	}
	r := strings.Replace
	for what, c := range map[string][3]string{
		"a log edited after its seal":    {good[0], r(good[1], "exit 1", "exit 0", 1), good[2]},
		"a record edited after its seal": {good[0], good[1], r(good[2], "tree: clean", "tree: dirty", 1)},
		"an unsealed log":                {good[0], good[1][:strings.LastIndex(good[1], "sha256: ")], good[2]},
		"a missing ticket":               {r(b, "--ticket 26ce997-win ", "", 1), log, rec},
		"a swapped ticket":               {r(b, "--ticket 26ce997-win", "--ticket 7a96e67-win", 1), log, rec},
		"a stale ticket":                 {r(b, "--ticket 26ce997-win", "--ticket 3fd5586-win", 1), log, rec},
		"the old ticket after it":        {r(b, "--ticket 26ce997-win", "--ticket 26ce997-win --ticket 3fd5586-win", 1), log, rec},
		"the ticket given twice":         {r(b, "--ticket 26ce997-win", "--ticket 26ce997-win --ticket=26ce997-win", 1), log, rec},
		"an = ticket of another E":       {r(b, "--ticket 26ce997-win", "--ticket=7a96e67-win", 1), log, rec},
		"the WSL ticket":                 {r(b, "--ticket 26ce997-win", "--ticket 26ce997-wsl", 1), log, rec},
		"a session-owned start":          {r(b, "`Win32_Process.Create`", "`Start-Job`", 1), log, rec},
		"no outer pid":                   {r(b, "Outer `lanerun` pid **95356**", "Outer pid unknown", 1), log, rec},
		"a worktree at another E":        {r(b, "add --detach ... 26ce9971", "add --detach ... 7a96e675", 1), log, rec},
		"a log run in another tree":      {b, r(log, `s102-26ce997-win\tools`, `s102-26ce997-win2\tools`, 1), rec},
		"a record outside the tree":      {b, log, r(rec, `s102-26ce997-win\docs`, `tmp\docs`, 1)},
		"a launcher of another build":    {r(b, "`origin/main` `ccc", "`origin/main` `ddd", 1), log, rec},
		"an unquoted exit":               {r(b, "`lanerun: exit 1`", "`lanerun: exit 0`", 1), log, rec},
		"a record exit 0":                {b, log, r(rec, "exit: 1", "exit: 0", 1)},
		"a record an hour late":          {b, log, r(rec, "22:08:36Z", "23:08:36Z", 1)},
		"a record before the release":    {b, r(log, "22:08:17.364Z", "22:08:40.000Z", 1), rec},
		"a second launch naming it":      {b + "\n" + r(strings.SplitN(b, "\n- **Lane records of `3fd", 2)[0], "R3", "R4", 1), log, rec},
	} {
		if c[0] == good[0] || c[1] == good[1] || c[2] == good[2] {
			if tqrLaunchOK(tqrStarts(c[0]), name, c[1], c[2]) == nil {
				t.Errorf("%s was accepted", what)
			}
			continue
		}
		c = tqrLaunchCase(c[0], c[1], c[2])
		if tqrLaunchOK(tqrStarts(c[0]), name, c[1], c[2]) == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	if tqrTickets(tqrStarts(r(good[0], "--ticket 26ce997-win", "--ticket 3fd5586-win", 1)), "3fd5586") == nil {
		t.Error("a launch under the old ticket passed tqrTickets")
	}
	if tqrTickets(tqrStarts(r(good[0], "--ticket 26ce997-win", "--ticket 26ce997-win --ticket 3fd5586-win", 1)), "3fd5586") == nil {
		t.Error("a launch with the old ticket after its own passed tqrTickets")
	}
}
