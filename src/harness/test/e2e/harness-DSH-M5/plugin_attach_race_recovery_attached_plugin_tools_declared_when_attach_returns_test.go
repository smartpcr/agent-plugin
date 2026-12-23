//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 15.1 "Attached Plugin Tools Declared When Attach Returns" (P-146)
// is checked from its PR description, read with gh pr view, against git, the
// archived load sessions the Race block names (where this host holds them) and
// fresh runs on C on the Windows lane host and in WSL. The repeat proof's host
// commands always run live on fresh clean checkouts of C, one after another,
// so the suite needs -timeout 20m (atdSuiteTimeout).

const (
	atdFeature  = "plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns.feature"
	atdBranch   = "ws/harness-DSH-M5/phase-plugin-attach-race-recovery-stage-attached-plugin-tools-declared-when-attach-returns"
	atdFile     = "src/harness/internal/boot/builtin/release_attach_test.go"
	atdCond     = "if len(seen) != 2 || !slices.Contains(declared(t, seen[1].Body), greet) {"
	atdRelease  = "TestReleaseResumeDoesNotRestoreAnAttachedPlugin"
	atdBuiltin  = pcrModule + "/internal/boot/builtin"
	atdCoverage = "tools/harness-gate/coverage.go"
	atdAlpha    = "docs/stories/harness-DSH-M5/"
	atdBeta     = "tools/harness-gate/test/"

	atdReleaseCmd = "GOWORK=off go -C src/harness test -tags= -count=10 -v -run '^" + atdRelease + "$' ./internal/boot/builtin"
	atdFiveCmd    = "GOWORK=off go -C src/harness test -count=1 ./internal/session/store/allevents/ ./internal/session/upload/ ./internal/ui/msg/ ./internal/ui/feedbackui/ ./internal/boot/builtin/"
	atdWarmCmd    = "GOWORK=off go -C src/harness test -count=1 -run '^$' ./internal/session/store/allevents/ ./internal/session/upload/ ./internal/ui/msg/ ./internal/ui/feedbackui/ ./internal/boot/builtin/ (compile only)"

	atdScan   = `"docs|/docs|"stories"|stories/|DSH-M5|harness-gate|repoRoot|show-toplevel|"rev-parse"|"\.git"|go\.work|runtime\.Caller|"\.\.", "\.\.", "\.\.", "\.\."|"(\.\./){4,}`
	atdTagged = `^//go:build (e2e|manual|replay|scenario)( &&[^|]*)?$`
)

var atdFive = []string{"internal/session/store/allevents", "internal/session/upload", "internal/ui/msg", "internal/ui/feedbackui", "internal/boot/builtin"}

// The tests P-146 names: a failure of any of them is never foreign.
var atdNamed = []string{atdRelease, "TestAttachDeclaresTheStubToolOnReturn", "TestAttachWithAnEmptyToolListingStaysRunning",
	"TestAttachWithARefusedToolListingIsDetached", "TestAttachRefusesAnIDAnInstalledPluginHolds", "TestAttachStartsWithoutTheConflictingOperation"}

var atdSHARe = regexp.MustCompile("`([0-9a-f]{7,40})")

// ---- the stage's shared facts ----

type atdSuite struct {
	once                sync.Once
	err                 error
	root, common, slug  string
	pr                  int
	head, squash, state string
	body                string
	listMu              sync.Mutex
	lists               map[string]atdList // P-151 (0) results by host, commit and dir
	coMu                sync.Mutex
	cos                 map[string]*atdHostCo // host checkouts by host and commit
}

type atdList struct {
	host  string
	funcs map[string][]string // function name -> the paths that declare it in dir
	diff  []string            // git diff --name-only --no-renames <mb> <x>
	out   string              // go list -tags= -test -deps ./<dir>
	err   error
}

var atd = &atdSuite{}

func (s *atdSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *atdSuite) setup() error {
	ps := &pcrSuite{}
	for _, argv := range [][]string{{"git", "--version"}, {"gh", "--version"}, {"go", "version"}} {
		if _, err := pcrOut("", argv[0], argv[1:]...); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", argv[0], err)
		}
	}
	top, err := pcrOut("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	ps.root = s.root
	common, err := ps.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	s.common = strings.TrimSpace(common)
	url, err := ps.git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`).FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return fmt.Errorf("fail (preflight: origin): %q is no GitHub remote", strings.TrimSpace(url))
	}
	s.slug = m[1]
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, atdBranch)
	out, err := pcrOut(s.root, "gh", "pr", "list", "-R", s.slug, "--head", atdBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", atdBranch, err)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref)); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	if s.head, err = s.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	fmt.Printf("    $ gh pr view %d --json body,state,mergeCommit\n", s.pr)
	out, err = pcrOut(s.root, "gh", "pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body,state,mergeCommit")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var v struct {
		Body        string `json:"body"`
		State       string `json:"state"`
		MergeCommit *struct {
			Oid string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return err
	}
	s.body, s.state = strings.ReplaceAll(v.Body, "\r\n", "\n"), v.State
	if v.MergeCommit != nil {
		s.squash = v.MergeCommit.Oid
	}
	fmt.Printf("    | PR #%d (%s), head %s, merge commit %q\n", s.pr, s.state, s.head, s.squash)
	return nil
}

func (s *atdSuite) git(args ...string) (string, error) { return pcrOut(s.root, "git", args...) }

func (s *atdSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit: %v", r, err)
	}
	return strings.TrimSpace(out), nil
}

func (s *atdSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	if err != nil {
		return nil, err
	}
	return pcrLines(out), nil
}

// block is the PR description's block under the heading that holds title.
func (s *atdSuite) block(title string) (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	b, ok := pcrBlock(s.body, title)
	if !ok {
		return "", fmt.Errorf("PR #%d's description has no %q heading", s.pr, title)
	}
	return b, nil
}

// heading is the first heading line of the description that holds title.
func (s *atdSuite) heading(title string) string {
	for _, l := range strings.Split(s.body, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "#") && strings.Contains(t, title) {
			return t
		}
	}
	return ""
}

// class is the one initial class the Race block states.
func (s *atdSuite) class() (string, error) {
	race, err := s.block("Race (P-146)")
	if err != nil {
		return "", err
	}
	var got []string
	for _, m := range regexp.MustCompile(`\*\*Initial class: \(([A-Z][0-9]?)\)`).FindAllStringSubmatch(race, -1) {
		if !slices.Contains(got, m[1]) {
			got = append(got, m[1])
		}
	}
	if len(got) != 1 {
		return "", fmt.Errorf("the Race block states %d initial classes %q, want exactly one", len(got), got)
	}
	if !slices.Contains([]string{"P1", "P2", "N", "S1", "S2", "S3"}, got[0]) {
		return "", fmt.Errorf("the Race block states the class (%s), which P-146 (2b) does not define (a subclass is required in (P) and (S))", got[0])
	}
	return got[0], nil
}

// unsupported refuses a class whose own checks need the T, R and V that
// only classes (P), (S1) and (S2) name: this suite checks (N) and (S3).
func atdUnsupported(class string) error {
	if class == "N" || class == "S3" {
		return nil
	}
	return fmt.Errorf("the block records class (%s); its T, R, hook and fix checks are not implemented by this suite, so the scenario cannot pass", class)
}

// sha is the full SHA of a short or full hash quoted in text after anchor.
func (s *atdSuite) sha(text, anchor string) (string, error) {
	i := strings.Index(text, anchor)
	if i < 0 {
		return "", fmt.Errorf("the block holds no %q", anchor)
	}
	m := atdSHARe.FindStringSubmatch(text[i+len(anchor):])
	if m == nil {
		return "", fmt.Errorf("no hash follows %q", anchor)
	}
	return s.rev(m[1])
}

// atdUnder reports whether p lies under one of the prefixes.
func atdUnder(p string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(x string) bool { return strings.HasPrefix(p, x) })
}

// ---- scenario 1: the diagnostic commit ----

type atdDiag struct {
	s           *atdSuite
	d           string
	names       []string
	u0, before  string
	count       int
	removed     []int
	removedText []string
	added       []string
}

func (st *atdDiag) given() error {
	race, err := st.s.block("Race (P-146)")
	if err != nil {
		return err
	}
	if st.d, err = st.s.sha(race, "(d) = "); err != nil {
		return err
	}
	fmt.Printf("    | (d) = %s\n", st.d)
	return nil
}

var atdHunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+\d+(?:,\d+)? @@`)

func (st *atdDiag) when() (err error) {
	fmt.Printf("    $ git diff --name-only %s~1 %s\n", st.d[:8], st.d[:8])
	if st.names, err = st.s.lines("diff", "--name-only", st.d+"~1", st.d); err != nil {
		return err
	}
	fmt.Printf("    $ git diff -U0 %s~1 %s\n", st.d[:8], st.d[:8])
	if st.u0, err = st.s.git("diff", "-U0", st.d+"~1", st.d); err != nil {
		return err
	}
	old := 0
	for _, l := range strings.Split(st.u0, "\n") {
		if m := atdHunkRe.FindStringSubmatch(l); m != nil {
			old, _ = strconv.Atoi(m[1])
			continue
		}
		switch {
		case strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			st.removed, st.removedText = append(st.removed, old), append(st.removedText, l[1:])
			old++
		case strings.HasPrefix(l, "+"):
			st.added = append(st.added, l[1:])
		}
	}
	if st.before, err = st.s.git("show", st.d+"~1:"+atdFile); err != nil {
		return err
	}
	fmt.Printf("    $ git show %s:%s | grep -cF %q\n", st.d[:8], atdFile, atdCond)
	after, err := st.s.git("show", st.d+":"+atdFile)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(after, "\n") {
		if strings.Contains(l, atdCond) {
			st.count++
		}
	}
	return nil
}

func (st *atdDiag) onlyFile() error {
	fmt.Printf("    | %q\n", st.names)
	if len(st.names) != 1 || st.names[0] != atdFile {
		return fmt.Errorf("(d) changes %q, want only %s", st.names, atdFile)
	}
	return nil
}

func (st *atdDiag) onlyFatalf() error {
	ls := strings.Split(st.before, "\n")
	if len(ls) < 316 || !strings.Contains(ls[315], "t.Fatalf(") || !strings.HasSuffix(strings.TrimSpace(ls[315]), ")") {
		return fmt.Errorf("old line 316 is not a one-line t.Fatalf call: %q", ls[min(315, len(ls)-1)])
	}
	if len(st.removed) == 0 {
		return errors.New("the -U0 diff removes no line")
	}
	for i, n := range st.removed {
		fmt.Printf("    | - old line %d: %s\n", n, strings.TrimSpace(st.removedText[i]))
		if n != 316 {
			return fmt.Errorf("the diff removes old line %d, outside the t.Fatalf call of old line 316", n)
		}
	}
	add := strings.Join(st.added, "\n")
	for _, want := range []string{"attach outcome: ", "json.Marshal"} {
		if !strings.Contains(add, want) {
			return fmt.Errorf("no added line holds %q", want)
		}
	}
	fmt.Printf("    | %d added lines hold \"attach outcome: \" and json.Marshal\n", len(st.added))
	return nil
}

func (st *atdDiag) grepOne() error {
	fmt.Printf("    | %d\n", st.count)
	if st.count != 1 {
		return fmt.Errorf("grep -cF prints %d, want 1", st.count)
	}
	return nil
}

// ---- scenario 2: the initial class ----

type atdSession struct {
	n                       int
	archive                 string
	load, probe             [3]string // start, end, exit as quoted
	builtin                 string
	probePass, probeFail    int
	loadPass, loadFail, bad int
	validSaid               bool
}

type atdInitial struct {
	s        *atdSuite
	race     string
	class    string
	sessions []atdSession
}

func (st *atdInitial) given() (err error) {
	if st.race, err = st.s.block("Race (P-146)"); err != nil {
		return err
	}
	_, err = st.s.block("Repeat proof (P-146)")
	return err
}

func atdInt(re *regexp.Regexp, text string, n int) (int, bool) {
	m := re.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	v, err := strconv.Atoi(m[n])
	return v, err == nil
}

