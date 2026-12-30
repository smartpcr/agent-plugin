//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.17 (P-268): the surface reader follows a stored value once. The long runs
// of the proof commit C are read from the committed copies of their sealed records;
// the trace's test, git, the PR's block and the look for Stage 7.5's runner are live.

const (
	asrTop    = "evidence_record_repair_recovery_architecture_surface_reader_time_repair_on_main"
	asrBranch = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-architecture-surface-reader-time-repair-on-main"
	asrBlock  = "Surface reader repair (P-268)"
	asrData   = "testdata/architecture_surface_reader_time_repair"
	asrLogs   = asrData + "_runners" // the runner.log files of Stage 7.5 as they ended

	// When C is replaced, these two and the records in asrData are taken again.
	asrC = "149a1cce844746e994f184f10e54790b5dc85d08"
	asrB = "39e0a5ca94c739aa6132c86ac1ad049ded785a2d"

	asrFast = "c7ed00bc38894cdbe22d4bc94750c3c963cf611d" // where B's reader ends in minutes
	asrSlow = "38869fa0c3cb8f1fa0b9200b77e4aee616117516" // where it took 70 minutes

	asrSlowBytes = 9562526
	asrSlowSum   = "A38275644AB09A552941979319C61B4E3B05F80AB206DFBA9788FB76EC31382B"
	asrReadLimit = 15 * time.Minute
	asrGateLimit = 30 * time.Minute
	asrLaneHold  = 400 * time.Minute
	asrSelfLimit = 110 * time.Minute

	asrGateCmd  = "GOWORK=off go -C " + rctsMod + " run . --root ../.. --through modules"
	asrTest     = "TestStoredValuesAreTracedOnce"
	asrTestCmd  = "GOWORK=off go -C " + rctsMod + " test -count=1 -v -run '^" + asrTest + "$' ./surface/"
	asrEdgesCmd = "GOWORK=off go -C " + rctsMod + " test -overlay <overlay> -count=1 -v -run '^TestE2EStoredEdges$' ./surface/"
	asrSurface  = rctsMod + "/surface"
	asrGolden   = asrSurface + "/testdata/stored/edges.golden"
	asrCycle    = "example.com/stored.useA1 -> example.com/stored.second"

	asrLaneRecord = "docs/stories/harness-DSH-M1/evidence/runs/win-50d2e0e-20261228T0835Z.txt"
	asrDistro     = "Ubuntu-24.04"
	asrNoHost     = "fail (preflight: service:windows-host)"
)

var (
	asrTags    = []string{"default", "dsh_bedrock", "dsh_vertex", "dsh_azure", "dsh_testupdatekey"}
	asrHosts   = []string{"windows", "wsl"}
	asrReaders = []string{asrSurface, rctsMod + "/archrules.go", rctsMod + "/go.mod", rctsMod + "/go.sum"}
)

type asrSuite struct {
	rctsSuite
	r268  string // the PR's squash commit, "" before its merge
	holds map[string]bool
}

var asr = &asrSuite{rctsSuite: rctsSuite{trees: map[string]*mgfTree{}}, holds: map[string]bool{}}

func (s *asrSuite) repo() error {
	if s.root != "" {
		return nil
	}
	top, err := mgfOut("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %w", err)
	}
	s.root, s.slug = filepath.FromSlash(strings.TrimSpace(top)), rctsSlug
	return nil
}

func (s *asrSuite) ready() error {
	s.once.Do(func() { s.err = rctsSteps(s.repo, s.setup) })
	return s.err
}

func (s *asrSuite) setup() error {
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if _, err := mgfOut(s.root, nil, "gh", "auth", "status"); err != nil {
		return fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	out, err := mgfOut(s.root, nil, "gh", "pr", "list", "-R", s.slug, "--head", asrBranch, "--state", "all", "--json", "number,headRefOid,mergeCommit")
	if err != nil {
		return fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	var prs []struct {
		Number      int
		HeadRefOid  string
		MergeCommit *struct{ OID string }
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), asrBranch)
	}
	s.pr = prs[0].Number
	if prs[0].MergeCommit != nil {
		s.r268 = prs[0].MergeCommit.OID
	}
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref), "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %w", err)
	}
	if s.head, err = s.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	base, err := s.git("merge-base", "origin/main", s.head)
	s.base = strings.TrimSpace(base)
	fmt.Printf("    | PR #%d, X %s, M %s, R268 %s\n", s.pr, s.head, s.base, s.r268)
	return err
}

// queueSquash is Stage 22.18's squash commit, "" before its merge.
func (s *asrSuite) queueSquash() (string, error) {
	out, err := mgfOut(s.root, nil, "gh", "pr", "list", "-R", s.slug, "--head", asrQueueStage, "--state", "merged", "--json", "mergeCommit", "--jq", ".[].mergeCommit.oid")
	if err != nil {
		return "", fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	if n := len(strings.Fields(out)); n > 1 {
		return "", fmt.Errorf("Stage 22.18 has %d merged PRs", n)
	}
	return strings.TrimSpace(out), nil
}

// text is the PR's description with its evidence comments, by P-87 (3) (a) to (c).
func (s *asrSuite) text() (string, error) {
	body, err := s.prBody()
	if err != nil {
		return "", fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range ls {
		m := lqbPointerRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		out, err := mgfOut(s.root, nil, "gh", "api", "repos/"+s.slug+"/issues/comments/"+m[1])
		if err != nil {
			return "", fmt.Errorf("%s: %w", lqbNoAccess, err)
		}
		var c struct {
			Body     string
			IssueURL string `json:"issue_url"`
		}
		if err := json.Unmarshal([]byte(out), &c); err != nil {
			return "", err
		}
		c.Body = strings.ReplaceAll(c.Body, "\r\n", "\n")
		if !strings.HasSuffix(c.IssueURL, "/issues/"+strconv.Itoa(s.pr)) || !strings.HasPrefix(c.Body, m[2]) {
			return "", fmt.Errorf("evidence comment %s is not PR #%d's %q", m[1], s.pr, m[2])
		}
		ls[i] = c.Body
	}
	return strings.Join(ls, "\n"), nil
}

func (s *asrSuite) block(text string) (string, error) {
	block, ok := mgfSection(text, asrBlock)
	if !ok {
		return "", fmt.Errorf("PR #%d's description has no %s block", s.pr, asrBlock)
	}
	return block, nil
}

// ---- the run records (P-268 (2) (t5)) ----

type asrRecord struct {
	name, raw                              string
	run, reader, tree, host, tag, cmd, out string
	started, ended                         time.Time
	size, peak                             int64
	sum, text                              string // the output file's SHA-256, the command's own output
}

func (r asrRecord) took() time.Duration { return r.ended.Sub(r.started) }

var (
	asrOutputRe = regexp.MustCompile(`^(\S+), (\d+) bytes, SHA-256 ([0-9A-F]{64})$`)
	asrPeakRe   = regexp.MustCompile(`^(\d+) bytes \(.+\)$`)
)

// asrRead reads a sealed record of a run that passed. The lines must be there in
// P-268's order, and the name and the command must fit them.
func asrRead(name string, b []byte) (r asrRecord, err error) {
	fail := func(format string, a ...any) (asrRecord, error) {
		return r, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, a...))
	}
	if err := rlsSealed(b); err != nil {
		return fail("%v", err)
	}
	if i := slices.IndexFunc(b, func(c byte) bool { return c == '\r' || c > 126 }); i >= 0 {
		return fail("byte %d is not ASCII with LF line ends", i)
	}
	r.name, r.raw = name, string(b)
	ls := strings.Split(strings.TrimSuffix(r.raw, "\n"), "\n")
	head, foot := []string{"run", "reader", "tree", "host", "tag", "command", "started", "output"}, []string{"ended", "exit", "peak-memory", "sha256"}
	if len(ls) < len(head)+len(foot) {
		return fail("%d lines", len(ls))
	}
	tail := len(ls) - len(foot)
	v := map[string]string{}
	for i, k := range slices.Concat(head, foot) {
		at := i
		if i >= len(head) {
			at = tail + i - len(head)
		}
		value, ok := strings.CutPrefix(ls[at], k+": ")
		if !ok {
			return fail("line %d is %q, want %s:", at+1, ls[at], k)
		}
		v[k] = value
	}
	r.run, r.reader, r.tree, r.host, r.tag, r.cmd = v["run"], v["reader"], v["tree"], v["host"], v["tag"], v["command"]
	r.text = strings.Join(ls[len(head):tail], "\n")
	if r.started, err = time.Parse(time.RFC3339, v["started"]); err != nil {
		return fail("%v", err)
	}
	if r.ended, err = time.Parse(time.RFC3339, v["ended"]); err != nil || !r.ended.After(r.started) {
		return fail("started %s, ended %s (%v)", v["started"], v["ended"], err)
	}
	if v["exit"] != "0" {
		return fail("exit: %s", v["exit"])
	}
	m := asrPeakRe.FindStringSubmatch(v["peak-memory"])
	if m == nil || strings.Trim(m[1], "0") == "" {
		return fail("peak-memory: %s", v["peak-memory"])
	}
	r.peak, _ = strconv.ParseInt(m[1], 10, 64)
	if want := fmt.Sprintf("%s-%s-%.7s-%s.txt", r.run, r.host, r.reader, r.tag); name != want {
		return fail("its lines are those of %s", want)
	}
	if r.run == "t4" {
		if r.cmd != asrGateCmd || v["output"] != "none" || r.tag != "all" {
			return fail("command %q, output %q, tag %q", r.cmd, v["output"], r.tag)
		}
		return r, nil
	}
	if m = asrOutputRe.FindStringSubmatch(v["output"]); m == nil {
		return fail("output: %s", v["output"])
	}
	r.out, r.sum = m[1], m[3]
	r.size, _ = strconv.ParseInt(m[2], 10, 64)
	arg := strings.Replace(r.tag, "default", `""`, 1)
	cmd := strings.ReplaceAll(r.cmd, `\`, "/")
	want := regexp.MustCompile(fmt.Sprintf(`^GOWORK=off GOPROXY=off \S+/%.7s/%s/p268read/p268read(\.exe)? \S+/%.7s/src/harness %s %s$`,
		r.reader, rctsMod, r.tree, arg, regexp.QuoteMeta(strings.ReplaceAll(r.out, `\`, "/"))))
	if !want.MatchString(cmd) || r.text != "" {
		return fail("command %q, or output of its own %q, does not fit the record's lines", r.cmd, r.text)
	}
	return r, nil
}

func asrRecords() (rs []asrRecord, err error) {
	files, err := os.ReadDir(asrData)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(asrData, f.Name()))
		if err != nil {
			return nil, err
		}
		r, err := asrRead(f.Name(), b)
		if err != nil {
			return nil, err
		}
		rs = append(rs, r)
	}
	if len(rs) != 23 {
		return nil, fmt.Errorf("%s has %d records, want 23", asrData, len(rs))
	}
	return rs, nil
}

// asrOf is the records of one run; there must be n.
func asrOf(run string, n int) ([]asrRecord, error) {
	rs, err := asrRecords()
	if err != nil {
		return nil, err
	}
	rs = slices.DeleteFunc(rs, func(r asrRecord) bool { return r.run != run })
	if len(rs) != n {
		return nil, fmt.Errorf("%d %s records, want %d", len(rs), run, n)
	}
	return rs, nil
}

type asrPair struct {
	host, tag string
	b, c      asrRecord
}

func asrPairs(rs []asrRecord) (ps []asrPair, err error) {
	for _, h := range asrHosts {
		for _, t := range asrTags {
			p := asrPair{host: h, tag: t}
			for _, side := range []struct {
				reader string
				to     *asrRecord
			}{{asrB, &p.b}, {asrC, &p.c}} {
				i := slices.IndexFunc(rs, func(r asrRecord) bool {
					return r.run == "t1" && r.host == h && r.tag == t && r.reader == side.reader && r.tree == asrFast
				})
				if i < 0 {
					return nil, fmt.Errorf("no t1 record of the reader of %s on %s for %s", side.reader, h, t)
				}
				*side.to = rs[i]
			}
			fmt.Printf("    | %s %s: %d and %d bytes, %.8s and %.8s, %s and %s\n", h, t, p.b.size, p.c.size, p.b.sum, p.c.sum, p.b.took(), p.c.took())
			ps = append(ps, p)
		}
	}
	return ps, nil
}

func asrSame(ps []asrPair) error {
	var errs []error
	for _, p := range ps {
		if p.b.size != p.c.size || p.b.sum != p.c.sum || p.b.size == 0 {
			errs = append(errs, fmt.Errorf("%s %s: the reader of B wrote %d bytes %s, C's %d bytes %s", p.host, p.tag, p.b.size, p.b.sum, p.c.size, p.c.sum))
		}
	}
	return errors.Join(errs...)
}

// ---- the gate records ----

// asrLine wants exactly one line of text that starts with prefix.
func asrLine(text, prefix string) (string, error) {
	var hits []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			hits = append(hits, l)
		}
	}
	if len(hits) != 1 {
		return "", fmt.Errorf("%d lines start with %q, want 1", len(hits), prefix)
	}
	return hits[0], nil
}

func asrGateTime(text, gate string) (time.Duration, error) {
	p := "harness-gate: PASS " + gate + " ("
	l, err := asrLine(text, p)
	if err != nil {
		return 0, err
	}
	return time.ParseDuration(strings.TrimSuffix(strings.TrimPrefix(l, p), ")"))
}

func asrGateOK(r asrRecord) error {
	if r.reader != asrC || r.tree != asrC {
		return fmt.Errorf("%s: reader %s, tree %s, want C", r.name, r.reader, r.tree)
	}
	if strings.Contains(r.text, "harness-gate: FAIL") {
		return fmt.Errorf("%s has a failed gate", r.name)
	}
	want := []string{"harness-gate: PASSED all 4 gates", "harness-gate: toolchain go1.27.5 "}
	for _, t := range asrTags {
		build := "-tags=" + t
		if t == "default" {
			build = "the default build"
		}
		want = append(want, "ok   src/harness: surface.Read ("+build+")", "ok   src/harness: architecture rules over "+build+" (archcheck ")
	}
	for _, w := range want {
		if _, err := asrLine(r.text, w); err != nil {
			return fmt.Errorf("%s: %w", r.name, err)
		}
	}
	return nil
}

// asrLaneFits puts the gate's time in place of the slow lane's own, once in modules
// and once more in self (P-268 (2) (t4)).
func asrLaneFits(lane string, modules time.Duration) error {
	was, err := asrGateTime(lane, "modules")
	if err != nil {
		return err
	}
	self, err := asrGateTime(lane, "self")
	if err != nil {
		return err
	}
	var at [2]time.Time
	for i, k := range []string{"started: ", "ended: "} {
		l, err := asrLine(lane, k)
		if err != nil {
			return err
		}
		if at[i], err = time.Parse(k+time.RFC3339, l); err != nil {
			return err
		}
	}
	all := at[1].Sub(at[0]) + 2*(modules-was)
	self += modules - was
	fmt.Printf("    | modules %s: the lane %s of %s, self %s of %s\n", modules, all, asrLaneHold, self, asrSelfLimit)
	if all > asrLaneHold || self > asrSelfLimit {
		return fmt.Errorf("with %s for modules the lane takes %s and self %s", modules, all, self)
	}
	return nil
}

// ---- the trace's test, live on this checkout ----

// asrEdges is laid over ./surface/ to print what both traces find, so that the suite
// compares them with the golden file itself.
const asrEdges = `package surface

import (
	"fmt"
	"testing"
)

func TestE2EStoredEdges(t *testing.T) {
	p := loadFixture(t, "stored")
	direct, _ := directCalls(p)
	fmt.Printf("<direct>\n%s</direct>\n<new>\n%s</new>\n", edgeLines(direct), edgeLines(p.Calls()))
}
`

type asrTraced struct {
	run, edges rctsRun
	golden     []string
}

func (s *asrSuite) fixture() (golden []string, err error) {
	if err := s.repo(); err != nil {
		return nil, err
	}
	if v, err := mgfOut(filepath.Join(s.root, filepath.FromSlash(rctsMod)), nil, "go", "env", "GOVERSION"); err != nil || strings.TrimSpace(v) != "go1.27.5" {
		return nil, fmt.Errorf("fail (preflight: service:go-toolchain): %s, want go1.27.5 (%v)", strings.TrimSpace(v), err)
	}
	b, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(asrGolden)))
	if err != nil {
		return nil, err
	}
	return mgfLines(string(b)), s.committed()
}

func (s *asrSuite) committed() error {
	st, err := s.git("status", "--porcelain", "--untracked-files=all", "--", asrSurface)
	if err != nil || st != "" {
		return fmt.Errorf("%s is not as committed (%v):\n%s", asrSurface, err, st)
	}
	return nil
}

func (s *asrSuite) traced(st *asrTraced) (err error) {
	// close is never called on this suite: it would remove this checkout.
	s.trees["checkout"] = &mgfTree{s: &s.mgfSuite, dir: s.root}
	if st.run, err = s.run("checkout", asrTestCmd, ""); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "asr-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	src, overlay := filepath.Join(dir, "src.txt"), filepath.Join(dir, "overlay.json")
	b, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(s.root, filepath.FromSlash(asrSurface), "e2e_edges_test.go"): src}})
	if err != nil {
		return err
	}
	if err := errors.Join(os.WriteFile(src, []byte(asrEdges), 0o600), os.WriteFile(overlay, b, 0o600)); err != nil {
		return err
	}
	st.edges, err = s.run("checkout", asrEdgesCmd, overlay)
	return err
}

func (st *asrTraced) edgesOK() error {
	if err := st.edges.passed(1, "TestE2EStoredEdges"); err != nil {
		return err
	}
	if !slices.IsSorted(st.golden) || !slices.Contains(st.golden, asrCycle) {
		return fmt.Errorf("%s is not sorted or has no %q", asrGolden, asrCycle)
	}
	for _, t := range []string{"direct", "new"} {
		_, rest, _ := strings.Cut(st.edges.out, "<"+t+">\n")
		got, _, ok := strings.Cut(rest, "</"+t+">")
		if !ok || !slices.Equal(mgfLines(got), st.golden) {
			return fmt.Errorf("the edges of the %s trace are not the golden file's:\n%s", t, got)
		}
	}
	return nil
}

var (
	asrVisitsRe = regexp.MustCompile(`visits: (\d+), direct trace (\d+)`)
	asrBoundRe  = regexp.MustCompile(`(?m)^const maxStoredVisits = (\d+)$`)
)

func (st *asrTraced) visitsOK() error {
	src, err := os.ReadFile(filepath.Join(asr.root, filepath.FromSlash(asrSurface), "stored_test.go"))
	if err != nil {
		return err
	}
	b, v := asrBoundRe.FindSubmatch(src), asrVisitsRe.FindStringSubmatch(st.run.out)
	if b == nil || v == nil {
		return errors.New("the test has no bound or its output no count of visits")
	}
	bound, _ := strconv.Atoi(string(b[1]))
	now, _ := strconv.Atoi(v[1])
	direct, _ := strconv.Atoi(v[2])
	fmt.Printf("    | %d visits, the direct trace %d, the bound %d\n", now, direct, bound)
	if now == 0 || now > bound || direct <= bound {
		return fmt.Errorf("%d visits and %d of the direct trace against the bound %d", now, direct, bound)
	}
	return nil
}

// ---- the marks of P-268 (8) (a) ----

type asrProc struct {
	Host, Owner, Exe, Cwd string
	PID, PPID             int
	Created               time.Time
	Ticks                 int64 // field 22 of /proc/<pid>/stat
	Args                  []string
	ended                 time.Time // set for a process the entry lists as ended
	mark                  string
}

func (p asrProc) String() string {
	return fmt.Sprintf("%s pid %d created %s: %s %q", p.Host, p.PID, p.Created.Format(time.RFC3339), p.mark, p.Args)
}

func (p asrProc) base() string {
	return strings.ToLower(path.Base(strings.ReplaceAll(p.Exe, `\`, "/")))
}

// same is P-268's identity: the pid with the creation time.
func (p asrProc) same(q asrProc) bool {
	if p.Host != q.Host || p.PID != q.PID {
		return false
	}
	if p.Host == "wsl" {
		return p.Ticks == q.Ticks
	}
	return p.Created.Truncate(time.Second).Equal(q.Created.Truncate(time.Second))
}

type asrMarks struct {
	me    map[string]string             // each host's account
	logs  map[string][]string           // runner.log by its folder, s75-i<n>
	holds func(string) (bool, error)    // whether a commit holds R268
	owner func(asrProc) (string, error) // asked only for a process that fits otherwise
}

var (
	asrRunnerRe  = regexp.MustCompile(`^E:\\work\\lanes\\(s75-i\d+)\\lanes\.ps1$`)
	asrWinLaneRe = regexp.MustCompile(`^E:\\t75\\([0-9a-f]{7})\\tools\\harness-gate\\lanes\\win\.ps1$`)
	asrWinRunRe  = regexp.MustCompile(`^E:\\t75\\([0-9a-f]{7})\\docs\\stories\\harness-DSH-M1\\evidence\\runs\\win-([0-9a-f]{7})-[0-9TZ]+\.txt$`)
	asrWSLMakeRe = regexp.MustCompile(`^/mnt/e/work/lanes/s75-i\d+/wsl-([0-9a-f]{7})\.sh$`)
	asrWSLDirRe  = regexp.MustCompile(`^/home/dsh/s75lane/([0-9a-f]{7})$`)
	asrWSLRunRe  = regexp.MustCompile(`^/home/dsh/s75lane/([0-9a-f]{7})/docs/stories/harness-DSH-M1/evidence/runs/wsl-([0-9a-f]{7})-[0-9TZ]+\.txt$`)
	asrLogRe     = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ) (.*)$`)
	asrCommitRe  = regexp.MustCompile(`^evidence commit E: ([0-9a-f]{40})`)
)

func asrStamped(l string) (at time.Time, text string, ok bool) {
	m := asrLogRe.FindStringSubmatch(l)
	if m == nil {
		return at, "", false
	}
	at, err := time.Parse(time.RFC3339, m[1])
	return at, m[2], err == nil
}

// runner finds the log's line of a runner created then, and the commit named after it.
func (m asrMarks) runner(dir string, created time.Time) (commit string, found bool) {
	created = created.Truncate(time.Second)
	for _, l := range m.logs[dir] {
		at, text, ok := asrStamped(l)
		if !ok {
			continue
		}
		found = found || !at.Before(created) && !at.After(created.Add(5*time.Minute))
		if c := asrCommitRe.FindStringSubmatch(text); found && c != nil {
			return c[1], true
		}
	}
	return "", found
}

// lane finds the commit whose lane a runner had started by created, give or take slack.
func (m asrMarks) lane(kind, short string, created time.Time, slack time.Duration) string {
	for _, ls := range m.logs {
		commit := ""
		for _, l := range ls {
			at, text, ok := asrStamped(l)
			if c := asrCommitRe.FindStringSubmatch(text); c != nil {
				commit = c[1]
			}
			if ok && strings.HasPrefix(commit, short) && strings.HasPrefix(text, kind+" lane starts") && !created.Truncate(time.Second).Before(at.Add(-slack)) {
				return commit
			}
		}
	}
	return ""
}