var (
	atdSessionRe = regexp.MustCompile(`(?m)^\*\*Session (\d+)\*\*`)
	atdArchiveRe = regexp.MustCompile("evidence archived in `([^`]+)`")
	atdWrapRe    = regexp.MustCompile("(?m)^\\| `(load|probe)\\.exit` \\| `([^`]+)` \\| `([^`]+)` \\| `(-?\\d+)` \\|")
	atdBuiltinRe = regexp.MustCompile("`load\\.txt` builtin line: `((?:ok|FAIL)\\s+\\S+/internal/boot/builtin\\s[^`]*)`")
	atdProbeRe   = regexp.MustCompile("the test in `probe\\.txt`: (\\d+) `--- PASS:`, (\\d+) `--- FAIL:`")
	atdLoadRe    = regexp.MustCompile("the test in `load\\.txt`: (\\d+) `--- PASS:`[^,]*, (\\d+) `--- FAIL:`")
	atdBadRe     = regexp.MustCompile("`\\[build failed\\]` / `\\[setup failed\\]` / `panic:` lines in either file: (\\d+)\\.")
)

func (st *atdInitial) when() (err error) {
	if st.class, err = st.s.class(); err != nil {
		return err
	}
	idx := atdSessionRe.FindAllStringSubmatchIndex(st.race, -1)
	for i, m := range idx {
		end := len(st.race)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		} else if j := strings.Index(st.race[m[0]:], "**Initial class:"); j > 0 {
			end = m[0] + j
		}
		text := st.race[m[0]:end]
		ss := atdSession{}
		ss.n, _ = strconv.Atoi(st.race[m[2]:m[3]])
		if a := atdArchiveRe.FindStringSubmatch(text); a != nil {
			ss.archive = a[1]
		}
		for _, w := range atdWrapRe.FindAllStringSubmatch(text, -1) {
			q := [3]string{w[2], w[3], w[4]}
			if w[1] == "load" {
				ss.load = q
			} else {
				ss.probe = q
			}
		}
		if b := atdBuiltinRe.FindStringSubmatch(text); b != nil {
			ss.builtin = b[1]
		}
		var ok1, ok2, ok3, ok4, ok5 bool
		ss.probePass, ok1 = atdInt(atdProbeRe, text, 1)
		ss.probeFail, ok2 = atdInt(atdProbeRe, text, 2)
		ss.loadPass, ok3 = atdInt(atdLoadRe, text, 1)
		ss.loadFail, ok4 = atdInt(atdLoadRe, text, 2)
		ss.bad, ok5 = atdInt(atdBadRe, text, 1)
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
			return fmt.Errorf("session %d does not quote its probe, load and bad-line counts", ss.n)
		}
		ss.validSaid = strings.Contains(text, "**Valid: yes.")
		st.sessions = append(st.sessions, ss)
	}
	fmt.Printf("    | %d quoted sessions, stated class (%s)\n", len(st.sessions), st.class)
	return nil
}

func (st *atdInitial) oneClass() error {
	fmt.Printf("    | Initial class: (%s)\n", st.class)
	return nil
}

func atdWrapper(p string) ([3]string, error) {
	var q [3]string
	b, err := os.ReadFile(p)
	if err != nil {
		return q, err
	}
	for _, l := range pcrLines(string(b)) {
		for i, k := range []string{"start: ", "end: ", "exit: "} {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), k); ok {
				q[i] = v
			}
		}
	}
	return q, nil
}

// archived checks the session's quotes against its archived wrapper files.
func (ss *atdSession) archived() error {
	if ss.archive == "" {
		return fmt.Errorf("session %d names no archive", ss.n)
	}
	if _, err := os.Stat(ss.archive); err != nil {
		fmt.Printf("    | session %d: archive %s is not on this host; its quotes are read as recorded\n", ss.n, ss.archive)
		return nil
	}
	for _, f := range []struct {
		name string
		want [3]string
	}{{"load.exit", ss.load}, {"probe.exit", ss.probe}} {
		got, err := atdWrapper(filepath.Join(ss.archive, f.name))
		if err != nil {
			return err
		}
		if got != f.want {
			return fmt.Errorf("session %d: %s holds %q, the block quotes %q", ss.n, f.name, got, f.want)
		}
	}
	read := func(n string) ([]string, error) {
		b, err := os.ReadFile(filepath.Join(ss.archive, n))
		return strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), err
	}
	load, err := read("load.txt")
	if err != nil {
		return err
	}
	probe, err := read("probe.txt")
	if err != nil {
		return err
	}
	count := func(ls []string, prefix string) (n int) {
		for _, l := range ls {
			if strings.HasPrefix(strings.TrimSpace(l), prefix) {
				n++
			}
		}
		return n
	}
	bad := 0
	for _, ls := range [][]string{load, probe} {
		for _, l := range ls {
			if strings.Contains(l, "[build failed]") || strings.Contains(l, "[setup failed]") || strings.HasPrefix(l, "panic:") {
				bad++
			}
		}
	}
	builtin := ""
	for _, l := range load {
		if f := strings.Fields(l); len(f) >= 2 && (f[0] == "ok" || f[0] == "FAIL") && f[1] == atdBuiltin {
			builtin = strings.Join(f, " ")
		}
	}
	got := []int{count(probe, "--- PASS: "+atdRelease+" "), count(probe, "--- FAIL: "+atdRelease), count(load, "--- PASS: "+atdRelease+" "), count(load, "--- FAIL: "+atdRelease), bad}
	want := []int{ss.probePass, ss.probeFail, ss.loadPass, ss.loadFail, ss.bad}
	if !slices.Equal(got, want) || builtin != strings.Join(strings.Fields(ss.builtin), " ") {
		return fmt.Errorf("session %d: archive %s counts %v and builtin line %q; the block quotes %v and %q", ss.n, ss.archive, got, builtin, want, ss.builtin)
	}
	fmt.Printf("    | session %d: archive %s matches its quotes\n", ss.n, ss.archive)
	return nil
}

func (st *atdInitial) valid() error {
	if len(st.sessions) == 0 {
		return errors.New("the Race block quotes no session")
	}
	for i := range st.sessions {
		ss := &st.sessions[i]
		var ts [4]time.Time
		for j, v := range []string{ss.load[0], ss.probe[0], ss.probe[1], ss.load[1]} {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				return fmt.Errorf("session %d: wrapper time %q: %v", ss.n, v, err)
			}
			ts[j] = t
		}
		if ts[0].After(ts[1]) || ts[1].After(ts[2]) || ts[2].After(ts[3]) {
			return fmt.Errorf("session %d: the wrapper times %v are not ordered load start <= probe start <= probe end <= load end", ss.n, ts)
		}
		if ss.load[2] == "" || ss.probe[2] == "" || ss.builtin == "" || ss.bad != 0 {
			return fmt.Errorf("session %d is not valid: exits %q/%q, builtin line %q, %d build/setup/panic lines", ss.n, ss.load[2], ss.probe[2], ss.builtin, ss.bad)
		}
		if !(ss.probe[2] == "0" && ss.probePass == 10) && ss.probeFail == 0 {
			return fmt.Errorf("session %d is not valid: probe exit %s with %d passes and no failure", ss.n, ss.probe[2], ss.probePass)
		}
		if !ss.validSaid {
			return fmt.Errorf("session %d is valid, but the block does not say so", ss.n)
		}
		if err := ss.archived(); err != nil {
			return err
		}
		fmt.Printf("    | session %d valid: %s <= %s <= %s <= %s; probe exit %s, %d PASS, %d FAIL; load FAIL %d\n",
			ss.n, ss.load[0], ss.probe[0], ss.probe[1], ss.load[1], ss.probe[2], ss.probePass, ss.probeFail, ss.loadFail)
	}
	return nil
}

func (st *atdInitial) derived() error {
	n := len(st.sessions) == 3
	for _, ss := range st.sessions {
		n = n && ss.probe[2] == "0" && ss.probePass == 10 && ss.probeFail == 0 && ss.loadFail == 0
	}
	if n {
		fmt.Printf("    | three valid sessions, each with probe exit 0, 10 PASS and no failure: (N)\n")
		if st.class != "N" {
			return fmt.Errorf("the sessions give (N), the block states (%s)", st.class)
		}
		return nil
	}
	if st.class == "N" {
		return errors.New("the block states (N), but its sessions are not three valid passing sessions")
	}
	return fmt.Errorf("the sessions hold a failure; decoding its attach outcome line for class (%s) is not implemented by this suite", st.class)
}

func (st *atdInitial) later() error {
	for _, l := range strings.Split(st.s.body, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "#") && strings.Contains(t, "Later class") {
			return fmt.Errorf("a Later class part exists (%q); checking its run is not implemented by this suite", t)
		}
	}
	for _, m := range regexp.MustCompile(`Later class: ([^*\n]*)`).FindAllStringSubmatch(st.s.body, -1) {
		if strings.TrimSpace(m[1]) != "none." {
			return fmt.Errorf("the description states \"Later class: %s\" without a Later class part", m[1])
		}
	}
	fmt.Printf("    | no Later class part; the description states \"Later class: none.\"\n")
	return nil
}

func (st *atdInitial) diffScope() error {
	if st.class != "N" && st.class != "S3" {
		return nil
	}
	fmt.Printf("    $ git diff --name-only origin/main...%s\n", st.s.head[:12])
	names, err := st.s.lines("diff", "--name-only", "origin/main..."+st.s.head)
	if err != nil {
		return err
	}
	for _, p := range names {
		fmt.Printf("    | %s\n", p)
		if p != atdFile && path.Base(p) != "p146_coverage_test.go" && p != atdCoverage {
			return fmt.Errorf("the stage's diff lists %s", p)
		}
	}
	return nil
}

// ---- scenarios 3 and 4: no T, hook, fix or regression test in (N) ----

type atdNoT struct {
	s       *atdSuite
	class   string
	listing []string
	reg     string
}

func (st *atdNoT) given() (err error) {
	st.class, err = st.s.class()
	return err
}

func (st *atdNoT) listFiles() error {
	fmt.Printf("    $ git ls-files '*attach_ready_test.go' '*attach_start_test.go' '*attach_declared_test.go' '*attach_empty_test.go' (at %s)\n", st.s.head[:12])
	all, err := st.s.lines("ls-tree", "-r", "--name-only", st.s.head)
	if err != nil {
		return err
	}
	for _, p := range all {
		if slices.Contains([]string{"attach_ready_test.go", "attach_start_test.go", "attach_declared_test.go", "attach_empty_test.go"}, path.Base(p)) {
			st.listing = append(st.listing, p)
		}
	}
	return nil
}

var atdNamesTRV = regexp.MustCompile("(?m)(^|[ (])(T|R|V|R\\*|\\(h\\)|\\(f\\)) = `")

func (st *atdNoT) classNT() error {
	if err := atdUnsupported(st.class); err != nil {
		return err
	}
	race, _ := st.s.block("Race (P-146)")
	reg, err := st.s.block("Regression (P-146)")
	if err != nil {
		return err
	}
	if m := atdNamesTRV.FindString(race + "\n" + reg); m != "" {
		return fmt.Errorf("class (%s), but the blocks name %q", st.class, strings.TrimSpace(m))
	}
	fmt.Printf("    | class (%s); the Race and Regression blocks name no T, R, V, R*, (h) or (f)\n", st.class)
	return nil
}

func (st *atdNoT) listingEmpty() error {
	if len(st.listing) != 0 {
		return fmt.Errorf("the head holds %q", st.listing)
	}
	fmt.Printf("    | (empty)\n")
	return nil
}

func (st *atdNoT) givenReg() (err error) {
	if st.class, err = st.s.class(); err != nil {
		return err
	}
	st.reg, err = st.s.block("Regression (P-146)")
	return err
}

func (st *atdNoT) readReg() error {
	fmt.Printf("    | Regression block: %d lines\n", len(pcrLines(st.reg)))
	return nil
}