// asrFile is the script of a PowerShell command line whose -File comes before any
// -Command or -EncodedCommand.
func asrFile(args []string) string {
	for i, a := range args[1:] {
		switch strings.ToLower(a) {
		case "-command", "-c", "-encodedcommand", "-e", "-ec", "-enc":
			return ""
		case "-file", "-f":
			if i+2 < len(args) {
				return args[i+2]
			}
		}
	}
	return ""
}

func asrEvidence(args []string, re *regexp.Regexp) (file, short string) {
	i := slices.Index(args, "--evidence")
	if i < 0 || i+1 == len(args) {
		return "", ""
	}
	if m := re.FindStringSubmatch(args[i+1]); m != nil && m[1] == m[2] {
		return args[i+1], m[1]
	}
	return "", ""
}

// own is the mark that a process bears itself, with what it rests on; "" for none.
func (m asrMarks) own(p asrProc) (kind, arg string, err error) {
	if len(p.Args) == 0 {
		return "", "", nil
	}
	commit, tool := "", strings.TrimSuffix(p.base(), ".exe")
	switch {
	case p.Host == "windows" && (tool == "pwsh" || tool == "powershell"):
		arg = asrFile(p.Args)
		if r := asrRunnerRe.FindStringSubmatch(arg); r != nil {
			var found bool
			dry := slices.ContainsFunc(p.Args, func(a string) bool { return strings.EqualFold(a, "-DryRun") })
			if commit, found = m.runner(r[1], p.Created); !found || dry {
				return "", "", nil
			}
			kind = "runner"
		} else if l := asrWinLaneRe.FindStringSubmatch(arg); l != nil {
			kind, commit = "windows lane", m.lane("win", l[1], p.Created, 0)
		}
	case p.Host == "windows" && (tool == "go" || tool == "harness-gate"):
		short := ""
		if arg, short = asrEvidence(p.Args, asrWinRunRe); arg != "" {
			kind, commit = "windows lane", m.lane("win", short, p.Created, 0)
		}
	case p.Host == "wsl":
		short := ""
		if len(p.Args) == 3 && p.Args[0] == "bash" && p.Args[1] == "-l" && asrWSLMakeRe.MatchString(p.Args[2]) {
			arg, short = p.Args[2], asrWSLMakeRe.FindStringSubmatch(p.Args[2])[1]
		} else if slices.Equal(p.Args, []string{"bash", rctsMod + "/lanes/wsl.sh"}) && asrWSLDirRe.MatchString(p.Cwd) {
			arg, short = p.Cwd, asrWSLDirRe.FindStringSubmatch(p.Cwd)[1]
		} else if tool == "go" || tool == "harness-gate" {
			arg, short = asrEvidence(p.Args, asrWSLRunRe)
		}
		if arg != "" {
			kind, commit = "wsl lane", m.lane("wsl", short, p.Created, time.Minute)
		}
	}
	if kind == "" || commit == "" && kind != "runner" {
		return "", "", nil
	}
	if commit != "" {
		if held, err := m.holds(commit); err != nil || held {
			return "", "", err
		}
	}
	if o, err := m.owner(p); err != nil || o != m.me[p.Host] {
		return "", "", err
	}
	return kind, arg, nil
}

// selected is what the marks select among procs: those with a mark of their own and
// the descendants of these and of the ended ones.
func (m asrMarks) selected(procs, ended []asrProc) (sel []asrProc, err error) {
	parents, rest := slices.Clone(ended), []asrProc(nil)
	for _, p := range procs {
		kind, arg, err := m.own(p)
		if err != nil {
			return nil, err
		}
		if kind == "" {
			rest = append(rest, p)
			continue
		}
		p.mark = kind + ": " + arg
		sel, parents = append(sel, p), append(parents, p)
	}
	for i := 0; i < len(parents); i++ {
		q := parents[i]
		for j, p := range rest {
			if p.mark != "" || p.Host != q.Host || p.PPID != q.PID || p.Created.Before(q.Created) || !q.ended.IsZero() && !p.Created.Before(q.ended) || p.base() == "wslhost.exe" {
				continue
			}
			if o, err := m.owner(p); err != nil {
				return nil, err
			} else if o != m.me[p.Host] {
				continue
			}
			rest[j].mark = fmt.Sprintf("descendant of pid %d", q.PID)
			sel, parents = append(sel, rest[j]), append(parents, rest[j])
		}
	}
	return sel, nil
}

// ---- the processes of both hosts, read only ----

const (
	asrWinList = `$ErrorActionPreference = 'Stop'; [Console]::OutputEncoding = [Text.UTF8Encoding]::new()
Add-Type -Namespace P268 -Name Argv -MemberDefinition @'
[DllImport("shell32", CharSet=CharSet.Unicode)] public static extern IntPtr CommandLineToArgvW(string s, out int n);
[DllImport("kernel32")] public static extern IntPtr LocalFree(IntPtr p);
public static string[] Split(string s) { int n; IntPtr p = CommandLineToArgvW(s, out n); var a = new string[n];
  for (int i = 0; i < n; i++) a[i] = Marshal.PtrToStringUni(Marshal.ReadIntPtr(p, i * IntPtr.Size)); LocalFree(p); return a; }
'@
$procs = foreach ($p in Get-CimInstance Win32_Process) { if ($p.CreationDate) {
  @{ PID = [int]$p.ProcessId; PPID = [int]$p.ParentProcessId; Created = $p.CreationDate.ToUniversalTime().ToString('o'); Exe = $(if ($p.ExecutablePath) { $p.ExecutablePath } else { $p.Name })
     Args = @(if ($p.CommandLine) { [P268.Argv]::Split($p.CommandLine) }) } } }
@{ Me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value; Procs = @($procs) } | ConvertTo-Json -Depth 4 -Compress`

	asrWinOwner = `$p = Get-CimInstance Win32_Process -Filter 'ProcessId=%d'; if ($p) { (Invoke-CimMethod -InputObject $p -MethodName GetOwnerSid).Sid }`

	asrWSLList = `import datetime, json, os
hz = os.sysconf('SC_CLK_TCK')
boot = [int(l.split()[1]) for l in open('/proc/stat') if l.startswith('btime')][0]
def link(d, n):
    try: return os.readlink(d + n)
    except OSError: return ''
procs = []
for pid in filter(str.isdigit, os.listdir('/proc')):
    d = '/proc/' + pid + '/'
    try:
        st = open(d + 'stat', errors='replace').read(); st = st[st.rindex(')') + 2:].split()
        args = open(d + 'cmdline', errors='replace').read().split('\0')[:-1]
        uid = os.stat(d).st_uid
    except OSError: continue
    if st[0] in 'ZX': continue
    at = datetime.datetime.fromtimestamp(boot + int(st[19]) / hz, datetime.timezone.utc)
    procs.append(dict(PID=int(pid), PPID=int(st[1]), Ticks=int(st[19]), Created=at.isoformat(), Owner='uid %d' % uid, Exe=link(d, 'exe'), Cwd=link(d, 'cwd'), Args=args))
print(json.dumps(dict(Me='uid %d' % os.getuid(), Procs=procs)))
`
	asrLanes = `E:\work\lanes`
)

func asrPwsh(root, script string) (string, error) {
	return mgfOut(root, nil, "pwsh", "-NoProfile", "-NonInteractive", "-Command", script)
}

// processes lists both hosts and names the account the suite runs under on each.
func (s *asrSuite) processes() (procs []asrProc, me map[string]string, err error) {
	win, err := asrPwsh(s.root, asrWinList)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", asrNoHost, err)
	}
	wsl, err := mgfOut(s.root, []byte(asrWSLList), "wsl.exe", "-d", asrDistro, "-e", "python3", "-")
	if err != nil {
		return nil, nil, fmt.Errorf("fail (preflight: service:linux-wsl): %w", err)
	}
	me = map[string]string{}
	for i, out := range []string{win, wsl} {
		var l struct {
			Me    string
			Procs []asrProc
		}
		if err := json.Unmarshal([]byte(out), &l); err != nil {
			return nil, nil, err
		}
		if len(l.Procs) == 0 || l.Me == "" {
			return nil, nil, fmt.Errorf("no process or no account was read on %s", asrHosts[i])
		}
		me[asrHosts[i]] = l.Me
		for _, p := range l.Procs {
			p.Host = asrHosts[i]
			procs = append(procs, p)
		}
		fmt.Printf("    | %s: %d processes read as %s\n", asrHosts[i], len(l.Procs), l.Me)
	}
	return procs, me, nil
}

func (s *asrSuite) ownerOf(p asrProc) (string, error) {
	if p.Owner != "" {
		return p.Owner, nil
	}
	out, err := asrPwsh(s.root, fmt.Sprintf(asrWinOwner, p.PID))
	return strings.TrimSpace(out), err
}

// asrHostLogs reads the runner.log of every s75-i<n> that Stage 7.5 has not yet filed.
func asrHostLogs() (map[string][]string, error) {
	if _, err := os.Stat(asrLanes); runtime.GOOS != "windows" || err != nil {
		return nil, fmt.Errorf("%s: %s is not there (%v)", asrNoHost, asrLanes, err)
	}
	return asrReadLogs(asrLanes+`\s75-i*\runner.log`, regexp.MustCompile(`\\(s75-i\d+)\\runner\.log$`))
}

// asrKeptLogs reads the committed copies, which stay when Stage 7.5 files its runs.
func asrKeptLogs() (map[string][]string, error) {
	return asrReadLogs(asrLogs+"/*", regexp.MustCompile(`[\\/](s75-i\d+)-runner\.txt$`))
}

func asrReadLogs(glob string, name *regexp.Regexp) (map[string][]string, error) {
	files, err := filepath.Glob(glob)
	logs := map[string][]string{}
	for _, f := range files {
		m := name.FindStringSubmatch(f)
		if m == nil {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		logs[m[1]] = mgfLines(strings.TrimPrefix(string(b), "\ufeff"))
	}
	return logs, err
}

// holdsR268 fetches a commit that this clone does not have.
func (s *asrSuite) holdsR268(commit string) (bool, error) {
	if held, ok := s.holds[commit]; ok || s.r268 == "" {
		return held, nil
	}
	if _, err := s.rev(commit); err != nil {
		if _, err := s.git("fetch", "-q", "origin", commit); err != nil {
			return false, fmt.Errorf("fail (preflight: network): %w", err)
		}
	}
	base, err := s.git("merge-base", s.r268, commit)
	if err != nil {
		return false, err
	}
	s.holds[commit] = strings.TrimSpace(base) == s.r268
	fmt.Printf("    | %s holds R268: %t\n", commit, s.holds[commit])
	return s.holds[commit], nil
}

// ---- the block's entry about the runners ----

type asrRunner struct {
	name, script, commit string
	log                  []string
}

type asrListed struct {
	asrProc
	mark, cmd, end string
	parent         time.Time // the parent's creation, zero when the entry does not give it
	noParent       string    // what the "parent pid:" line says in its place
	below          []string  // the lines below the "parent pid:" line
}

type asrEntry struct {
	me      map[string]string
	runners []asrRunner
	ended   []asrListed
	gone    []asrListed // selected, and gone before their turn
}

var (
	asrAccountRe   = regexp.MustCompile(`^Account: .*SID (S-[\d-]+), on Windows; (uid \d+) in the distribution ` + regexp.QuoteMeta(asrDistro))
	asrRunnerRowRe = regexp.MustCompile(`^- (s75-i\d+): script (\S+), commit ([0-9a-f]{40}|none yet);`)
	asrListedRe    = regexp.MustCompile(`^- (windows|wsl) pid (\d+)(?:, created ([^\s,]+)(?: \(field 22 of /proc/<pid>/stat: (\d+)\))?)?(?:, owner (.+))?$`)
	asrFieldRe     = regexp.MustCompile(`^  (executable|parent pid|mark|end|command line): (.+)$`)
	asrParentRe    = regexp.MustCompile(`^(\d+)(?:,| \(parent) created ([^\s)]+)\)?$`)
	asrNoParentRe  = regexp.MustCompile(`^(\d+)(?:; (.*))?$`)
	asrDescRe      = regexp.MustCompile(`^descendant of pid (\d+) created (\S+)$`)
	asrWordRe      = regexp.MustCompile(`"[^"]*"|\S+`)
)

func asrReadEntry(lines []string) (*asrEntry, error) {
	e := &asrEntry{me: map[string]string{}}
	var into *[]asrListed
	inLog, inParent := false, false
	for _, l := range lines {
		if m := asrAccountRe.FindStringSubmatch(l); m != nil {
			e.me["windows"], e.me["wsl"] = m[1], m[2]
			continue
		}
		switch {
		case strings.HasPrefix(l, "Processes ended by this step"):
			into = &e.ended
		case strings.HasPrefix(l, "Selected in the first listing and gone by themselves"):
			into = &e.gone
		case strings.HasPrefix(l, "Left alone"):
			into = nil
		}
		if m := asrRunnerRowRe.FindStringSubmatch(l); m != nil {
			e.runners, inLog = append(e.runners, asrRunner{name: m[1], script: m[2], commit: m[3]}), false
			continue
		}
		if l == "  last lines of its runner.log:" {
			inLog = true
			continue
		}
		if text, ok := strings.CutPrefix(l, "    "); ok && inLog && len(e.runners) > 0 {
			r := &e.runners[len(e.runners)-1]
			r.log = append(r.log, text)
			continue
		}
		inLog = false
		if into == nil {
			continue
		}
		if m := asrListedRe.FindStringSubmatch(l); m != nil {
			p := asrListed{asrProc: asrProc{Host: m[1], Owner: m[5]}}
			p.PID, _ = strconv.Atoi(m[2])
			p.Ticks, _ = strconv.ParseInt("0"+m[4], 10, 64)
			var err error
			if m[3] != "" {
				if p.Created, err = time.Parse(time.RFC3339, m[3]); err != nil {
					return nil, err
				}
			}
			*into, inParent = append(*into, p), false
			continue
		}
		if strings.HasPrefix(l, "- ") {
			return nil, fmt.Errorf("the entry lists a process in an unknown form: %s", l)
		}
		if text, ok := strings.CutPrefix(l, "    "); ok && inParent {
			p := &(*into)[len(*into)-1]
			p.below = append(p.below, text)
			continue
		}
		inParent = false
		f := asrFieldRe.FindStringSubmatch(l)
		if f == nil || len(*into) == 0 {
			continue
		}
		p := &(*into)[len(*into)-1]
		var err error
		switch f[1] {
		case "executable":
			p.Exe = f[2]
		case "parent pid":
			inParent = true
			if m := asrParentRe.FindStringSubmatch(f[2]); m != nil {
				p.PPID, _ = strconv.Atoi(m[1])
				p.parent, err = time.Parse(time.RFC3339, m[2])
			} else if m := asrNoParentRe.FindStringSubmatch(f[2]); m != nil {
				p.PPID, _ = strconv.Atoi(m[1])
				p.noParent = m[2]
			} else {
				err = fmt.Errorf("its parent pid line is %q", f[2])
			}
		case "mark":
			p.mark = f[2]
			_, p.Cwd, _ = strings.Cut(f[2], ", cwd ")
		case "end":
			p.end = f[2]
			p.ended, err = time.Parse("ended "+time.RFC3339, f[2])
		case "command line":
			p.cmd = f[2]
			for _, w := range asrWordRe.FindAllString(f[2], -1) {
				p.Args = append(p.Args, strings.Trim(w, `"`))
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s pid %d: %w", p.Host, p.PID, err)
		}
	}
	if len(e.me) != 2 || len(e.runners) == 0 {
		return nil, errors.New("the entry names no account of both hosts or no runner")
	}
	return e, nil
}

func (e *asrEntry) procs() (ps []asrProc) {
	for _, p := range e.ended {
		ps = append(ps, p.asrProc)
	}
	return ps
}

// runnersOK wants the quoted lines to be the last ones of the recorded log, a log that
// is still on the lane machine to be that recorded one, and no runner there that
// started before the step's last end to be missing.
func (e *asrEntry) runnersOK(host, kept map[string][]string) error {
	want := map[string]string{"s75-i6": "ecfa5c96", "s75-i7": "2b9bc1fe"}
	var last time.Time
	for _, p := range e.ended {
		if p.ended.After(last) {
			last = p.ended
		}
	}
	names := map[string]bool{}
	for _, r := range e.runners {
		names[r.name] = true
		if r.script != asrLanes+`\`+r.name+`\lanes.ps1` || len(r.log) == 0 || !strings.HasPrefix(r.commit, want[r.name]) {
			return fmt.Errorf("the entry of %s has the script %s, the commit %s and %d log lines", r.name, r.script, r.commit, len(r.log))
		}
		log := kept[r.name]
		if len(log) < len(r.log) || !slices.Equal(log[len(log)-len(r.log):], r.log) {
			return fmt.Errorf("the quoted lines are not the last ones of %s's runner.log (%d lines recorded):\n%s", r.name, len(log), strings.Join(r.log, "\n"))
		}
		now, there := host[r.name]
		if there && !slices.Equal(now, log) {
			return fmt.Errorf("%s's runner.log on the host is not the recorded one", r.name)
		}
		fmt.Printf("    | %s: %s, the last %d of %d log lines quoted, log on the host: %t\n", r.name, r.commit, len(r.log), len(log), there)
	}
	for n := range want {
		if !names[n] {
			return fmt.Errorf("the entry does not name %s", n)
		}
	}
	for dir, log := range host {
		if len(log) == 0 {
			continue
		}
		if at, _, ok := asrStamped(log[0]); ok && at.Before(last) && !names[dir] {
			return fmt.Errorf("the runner %s started at %s and is not in the entry", dir, at)
		}
	}
	return nil
}

// endedOK applies the marks to each process listed as ended, from its quoted fields.
func (e *asrEntry) endedOK(m asrMarks) error {
	var errs []error
	for _, p := range e.ended {
		bad := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("%s pid %d: %s", p.Host, p.PID, fmt.Sprintf(format, a...)))
		}
		if p.Owner != m.me[p.Host] || p.Owner != e.me[p.Host] {
			bad("its owner %s is not the agent's account", p.Owner)
		}
		if p.Exe == "" || p.PPID == 0 || p.mark == "" || !p.ended.After(p.Created) || p.Host == "wsl" && p.Ticks == 0 {
			bad("a field is missing: %+v", p)
			continue
		}
		if d := asrDescRe.FindStringSubmatch(p.mark); d != nil {
			at, err := time.Parse(time.RFC3339, d[2])
			i := slices.IndexFunc(slices.Concat(e.ended, e.gone), func(q asrListed) bool {
				return q.Host == p.Host && q.PID == p.PPID && q.Created.Equal(at) && q.Created.Equal(p.parent)
			})
			if err != nil || d[1] != strconv.Itoa(p.PPID) || i < 0 || !p.Created.After(at) {
				bad("its mark %q is not an earlier process of the entry", p.mark)
			}
			fmt.Printf("    | %s pid %d: %s\n", p.Host, p.PID, p.mark)
			continue
		}
		kind, arg, err := m.own(p.asrProc)
		if err != nil {
			return err
		}
		if kind == "" || !strings.HasPrefix(p.mark, kind+": ") || !strings.Contains(p.mark, arg) {
			bad("its fields give the mark %q %q, the entry %q", kind, arg, p.mark)
		}
		fmt.Printf("    | %s pid %d: %s, %s\n", p.Host, p.PID, kind, arg)
		if p.parent.After(p.Created) {
			bad("its parent was created at %s, after it", p.parent)
		}
		if kind == "runner" && !slices.ContainsFunc(e.runners, func(r asrRunner) bool { return r.script == arg }) {
			bad("its runner %s has no entry", arg)
		}
	}
	if len(e.ended) == 0 {
		errs = append(errs, errors.New("the entry lists no process as ended, and s75-i7 was running"))
	}
	return errors.Join(errs...)
}

// The one process whose parent's creation time P-268 (8) (a), "The one field that
// #1029 cannot give", lets the entry leave out. No other process has this exception.
const (
	asrLonePID     = 166072
	asrLoneCreated = "2026-12-29T18:48:40.5552438Z"
	asrLoneParent  = 42640
	asrLoneMark    = `runner: -File E:\work\lanes\s75-i7\lanes.ps1; runner.log line 2026-12-29T18:48:40Z`
)

var (
	asrNoTimeRe = regexp.MustCompile(`^creation time not recorded: \S`)
	asrLostRe   = regexp.MustCompile(`\bnot recoverable: \S`)
	asrClockRe  = regexp.MustCompile(`\d\d:\d\d`)
)

func (p asrListed) lone() bool {
	return p.Host == "windows" && p.PID == asrLonePID && p.Created.Format(time.RFC3339Nano) == asrLoneCreated &&
		p.PPID == asrLoneParent && p.mark == asrLoneMark
}

// explained: the "parent pid:" line gives the reason and no time, not even an inferred
// one, and a line below it says what was searched.
func (p asrListed) explained() bool {
	return p.parent.IsZero() && asrNoTimeRe.MatchString(p.noParent) && !asrClockRe.MatchString(p.noParent) &&
		slices.ContainsFunc(p.below, asrLostRe.MatchString)
}

// fieldsOK wants all that P-268 (8) (a) has the PR quote for each process ended.
func (e *asrEntry) fieldsOK() error {
	var errs []error
	for _, p := range e.ended {
		parent, noParent := fmt.Sprintf("creation time of its parent, pid %d", p.PPID), p.parent.IsZero()
		if p.lone() {
			parent, noParent = "reason and the search in place of the "+parent, !p.explained()
		}
		for _, f := range []struct {
			what    string
			missing bool
		}{
			{"creation time", p.Created.IsZero()},
			{"start time in field 22", p.Host == "wsl" && p.Ticks == 0},
			{"owner", p.Owner == ""},
			{"executable", p.Exe == ""},
			{"parent's pid", p.PPID == 0},
			{parent, noParent},
			{"mark", p.mark == ""},
			{"time of its end", p.ended.IsZero()},
			{"command line", p.cmd == "" && !strings.HasPrefix(p.mark, "descendant ")},
		} {
			if f.missing {
				errs = append(errs, fmt.Errorf("%s pid %d: the entry does not give the %s, which P-268 (8) (a) asks for", p.Host, p.PID, f.what))
			}
		}
	}
	return errors.Join(errs...)
}

// asrFieldsFail changes the entry's text, one place at a time, and wants fieldsOK to
// fail for the process changed and with the field named.
func asrFieldsFail(lines []string) error {
	entry, err := asrReadEntry(lines)
	if err != nil {
		return err
	}
	text := strings.Join(lines, "\n") + "\n"
	ended := strings.Index(text, "\nProcesses ended by this step")
	try := func(what string, p asrListed, re, with, want string) error {
		at := ended + strings.Index(text[ended:], fmt.Sprintf("\n- %s pid %d,", p.Host, p.PID)) + 1
		old, rx := text[at:], regexp.MustCompile("(?m)"+re)
		for _, stop := range []string{"\n- ", "\n\n"} {
			if i := strings.Index(old, stop); i >= 0 {
				old = old[:i+1]
			}
		}
		if n := len(rx.FindAllString(old, -1)); n != 1 {
			return fmt.Errorf("%s: %d places to change in\n%s", what, n, old)
		}
		changed, err := asrReadEntry(strings.Split(text[:at]+rx.ReplaceAllString(old, with)+text[at+len(old):], "\n"))
		if err != nil {
			return fmt.Errorf("%s: the changed entry cannot be read: %w", what, err)
		}
		if err = changed.fieldsOK(); err == nil || !strings.Contains(err.Error(), "the entry does not give the "+want) {
			return fmt.Errorf("%s: want a failure for the %s, got %v", what, want, err)
		}
		fmt.Printf("    | %s: fails\n", what)
		return nil
	}
	i := slices.IndexFunc(entry.ended, asrListed.lone)
	if i < 0 {
		return fmt.Errorf("the entry does not list pid %d as P-268 (8) (a) has it", asrLonePID)
	}
	const noTime, noReason = "creation time of its parent", "reason and the search"
	var errs []error
	for _, c := range []struct{ what, re, with, want string }{
		{"no word on the missing time", `^(  parent pid: \d+);.*$`, "$1", noReason},
		{"no reason", `(creation time not recorded:).*$`, "$1", noReason},
		{"no word on the search", `^    .*not recoverable:.*\n`, "", noReason},
		{"nothing said to be searched", `(not recoverable:).*$`, "$1", noReason},
		{"an inferred time beside the reason", `^(  parent pid: \d+;.*)$`, "$1; about 18:48:22Z", noReason},
		{"an inferred time as the parent's", `^(  parent pid: \d+);.*$`, "$1, created 2026-12-29T18:48:22Z", noReason},
		{"no creation time", `^(- windows pid \d+), created [^,]+`, "$1", "creation time,"},
		{"no owner", `^(- windows pid .*), owner .*$`, "$1", "owner,"},
		{"no executable", `^  executable: .*\n`, "", "executable,"},
		{"no parent's pid", `^  parent pid: .*\n`, "", "parent's pid,"},
		{"no mark", `^  mark: .*\n`, "", "mark,"},
		{"no end", `^  end: .*\n`, "", "time of its end,"},
		{"no command line", `^  command line: .*\n`, "", "command line,"},
		{"another pid", `^- windows pid \d+`, "- windows pid 166073", noTime},
		{"another host", `^- windows pid`, "- wsl pid", noTime},
		{"another creation time", `created 2026-12-29T18:48:40\.5552438Z`, "created 2026-12-29T18:48:40.5552439Z", noTime},
		{"another parent pid", `^  parent pid: \d+`, "  parent pid: 42641", noTime},
		{"another runner in the mark", `^(  mark: .*s75-i)7`, "${1}8", noTime},
		{"another kind of mark", `^  mark: runner:`, "  mark: windows lane:", noTime},
	} {
		errs = append(errs, try(fmt.Sprintf("pid %d, %s", asrLonePID, c.what), entry.ended[i], c.re, c.with, c.want))
	}
	why := "; " + entry.ended[i].noParent + "\n    " + strings.Join(entry.ended[i].below, "\n    ")
	for j, p := range entry.ended {
		if j == i {
			continue
		}
		what := fmt.Sprintf("%s pid %d, no creation time of its parent", p.Host, p.PID)
		errs = append(errs, try(what, p, `^(  parent pid: \d+), created .*$`, "$1", noTime),
			try(what+" but the reason of the other", p, `^(  parent pid: \d+), created .*$`, "${1}"+strings.ReplaceAll(why, "$", "$$"), noTime))
	}
	return errors.Join(errs...)
}

// leftAlone plants, beside the runner and the WSL lane that the entry lists, the
// processes that P-268 (8) (a) leaves alone. Each has a twin that the marks select.
func (e *asrEntry) leftAlone(m asrMarks) error {
	i := slices.IndexFunc(e.ended, func(p asrListed) bool { return strings.HasPrefix(p.mark, "runner: ") })
	if i < 0 {
		return errors.New("the entry lists no ended runner")
	}
	runner := e.ended[i].asrProc
	runner.ended = time.Time{}
	m.owner = func(p asrProc) (string, error) { return p.Owner, nil }
	holds := func(held bool) func(string) (bool, error) { return func(string) (bool, error) { return held, nil } }
	m.holds = holds(false)
	r268 := m
	r268.holds = holds(true)
	with := func(edit func(*asrProc)) asrProc { p := runner; edit(&p); return p }
	child := func(at time.Time) asrProc {
		return asrProc{Host: "windows", Owner: runner.Owner, Exe: `C:\Windows\System32\cmd.exe`, PID: runner.PID + 1, PPID: runner.PID, Created: at, Args: []string{"cmd.exe"}}
	}
	ended := e.ended[i].asrProc
	// A runner started a day later, when R268 is on main: only its log tells whether it
	// waits for a commit or has one.
	later := with(func(p *asrProc) { p.PID, p.Created = p.PID+2, ended.ended.Add(24*time.Hour) })
	dir := asrRunnerRe.FindStringSubmatch(asrFile(later.Args))[1]
	logged := func(m asrMarks, text ...string) asrMarks {
		m.logs = maps.Clone(m.logs)
		m.logs[dir] = nil
		for i, l := range text {
			m.logs[dir] = append(m.logs[dir], later.Created.Add(time.Duration(i)*time.Minute).UTC().Format(time.RFC3339)+" "+l)
		}
		return m
	}
	const starts, commit = "limits: affinity 0xFFFF", "evidence commit E: " + asrC
	for _, c := range []struct {
		what  string
		m     asrMarks
		p     asrProc
		ended []asrProc
		want  int
	}{
		{"the runner itself", m, runner, nil, 1},
		{"a path of Stage 7.5 after -Command", m, with(func(p *asrProc) {
			p.Args = []string{"pwsh.exe", "-Command", "Get-Content", "-File", runner.Args[slices.Index(runner.Args, "-File")+1]}
		}), nil, 0},
		{"another owner", m, with(func(p *asrProc) { p.Owner = "S-1-5-18" }), nil, 0},
		{"a runner on a commit that holds R268", r268, runner, nil, 0},
		{"a later runner that waits for a commit", logged(r268, starts), later, nil, 1},
		{"that runner once its commit holds R268", logged(r268, starts, commit), later, nil, 0},
		{"that runner once its commit does not hold R268", logged(m, starts, commit), later, nil, 1},
		{"a child of the ended runner", m, child(ended.ended.Add(-time.Second)), []asrProc{ended}, 1},
		{"a child of a later process with its pid", m, child(ended.ended.Add(time.Second)), []asrProc{ended}, 0},
	} {
		sel, err := c.m.selected([]asrProc{c.p}, c.ended)
		if err != nil {
			return err
		}
		fmt.Printf("    | %s: selected %d\n", c.what, len(sel))
		if len(sel) != c.want {
			return fmt.Errorf("the marks select %d of %s, want %d", len(sel), c.what, c.want)
		}
	}
	if again := with(func(p *asrProc) { p.Created = ended.ended.Add(time.Hour) }); again.same(ended) || !runner.same(ended) {
		return errors.New("a later process with an ended pid is taken for the ended one")
	}
	return nil
}

// ---- the block's proof ----

var (
	asrBlockCRe = regexp.MustCompile("(?m)^- C, the proof commit: `([0-9a-f]{40})`$")
	asrBlockBRe = regexp.MustCompile("(?m)^- B, its merge base with `origin/main`: `([0-9a-f]{40})`$")
	asrBlockT2  = regexp.MustCompile("(?m)^\\*\\*\\(t2\\)\\*\\* `([0-9a-f]+)`, Windows, default tag: ([0-9.]+) s from `started:` to `ended:` .*?, (\\d+) bytes and SHA-256 `([0-9A-F]{64})`")
	asrBlockT4  = regexp.MustCompile("(?m)^- (windows|wsl): `(harness-gate: PASS modules \\([^)]+\\))`")
)

func asrQuoted(block string, rs []asrRecord) error {
	ps, err := asrPairs(rs)
	if err != nil {
		return err
	}
	if err := asrSame(ps); err != nil {
		return err
	}
	rows := map[string][]string{}
	n := 0
	for _, l := range strings.Split(block, "\n") {
		if c := mgfCells(l); strings.HasPrefix(l, "| w") && len(c) == 9 {
			rows[c[0]+" "+c[1]] = c
			n++
		}
	}
	if n != len(ps) || len(rows) != len(ps) {
		return fmt.Errorf("the block's t1 table has %d rows for %d pairs, want %d", n, len(rows), len(ps))
	}
	for _, p := range ps {
		c := rows[p.host+" "+p.tag]
		if len(c) != 9 || c[2] != strconv.FormatInt(p.c.size, 10) || c[3] != "`"+p.b.sum+"`" || c[4] != "`"+p.c.sum+"`" ||
			c[5] != fmt.Sprintf("%.0f s", p.b.took().Seconds()) || c[6] != fmt.Sprintf("%.0f s", p.c.took().Seconds()) {
			return fmt.Errorf("the block's t1 row of %s %s is %q, not what the records have", p.host, p.tag, c)
		}
	}
	for _, r := range rs {
		switch r.run {
		case "t2":
			m := asrBlockT2.FindStringSubmatch(block)
			if m == nil || !strings.HasPrefix(asrSlow, m[1]) || m[3] != strconv.Itoa(asrSlowBytes) || m[4] != asrSlowSum || m[4] != r.sum {
				return fmt.Errorf("the block's t2 line is %q", m)
			}
			if s, err := strconv.ParseFloat(m[2], 64); err != nil || math.Abs(s-r.took().Seconds()) > 0.001 || r.took() > asrReadLimit {
				return fmt.Errorf("the block gives t2 %s s, the record %s (%v)", m[2], r.took(), err)
			}
		case "t4":
			line, err := asrLine(r.text, "harness-gate: PASS modules (")
			if err != nil {
				return err
			}
			var got []string
			for _, m := range asrBlockT4.FindAllStringSubmatch(block, -1) {
				if m[1] == r.host {
					got = append(got, m[2])
				}
			}
			if took, err := asrGateTime(r.text, "modules"); err != nil || took > asrGateLimit || !slices.Equal(got, []string{line}) {
				return fmt.Errorf("the block quotes %q for %s, the record has %q (%v)", got, r.host, line, err)
			}
		}
	}
	return nil
}

// asrQuotedRecords wants each record in the block in full, byte for byte the copy.
func asrQuotedRecords(block string, rs []asrRecord) error {
	quoted := map[string]string{}
	for _, f := range lqbFences(block) {
		if len(f.lines) > 0 && strings.HasPrefix(f.lines[0], "run: ") {
			name := strings.Trim(f.intro, "`")
			if _, twice := quoted[name]; twice {
				return fmt.Errorf("the block quotes %s twice", name)
			}
			quoted[name] = strings.Join(f.lines, "\n") + "\n"
		}
	}
	for _, r := range rs {
		if quoted[r.name] != r.raw {
			return fmt.Errorf("the block's %s is not the suite's copy:\n%s", r.name, mgfTail(quoted[r.name], 5))
		}
		fmt.Printf("    | %s: %.1f GiB, %s\n", r.name, float64(r.peak)/(1<<30), r.raw[strings.LastIndex(r.raw, "sha256: "):len(r.raw)-1])
	}
	if len(quoted) != len(rs) {
		return fmt.Errorf("the block quotes %d records, the suite has %d", len(quoted), len(rs))
	}
	return nil
}