func (st *atdNoT) noRegression() error {
	if err := st.classNT(); err != nil {
		return err
	}
	if !strings.Contains(st.reg, "No regression test exists") {
		return errors.New("the Regression block does not state that no regression test exists")
	}
	fmt.Printf("    | \"No regression test exists\"\n")
	return nil
}

func (st *atdNoT) noHookOrT() error {
	all, err := st.s.lines("ls-tree", "-r", "--name-only", st.s.head, "--", "docs/stories/harness-DSH-M5/evidence")
	if err != nil {
		return err
	}
	for _, p := range all {
		if strings.HasPrefix(path.Base(p), "p146-hooks-") {
			return fmt.Errorf("the head holds the hook patch %s", p)
		}
	}
	fmt.Printf("    $ git diff --name-only --diff-filter=A origin/main...%s -- '*_test.go'\n", st.s.head[:12])
	added, err := st.s.lines("diff", "--name-only", "--diff-filter=A", "origin/main..."+st.s.head, "--", "*_test.go")
	if err != nil {
		return err
	}
	for _, p := range added {
		if p != atdFile {
			return fmt.Errorf("the stage's diff adds the test file %s", p)
		}
	}
	fmt.Printf("    | no hook patch; the diff adds no test file\n")
	return nil
}

// ---- scenario 5: staticcheck corrections ----

type atdStatic struct {
	s    *atdSuite
	d    string
	rows []string
	log  []string
}

var atdFindingRe = regexp.MustCompile(`([\w./-]+\.go):(\d+):(\d+): [^\x60]+ \((\w+)\)`)

func (st *atdStatic) given() error {
	race, err := st.s.block("Race (P-146)")
	if err != nil {
		return err
	}
	if st.d, err = st.s.sha(race, "(d) = "); err != nil {
		return err
	}
	rec, err := st.s.block("Staticcheck corrections")
	if err != nil {
		return err
	}
	for _, l := range pcrLines(rec) {
		if strings.HasPrefix(strings.TrimSpace(l), "|") && atdSHARe.MatchString(l) {
			st.rows = append(st.rows, l)
		}
	}
	if len(st.rows) == 0 && !strings.HasPrefix(strings.TrimSpace(rec), "None.") {
		return errors.New("the Staticcheck corrections record has no row and does not read \"None.\"")
	}
	fmt.Printf("    | %d correction rows\n", len(st.rows))
	return nil
}

func (st *atdStatic) when() (err error) {
	fmt.Printf("    $ git log --first-parent --no-merges --format=%%H %s..%s -- src/harness\n", st.d[:8], st.s.head[:12])
	if st.log, err = st.s.lines("log", "--first-parent", "--no-merges", "--format=%H", st.d+".."+st.s.head, "--", "src/harness"); err != nil {
		return err
	}
	for _, c := range st.log {
		fmt.Printf("    | %s\n", c)
	}
	if len(st.log) == 0 {
		fmt.Printf("    | (empty)\n")
	}
	return nil
}

func (st *atdStatic) rowHash(row string) (string, error) {
	return st.s.rev(atdSHARe.FindStringSubmatch(row)[1])
}

func (st *atdStatic) rowsInLog() error {
	for _, row := range st.rows {
		c, err := st.rowHash(row)
		if err != nil {
			return err
		}
		if !slices.Contains(st.log, c) || c == st.d {
			return fmt.Errorf("row %s: its hash is not a commit of the log after (d)", c[:12])
		}
		added, err := st.s.lines("diff", "--name-only", "--diff-filter=A", c+"~1", c)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(added, func(p string) bool { return strings.HasSuffix(p, "_test.go") }) {
			return fmt.Errorf("row %s: the commit adds a test file %q", c[:12], added)
		}
	}
	return nil
}

func (st *atdStatic) rowsConfined() error {
	for i, row := range st.rows {
		c, err := st.rowHash(row)
		if err != nil {
			return err
		}
		named := map[string][]int{}
		seen := map[string]bool{}
		for _, m := range atdFindingRe.FindAllStringSubmatch(row, -1) {
			if seen[m[0]] {
				return fmt.Errorf("row %s quotes %q twice", c[:12], m[0])
			}
			seen[m[0]] = true
			n, _ := strconv.Atoi(m[2])
			named[m[1]] = append(named[m[1]], n)
		}
		names, err := st.s.lines("diff", "--name-only", c+"~1", c)
		if err != nil {
			return err
		}
		own, err := st.s.lines("diff", "--name-only", "origin/main..."+c+"~1", "--", "src/harness")
		if err != nil {
			return err
		}
		for _, p := range names {
			if _, ok := named[p]; !ok || !slices.Contains(own, p) {
				return fmt.Errorf("row %s: the commit changes %s, which no finding names or the own diff does not list", c[:12], p)
			}
			u0, err := st.s.git("diff", "-U0", c+"~1", c, "--", p)
			if err != nil {
				return err
			}
			for _, l := range strings.Split(u0, "\n") {
				m := atdHunkRe.FindStringSubmatch(l)
				if m == nil {
					continue
				}
				a, _ := strconv.Atoi(m[1])
				b := 1
				if m[2] != "" {
					b, _ = strconv.Atoi(m[2])
				}
				lo, hi := a, a+b-1
				if b == 0 {
					lo, hi = a+1, a+1
				}
				for n := lo; n <= hi; n++ {
					if !slices.Contains(named[p], n) {
						return fmt.Errorf("row %s: hunk %q changes %s:%d, which no finding names", c[:12], l, p, n)
					}
				}
			}
		}
		green := strings.Contains(row, "gates: green")
		if !green && !(strings.Contains(row, "gates: red") && strings.Contains(row, "superseded by")) {
			return fmt.Errorf("row %s reads neither gates: green nor gates: red superseded by a row", c[:12])
		}
		if i == len(st.rows)-1 && !green {
			return fmt.Errorf("the final row %s does not read gates: green", c[:12])
		}
	}
	if len(st.rows) == 0 {
		fmt.Printf("    | no row: nothing to confine\n")
	}
	return nil
}

func (st *atdStatic) logAccounted() error {
	for _, c := range st.log {
		if slices.ContainsFunc(st.rows, func(r string) bool { h, err := st.rowHash(r); return err == nil && h == c }) {
			continue
		}
		names, err := st.s.lines("diff", "--name-only", c+"~1", c)
		if err != nil {
			return err
		}
		if len(names) == 0 || slices.ContainsFunc(names, func(p string) bool { return path.Base(p) != "p146_coverage_test.go" }) {
			return fmt.Errorf("the log prints %s, which is no correction row and changes %q", c[:12], names)
		}
	}
	return nil
}

// ---- P-156 (1): carried commits ----

type atdCarry struct {
	fails []string
}

func (s *atdSuite) mergeBase(y string) (string, error) {
	out, err := s.git("merge-base", "origin/main", y)
	return strings.TrimSpace(out), err
}

// scan is P-156 (1) (iv)'s reader scan on y, less the tagged files.
func (s *atdSuite) scan(y string) ([]string, error) {
	grep := func(pat string, specs ...string) ([]string, error) {
		out, err := s.git(append([]string{"grep", "-l", "-E", pat, y, "--"}, specs...)...)
		if err != nil && strings.TrimSpace(out) != "" {
			return nil, err
		}
		var ps []string
		for _, l := range pcrLines(out) {
			ps = append(ps, strings.TrimPrefix(l, y+":"))
		}
		return ps, nil
	}
	hits, err := grep(atdScan, "src/*.go", "src/*.sh", "src/*.ps1", "src/*.py")
	if err != nil {
		return nil, err
	}
	tagged, err := grep(atdTagged, "src/*.go")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(hits, func(p string) bool { return slices.Contains(tagged, p) }), nil
}

// carried runs P-156 (1)'s checks for y (kind "C" or "M") against x, with
// B the (iv) baseline, and records each failed check.
func (s *atdSuite) carried(kind, y, x, b string) (*atdCarry, error) {
	c := &atdCarry{}
	fmt.Printf("    $ git log --first-parent --no-merges --format=%%H %s..%s\n", y[:8], x[:8])
	nm, err := s.lines("log", "--first-parent", "--no-merges", "--format=%H", y+".."+x)
	if err != nil {
		return nil, err
	}
	for _, h := range nm {
		names, err := s.lines("diff", "--name-only", h+"~1", h)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(names, func(p string) bool { return !strings.HasPrefix(p, "docs/") }) {
			c.fails = append(c.fails, fmt.Sprintf("(i) %s is no merge and changes %q outside docs/", h[:12], names))
		}
	}
	fmt.Printf("    | (i) %d non-merge commits after %s\n", len(nm), y[:8])
	var texts [2]string
	for i, z := range []string{y, x} {
		mb, err := s.mergeBase(z)
		if err != nil {
			return nil, err
		}
		fmt.Printf("    $ git diff --no-renames %s %s -- . ':!docs'\n", mb[:8], z[:8])
		if texts[i], err = s.git("diff", "--no-renames", mb, z, "--", ".", ":!docs"); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(texts[i]))
		fmt.Printf("    | %d lines, sha256 %s\n", len(pcrLines(texts[i])), strings.ToUpper(hex.EncodeToString(sum[:])))
	}
	if texts[0] != texts[1] {
		c.fails = append(c.fails, "(ii) the own diffs of "+y[:8]+" and "+x[:8]+" differ")
	}
	fmt.Printf("    $ git diff --name-only --no-renames %s %s\n", y[:8], x[:8])
	names, err := s.lines("diff", "--name-only", "--no-renames", y, x)
	if err != nil {
		return nil, err
	}
	exempt, why := false, ""
	if kind == "M" && slices.ContainsFunc(names, func(p string) bool { return atdUnder(p, atdAlpha, atdBeta) }) {
		if exempt, why, err = s.reader(y, b); err != nil {
			return nil, err
		}
		if !exempt {
			c.fails = append(c.fails, "(iv) "+why)
		}
	} else if kind == "M" {
		fmt.Printf("    | (iv) not needed: no carried path under (alpha) or (beta)\n")
	}
	for _, p := range names {
		proof := atdUnder(p, "src/harness/") || p == "go.work" || p == "go.work.sum"
		if kind == "M" {
			proof = !(exempt && atdUnder(p, atdAlpha, atdBeta))
		}
		if !proof {
			continue
		}
		by, _ := s.git("log", "--first-parent", "--format=%h %s", "-1", y+".."+x, "--", p)
		note := ""
		if kind == "M" && atdUnder(p, atdAlpha, atdBeta) {
			note = " (no (iv) exemption: see the (iv) failure)"
		}
		c.fails = append(c.fails, fmt.Sprintf("(iii) %s is a proof path for %s, brought by %s%s", p, kind, strings.TrimSpace(by), note))
	}
	fmt.Printf("    | (iii) %d paths after %s, %d failed checks in all\n", len(names), y[:8], len(c.fails))
	return c, nil
}

// reader is P-156 (1) (iv) for y against the baseline b. When (iv) fails it
// also returns why, so the report names (iv) rather than only the (iii)
// paths it leaves unexempted. P-156 (1) (iv) lets a block quote an audit when
// the scan lists differ; this suite does not check such an audit, so a
// difference fails (iv) here and the reason says so.
func (s *atdSuite) reader(y, b string) (bool, string, error) {
	fmt.Printf("    $ git grep -l -E '<P-156 (iv) scan>' %s, less the e2e/manual/replay/scenario files (and the same on B = %s)\n", y[:8], b[:8])
	py, err := s.scan(y)
	if err != nil {
		return false, "", err
	}
	pb, err := s.scan(b)
	if err != nil {
		return false, "", err
	}
	fmt.Printf("    | (iv) %d paths on %s, %d on B\n", len(py), y[:8], len(pb))
	if !slices.Equal(py, pb) {
		only := func(a, o []string) []string {
			return slices.DeleteFunc(slices.Clone(a), func(p string) bool { return slices.Contains(o, p) })
		}
		why := fmt.Sprintf("the reader scan on %s differs from B = %s (only on %s: %q; only on B: %q). "+
			"P-156 (1) (iv) then needs the audit quoted in the block, which this suite does not check, "+
			"so (iv) fails here and the carried (alpha)/(beta) paths stay proof paths; "+
			"check the block's audit by hand, or move M to the newest commit",
			y[:8], b[:8], y[:8], only(py, pb), only(pb, py))
		fmt.Printf("    | (iv) failed: %s\n", why)
		return false, why, nil
	}
	out, err := s.git(append([]string{"diff", "--name-only", b, y, "--"}, py...)...)
	if err != nil {
		return false, "", err
	}
	changed := pcrLines(out)
	fmt.Printf("    | (iv) git diff --quiet %s %s -- <%d paths>: %v\n", b[:8], y[:8], len(py), len(changed) == 0)
	if len(changed) > 0 {
		return false, fmt.Sprintf("the reader scan lists the same %d paths on %s and B = %s, but %q differ between them", len(py), y[:8], b[:8], changed), nil
	}
	return true, "", nil
}

func (c *atdCarry) check(kind, y string) error {
	if c == nil {
		return errors.New("P-156 (1) did not run")
	}
	if len(c.fails) > 0 {
		return fmt.Errorf("the commits after %s = %s are not carried for %s (P-156 (1)), so %s must move to the newest commit and its runs be made again:\n%s",
			kind, y[:12], kind, kind, strings.Join(c.fails, "\n"))
	}
	fmt.Printf("    | the commits after %s are carried for %s\n", y[:8], kind)
	return nil
}

// ---- P-151 (0): foreign failures ----

// hostChecks runs P-151 (0)'s git grep, git diff and go list for package dir
// of x in a fresh checkout of x on host, the host whose run the failure is
// from, and keeps the result by host, commit and dir.
func (s *atdSuite) hostChecks(host, x, dir string) atdList {
	s.listMu.Lock()
	defer s.listMu.Unlock()
	if s.lists == nil {
		s.lists = map[string]atdList{}
	}
	key := host + " " + x + " " + dir
	if r, ok := s.lists[key]; ok {
		return r
	}
	r := s.runHostChecks(host, x, dir)
	s.lists[key] = r
	return r
}

// atdHostCo is one fresh clean checkout of a commit on one lane host, with
// the commit's merge base present, shared by every host-side check of that
// commit on that host.
type atdHostCo struct {
	h   *pcrHost
	mb  string
	err error
}

// hostCo opens, once per host and commit, the checkout of x on host that the
// host's read-only checks run in; closeHostCos removes them when the suite
// ends.
func (s *atdSuite) hostCo(host, x string) (*pcrHost, string, error) {
	s.coMu.Lock()
	defer s.coMu.Unlock()
	if s.cos == nil {
		s.cos = map[string]*atdHostCo{}
	}
	key := host + " " + x
	if c, ok := s.cos[key]; ok {
		return c.h, c.mb, c.err
	}
	c := &atdHostCo{}
	s.cos[key] = c
	if c.mb, c.err = s.mergeBase(x); c.err != nil {
		return nil, "", c.err
	}
	ps := &pcrSuite{root: s.root, common: s.common, slug: s.slug, head: x}
	switch host {
	case "Windows":
		c.h, c.err = ps.windowsCheckout("atd-list")
	case "WSL":
		c.h, c.err = ps.wslCheckout()
	default:
		c.err = fmt.Errorf("no lane host %q", host)
	}
	if c.err != nil {
		return nil, "", c.err
	}
	if host == "WSL" {
		// The WSL checkout is shallow: fetch the merge base's commit too.
		src, err := pcrOut(s.root, "wsl.exe", "-d", pcrWSLDistro(), "-e", "wslpath", "-a", filepath.ToSlash(s.common))
		if err == nil {
			fmt.Printf("    $ [WSL] git fetch -q --depth 1 %s %s (into %s)\n", strings.TrimSpace(src), c.mb[:12], c.h.dir)
			_, err = c.h.output("", "git", "fetch", "-q", "--depth", "1", strings.TrimSpace(src), c.mb)
		}
		if err != nil {
			c.h.remove()
			c.h, c.err = nil, err
			return nil, "", err
		}
	}
	return c.h, c.mb, nil
}

// closeHostCos removes every checkout hostCo opened.
func (s *atdSuite) closeHostCos() {
	s.coMu.Lock()
	defer s.coMu.Unlock()
	for k, c := range s.cos {
		if c.h != nil {
			c.h.remove()
		}
		delete(s.cos, k)
	}
}

func (s *atdSuite) runHostChecks(host, x, dir string) atdList {
	h, mb, err := s.hostCo(host, x)
	if err != nil {
		return atdList{err: err}
	}
	ctx, cancel := pcrCtx()
	defer cancel()
	r := atdList{host: host, funcs: map[string][]string{}}
	fmt.Printf("    $ [%s] git grep -E '^func <name>\\(' %s -- src/harness/%s (checkout %s)\n", host, x[:8], dir, h.dir)
	gr := h.run(ctx, "", nil, "git", "grep", "-E", `^func [A-Za-z_][A-Za-z0-9_]*\(`, "HEAD", "--", "src/harness/"+dir)
	if gr.exit != 0 && gr.exit != 1 {
		return atdList{err: fmt.Errorf("%s: git grep on %s exits %d\n%s", host, x[:8], gr.exit, pcrTail(gr.out, 15))}
	}
	for _, l := range pcrLines(gr.out) {
		p, src, ok := strings.Cut(strings.TrimPrefix(l, "HEAD:"), ":")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(src, "func "), "(")
		r.funcs[name] = append(r.funcs[name], p)
	}
	fmt.Printf("    $ [%s] git diff --name-only --no-renames %s %s\n", host, mb[:8], x[:8])
	diff, err := h.output("", "git", "diff", "--name-only", "--no-renames", mb, "HEAD")
	if err != nil {
		return atdList{err: err}
	}
	r.diff = pcrLines(diff)
	fmt.Printf("    $ [%s] GOWORK=off go -C src/harness list -tags= -test -deps ./%s (checkout of %s)\n", host, dir, x[:8])
	lr := h.run(ctx, "src/harness", pcrLaneEnv, "go", "list", "-tags=", "-test", "-deps", "./"+dir)
	r.out = lr.out
	if lr.exit != 0 {
		r.err = fmt.Errorf("%s: go list -tags= -test -deps ./%s on %s exits %d\n%s", host, dir, x[:8], lr.exit, pcrTail(lr.out, 15))
	}
	return r
}

// foreign runs P-151 (0)'s checks for test name, of package dir, on x, on
// the host whose run printed the failure.
func (s *atdSuite) foreign(host, x, name, dir string) (file string, deps int, err error) {
	if slices.Contains(atdNamed, strings.SplitN(name, "/", 2)[0]) {
		return "", 0, fmt.Errorf("%s is a test P-146 names", name)
	}
	hc := s.hostChecks(host, x, dir)
	if hc.err != nil {
		return "", 0, hc.err
	}
	ps := hc.funcs[name]
	if len(ps) != 1 {
		return "", 0, fmt.Errorf("[%s] git grep for func %s on %s prints %d paths", host, name, x[:8], len(ps))
	}
	file = ps[0]
	diff, list := hc.diff, hc.out
	if slices.Contains(diff, file) {
		return "", 0, fmt.Errorf("[%s] %s is in the diff of %s", host, file, x[:8])
	}
	for _, p := range diff {
		if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") && strings.HasPrefix(p, "src/harness/") {
			ip := pcrModule + "/" + path.Dir(strings.TrimPrefix(p, "src/harness/"))
			if slices.Contains(pcrLines(list), ip) {
				return "", 0, fmt.Errorf("go list -deps ./%s holds %s, which the diff changes", dir, ip)
			}
		}
	}
	fmt.Printf("    | [%s] P-151 (0) %s: one path %s outside the diff; go list -tags= -test -deps ./%s exits 0 with %d packages\n", host, name, file, dir, len(pcrLines(list)))
	return file, len(pcrLines(list)), nil
}

// atdMsgRe matches a test's message line, `<file>_test.go:<line>: ...`.
var atdMsgRe = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)

// atdClassify reads one run of a multi-package go test command under P-151
// (1): one result line per package, each ok or a FAIL whose own output is
// foreign-only, and an exit code matching them.
func atdClassify(out string, exit int, pkgs []string, foreign func(name, dir string) error) error {
	ls := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	results := map[string]int{}
	var fails []string
	start := 0
	for i, l := range ls {
		if strings.Contains(l, "[build failed]") || strings.Contains(l, "[setup failed]") || strings.HasPrefix(l, "panic:") {
			return fmt.Errorf("line %q", l)
		}
		f := strings.Fields(l)
		if len(f) < 2 || (f[0] != "ok" && f[0] != "FAIL" && f[0] != "?") || !strings.HasPrefix(f[1], pcrModule+"/") {
			continue
		}
		dir := strings.TrimPrefix(f[1], pcrModule+"/")
		if !slices.Contains(pkgs, dir) {
			return fmt.Errorf("a result line for %s, outside the command's packages", f[1])
		}
		results[dir]++
		if f[0] == "?" {
			return fmt.Errorf("%s has no test files", dir)
		}
		if f[0] == "FAIL" {
			var top []string
			for j, o := range ls[start:i] {
				if n, ok := strings.CutPrefix(o, "--- FAIL: "); ok {
					top = append(top, strings.Fields(n)[0])
					msg := "(none)"
					for _, m := range ls[start+j+1 : i] {
						if atdMsgRe.MatchString(m) {
							msg = strings.TrimSpace(m)
							break
						}
					}
					fmt.Printf("    | failed test in P = %s: %q, first message line %q\n", dir, o, msg)
				}
			}
			if len(top) == 0 {
				return fmt.Errorf("FAIL %s with no top-level --- FAIL: line", dir)
			}
			for _, n := range top {
				if err := foreign(n, dir); err != nil {
					return fmt.Errorf("FAIL %s: %s is not foreign: %v", dir, n, err)
				}
			}
			fails = append(fails, dir)
		}
		start = i + 1
	}
	for _, p := range pkgs {
		if results[p] != 1 {
			return fmt.Errorf("%d result lines for %s, want 1", results[p], p)
		}
	}
	if want := min(len(fails), 1); exit != want {
		return fmt.Errorf("exit %d beside %d foreign FAIL lines, want %d", exit, len(fails), want)
	}
	return nil
}

// ---- scenario 6: the repeat proof on C ----

type atdRun struct {
	label, cmd, out string
	file            string // where the whole output is kept
	exit            int
	took            time.Duration
}

type atdRepeat struct {
	s        *atdSuite
	block    string
	c        string
	parts    map[string]string // host -> part text
	partC    map[string]string
	carry    *atdCarry
	runs     map[string][]atdRun // host -> release, five-1..3[, five-r1..3]
	classErr map[string]error
}

var atdHosts = []string{"Windows", "WSL"}

func (st *atdRepeat) given() (err error) {
	if st.block, err = st.s.block("Repeat proof (P-146)"); err != nil {
		return err
	}
	if st.c, err = st.s.sha(st.block, "**C = "); err != nil {
		return err
	}
	st.parts, st.partC = map[string]string{}, map[string]string{}
	for _, h := range atdHosts {
		head := st.s.heading(h + " on C = ")
		if head == "" {
			return fmt.Errorf("the Repeat proof block has no %q part", h+" on C = ")
		}
		if st.partC[h], err = st.s.sha(head, "C = "); err != nil {
			return err
		}
		st.parts[h], _ = pcrBlock(st.s.body, head)
		fmt.Printf("    | %s part: %s\n", h, head)
	}
	fmt.Printf("    | C = %s, head %s\n", st.c, st.s.head)
	return nil
}

func (st *atdRepeat) checks() (err error) {
	st.carry, err = st.s.carried("C", st.c, st.s.head, "")
	return err
}

// atdNamedTests are the tests P-146 (2f) names: a --- FAIL of any of them, at
// any depth and in any of the host's runs, fails the scenario at once and is
// never answered by P-151 (1)'s rerun.
var atdNamedTests = []string{atdRelease, "TestAttachDeclaresTheStubToolOnReturn", "TestAttachWithAnEmptyToolListingStaysRunning", "TestAttachWithARefusedToolListingIsDetached"}