func asrCommits(rs []asrRecord) error {
	n := map[string]int{}
	for _, r := range rs {
		n[r.run+" "+r.reader+" "+r.tree]++
	}
	fmt.Printf("    | records by run, reader and tree: %v\n", n)
	want := map[string]int{"t1 " + asrB + " " + asrFast: 10, "t1 " + asrC + " " + asrFast: 10, "t2 " + asrC + " " + asrSlow: 1, "t4 " + asrC + " " + asrC: 2}
	for k, v := range want {
		if n[k] != v {
			return fmt.Errorf("%d records of %s, want %d", n[k], k, v)
		}
	}
	if len(n) != len(want) {
		return fmt.Errorf("the records are of %v", n)
	}
	return nil
}

// ---- gatefail commits (P-269 (6)) ----

const (
	asrRunsDir    = "docs/stories/harness-DSH-M5/evidence/runs/"
	asrRootPkg    = "github.com/smartpcr/agent-plugin/" + rctsMod
	asrTimeLimit  = "panic: test timed out after 30m0s"
	asrGatefailN  = 2 // a stage makes two at most
	asrQueueStage = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-harness-gate-root-test-time-and-queue-test-repair-on-main"
)

type asrFlaky struct{ name, sub, file, line, pkg string }

// asrSix is P-269's table; the table gives no line for the lanediag test.
var asrSix = []asrFlaky{
	{"TestLaneQueueLapsesUnclaimedWindows", "", "lanequeue_test.go", "613", asrRootPkg},
	{"TestLaneQueueKeepsADiagnosisTurn", "A_never_claims", "lanequeue_test.go", "648", asrRootPkg},
	{"TestLanerunStandLogsOnlyChanges", "", "lanequeue_test.go", "977", asrRootPkg},
	{"TestLanediagPassesItsTicketAndYields", "the_queue_lock_is_busy_at_its_yield", "lanediag_test.go", "", asrRootPkg},
	{"TestAckProbeJoinsTheSender", "sends_and_exits", "ackprobe_test.go", "157", asrRootPkg},
	{"TestS39MCPProbeHelperServer", "never_answers_initialize", "dhs39stdio_test.go", "235", asrRootPkg + "/acceptance"},
}