// atdNamedFailure returns the first --- FAIL line of a named test in out and
// that failure's own lines.
func atdNamedFailure(out string) (string, []string) {
	ls := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	for i, l := range ls {
		rest, ok := strings.CutPrefix(strings.TrimSpace(l), "--- FAIL: ")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(strings.Fields(rest + " ")[0], "/")
		if slices.Contains(atdNamedTests, name) {
			return strings.TrimSpace(l), atdFailureLines(ls, i)
		}
	}
	return "", nil
}

// atdFailureLines returns the own lines of the failure whose --- FAIL: line is
// ls[i]: with -v the lines from the test's last === RUN, === CONT or === NAME
// line, and in either mode the indented lines after the --- FAIL: line, so a
// t.Fatalf message, its attach outcome: line and its stderr are all kept.
func atdFailureLines(ls []string, i int) []string {
	name := strings.Fields(strings.TrimPrefix(strings.TrimSpace(ls[i]), "--- FAIL: ") + " ")[0]
	from := i
	for j := i - 1; j >= 0; j-- {
		if f := strings.Fields(ls[j]); len(f) == 3 && f[0] == "===" && f[2] == name && (f[1] == "RUN" || f[1] == "CONT" || f[1] == "NAME") {
			from = j
			break
		}
		if strings.HasPrefix(strings.TrimSpace(ls[j]), "--- ") && strings.Contains(ls[j], " "+name+" ") {
			break
		}
	}
	to := i + 1
	for to < len(ls) && (strings.HasPrefix(ls[to], " ") || strings.HasPrefix(ls[to], "\t")) {
		to++
	}
	return ls[from:to]
}

// atdOutcome returns the first attach outcome: line of a failure's own lines.
func atdOutcome(own []string) string {
	for _, l := range own {
		if _, o, ok := strings.Cut(l, "attach outcome: "); ok {
			return "attach outcome: " + strings.TrimSpace(o)
		}
	}
	return "(no attach outcome: line in the failure's own lines)"
}

// atdHostVerdict reads one host's runs: fatal names a named-test failure,
// which no rerun may replace, with its own lines; rerun names the first run
// P-151 (1) does not pass, which earns the host its one rerun.
func atdHostVerdict(host string, runs []atdRun, classify func(atdRun) error) (fatal, rerun error) {
	for _, r := range runs {
		if l, own := atdNamedFailure(r.out); l != "" {
			kept := ""
			if r.file != "" {
				kept = "; the run's whole output is kept in " + r.file
			}
			return fmt.Errorf("%s %s: %q is a failure of a test P-146 (2f) names, which fails the scenario at once, with no rerun; %s%s; the failure's own lines:\n%s",
				host, r.label, l, atdOutcome(own), kept, strings.Join(own, "\n")), nil
		}
	}
	for _, r := range runs {
		if r.label == "release" {
			continue
		}
		if err := classify(r); err != nil {
			return nil, fmt.Errorf("%s %s: %v", host, r.label, err)
		}
	}
	return nil, nil
}

func (st *atdRepeat) checkout(host string) (*pcrHost, error) {
	ps := &pcrSuite{root: st.s.root, common: st.s.common, slug: st.s.slug, head: st.c}
	if host == "Windows" {
		return ps.windowsCheckout("atd")
	}
	return ps.wslCheckout()
}

// atdStep is one command of the repeat proof: the release test's ten runs
// ("release") or one run of the five-package command (any other label).
type atdStep struct{ host, label string }

// atdOpen is one host's fresh clean checkout of C after a compile-only
// warm-up of the five packages.
type atdOpen struct {
	h    *pcrHost
	warm time.Duration
}

func atdFiveArgs() []string {
	five := []string{"-C", "src/harness", "test", "-count=1"}
	for _, p := range atdFive {
		five = append(five, "./"+p+"/")
	}
	return five
}

func (st *atdRepeat) open(ctx context.Context, host string) (*atdOpen, error) {
	h, err := st.checkout(host)
	if err != nil {
		return nil, err
	}
	five := atdFiveArgs()
	warm := h.goCmd(ctx, atdWarmCmd, append(slices.Clone(five[:4]), append([]string{"-run", "^$"}, five[4:]...)...)...)
	if warm.exit != 0 {
		fmt.Printf("    | [%s] the warm-up exits %d; the runs below read the build as they find it\n%s\n", host, warm.exit, pcrTail(warm.out, 10))
	}
	return &atdOpen{h: h, warm: warm.took}, nil
}

func (o *atdOpen) run(ctx context.Context, label string) atdRun {
	var r pcrRun
	if label == "release" {
		r = o.h.goCmd(ctx, atdReleaseCmd, "-C", "src/harness", "test", "-tags=", "-count=10", "-v", "-run", "^"+atdRelease+"$", "./internal/boot/builtin")
	} else {
		r = o.h.goCmd(ctx, atdFiveCmd+" ("+label+")", atdFiveArgs()...)
		r.cmd = atdFiveCmd
	}
	return atdRun{label: label, cmd: r.cmd, out: r.out, exit: r.exit, took: r.took}
}

// atdSuiteTimeout is the -timeout the README's run command gives the suite:
// the repeat proof runs its commands one after another, which go test's
// default ten-minute deadline cannot hold.
const atdSuiteTimeout = "20m"

// atdFirstPhases is the first round on both hosts. The two checkouts and
// compile-only warm-ups run side by side; then every command runs alone, one
// phase each: each host's release test, as P-146 (2f) runs it, then Windows'
// three five-package runs one after another, then WSL's (P-146 (2f), P-156
// (2)). The five-package command includes ./internal/boot/builtin/ and so the
// load-sensitive release test, so no two of the proof's test runs ever load
// the machine at once.
func atdFirstPhases() [][]atdStep {
	var phases [][]atdStep
	for _, h := range atdHosts {
		phases = append(phases, []atdStep{{h, "release"}})
	}
	for _, h := range atdHosts {
		phases = append(phases, atdFivePhases(h, "five-1", "five-2", "five-3")...)
	}
	return phases
}

// atdFivePhases runs host's five-package runs with the given labels one after
// another, each alone in its own phase.
func atdFivePhases(host string, labels ...string) [][]atdStep {
	var phases [][]atdStep
	for _, l := range labels {
		phases = append(phases, []atdStep{{host, l}})
	}
	return phases
}

// hostRuns opens a fresh clean checkout of C on each host the phases name,
// side by side, then runs the phases in order, each phase's steps side by
// side, and returns each host's runs in phase order. A run cut off by the
// proof's budget comes back with an *atdCutOff error beside the runs, which
// the caller reads after any failure of a named test.
func (st *atdRepeat) hostRuns(phases [][]atdStep) (map[string][]atdRun, error) {
	ctx, cancel := atdProofCtx()
	defer cancel()
	start := time.Now()
	var hosts []string
	for _, ph := range phases {
		for _, s := range ph {
			if !slices.Contains(hosts, s.host) {
				hosts = append(hosts, s.host)
			}
		}
	}
	opens := make([]*atdOpen, len(hosts))
	errs := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opens[i], errs[i] = st.open(ctx, h)
		}()
	}
	wg.Wait()
	for _, o := range opens {
		if o != nil {
			defer o.h.remove()
		}
	}
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("%s: %v", hosts[i], err)
		}
	}
	runs := map[string][]atdRun{}
	for _, ph := range phases {
		got := make([]atdRun, len(ph))
		for i, s := range ph {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got[i] = opens[slices.Index(hosts, s.host)].run(ctx, s.label)
			}()
		}
		wg.Wait()
		for i, s := range ph {
			runs[s.host] = append(runs[s.host], got[i])
		}
	}
	dir := filepath.Join(os.TempDir(), "atd-runs", st.c[:8]+"-"+time.Now().UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	cut := &atdCutOff{took: time.Since(start)}
	for i, host := range hosts {
		cut.warm = append(cut.warm, fmt.Sprintf("%s warm-up %.1fs", host, opens[i].warm.Seconds()))
		for j, r := range runs[host] {
			r.file = filepath.Join(dir, host+"-"+r.label+".txt")
			runs[host][j].file = r.file
			if err := os.WriteFile(r.file, []byte("$ "+r.cmd+"\n"+r.out+fmt.Sprintf("\nexit: %d\n", r.exit)), 0o644); err != nil {
				return nil, err
			}
			fmt.Printf("    | [%s] %s: exit %d after %.1fs, output kept in %s\n", host, r.label, r.exit, r.took.Seconds(), r.file)
			if l, own := atdNamedFailure(r.out); l != "" {
				fmt.Printf("    | [%s] %s: %s, %s; its own lines:\n%s\n", host, r.label, l, atdOutcome(own), atdIndent(own))
			}
			cut.runs = append(cut.runs, fmt.Sprintf("%s %s exit %d after %.1fs", host, r.label, r.exit, r.took.Seconds()))
		}
	}
	if ctx.Err() != nil {
		cut.hosts = strings.Join(hosts, " and ")
		return runs, cut
	}
	return runs, nil
}

// atdLaterReserve is the time the live runs of the repeat proof leave on the
// suite's deadline for the scenarios after them, so their git and go list
// checks are never starved by a slow proof.
const atdLaterReserve = 2 * time.Minute

// atdProofCtx bounds the repeat proof's host commands by the suite's
// deadline, less pcrCtx's minute for cleanups and atdLaterReserve.
func atdProofCtx() (context.Context, context.CancelFunc) {
	if left, ok := pcrLeft(); ok {
		return context.WithTimeout(context.Background(), left-time.Minute-atdLaterReserve)
	}
	return context.WithCancel(context.Background())
}

// atdCutOff is a host's runs cut off by the proof's budget: an unfinished
// run decides nothing, so it is neither a pass nor a P-151 (1) outcome.
type atdCutOff struct {
	hosts      string
	took       time.Duration
	warm, runs []string
}

func (c *atdCutOff) Error() string {
	return fmt.Sprintf("%s: the repeat proof's budget (the suite's deadline less %v for cleanups and the later scenarios) ran out %v after the checkouts (%s; %s): a run was cut off and decides nothing; run the suite again with -timeout %s (the README's run command) on a quiet host",
		c.hosts, time.Minute+atdLaterReserve, c.took.Round(time.Second), strings.Join(c.warm, ", "), strings.Join(c.runs, ", "), atdSuiteTimeout)
}

func atdIndent(ls []string) string {
	var b strings.Builder
	for i, l := range ls {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("    |   " + l)
	}
	return b.String()
}

// atdRerunLeft fails a host's one rerun before it starts when the suite's
// deadline cannot hold it: the rerun would be cut off and decide nothing. The
// rerun's three runs go one after another, so it needs their summed time.
func atdRerunLeft(host string, first []atdRun) error {
	var need time.Duration
	for _, r := range first {
		if r.label != "release" {
			need += r.took
		}
	}
	need += need / 2
	if left, ok := pcrLeft(); ok && left-time.Minute-atdLaterReserve < need {
		return fmt.Errorf("%s: the one rerun of the three five-package runs needs about %v and the proof's budget leaves %v; rerun the suite with a longer -timeout", host, need.Round(time.Second), (left - time.Minute - atdLaterReserve).Round(time.Second))
	}
	return nil
}

// fiveOK classifies one of host's five-package runs, with P-151 (0)'s checks
// on that host.
func (st *atdRepeat) fiveOK(host string) func(atdRun) error {
	return func(r atdRun) error {
		return atdClassify(r.out, r.exit, atdFive, func(name, dir string) error {
			_, _, err := st.s.foreign(host, st.c, name, dir)
			return err
		})
	}
}