func (f asrFlaky) path() string {
	return strings.TrimPrefix(f.pkg, "github.com/smartpcr/agent-plugin/") + "/" + f.file
}

var (
	asrGatefailRe = regexp.MustCompile(`^` + regexp.QuoteMeta(asrRunsDir) + `gatefail-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)
	asrFullHashRe = regexp.MustCompile(`^(?:commit: )?([0-9a-f]{40})$`)
	asrFailRe     = regexp.MustCompile(`^( *)--- FAIL: ([^\s/]+)(?:/(\S+))? \([0-9.]+s\)$`)
	asrWhereRe    = regexp.MustCompile(`^( +)(\w+_test\.go):(\d+): `)
	asrFailPkgRe  = regexp.MustCompile(`^FAIL\t(\S+)\t[0-9.]+s$`)
	asrFailEndRe  = regexp.MustCompile(`^(FAIL|exit status \d+)$`)
	asrRunningRe  = regexp.MustCompile(`^\t(running tests:|\tTest\S+ \([0-9a-z.]+\))$`)
	asrRootTestRe = regexp.MustCompile(`^` + rctsMod + `/[^/]+_test\.go$`)
)

type asrGatefail struct {
	failed string
	lines  []string // the failing lines
	tests  []asrFlaky
	limit  bool // the root package's time limit, and no failed test
}

// concerns says whether a path is a test file that the failure is about.
func (g asrGatefail) concerns(p string) bool {
	return g.limit && asrRootTestRe.MatchString(p) || slices.ContainsFunc(g.tests, func(f asrFlaky) bool { return f.path() == p })
}

// asrReadGatefail wants the failed commit's full hash and then failing lines of the
// kind P-269 (6) is for, and nothing else.
func asrReadGatefail(text string) (g asrGatefail, err error) {
	ls := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	m := asrFullHashRe.FindStringSubmatch(ls[0])
	if m == nil {
		return g, fmt.Errorf("its first line %q is no full hash", ls[0])
	}
	g.failed = m[1]
	var cur *asrFlaky
	inCase, deep := false, -1 // in the table's case; the indent of the last place named
	shown, pkgs := map[string]bool{}, []string{}
	for _, l := range ls[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		g.lines = append(g.lines, l)
		if m := asrFailRe.FindStringSubmatch(l); m != nil {
			deep = -1
			if m[3] != "" {
				if cur == nil || m[2] != cur.name || m[3] != cur.sub || m[1] == "" {
					return g, fmt.Errorf("%s/%s is not the case of the table", m[2], m[3])
				}
				inCase = true
				continue
			}
			i := slices.IndexFunc(asrSix, func(f asrFlaky) bool { return f.name == m[2] })
			if i < 0 || m[1] != "" {
				return g, fmt.Errorf("%s is none of the six tests", m[2])
			}
			cur, inCase = &asrSix[i], asrSix[i].sub == ""
			g.tests = append(g.tests, *cur)
			continue
		}
		if m := asrWhereRe.FindStringSubmatch(l); m != nil && (deep < 0 || len(m[1]) <= deep) {
			if cur == nil || !inCase || m[2] != cur.file || cur.line != "" && m[3] != cur.line {
				return g, fmt.Errorf("%s:%s is not the line of the table", m[2], m[3])
			}
			shown[cur.name], deep = true, len(m[1])
			continue
		}
		if deep >= 0 && len(l)-len(strings.TrimLeft(l, " ")) > deep {
			continue // the rest of the failure's message
		}
		cur, deep = nil, -1
		switch m := asrFailPkgRe.FindStringSubmatch(l); {
		case m != nil:
			pkgs = append(pkgs, m[1])
		case l == asrTimeLimit:
			g.limit = true
		case strings.HasPrefix(l, "panic:"):
			return g, fmt.Errorf("%q is another panic", l)
		case asrFailEndRe.MatchString(l) || g.limit && asrRunningRe.MatchString(l):
		default:
			return g, fmt.Errorf("%q is no failing line", l)
		}
	}
	if g.limit == (len(g.tests) > 0) {
		return g, fmt.Errorf("it has %d failed tests, time limit %t, want one of the two", len(g.tests), g.limit)
	}
	if g.limit && len(pkgs) == 0 {
		return g, errors.New("it does not name the package that ended at the time limit")
	}
	for _, p := range pkgs {
		if g.limit && p != asrRootPkg || !g.limit && !slices.ContainsFunc(g.tests, func(f asrFlaky) bool { return f.pkg == p }) {
			return g, fmt.Errorf("%s fails too", p)
		}
	}
	for _, f := range g.tests {
		if !shown[f.name] {
			return g, fmt.Errorf("the failing line of %s is missing", f.name)
		}
	}
	return g, nil
}

// asrListsGatefail wants one item of the PR to name both commits and quote the lines.
func asrListsGatefail(pr, c string, g asrGatefail) error {
	ls := strings.Split(pr, "\n")
	for i, l := range ls {
		if !strings.Contains(l, c[:7]) || !strings.Contains(l, g.failed[:7]) {
			continue
		}
		end := slices.IndexFunc(ls[i+1:], func(l string) bool { return strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "#") })
		if end < 0 {
			end = len(ls) - i - 1
		}
		item := strings.Join(ls[i:i+1+end], "\n")
		for _, f := range g.lines {
			if !strings.Contains(item, strings.TrimSpace(f)) {
				return fmt.Errorf("the PR's entry lacks its failing line %q", f)
			}
		}
		return nil
	}
	return errors.New("the PR has no entry of it with the failed commit")
}

type asrGit func(args ...string) (string, error)

// holds says whether commit c has commit a in its history.
func (git asrGit) holds(c, a string) (bool, error) {
	base, err := git("merge-base", a, c)
	return strings.TrimSpace(base) == a, err
}

// gatefail checks commit c, which adds p, by every rule of P-269 (6) but the count.
func (git asrGit) gatefail(c, p, head, cutoff, pr string, changed []string) error {
	out, err := git("rev-list", "--parents", "-n", "1", c)
	if err != nil {
		return err
	}
	if n := len(strings.Fields(out)) - 1; n != 1 {
		return fmt.Errorf("it has %d parents", n)
	}
	if out, err = git("diff", "--name-status", "--no-renames", c+"~1", c); err != nil {
		return err
	}
	if ls := mgfLines(out); !slices.Equal(ls, []string{"A\t" + p}) {
		return fmt.Errorf("it changes %q, not only this file", ls)
	}
	name := asrGatefailRe.FindStringSubmatch(p)
	if name == nil {
		return errors.New("this is no name of a gatefail file")
	}
	if _, err := time.Parse("20060102T1504Z", name[2]); err != nil {
		return fmt.Errorf("the name has no UTC stamp: %w", err)
	}
	if out, err = git("show", c+":"+p); err != nil {
		return err
	}
	g, err := asrReadGatefail(out)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(g.failed, name[1]) {
		return fmt.Errorf("its hash %s does not begin with %s", g.failed, name[1])
	}
	if held, err := git.holds(c, g.failed); err != nil || !held {
		return fmt.Errorf("%s is no ancestor of it (%v)", g.failed, err)
	}
	if cutoff != "" {
		if held, err := git.holds(g.failed, cutoff); err != nil || held {
			return fmt.Errorf("%s holds Stage 22.18's squash commit: %t (%v)", g.failed, held, err)
		}
	}
	if i := slices.IndexFunc(changed, g.concerns); i >= 0 {
		return fmt.Errorf("the stage changes the test file concerned, %s", changed[i])
	}
	if err := asrListsGatefail(pr, c, g); err != nil {
		return err
	}
	if _, err := git("diff", "--quiet", c, head, "--", p); err != nil {
		return fmt.Errorf("X holds it with other bytes: %w", err)
	}
	return nil
}

// paths lists what changed from base to head without this stage's e2e files and the
// files of its gatefail commits, which it lists in out. A gatefail- file that breaks a
// rule stays in left and gives an error.
func (git asrGit) paths(base, head, cutoff, pr string) (left, out []string, err error) {
	diff, err := git("diff", "--name-only", "--no-renames", base, head)
	if err != nil {
		return nil, nil, err
	}
	adds := []string{"log", "--full-history", "-m", "--no-renames", "--diff-filter=A", "--format=%H"}
	all, err := git(append(adds, base+".."+head, "--", ":(glob)"+asrRunsDir+"gatefail-*")...)
	if err != nil {
		return nil, nil, err
	}
	n := len(slices.Compact(slices.Sorted(slices.Values(mgfLines(all)))))
	changed := mgfLines(diff)
	var errs []error
	for _, p := range changed {
		if dir := rctsMod + "/test/e2e/harness-DSH-M5/"; strings.HasPrefix(p, dir+asrTop) || strings.HasPrefix(p, dir+asrData) {
			continue
		}
		if !strings.HasPrefix(path.Base(p), "gatefail-") {
			left = append(left, p)
			continue
		}
		added, err := git(append(adds, base+".."+head, "--", ":(literal)"+p)...)
		if err != nil {
			return nil, nil, err
		}
		bad := errors.New("no commit from M to X adds it")
		if n > asrGatefailN {
			bad = fmt.Errorf("the stage has %d gatefail commits, want at most %d", n, asrGatefailN)
		} else {
			for _, c := range slices.Compact(mgfLines(added)) {
				if bad = git.gatefail(c, p, head, cutoff, pr, changed); bad == nil {
					break
				}
				bad = fmt.Errorf("commit %.7s: %w", c, bad)
			}
		}
		if bad == nil {
			out = append(out, p)
			continue
		}
		left, errs = append(left, p), append(errs, fmt.Errorf("%s: %w", p, bad))
	}
	return left, out, errors.Join(errs...)
}

func asrStray(left []string) []string {
	return slices.DeleteFunc(slices.Clone(left), func(p string) bool { return strings.HasPrefix(p, asrSurface+"/") })
}

const (
	asrSixLines = `--- FAIL: TestLaneQueueLapsesUnclaimedWindows (31.42s)
    lanequeue_test.go:613: C after A's window: exit 0, want 121:
        lanerun: gen 7
--- FAIL: TestLaneQueueKeepsADiagnosisTurn (0.00s)
    --- FAIL: TestLaneQueueKeepsADiagnosisTurn/A_never_claims (12.07s)
        lanequeue_test.go:648: B in A's turn: exit 0, want 121:
            lanerun: gen 3
--- FAIL: TestLanerunStandLogsOnlyChanges (4.88s)
    lanequeue_test.go:977: the ticket's tries span 0s, want many tries over the stand
--- FAIL: TestLanediagPassesItsTicketAndYields (0.02s)
    --- FAIL: TestLanediagPassesItsTicketAndYields/the_queue_lock_is_busy_at_its_yield (47.31s)
        lanediag_test.go:1661: bbbbbbb-win in the unyielded turn: exit 0, want 121:
            lanerun: gen 4
--- FAIL: TestAckProbeJoinsTheSender (0.00s)
    --- FAIL: TestAckProbeJoinsTheSender/sends_and_exits (3.01s)
        ackprobe_test.go:157: got "", context deadline exceeded; want the acknowledgment read back
FAIL
FAIL	` + asrRootPkg + `	1286.312s
--- FAIL: TestS39MCPProbeHelperServer (0.00s)
    --- FAIL: TestS39MCPProbeHelperServer/never_answers_initialize (2.04s)
        dhs39stdio_test.go:235: server received [], want [initialize]
FAIL
FAIL	` + asrRootPkg + `/acceptance	61.207s
`
	asrOneLine = `--- FAIL: TestLanerunStandLogsOnlyChanges (4.88s)
    lanequeue_test.go:977: the ticket's tries span 0s, want many tries over the stand
`
	asrLimitLines = asrTimeLimit + `
	running tests:
		TestLaneQueueSerializesTheHandover (19m2s)
FAIL	` + asrRootPkg + `	1801.604s
`
)

// asrPlanted runs paths on commits of a repository of its own: each case is a branch
// after two commits of the stage, F and G, that change the reader and whose gates failed.
func asrPlanted() (err error) {
	dir, err := os.MkdirTemp("", "asr-gatefail-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	git := asrGit(func(args ...string) (string, error) { return mgfOut(dir, nil, "git", args...) })
	if _, err := git("init", "-q"); err != nil {
		return err
	}
	commit := func(ref, from, merge string, files map[string]string) string {
		b := &strings.Builder{}
		fmt.Fprintf(b, "commit refs/heads/%s\ncommitter e2e <e2e@example.com> 1798560000 +0000\ndata %d\n%s\n", ref, len(ref), ref)
		if from != "" {
			fmt.Fprintf(b, "from %s\n", from)
		}
		if merge != "" {
			fmt.Fprintf(b, "merge %s\n", merge)
		}
		for _, p := range slices.Sorted(maps.Keys(files)) {
			fmt.Fprintf(b, "M 100644 inline %s\ndata %d\n%s\n", p, len(files[p]), files[p])
		}
		return b.String() + "\n"
	}
	load := func(stream string) (map[string]string, error) {
		if _, err := mgfOut(dir, []byte(stream), "git", "fast-import", "--quiet"); err != nil {
			return nil, err
		}
		out, err := git("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")
		refs := map[string]string{}
		for _, l := range mgfLines(out) {
			name, hash, _ := strings.Cut(l, " ")
			refs[name] = hash
		}
		return refs, err
	}
	reader, queueTest := asrSurface+"/trace.go", asrSix[0].path()
	refs, err := load(commit("M", "", "", map[string]string{reader: "0", queueTest: "0"}) +
		commit("squash", "refs/heads/M", "", map[string]string{queueTest: "1"}) +
		commit("F", "refs/heads/M", "", map[string]string{reader: "1"}) +
		commit("G", "refs/heads/F", "", map[string]string{reader: "2"}))
	if err != nil {
		return err
	}
	F, G, squash := refs["F"], refs["G"], refs["squash"]
	file := func(failed string) string { return asrRunsDir + "gatefail-" + failed[:7] + "-20261229T1830Z.txt" }
	rec := func(failed, lines string) map[string]string {
		return map[string]string{file(failed): "commit: " + failed + "\n" + lines}
	}
	at := func(p, text string) []map[string]string { return []map[string]string{{p: text}} }
	six := []map[string]string{rec(G, asrSixLines)}
	one := func(old, with string) []map[string]string {
		return []map[string]string{rec(G, strings.Replace(asrOneLine, old, with, 1))}
	}
	type planted struct {
		what    string
		commits []map[string]string
		merge   string
		cutoff  string
		pr      func(string) string
		out     int
		want    string // of the error, "" for none
	}
	cases := []planted{
		{what: "a record of the six tests", commits: six, out: 1},
		{what: "a record of the time limit", commits: []map[string]string{rec(G, asrLimitLines)}, out: 1},
		{what: "two records", commits: []map[string]string{rec(F, asrOneLine), rec(G, asrLimitLines)}, out: 2},
		{what: "a record and a later change of the reader", commits: append(slices.Clone(six), map[string]string{reader: "3"}), out: 1},

		{what: "a record that a later commit changes", commits: append(slices.Clone(six), rec(G, asrOneLine)), want: "other bytes"},
		{what: "a third record", commits: []map[string]string{rec(F, asrOneLine), rec(G, asrOneLine), at(strings.Replace(file(G), "1830Z", "1930Z", 1), "commit: "+G+"\n"+asrOneLine)[0]}, want: "3 gatefail commits"},
		{what: "a commit with a further path", commits: []map[string]string{{file(G): six[0][file(G)], reader: "3"}}, want: "not only this file"},
		{what: "a merge commit", commits: six, merge: F, want: "2 parents"},
		{what: "a record in another folder", commits: at(asrSurface+"/"+path.Base(file(G)), six[0][file(G)]), want: "no name of a gatefail file"},
		{what: "a name without its hash", commits: at(asrRunsDir+"gatefail-20261229T1830Z.txt", six[0][file(G)]), want: "no name of a gatefail file"},
		{what: "a name with an impossible stamp", commits: at(strings.Replace(file(G), "1229T", "1329T", 1), six[0][file(G)]), want: "no UTC stamp"},
		{what: "a name with another commit's hash", commits: at(file(F), six[0][file(G)]), want: "does not begin with"},
		{what: "a short hash", commits: at(file(G), G[:7]+"\n"+asrOneLine), want: "no full hash"},
		{what: "a failed commit that is no ancestor", commits: []map[string]string{rec(squash, asrOneLine)}, want: "no ancestor"},
		{what: "a failed commit that holds the cutoff", commits: six, cutoff: F, want: "squash commit: true"},
		{what: "another failed test", commits: []map[string]string{rec(G, asrOneLine+"--- FAIL: TestBudgetStoreAppend (1.20s)\n    budget_test.go:88: late\n")}, want: "none of the six"},
		{what: "another case of one of the six", commits: []map[string]string{rec(G, strings.Replace(asrSixLines, "A_never_claims", "A_yields", 1))}, want: "not the case of the table"},
		{what: "another line of one of the six", commits: one(":977:", ":970:"), want: "not the line of the table"},
		{what: "one of the six without its line", commits: one(asrOneLine[strings.Index(asrOneLine, "\n")+1:], ""), want: "failing line of TestLanerunStandLogsOnlyChanges is missing"},
		{what: "another package that fails", commits: []map[string]string{rec(G, asrOneLine+"FAIL\t"+asrRootPkg+"/analyzers\t3.1s\n")}, want: "/analyzers fails too"},
		{what: "another panic", commits: []map[string]string{rec(G, "panic: runtime error: index out of range\n")}, want: "another panic"},
		{what: "another time limit", commits: []map[string]string{rec(G, strings.Replace(asrLimitLines, "30m0s", "10m0s", 1))}, want: "another panic"},
		{what: "the time limit of another package", commits: []map[string]string{rec(G, strings.Replace(asrLimitLines, "harness-gate\t", "harness-gate/surface\t", 1))}, want: "/surface fails too"},
		{what: "the time limit beside a failed test", commits: []map[string]string{rec(G, asrOneLine+asrLimitLines)}, want: "want one of the two"},
		{what: "no failing line", commits: []map[string]string{rec(G, "")}, want: "want one of the two"},
		{what: "a further text", commits: []map[string]string{rec(G, asrOneLine+"The host was busy.\n")}, want: "no failing line"},
		{what: "a stage that changes the test file concerned", commits: append([]map[string]string{{queueTest: "2"}}, six...), want: "changes the test file concerned"},
		{what: "the time limit in a stage that changes a root test", commits: []map[string]string{{rctsMod + "/new_test.go": "1"}, rec(G, asrLimitLines)}, want: "changes the test file concerned"},
		{what: "a record that the PR does not list", commits: six, pr: func(string) string { return "" }, want: "the PR has no entry"},
		{what: "a PR that does not name the failed commit", commits: six, pr: func(s string) string { return strings.ReplaceAll(s, G, F) }, want: "the PR has no entry"},
		{what: "a PR without one of its failing lines", commits: six, pr: func(s string) string { return strings.Replace(s, "lanequeue_test.go:977:", "", 1) }, want: "lacks its failing line"},
	}
	stream := &strings.Builder{}
	for i, c := range cases {
		from := G
		for j, files := range c.commits {
			merge := ""
			if j == 0 {
				merge = c.merge
			}
			ref := fmt.Sprintf("c%d-%d", i, j)
			stream.WriteString(commit(ref, from, merge, files))
			from = "refs/heads/" + ref
		}
	}
	if refs, err = load(stream.String()); err != nil {
		return err
	}
	for i, c := range cases {
		pr, records := &strings.Builder{}, []string{}
		for j, files := range c.commits {
			for p, text := range files {
				if strings.HasPrefix(path.Base(p), "gatefail-") {
					hash, lines, _ := strings.Cut(strings.TrimPrefix(text, "commit: "), "\n")
					fmt.Fprintf(pr, "- Gatefail commit `%s` for the failed gate of `%s`:\n%s\n", refs[fmt.Sprintf("c%d-%d", i, j)], hash, lines)
					records = append(records, p)
				}
			}
		}
		text, cutoff := pr.String(), squash
		if c.pr != nil {
			text = c.pr(text)
		}
		if c.cutoff != "" {
			cutoff = c.cutoff
		}
		left, out, err := git.paths(refs["M"], refs[fmt.Sprintf("c%d-%d", i, len(c.commits)-1)], cutoff, text)
		if c.want == "" {
			if stray := asrStray(left); err != nil || len(out) != c.out || len(stray) > 0 {
				return fmt.Errorf("%s: want %d files left out, got %q, and outside the reader %q: %w", c.what, c.out, out, stray, err)
			}
			fmt.Printf("    | %s: %d left out\n", c.what, len(out))
			continue
		}
		kept := !slices.ContainsFunc(records, func(p string) bool { return !slices.Contains(left, p) })
		if err == nil || !strings.Contains(err.Error(), c.want) || len(out) > 0 || !kept {
			return fmt.Errorf("%s: want a failure with %q and nothing left out, got %q left out and %v", c.what, c.want, out, err)
		}
		fmt.Printf("    | %s: fails, %s\n", c.what, c.want)
	}
	return nil
}

// ---- the steps ----

type asrState struct {
	records []asrRecord
	pairs   []asrPair
	traced  asrTraced
	modules []time.Duration

	pr    string // the PR's text
	block string
	entry *asrEntry
	lines []string // the entry's text
	marks asrMarks
	host  map[string][]string
	kept  map[string][]string
	procs []asrProc
	sel   []asrProc

	left, leftOut, readers []string
	gatefail               error // what paths says of a gatefail- file that breaks a rule
	base                   string
}

func (st *asrState) of(run string, n int) func() error {
	return func() (err error) {
		st.records, err = asrOf(run, n)
		return err
	}
}

func (st *asrState) given() (err error) {
	if err = asr.ready(); err != nil {
		return err
	}
	if st.pr, err = asr.text(); err != nil {
		return err
	}
	if st.block, err = asr.block(st.pr); err != nil {
		return err
	}
	st.records, err = asrRecords()
	return err
}

func (st *asrState) look() (err error) {
	for _, f := range lqbFences(st.block) {
		if strings.HasPrefix(f.intro, "#### Stage 7.5's runners") {
			st.lines = f.lines
			if st.entry, err = asrReadEntry(f.lines); err != nil {
				return err
			}
		}
	}
	if st.entry == nil {
		return errors.New("the block has no entry about Stage 7.5's runners")
	}
	var me map[string]string
	if st.host, err = asrHostLogs(); err != nil {
		return err
	}
	if st.kept, err = asrKeptLogs(); err != nil {
		return err
	}
	logs := maps.Clone(st.kept)
	maps.Copy(logs, st.host)
	if st.procs, me, err = asr.processes(); err != nil {
		return err
	}
	st.marks = asrMarks{me: me, logs: logs, holds: asr.holdsR268, owner: asr.ownerOf}
	st.sel, err = st.marks.selected(st.procs, st.entry.procs())
	return err
}

func (st *asrState) noneBack() error {
	for _, q := range slices.Concat(st.entry.ended, st.entry.gone) {
		if i := slices.IndexFunc(st.procs, q.same); i >= 0 {
			return fmt.Errorf("still there: %s", st.procs[i])
		}
	}
	return nil
}

func (st *asrState) noneSelected() error {
	fmt.Printf("    | %d of %d processes selected\n", len(st.sel), len(st.procs))
	if len(st.sel) > 0 {
		return fmt.Errorf("the marks select %v", st.sel)
	}
	return nil
}

func (st *asrState) readGit() error {
	c, b := asrBlockCRe.FindStringSubmatch(st.block), asrBlockBRe.FindStringSubmatch(st.block)
	if c == nil || b == nil || c[1] != asrC || b[1] != asrB {
		return fmt.Errorf("the block's C and B are %q and %q, the suite's records are of %s and %s", c, b, asrC, asrB)
	}
	cutoff, err := asr.queueSquash()
	if err != nil {
		return err
	}
	st.left, st.leftOut, st.gatefail = asrGit(asr.git).paths(asr.base, asr.head, cutoff, st.pr)
	out := ""
	if out, err = asr.git(append([]string{"diff", "--name-only", "--no-renames", asrC, asr.head, "--"}, asrReaders...)...); err != nil {
		return err
	}
	st.readers = mgfLines(out)
	out, err = asr.git("merge-base", asrC, "origin/main")
	st.base = strings.TrimSpace(out)
	fmt.Printf("    | %d paths left from M to X, %d reader paths from C to X, merge base of C %s\n", len(st.left), len(st.readers), st.base)
	return err
}

var asrKW map[string][]string

func InitializeScenario_evidence_record_repair_recovery_architecture_surface_reader_time_repair_on_main(ctx *godog.ScenarioContext) {
	st := &asrState{}
	(&mgfTrace{kw: asrKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("the sealed t1 run records of C, in which the readers of B and C read src/harness of c7ed00bc3 on the Windows lane machine and in its WSL distribution", st.of("t1", 20))
	step("the records are read for the default tag, dsh_bedrock, dsh_vertex, dsh_azure and dsh_testupdatekey", func() (err error) {
		st.pairs, err = asrPairs(st.records)
		return err
	})
	step("there are twenty, each with a last line that fits its bytes, exit 0 and the expected reader, tree, host and tag", func() error {
		if 2*len(st.pairs) != len(st.records) || len(st.records) != 20 {
			return fmt.Errorf("%d records make %d pairs", len(st.records), len(st.pairs))
		}
		return nil
	})
	step("on each host the two files of every tag have the same byte count and SHA-256", func() error { return asrSame(st.pairs) })

	step("the sealed t2 run record of C, in which C's reader read src/harness of "+asrSlow+" on the Windows lane machine for the default tag", st.of("t2", 1))
	step("its started and ended lines and its output line are read", func() error {
		r := st.records[0]
		fmt.Printf("    | %s: %s, %d bytes, %s\n", r.name, r.took(), r.size, r.sum)
		if r.reader != asrC || r.tree != asrSlow || r.host != "windows" || r.tag != "default" {
			return fmt.Errorf("the record is of reader %s, tree %s, %s, %s", r.reader, r.tree, r.host, r.tag)
		}
		return nil
	})
	step("the run ended with exit 0 within 15 minutes", func() error {
		if took := st.records[0].took(); took > asrReadLimit {
			return fmt.Errorf("the run took %s, want at most %s", took, asrReadLimit)
		}
		return nil
	})
	step(fmt.Sprintf("its file has %d bytes and the SHA-256 %s", asrSlowBytes, asrSlowSum), func() error {
		if r := st.records[0]; r.size != asrSlowBytes || r.sum != asrSlowSum {
			return fmt.Errorf("the file has %d bytes and %s", r.size, r.sum)
		}
		return nil
	})

	step("the fixture with a cycle of stored values and many call sites and its committed edges.golden", func() (err error) {
		st.traced.golden, err = asr.fixture()
		return err
	})
	step(asrTest+" runs in ./surface/ without -update", func() error { return asr.traced(&st.traced) })
	step("it exits 0 with one PASS line and leaves the fixture and the golden file as committed", func() error {
		return errors.Join(st.traced.run.passed(1, asrTest), asr.committed())
	})
	step("the edges of the new trace and those of the direct trace each equal the golden file's lines, one through the cycle among them", st.traced.edgesOK)
	step("the new trace visits at most the test's bound of keys and the direct trace more", st.traced.visitsOK)

	step("the sealed t4 run records of C, in which the gates through modules ran in a clean checkout of C on the Windows lane machine and in its WSL distribution", st.of("t4", 2))
	step("the gate lines of both records are read", func() error {
		for i, r := range st.records {
			d, err := asrGateTime(r.text, "modules")
			if err != nil || r.host != asrHosts[i] {
				return fmt.Errorf("%s: %w", r.name, err)
			}
			fmt.Printf("    | %s: modules %s, %.1f GiB\n", r.host, d, float64(r.peak)/(1<<30))
			st.modules = append(st.modules, d)
		}
		return nil
	})
	step("each run exited 0 and printed ok for surface.Read and for the architecture rules of all five tags", func() error {
		return errors.Join(asrGateOK(st.records[0]), asrGateOK(st.records[1]))
	})
	step("each has one PASS modules line with at most 30 minutes", func() error {
		if m := slices.Max(st.modules); len(st.modules) != 2 || m > asrGateLimit {
			return fmt.Errorf("the gate took %s", st.modules)
		}
		return nil
	})
	step("a lane as slow as win-50d2e0e-20261228T0835Z.txt with these times in modules and in self ends inside 400 minutes with self inside 110", func() error {
		if err := asr.repo(); err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(asr.root, filepath.FromSlash(asrLaneRecord)))
		if err != nil {
			return err
		}
		lane := strings.ReplaceAll(string(b), "\r\n", "\n")
		return errors.Join(asrLaneFits(lane, st.modules[0]), asrLaneFits(lane, st.modules[1]))
	})

	step("the PR's Surface reader repair (P-268) block and the lane machine after this stage's first step", st.given)
	step("the block's entry about the runners is read and the marks of P-268 (8) (a) are applied to the processes of Windows and of the WSL distribution", st.look)
	step("the entry names s75-i6 with ecfa5c96, s75-i7 with 2b9bc1fe and any later runner that was found, each with its script, its commit or none yet and the last lines of its runner.log", func() error { return st.entry.runnersOK(st.host, st.kept) })
	step("the fields of every process it lists as ended fit the mark it names", func() error { return st.entry.endedOK(st.marks) })
	step("no process of either host has both the pid and the creation time of one listed as ended", st.noneBack)
	step("the marks select no process of a commit without R268", st.noneSelected)
	step("a process that only has a path of Stage 7.5 in its command line, one of another owner, one that uses an ended pid again and a runner on a commit that holds R268 are not selected, and a runner created after the merge of R268 that still waits for a commit is", func() error { return st.entry.leftAlone(st.marks) })
	step("every process it lists as ended has all the fields that P-268 (8) (a) asks for, except the creation time of parent pid 42640 in the entry of Windows pid 166072, which says that it is not recorded and not recoverable", func() error { return st.entry.fieldsOK() })
	step("on changed copies of the entry this check fails when that explanation or any other field of pid 166072 is missing, when its pid, creation time, parent pid or mark is another one, and when any other process lacks its parent's creation time", func() error { return asrFieldsFail(st.lines) })

	step("this stage's PR head X with origin/main fetched, M its merge base with origin/main, and the PR's Surface reader repair (P-268) block with its proof commit C and B", st.given)
	step("the paths from M to X, the ancestry of C, the reader paths from C to X and the merge base of C with origin/main are read", st.readGit)
	step("the file of each commit from M to X that meets every rule of P-269 (6) for a gatefail commit is left out, and no other gatefail file is there", func() error {
		fmt.Printf("    | gatefail files left out: %d %q\n", len(st.leftOut), st.leftOut)
		return st.gatefail
	})
	step("on planted commits the same check leaves out a valid record of the six tests, one of the time limit and two in one stage, and fails for a record that breaks any one rule, for a third one and for one that a later commit changed", asrPlanted)
	step("every path that is left, without this stage's e2e files, starts with tools/harness-gate/surface/", func() error {
		if stray := asrStray(st.left); len(st.left) == 0 || len(stray) > 0 {
			return fmt.Errorf("%d paths, outside the reader %q", len(st.left), stray)
		}
		return nil
	})
	step("C is an ancestor of X and no reader path changed from C to X", func() error {
		if _, err := asr.git("merge-base", "--is-ancestor", asrC, asr.head); err != nil {
			return fmt.Errorf("C is not an ancestor of X: %w", err)
		}
		if len(st.readers) > 0 {
			return fmt.Errorf("X changes the reader after C, so all 23 runs are to be made again: %q", st.readers)
		}
		return nil
	})
	step("the merge base of C with origin/main is B", func() error {
		if st.base != asrB {
			return fmt.Errorf("it is %s, want %s", st.base, asrB)
		}
		return nil
	})
	step("ten t1 records have B as reader, the other thirteen records have C, and both t4 records have C as tree", func() error { return asrCommits(st.records) })
	step("the block quotes for C the ten equal pairs of hashes, the hash and the time of 38869fa0 and the modules line of both hosts, as the records have them", func() error { return asrQuoted(st.block, st.records) })
	step("the block quotes the 23 run records with the peak memory of each run, equal to the suite's committed copies", func() error { return asrQuotedRecords(st.block, st.records) })
}

func TestE2E_evidence_record_repair_recovery_architecture_surface_reader_time_repair_on_main(t *testing.T) {
	var err error
	if asrKW, err = mgfKeywords(asrTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	asr.end, _ = t.Deadline()
	suite := godog.TestSuite{
		Name:                asrTop,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_architecture_surface_reader_time_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{asrTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the architecture surface reader time repair on main scenarios failed")
	}
}