// hostCommands runs the repeat proof on C live on both hosts
// (atdFirstPhases), then reads each host's runs: a failure of a named test on
// either host fails the scenario at once, a cut-off run decides nothing, and
// a host whose five-package runs fail P-151 (1) gets its one rerun of them in
// a fresh checkout.
func (st *atdRepeat) hostCommands() error {
	st.runs, st.classErr = map[string][]atdRun{}, map[string]error{}
	first, err := st.hostRuns(atdFirstPhases())
	var cut *atdCutOff
	if err != nil && !errors.As(err, &cut) {
		return err
	}
	bads := map[string]error{}
	for _, h := range atdHosts {
		fatal, bad := atdHostVerdict(h, first[h], st.fiveOK(h))
		if fatal != nil {
			return fatal
		}
		bads[h] = bad
	}
	if cut != nil {
		return cut
	}
	for _, h := range atdHosts {
		runs, bad := first[h], bads[h]
		if bad != nil {
			fmt.Printf("    | %v; one rerun of the three five-package runs in a fresh checkout (P-151 (1))\n", bad)
			if err := atdRerunLeft(h, runs); err != nil {
				return fmt.Errorf("%v (first outcome: %v)", err, bad)
			}
			again, err := st.hostRuns(atdFivePhases(h, "five-r1", "five-r2", "five-r3"))
			if err != nil && !errors.As(err, &cut) {
				return err
			}
			fatal, b := atdHostVerdict(h, again[h], st.fiveOK(h))
			if fatal != nil {
				return fatal
			}
			bad = b
			if cut != nil {
				return cut
			}
			runs = append(runs[:1], again[h]...)
		}
		st.runs[h], st.classErr[h] = runs, bad
	}
	return nil
}

var atdRowRe = regexp.MustCompile(`(?m)^\| (\d+) \| (.+?) \| \**(\d+)\**[^|]*\| (.+?) \|$`)

func (st *atdRepeat) partsPass() error {
	for _, h := range atdHosts {
		if st.partC[h] != st.c {
			return fmt.Errorf("the %s part names C = %s, the block %s", h, st.partC[h], st.c)
		}
		rows := atdRowRe.FindAllStringSubmatch(st.parts[h], -1)
		if len(rows) < 4 {
			return fmt.Errorf("the %s part quotes %d command rows, want the release test and three five-package runs", h, len(rows))
		}
		for i, r := range rows {
			switch {
			case r[3] == "1" && i >= 1:
				// P-151 (1) passes a five-package row with exit 1 when every
				// failure is foreign and quoted with P, its file and the three
				// P-151 (0) checks, rerun on C. This suite does not parse
				// those quotes, so it cannot accept such a row.
				return fmt.Errorf("the %s part's row %s exits 1; checking a recorded foreign-only pass (its quoted P, file and P-151 (0) checks rerun on C) is not implemented by this suite, so the scenario cannot pass", h, r[1])
			case r[3] != "0":
				return fmt.Errorf("the %s part's row %s exits %s, which no P-151 (1) pass allows", h, r[1], r[3])
			}
			switch {
			case i == 0 && (!strings.Contains(r[2], "-count=10 -v -run '^"+atdRelease+"$' ./internal/boot/builtin") || !strings.HasPrefix(r[4], "10 `--- PASS`, 0 `--- FAIL`")):
				return fmt.Errorf("the %s part's release row reads %q / %q", h, r[2], r[4])
			case i >= 1 && i <= 3 && !strings.HasPrefix(r[4], "5 `ok`, 0 `FAIL`"):
				return fmt.Errorf("the %s part's five-package row %s reads %q", h, r[1], r[4])
			case i == 1 && (strings.Contains(r[2], "-skip") || !strings.Contains(r[2], "./internal/ui/feedbackui/ ./internal/boot/builtin/")):
				return fmt.Errorf("the %s part's five-package command is %q", h, r[2])
			}
		}
		fmt.Printf("    | %s on C = %s: %d rows, each exit 0\n", h, st.c[:8], len(rows))
	}
	return nil
}

func (st *atdRepeat) releasePass() error {
	for _, h := range atdHosts {
		r := st.runs[h][0]
		pass := 0
		for _, l := range strings.Split(r.out, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "--- PASS: "+atdRelease+" ") {
				pass++
			}
		}
		fmt.Printf("    | [%s] exit %d, %d --- PASS\n", h, r.exit, pass)
		if r.exit != 0 || pass != 10 || strings.Contains(r.out, "--- FAIL") {
			return fmt.Errorf("%s: the release test exits %d with %d --- PASS lines\n%s", h, r.exit, pass, pcrTail(r.out, 20))
		}
	}
	return nil
}

func (st *atdRepeat) fivePass() error {
	for _, h := range atdHosts {
		if err := st.classErr[h]; err != nil {
			return fmt.Errorf("%v (after the one rerun P-151 (1) allows)", err)
		}
		for _, r := range st.runs[h][1:] {
			fmt.Printf("    | [%s] %s exit %d: %s\n", h, r.label, r.exit, strings.Join(atdResultLines(r.out), "; "))
		}
	}
	return nil
}

func atdResultLines(out string) []string {
	var rs []string
	for _, l := range pcrLines(out) {
		if f := strings.Fields(l); len(f) >= 2 && (f[0] == "ok" || f[0] == "FAIL") && strings.HasPrefix(f[1], pcrModule) {
			rs = append(rs, f[0]+" "+strings.TrimPrefix(f[1], pcrModule+"/"))
		}
	}
	return rs
}

func (st *atdRepeat) carriedC() error { return st.carry.check("C", st.c) }

// ---- scenario 7: the squash commit ----

type atdSquash struct {
	s     *atdSuite
	class string
	names []string
	gate  string
}

func (st *atdSquash) given() (err error) {
	if st.class, err = st.s.class(); err != nil {
		return err
	}
	if st.s.state != "MERGED" || st.s.squash == "" {
		return fmt.Errorf("PR #%d is %s with merge commit %q, not merged", st.s.pr, st.s.state, st.s.squash)
	}
	if _, err := st.s.rev(st.s.squash); err != nil {
		return err
	}
	fmt.Printf("    | squash commit s = %s, class (%s)\n", st.s.squash, st.class)
	return nil
}

func (st *atdSquash) when() (err error) {
	s := st.s.squash
	fmt.Printf("    $ git diff --name-only %s~1 %s\n", s[:8], s[:8])
	if st.names, err = st.s.lines("diff", "--name-only", s+"~1", s); err != nil {
		return err
	}
	fmt.Printf("    $ git diff %s~1 %s -- tools/harness-gate\n", s[:8], s[:8])
	st.gate, err = st.s.git("diff", s+"~1", s, "--", "tools/harness-gate")
	return err
}

func (st *atdSquash) namesOK() error {
	if err := atdUnsupported(st.class); err != nil {
		return err
	}
	cov, err := st.s.block("Coverage (P-146)")
	if err != nil {
		return err
	}
	for _, p := range st.names {
		fmt.Printf("    | %s\n", p)
		switch {
		case p == atdFile:
		case path.Base(p) == "p146_coverage_test.go" && strings.Contains(cov, p):
		case p == atdCoverage && regexp.MustCompile("(?i)pin deletion[^\n]*`[0-9a-f]{7,40}`").MatchString(cov):
		default:
			return fmt.Errorf("the squash commit changes %s, which class (%s) does not allow", p, st.class)
		}
	}
	return nil
}

func (st *atdSquash) gateEmpty() error {
	if strings.TrimSpace(st.gate) == "" {
		fmt.Printf("    | (empty)\n")
		return nil
	}
	var changed []string
	for _, l := range strings.Split(st.gate, "\n") {
		if (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")) && !strings.HasPrefix(l, "+++") && !strings.HasPrefix(l, "---") {
			changed = append(changed, l)
		}
	}
	if len(changed) != 1 || !strings.HasPrefix(changed[0], "-") || !slices.Contains(st.names, atdCoverage) {
		return fmt.Errorf("the squash commit changes tools/harness-gate beyond one deleted pin line:\n%s", pcrTail(st.gate, 20))
	}
	return nil
}

// ---- scenario 8: the coverage runs on M ----

type atdCovRun struct {
	host, label, limitLabel, text, cmd string
	n, exit                            int
	final                              bool
	lines                              []string // the quoted output, fence indent removed
}

type atdCoverageState struct {
	s       *atdSuite
	class   string
	cov     string
	m, mb   string
	section string
	carry   *atdCarry
	runs    []*atdCovRun
	floor   map[string]int
	want    []string
	checks  map[*atdCovRun]error
}

func (st *atdCoverageState) given() (err error) {
	if st.class, err = st.s.class(); err != nil {
		return err
	}
	if st.cov, err = st.s.block("Coverage (P-146)"); err != nil {
		return err
	}
	head := st.s.heading("Measured commit M = ")
	if head == "" {
		return errors.New("the Coverage block has no Measured commit M part")
	}
	if st.m, err = st.s.sha(head, "M = "); err != nil {
		return err
	}
	st.section, _ = pcrBlock(st.s.body, head)
	if st.mb, err = st.s.mergeBase(st.m); err != nil {
		return err
	}
	fmt.Printf("    | M = %s, merge base %s, head %s\n", st.m, st.mb, st.s.head)
	return nil
}

func (st *atdCoverageState) checksM() (err error) {
	b := "3e143c66"
	if m := regexp.MustCompile("Baseline B = `([0-9a-f]{7,40})`").FindStringSubmatch(st.section); m != nil {
		b = m[1]
	}
	if b, err = st.s.rev(b); err != nil {
		return err
	}
	st.carry, err = st.s.carried("M", st.m, st.s.head, b)
	return err
}

var atdCovRunRe = regexp.MustCompile(`(?m)^- \*\*(Windows|WSL), run (\d+) on M(, final run)?: (.+?)\*\* Limit run: ([^.\n]+)\.`)

func (st *atdCoverageState) readRuns() error {
	for _, m := range atdCovRunRe.FindAllStringSubmatchIndex(st.section, -1) {
		end := len(st.section)
		if j := regexp.MustCompile(`(?m)^- `).FindStringIndex(st.section[m[1]:]); j != nil {
			end = m[1] + j[0]
		}
		g := func(k int) string {
			if m[2*k] < 0 {
				return ""
			}
			return st.section[m[2*k]:m[2*k+1]]
		}
		r := &atdCovRun{host: g(1), final: g(3) != "", label: g(4), limitLabel: strings.TrimSpace(g(5)), text: st.section[m[0]:end]}
		r.n, _ = strconv.Atoi(g(2))
		ex := regexp.MustCompile(`coverage: exit: (\d+)`).FindStringSubmatch(r.text)
		if ex == nil {
			return fmt.Errorf("%s run %d on M quotes no exit", r.host, r.n)
		}
		r.exit, _ = strconv.Atoi(ex[1])
		if c := regexp.MustCompile("Command `([^`]+)`").FindStringSubmatch(r.text); c != nil {
			r.cmd = c[1]
		}
		indent, in := "", false
		for _, l := range strings.Split(r.text, "\n") {
			if t := strings.TrimSpace(l); strings.HasPrefix(t, "```") {
				in, indent = !in, l[:len(l)-len(strings.TrimLeft(l, " "))]
				continue
			}
			if in {
				r.lines = append(r.lines, strings.TrimPrefix(l, indent))
			}
		}
		st.runs = append(st.runs, r)
		fmt.Printf("    | %s run %d on M (final %v): exit %d, %d quoted lines, limit run: %s\n", r.host, r.n, r.final, r.exit, len(r.lines), r.limitLabel)
	}
	for _, h := range atdHosts {
		if !slices.ContainsFunc(st.runs, func(r *atdCovRun) bool { return r.host == h }) {
			return fmt.Errorf("the block records no %s run on M", h)
		}
	}
	return nil
}

// binaries are the run's failed test binaries with their top-level failures.
func (r *atdCovRun) binaries() map[string][]string {
	out := map[string][]string{}
	cur := ""
	for _, l := range r.lines {
		f := strings.Fields(l)
		switch {
		case len(f) >= 2 && f[0] == "FAIL" && strings.HasPrefix(f[1], "src/harness/"):
			cur = strings.TrimSuffix(strings.TrimPrefix(f[1], "src/harness/"), ":")
			out[cur] = nil
		case len(f) >= 2 && f[0] == "ok":
			cur = ""
		case cur != "" && strings.HasPrefix(l, "--- FAIL: "):
			out[cur] = append(out[cur], f[2])
		}
	}
	return out
}

func (st *atdCoverageState) rerunChecks() error {
	st.checks = map[*atdCovRun]error{}
	for _, r := range st.runs {
		if err := atdUnsupported(st.class); err == nil {
			if err := st.u1u2(r); err != nil {
				st.checks[r] = err
				continue
			}
		}
		for dir, names := range r.binaries() {
			for _, n := range names {
				file, deps, err := st.s.foreign(r.host, st.m, n, dir)
				switch {
				case err != nil:
				case !strings.Contains(r.text, file):
					err = fmt.Errorf("the block does not quote %s for %s", file, n)
				case regexp.MustCompile(`exits 0 with \d+ packages`).MatchString(r.text) && !strings.Contains(r.text, fmt.Sprintf("exits 0 with %d packages", deps)):
					err = fmt.Errorf("go list prints %d packages, not the count the block quotes", deps)
				}
				if err != nil {
					st.checks[r] = fmt.Errorf("%s run %d: %s: %v", r.host, r.n, n, err)
				}
			}
		}
	}
	return nil
}

// u1u2 reruns (U1) and (U2) on M, in the checkout of M on the run's own host,
// and compares them with the run's quotes.
func (st *atdCoverageState) u1u2(r *atdCovRun) error {
	if !strings.Contains(r.text, "(U1)") {
		return nil
	}
	h, mb, err := st.s.hostCo(r.host, st.m)
	if err != nil {
		return err
	}
	if mb != st.mb {
		return fmt.Errorf("[%s] merge base %s is not %s", r.host, mb, st.mb)
	}
	fmt.Printf("    $ [%s] git diff --name-only --no-renames %s %s -- src/harness (U1); git diff --numstat and git diff of release_attach_test.go (U2) (checkout %s)\n", r.host, mb[:8], st.m[:8], h.dir)
	out, err := h.output("", "git", "diff", "--name-only", "--no-renames", mb, "HEAD", "--", "src/harness")
	if err != nil {
		return err
	}
	u1 := pcrLines(out)
	if len(u1) != 1 || u1[0] != atdFile || !strings.Contains(r.text, "`"+atdFile+"` only") {
		return fmt.Errorf("[%s] (U1) prints %q, the block quotes only %s", r.host, u1, atdFile)
	}
	ns, err := h.output("", "git", "diff", "--numstat", mb, "HEAD", "--", atdFile)
	if err != nil {
		return err
	}
	f := strings.Fields(ns)
	if len(f) < 2 || !strings.Contains(r.text, "`"+f[0]+"\t"+f[1]+"`") {
		return fmt.Errorf("[%s] (U2) numstat %q is not the quoted one", r.host, strings.TrimSpace(ns))
	}
	full, err := h.output("", "git", "diff", mb, "HEAD", "--", atdFile)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(full, "\n") {
		if strings.HasPrefix(l, "@@ ") {
			h := l[:strings.Index(l[3:], "@@")+5]
			if !strings.Contains(r.text, "`"+h+"`") {
				return fmt.Errorf("(U2) hunk %q is not quoted", h)
			}
		}
	}
	fmt.Printf("    | %s run %d: (U1) %s only; (U2) %s\t%s with its quoted hunks\n", r.host, r.n, atdFile, f[0], f[1])
	return nil
}

// floors reads each expected package's floor from coverage.go on M.
func (st *atdCoverageState) floors() error {
	src, err := st.s.git("show", st.m+":"+atdCoverage)
	if err != nil {
		return err
	}
	base, ok := atdInt(regexp.MustCompile(`CoverageFloor\s*=\s*(\d+)`), src, 1)
	if !ok {
		return errors.New("coverage.go on M has no CoverageFloor")
	}
	names, err := st.s.lines("diff", "--name-only", "--no-renames", st.mb, st.m, "--", "src/harness")
	if err != nil {
		return err
	}
	st.floor = map[string]int{}
	for _, p := range names {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		pkg := pcrModule + "/" + path.Dir(strings.TrimPrefix(p, "src/harness/"))
		if _, ok := st.floor[pkg]; ok {
			continue
		}
		st.want = append(st.want, pkg)
		st.floor[pkg] = base
		if v, ok := atdInt(regexp.MustCompile(`"`+regexp.QuoteMeta(pkg)+`":\s*(\d+)`), src, 1); ok {
			st.floor[pkg] = v
		}
	}
	return nil
}

var atdFigureRe = regexp.MustCompile(`^changed-coverage: (\S+) (?:>= )?([\d.]+)% floor (\d+) (complete|partial)`)

func (st *atdCoverageState) noJudgedFailure() error {
	if err := st.floors(); err != nil {
		return err
	}
	for _, r := range st.runs {
		if r.exit == 1 {
			return fmt.Errorf("%s run %d on M exits 1", r.host, r.n)
		}
		for _, l := range r.lines {
			if m := atdFigureRe.FindStringSubmatch(l); m != nil {
				x, _ := strconv.ParseFloat(m[2], 64)
				if fl, ok := st.floor[m[1]]; !ok || x < float64(fl) || m[3] != strconv.Itoa(fl) {
					return fmt.Errorf("%s run %d on M: %q is under its floor %d", r.host, r.n, l, st.floor[m[1]])
				}
			}
			if strings.HasPrefix(l, "--- FAIL: ") && slices.Contains(atdNamed, strings.Fields(l)[2]) {
				return fmt.Errorf("%s run %d on M fails the named test: %q", r.host, r.n, l)
			}
		}
	}
	if strings.Contains(st.section, "(2B) command") && !strings.Contains(st.section, "No (2B) command was run on M") {
		return errors.New("the block records a (2B) run on M; reading it is not implemented by this suite")
	}
	fmt.Printf("    | no run on M exits 1 or prints a figure under its floor %v; no (2B) run on M\n", st.floor)
	return nil
}

func (st *atdCoverageState) final(h string) (*atdCovRun, error) {
	var f []*atdCovRun
	for _, r := range st.runs {
		if r.host == h && r.final {
			f = append(f, r)
		}
	}
	if len(f) != 1 {
		return nil, fmt.Errorf("the block marks %d %s runs on M final, want 1", len(f), h)
	}
	return f[0], nil
}

func atdPkgLines(r *atdCovRun) map[string][]string {
	m := map[string][]string{}
	for _, l := range r.lines {
		if rest, ok := strings.CutPrefix(l, "changed-coverage: "); ok && !strings.HasPrefix(rest, "not judged") && !strings.HasPrefix(rest, "FAILED") {
			p := strings.Fields(rest)[0]
			m[p] = append(m[p], l)
		}
	}
	return m
}

func (st *atdCoverageState) finalLines() error {
	for _, h := range atdHosts {
		r, err := st.final(h)
		if err != nil {
			return err
		}
		pl := atdPkgLines(r)
		if r.exit != 0 || len(pl) != len(st.want) {
			return fmt.Errorf("%s's final run exits %d with package lines %q, want exit 0 and one line for each of %q", h, r.exit, pl, st.want)
		}
		for _, p := range st.want {
			if len(pl[p]) != 1 {
				return fmt.Errorf("%s's final run prints %d lines for %s", h, len(pl[p]), p)
			}
		}
		if _, ok := pl[atdBuiltin]; !ok {
			return fmt.Errorf("%s's final run prints no line for %s", h, atdBuiltin)
		}
		fmt.Printf("    | [%s] final run %d: exit 0; %s\n", h, r.n, pl[atdBuiltin][0])
	}
	return nil
}

var atdNotJudgedRe = regexp.MustCompile(`^changed-coverage: (?:(\S+) )?not judged \((.*)\)$`)

func (st *atdCoverageState) settled() error {
	for _, h := range atdHosts {
		r, _ := st.final(h)
		figures, foreignBins := 0, 0
		for _, l := range r.lines {
			if m := atdFigureRe.FindStringSubmatch(l); m != nil {
				x, _ := strconv.ParseFloat(m[2], 64)
				if m[4] != "complete" && !(m[4] == "partial" && x >= 85) {
					return fmt.Errorf("[%s] %q is neither complete nor an unpinned partial figure at 85 or more", h, l)
				}
				figures++
			}
			if m := atdNotJudgedRe.FindStringSubmatch(l); m != nil {
				bin, ok := strings.CutPrefix(m[2], "test binary ")
				if !ok || !strings.HasSuffix(bin, ".test failed") {
					return fmt.Errorf("[%s] %q is not judged for another reason than a failed test binary", h, l)
				}
				foreignBins++
			}
		}
		switch {
		case foreignBins == 0:
			if !strings.Contains(r.label, "judged") || strings.Contains(r.label, "not measured") {
				return fmt.Errorf("[%s] the final run is judged, but the block records %q", h, r.label)
			}
			fmt.Printf("    | [%s] (a) every package line is a complete figure at or above its floor: %s\n", h, r.label)
		default:
			if err := atdUnsupported(st.class); err != nil {
				return err
			}
			if err := st.checks[r]; err != nil {
				return err
			}
			if len(r.binaries()) == 0 {
				return fmt.Errorf("[%s] a not-judged run quotes no failed binary's output", h)
			}
			if !strings.Contains(r.label, "closed by P-151 (2A), not measured") || !strings.Contains(r.text, "(U1)") || !strings.Contains(r.text, "(U2)") {
				return fmt.Errorf("[%s] the not-judged final run is recorded %q without (U1) and (U2)", h, r.label)
			}
			fmt.Printf("    | [%s] (b) foreign not-judged run, %d failed binaries, each foreign; %s\n", h, len(r.binaries()), r.label)
		}
	}
	return nil
}

func (st *atdCoverageState) limits() error {
	for _, h := range atdHosts {
		var runs []*atdCovRun
		for _, r := range st.runs {
			if r.host == h {
				runs = append(runs, r)
			}
		}
		slices.SortFunc(runs, func(a, b *atdCovRun) int { return a.n - b.n })
		limit := 0
		for i, r := range runs {
			hit := slices.ContainsFunc(r.lines, func(l string) bool {
				return l == "changed-coverage: not judged (limit during discovery)" || strings.HasSuffix(l, " not judged (limit)")
			})
			if hit {
				limit++
				if i+1 >= len(runs) || !strings.Contains(runs[i+1].cmd, "--limit 360m") {
					return fmt.Errorf("[%s] run %d is a limit run with no 360m run after it", h, r.n)
				}
			}
			if (limit == 0) != (r.limitLabel == "none") {
				return fmt.Errorf("[%s] run %d is labelled %q with %d limit runs", h, r.n, r.limitLabel, limit)
			}
		}
		if limit > 1 {
			return fmt.Errorf("[%s] %d limit runs on M", h, limit)
		}
		fmt.Printf("    | [%s] %d runs on M, %d limit runs, labelled %q\n", h, len(runs), limit, runs[len(runs)-1].limitLabel)
	}
	return nil
}

func (st *atdCoverageState) carriedM() error { return st.carry.check("M", st.m) }

// ---- the step trace Forge reads ----

var atdKW map[string][]string

type atdTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []pcrTraced
	start   time.Time
	failed  bool
}

func (tr *atdTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = atdTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(atdKW[tr.name]) {
			kw = atdKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, pcrTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, pcrSeconds(d))
		case err != nil:
			tr.failed = true
			first, rest := pcrTraceLines(err)
			for _, l := range rest {
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%s)\n", first, pcrSeconds(d))
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", pcrSeconds(d))
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, pcrSeconds(d))
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.printed) != len(tr.want) || len(atdKW[tr.name]) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced, %d keywords", len(tr.printed), len(tr.want), len(atdKW[tr.name]))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		return c, nil
	})
}

func atdKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(atdFeature)
	if err != nil {
		return nil, err
	}
	m, cur := map[string][]string{}, ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

func InitializeScenario_plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns(ctx *godog.ScenarioContext) {
	s := atd
	diag := &atdDiag{s: s}
	initial := &atdInitial{s: s}
	not := &atdNoT{s: s}
	static := &atdStatic{s: s}
	rep := &atdRepeat{s: s}
	sq := &atdSquash{s: s}
	cov := &atdCoverageState{s: s}
	(&atdTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*diag, *initial, *not, *static, *rep, *sq, *cov = atdDiag{s: s}, atdInitial{s: s}, atdNoT{s: s}, atdStatic{s: s}, atdRepeat{s: s}, atdSquash{s: s}, atdCoverageState{s: s}
		return c, nil
	})
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("the commit (d) that the PR's Race (P-146) block names", diag.given)
	step("git diff --name-only and git diff -U0 run between (d)~1 and (d), and (d)'s release_attach_test.go is searched for the line-315 condition", diag.when)
	step("the name list holds only src/harness/internal/boot/builtin/release_attach_test.go", diag.onlyFile)
	step(`every removed line belongs to the t.Fatalf call of old line 316, and the added lines hold "attach outcome: " and json.Marshal`, diag.onlyFatalf)
	step("the grep counts the line-315 condition once", diag.grepOne)

	step("the PR's Race (P-146) block and its Repeat proof (P-146) block, read with gh pr view", initial.given)
	step("the block's Initial class part is read against P-146 (2b) to (2d), and its Later class part, if any, against P-146 (2c)", initial.when)
	step("the block states exactly one initial class", initial.oneClass)
	step("each quoted load session is valid, with its wrapper times in order and the archived wrapper files, where this host holds them, matching its quotes", initial.valid)
	step("the class the valid sessions give is the class the block states", initial.derived)
	step("no Later class part exists, or exactly one moves from (N) or (S3) by a permitted move", initial.later)
	step("in (N) and (S3) git diff --name-only origin/main...<head> lists no path except release_attach_test.go, p146_coverage_test.go files and a coverage.go entry", initial.diffScope)

	step("the head of this stage's branch and the class the Race (P-146) block records", not.given)
	step("git ls-files lists the attach_ready, attach_start, attach_declared and attach_empty test files at the head", not.listFiles)
	step("the class is (N) or (S3), so the block names no test T, package R or observable V and the class (P), (S1) and (S2) runs do not apply", not.classNT)
	step("the listing prints nothing", not.listingEmpty)

	step("the PR's Regression (P-146) block and the class the Race (P-146) block records", not.givenReg)
	step("the block is read for its demonstration, hook chain, fix commit (f) and R*", not.readReg)
	step("in (N) and (S3) the block states that no regression test exists", not.noRegression)
	step("the head holds no hook patch under docs/stories/harness-DSH-M5/evidence and the stage's diff adds no test file but release_attach_test.go", not.noHookOrT)

	step("the Regression (P-146) block's Staticcheck corrections record and the branch's head", static.given)
	step("git log --first-parent --no-merges --format=%H <d>..<head> -- src/harness runs, and the three diffs run for each row's hash", static.when)
	step("every row's hash is printed by the log and is no hook-chain, fix or test-adding commit", static.rowsInLog)
	step("every row quotes its findings once, changes only the named lines and ends its sequence with gates: green", static.rowsConfined)
	step("every commit the log prints is a row of the record or a commit that changes only p146_coverage_test.go files", static.logAccounted)

	step("the PR's Repeat proof (P-146) block, the commit C that both its Windows and its WSL parts name, and the branch's head", rep.given)
	step("P-156 (1)'s three checks for C against the head run", rep.checks)
	step("the release test with -count=10 and Stage 3.2's five-package command without its -skip, three times, run on C on the Windows lane host and in WSL", rep.hostCommands)
	step("both parts name the same C and each quotes, for every command, results that pass under P-151 (1)", rep.partsPass)
	step(`each host prints 10 "--- PASS" and no "--- FAIL" for the release test`, rep.releasePass)
	step("each host's three five-package runs pass under P-151 (0) and (1), each package alone", rep.fivePass)
	step("the commits after C are carried for C under P-156 (1) (i), (ii) and (iii)", rep.carriedC)

	step("this stage's merged PR, its squash commit <s> and the Race (P-146) block's class", sq.given)
	step("git diff --name-only <s>~1 <s> and git diff <s>~1 <s> -- tools/harness-gate run", sq.when)
	step("the first lists only src/harness/internal/boot/builtin/release_attach_test.go and the paths the class allows", sq.namesOK)
	step("the second prints nothing", sq.gateEmpty)

	step("the Coverage (P-146) block read with gh pr view, the measured commit M it names and the branch's head with origin/main fetched", cov.given)
	step("P-156 (1)'s checks for M against the head run, with (iv) when that diff lists a path under docs/stories/harness-DSH-M5/ or tools/harness-gate/test/", cov.checksM)
	step("each host's recorded runs on M are read from the block", cov.readRuns)
	step("the read-only checks the block's verdicts cite are rerun on M on the host they name", cov.rerunChecks)
	step("no run recorded on M exits 1 or prints a figure under its floor, and no (2B) run on M shows a failure of a named test", cov.noJudgedFailure)
	step("each host's final run on M exits 0 with exactly one changed-coverage line, for internal/boot/builtin", cov.finalLines)
	step("each final run is a complete figure at or above its floor, or a foreign not-judged run closed by P-151 (2A) whose (U1), (U2) and P-151 (0) checks print what the block quotes", cov.settled)
	step("each host has no limit run on M and its limit run label says none", cov.limits)
	step("the commits after M are carried for M under P-156 (1) (i) to (iv)", cov.carriedM)
}

// P-151 (1): a foreign-only FAIL passes with exit 1; every other outcome
// fails the run.
func TestAtdClassifiesFivePackageRuns(t *testing.T) {
	ok := func(p string) string { return "ok  \t" + pcrModule + "/" + p + "\t1.0s\n" }
	all := ok("a") + ok("b")
	failB := ok("a") + "--- FAIL: TestForeign (1.00s)\n    x_test.go:1: boom\nFAIL\nFAIL\t" + pcrModule + "/b\t1.0s\n"
	foreign := func(name, _ string) error {
		if name == "TestForeign" {
			return nil
		}
		return errors.New("not foreign")
	}
	cases := []struct {
		name string
		out  string
		exit int
		ok   bool
	}{
		{"all ok", all, 0, true},
		{"foreign FAIL with exit 1", failB, 1, true},
		{"foreign FAIL with exit 0", failB, 0, false},
		{"exit 1 beside all ok", all, 1, false},
		{"own failure", strings.Replace(failB, "TestForeign", "TestOwn", 1), 1, false},
		{"FAIL without a --- FAIL line", ok("a") + "FAIL\t" + pcrModule + "/b\t1.0s\n", 1, false},
		{"missing result line", ok("a"), 0, false},
		{"second result line", all + ok("b"), 0, false},
		{"panic", "panic: x\n" + all, 0, false},
		{"build failed", all + "FAIL\t" + pcrModule + "/c [build failed]\n", 0, false},
	}
	for _, c := range cases {
		if err := atdClassify(c.out, c.exit, []string{"a", "b"}, foreign); (err == nil) != c.ok {
			t.Errorf("%s: atdClassify = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestAtdNamedTestFailureIsNeverRerun(t *testing.T) {
	ok := "ok  \t" + pcrModule + "/internal/boot/builtin\t1.0s\n"
	classify := func(r atdRun) error {
		if strings.Contains(r.out, "FAIL") {
			return errors.New("not foreign")
		}
		return nil
	}
	nested := "--- FAIL: " + atdRelease + " (9.00s)\nFAIL\nFAIL\t" + pcrModule + "/internal/boot/builtin\t9.0s\n"
	sub := "--- FAIL: TestOuter (1.00s)\n    --- FAIL: TestAttachWithAnEmptyToolListingStaysRunning/x (1.00s)\n"
	cases := []struct {
		name         string
		runs         []atdRun
		fatal, rerun bool
	}{
		{"all pass", []atdRun{{label: "release", out: "--- PASS: " + atdRelease}, {label: "five-1", out: ok}}, false, false},
		{"release test fails inside a five-package run", []atdRun{{label: "release"}, {label: "five-2", out: nested}}, true, false},
		{"named subtest fails at depth", []atdRun{{label: "release"}, {label: "five-1", out: sub}}, true, false},
		{"release run fails", []atdRun{{label: "release", out: "--- FAIL: " + atdRelease + " (1.00s)"}, {label: "five-1", out: ok}}, true, false},
		{"other failure earns the rerun", []atdRun{{label: "release"}, {label: "five-1", out: "--- FAIL: TestOther (1.00s)\nFAIL"}}, false, true},
	}
	for _, c := range cases {
		fatal, rerun := atdHostVerdict("Windows", c.runs, classify)
		if (fatal != nil) != c.fatal || (rerun != nil) != c.rerun {
			t.Errorf("%s: atdHostVerdict = (%v, %v), want fatal %v, rerun %v", c.name, fatal, rerun, c.fatal, c.rerun)
		}
	}
}

func TestAtdNamedFailureQuotesItsAttachOutcome(t *testing.T) {
	outcome := `attach outcome: {"result":"ok","detached":[]}`
	verbose := "=== RUN   " + atdRelease + "\n--- PASS: " + atdRelease + " (9.00s)\n" +
		"=== RUN   " + atdRelease + "\n" +
		"    release_attach_test.go:316: after the attach the provider got 2 requests; the second must declare plugin__stub__greet\n" +
		"        " + outcome + "\n        stderr line\n" +
		"--- FAIL: " + atdRelease + " (11.03s)\n=== RUN   " + atdRelease + "\nFAIL\n"
	quiet := "--- FAIL: " + atdRelease + " (11.03s)\n" +
		"    release_attach_test.go:316: after the attach the provider got 2 requests; the second must declare plugin__stub__greet\n" +
		"        " + outcome + "\nFAIL\n"
	for name, out := range map[string]string{"-v": verbose, "without -v": quiet} {
		fatal, _ := atdHostVerdict("Windows", []atdRun{{label: "release", out: out, file: "kept.txt"}}, nil)
		if fatal == nil {
			t.Fatalf("%s: no fatal verdict", name)
		}
		msg := fatal.Error()
		for _, want := range []string{"release_attach_test.go:316: after the attach", "; " + outcome + "; ", "kept.txt"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: the verdict lacks %q:\n%s", name, want, msg)
			}
		}
		if strings.Contains(msg, "--- PASS") || strings.Count(msg, "=== RUN") > 1 {
			t.Errorf("%s: the verdict quotes lines of another run:\n%s", name, msg)
		}
	}
}

func TestAtdReleaseTestRunsAloneOnEachHost(t *testing.T) {
	var want []atdStep
	for _, h := range atdHosts {
		want = append(want, atdStep{h, "release"})
	}
	for _, h := range atdHosts {
		want = append(want, atdStep{h, "five-1"}, atdStep{h, "five-2"}, atdStep{h, "five-3"})
	}
	ph := atdFirstPhases()
	if len(ph) != len(want) {
		t.Fatalf("%d phases, want %d, each command alone: %v", len(ph), len(want), ph)
	}
	for i, p := range ph {
		if len(p) != 1 || p[0] != want[i] {
			t.Errorf("phase %d is %v, want %v alone", i, p, want[i])
		}
	}
	for i, p := range atdFivePhases("WSL", "five-r1", "five-r2", "five-r3") {
		if len(p) != 1 || p[0] != (atdStep{"WSL", fmt.Sprintf("five-r%d", i+1)}) {
			t.Errorf("rerun phase %d is %v, want WSL five-r%d alone", i, p, i+1)
		}
	}
}

func TestE2E_plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns(t *testing.T) {
	var err error
	if atdKW, err = atdKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	pcrOuterT = t
	t.Cleanup(atd.closeHostCos)
	suite := godog.TestSuite{
		Name:                "plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns",
		ScenarioInitializer: InitializeScenario_plugin_attach_race_recovery_attached_plugin_tools_declared_when_attach_returns,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{atdFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the attached plugin tools declared when attach returns scenarios failed")
	}
}
