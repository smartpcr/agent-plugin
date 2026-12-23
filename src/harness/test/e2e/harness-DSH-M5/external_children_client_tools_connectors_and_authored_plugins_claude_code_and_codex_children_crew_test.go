//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cucumber/godog"
)

// P-134 (5)'s crew-fix check and P-111's fleet repair check: the package
// runs happen in fresh detached worktrees of the squash commit, B and Rf.

const cccPartMax = 60000

// cccWorktree adds a fresh detached worktree of rev under a directory this
// test process creates (os.MkdirTemp, unique per invocation), so concurrent
// runs never share one; cccStopAll removes only the worktrees listed here.
func cccWorktree(r *cccRepo, rev string) (string, error) {
	own, err := os.MkdirTemp("", "ccc-wt-"+rev[:12]+"-")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(own, "wt")
	cccBg.mu.Lock()
	cccBg.wts = append(cccBg.wts, own)
	cccBg.mu.Unlock()
	if _, err := r.git("worktree", "add", "--quiet", "--detach", dir, rev); err != nil {
		return "", err
	}
	return dir, nil
}

// cccJob is one background check, run at most once per test process.
type cccJob struct {
	once    sync.Once
	started atomic.Bool
	done    chan struct{}
}

func (j *cccJob) start(f func()) {
	j.once.Do(func() {
		j.started.Store(true)
		go func() { defer close(j.done); f() }()
	})
}

func (j *cccJob) wait() {
	if j.started.Load() {
		<-j.done
	}
}

// cccBg holds the package runs of the crew-fix and fleet rows and the clean
// merge checks of the chain rows. TestE2E starts them before the scenarios
// so that they overlap the git-only rows; a step that needs one starts it
// (if not started) and waits for it.
var cccBg = struct {
	crew, fleet, merges cccJob
	crewRes             *cccCrew
	crewErr             error
	fleetRes            *cccFleet
	mu                  sync.Mutex
	wts                 []string
}{
	crew:   cccJob{done: make(chan struct{})},
	fleet:  cccJob{done: make(chan struct{})},
	merges: cccJob{done: make(chan struct{})},
}

func cccStartCrew() {
	cccBg.crew.start(func() { cccBg.crewRes, cccBg.crewErr = cccCrewRuns() })
}

func cccStartFleet() { cccBg.fleet.start(func() { cccBg.fleetRes = cccFleetRuns() }) }

// cccStartMerges checks every first-parent merge from M to the head with
// git merge-tree, eight at a time, filling cleanMerge's cache.
func cccStartMerges() {
	cccBg.merges.start(func() {
		rs := &cccRS{quiet: true}
		if rs.ready() != nil {
			return
		}
		cs, err := rs.r.lines("rev-list", "--first-parent", "--merges", rs.M+".."+rs.r.head)
		if err != nil {
			return
		}
		ch := make(chan string)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for c := range ch {
					rs.r.cleanMerge(c)
				}
			}()
		}
		for _, c := range append(cs, rs.M) {
			ch <- c
		}
		close(ch)
		wg.Wait()
	})
}

// cccStartAll starts every background check; cccStopAll waits for the
// started ones and removes their worktrees. The crew-fix runs start before
// the fleet runs, whose profiles wait for them.
func cccStartAll() { cccStartMerges(); cccStartCrew(); cccStartFleet() }

// cccPrestart starts the background checks of the scenarios -run selects:
// as testing does, the pattern splits at each top-level | into alternatives
// and each alternative at each top-level / into levels, the second level
// matching a scenario's subtest name (its title, spaces as underscores).
// An alternative with no second level selects every scenario.
func cccPrestart(run string) error {
	var subs []*regexp.Regexp
	for _, alt := range cccSplitRun(run, '|') {
		lv := cccSplitRun(alt, '/')
		if len(lv) < 2 {
			cccStartAll()
			return nil
		}
		re, err := regexp.Compile(lv[1])
		if err != nil {
			return fmt.Errorf("-run %q: %v", run, err)
		}
		subs = append(subs, re)
	}
	body, err := os.ReadFile(cccFeature)
	if err != nil {
		return err
	}
	tagged, crew, fleet := false, false, false
	for _, l := range strings.Split(string(body), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "@") {
			tagged = slices.Contains(strings.Fields(l), "@repo-files")
			continue
		}
		title, ok := strings.CutPrefix(l, "Scenario: ")
		if !ok {
			title, ok = strings.CutPrefix(l, "Scenario Outline: ")
		}
		if !ok {
			continue
		}
		repo := tagged
		tagged = false
		if !slices.ContainsFunc(subs, func(re *regexp.Regexp) bool { return re.MatchString(strings.ReplaceAll(title, " ", "_")) }) {
			continue
		}
		if repo {
			cccStartMerges()
		}
		switch {
		case strings.HasPrefix(title, "Fleet repair FR"):
			fleet = true
		case strings.HasPrefix(title, "Review-crew fixes"):
			crew = true
		}
	}
	if crew {
		cccStartCrew()
	}
	if fleet {
		cccStartFleet()
	}
	return nil
}

// cccSplitRun splits s at each sep outside brackets and parentheses, as
// testing splits -run.
func cccSplitRun(s string, sep byte) []string {
	var out []string
	cs, cp, start := 0, 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[':
			cs++
		case ']':
			cs = max(cs-1, 0)
		case '(':
			if cs == 0 {
				cp++
			}
		case ')':
			if cs == 0 {
				cp--
			}
		case '\\':
			i++
		case sep:
			if cs == 0 && cp == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

func cccStopAll() {
	cccBg.merges.wait()
	cccBg.fleet.wait()
	cccBg.crew.wait()
	if r := cccRepoOnce.r; r != nil {
		for _, own := range cccBg.wts {
			if _, err := os.Stat(filepath.Join(own, "wt")); err == nil {
				r.gitx("worktree", "remove", "--force", filepath.Join(own, "wt"))
			}
			os.RemoveAll(own)
		}
	}
}

// cccRun is one command of a package check with its canonical output.
type cccRun struct {
	id, line string
	code     int
	out      string
	dur      time.Duration
}

// cccGoIn runs go in the src/harness module of a worktree as the harness gate
// runs it (workspace off, no inherited GOFLAGS); env adds variables.
//
// GOFLAGS=-trimpath (inherited by the go build the fleet tests run through
// launcher.Build) keys go's build cache by import path instead of by the
// worktree's directory, which is unique to each invocation: without it every
// run recompiles the module cold. None of the packages run here reads its
// source paths (no runtime.Caller); go vet and go test report the same.
func cccGoIn(wt string, env []string, args ...string) cccRun {
	run := cccRun{line: "GOWORK=off go -C src/harness " + strings.Join(args, " ")}
	cmd, err := cccGoCmd(args...)
	if err != nil {
		return cccRun{line: run.line, code: -1, out: err.Error()}
	}
	cmd.Dir = filepath.Join(wt, "src", "harness")
	cmd.Env = append(append(cmd.Env, "GOFLAGS=-trimpath"), env...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	start := time.Now()
	err = cmd.Run()
	run.dur = time.Since(start)
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		run.code = ee.ExitCode()
	case err != nil:
		run.code, run.out = -1, err.Error()
		return run
	}
	run.out = cccCanon(b.String())
	return run
}

// cccCanon is P-134 (5f)'s canonical text: CRLF to LF, one LF appended only
// to a non-empty text that lacks it.
func cccCanon(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

func cccSum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// ---- P-134 (5) ----

type cccPkg struct {
	dir, imp string
	files    []string          // changed files, relative to src/harness
	sel      map[string]string // changed Go file -> its selection
	verdict  map[string]string // changed test file -> its verdict
	runs     []cccRun
}

type cccCrew struct {
	commits []string // first-parent R..head, oldest first
	kinds   map[string]string
	pkgs    []*cccPkg
	doc     string
}

var cccCrewState = map[*cccRS]*cccCrew{}
var cccCrewMu sync.Mutex

func (rs *cccRS) crew() *cccCrew {
	cccCrewMu.Lock()
	defer cccCrewMu.Unlock()
	c := cccCrewState[rs]
	if c == nil {
		c = &cccCrew{kinds: map[string]string{}}
		cccCrewState[rs] = c
		rs.cleanup = append(rs.cleanup, func() { cccCrewMu.Lock(); delete(cccCrewState, rs); cccCrewMu.Unlock() })
	}
	return c
}

const cccListT = "GoFiles {{join .GoFiles \" \"}}\nCgoFiles {{join .CgoFiles \" \"}}\nTestGoFiles {{join .TestGoFiles \" \"}}\nXTestGoFiles {{join .XTestGoFiles \" \"}}\nIgnoredGoFiles {{join .IgnoredGoFiles \" \"}}"

func cccListed(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		for _, x := range f[min(1, len(f)):] {
			m[x] = f[0]
		}
	}
	return m
}

func (rs *cccRS) crewRead() error {
	cccStartCrew()
	cccBg.crew.wait()
	if cccBg.crewErr != nil {
		return cccBg.crewErr
	}
	cccCrewMu.Lock()
	cccCrewState[rs] = cccBg.crewRes
	cccCrewMu.Unlock()
	rs.cleanup = append(rs.cleanup, func() { cccCrewMu.Lock(); delete(cccCrewState, rs); cccCrewMu.Unlock() })
	for _, k := range rs.crew().pkgs {
		fmt.Printf("    %s: %v\n", k.dir, k.files)
	}
	return nil
}

// cccSelect reads each changed Go file's selection from its package's
// untagged and -tags scenario go list outputs.
func cccSelect(files []string, untagged, scenario string) (map[string]string, bool) {
	un, sc := cccListed(untagged), cccListed(scenario)
	sel, any := map[string]string{}, false
	for _, f := range files {
		b := path.Base(f)
		if !strings.HasSuffix(b, ".go") {
			continue
		}
		switch {
		case un[b] != "" && un[b] != "IgnoredGoFiles":
			sel[f], any = un[b], true
		case sc[b] != "" && sc[b] != "IgnoredGoFiles":
			sel[f] = "scenario only"
		default:
			sel[f] = "excluded on " + runtime.GOOS
		}
	}
	return sel, any
}

// cccCrewRuns lists the crew fixes after <R> and runs each changed package's
// checks in a fresh worktree of the squash commit.
func cccCrewRuns() (*cccCrew, error) {
	rs := &cccRS{quiet: true}
	if err := rs.ready(); err != nil {
		return nil, err
	}
	r, c := rs.r, &cccCrew{kinds: map[string]string{}}
	var err error
	if c.commits, err = r.lines("rev-list", "--reverse", "--first-parent", rs.R+".."+r.head); err != nil {
		return nil, err
	}
	byDir := map[string]*cccPkg{}
	for _, x := range c.commits {
		if c.kinds[x], err = rs.classify(x); err != nil {
			return nil, err
		}
		if c.kinds[x] != "crew fix (P-134 (5d))" {
			continue
		}
		ns, err := r.nameStatus(x)
		if err != nil {
			return nil, err
		}
		for _, l := range ns {
			p := strings.TrimPrefix(l[len(l)-1], "src/harness/")
			if p == l[len(l)-1] {
				continue // docs/ change: no package
			}
			dir := path.Dir(p)
			for !strings.HasSuffix(p, ".go") && dir != "." {
				if ok, _ := r.gitx("cat-file", "-e", r.squash+":src/harness/"+dir); ok.code == 0 {
					if ls, _ := r.lines("ls-tree", "--name-only", r.squash, "--", "src/harness/"+dir+"/"); slices.ContainsFunc(ls, func(s string) bool { return strings.HasSuffix(s, ".go") }) {
						break
					}
				}
				dir = path.Dir(dir)
			}
			k := byDir[dir]
			if k == nil {
				k = &cccPkg{dir: dir, sel: map[string]string{}}
				byDir[dir] = k
				c.pkgs = append(c.pkgs, k)
			}
			if !slices.Contains(k.files, p) {
				k.files = append(k.files, p)
			}
		}
	}
	slices.SortFunc(c.pkgs, func(a, b *cccPkg) int { return strings.Compare(a.dir, b.dir) })
	if len(c.pkgs) == 0 {
		return c, nil
	}
	wt, err := cccWorktree(r, r.squash)
	if err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	for _, k := range c.pkgs {
		wg.Add(1)
		go func(k *cccPkg) {
			defer wg.Done()
			p := "./" + k.dir
			l0 := cccGoIn(wt, nil, "list", "-e", "-f", cccListT, p)
			l1 := cccGoIn(wt, nil, "list", "-e", "-tags", "scenario", "-f", cccListT, p)
			l0.id, l1.id = "go list (untagged) "+k.dir, "go list (-tags scenario) "+k.dir
			l0.line = strings.Replace(l0.line, cccListT, "'<T>'", 1)
			l1.line = strings.Replace(l1.line, cccListT, "'<T>'", 1)
			k.runs = append(k.runs, l0, l1)
			var untagged bool
			k.sel, untagged = cccSelect(k.files, l0.out, l1.out)
			if untagged {
				v := cccGoIn(wt, nil, "vet", p)
				t := cccGoIn(wt, nil, "test", "-count=1", "-json", p)
				v.id, t.id = "go vet "+k.dir, "go test -json "+k.dir
				k.runs = append(k.runs, v, t)
			}
		}(k)
	}
	wg.Wait()
	return c, nil
}

func (rs *cccRS) crewArchitect() error {
	r := rs.r
	cs, err := r.lines("rev-list", "--first-parent", "--no-merges", "--author=forge-architect@local", rs.N+".."+r.head)
	if err != nil {
		return err
	}
	for _, c := range cs {
		after, err := r.anc(rs.R, c+"^1")
		if err != nil {
			return err
		}
		if !after || c == rs.E || strings.Contains(rs.reviews, c[:8]) {
			return fmt.Errorf("forge-architect@local commit %.8s lies before <R>, is E or is named in the Review fixes (P-134) block", c)
		}
	}
	fmt.Printf("    %d forge-architect@local commits, all after <R>\n", len(cs))
	return nil
}

// crewSuffix fails unless every first-parent commit after <R> was classified
// as one of the three kinds the suffix allows; classify also accepts runs/ log
// commits, which belong only before <R>.
func (rs *cccRS) crewSuffix() error {
	c := rs.crew()
	for _, x := range c.commits {
		k, ok := c.kinds[x]
		switch {
		case !ok:
			return fmt.Errorf("%.8s after <R> was never classified", x)
		case k != "clean Forge merge of main" && k != "lanes-end fix (P-140)" && k != "crew fix (P-134 (5d))":
			return fmt.Errorf("%.8s after <R> is a %q, not a clean Forge merge, a lanes-end fix (P-140) or a crew fix (P-134 (5d))", x, k)
		}
		fmt.Printf("    %.8s %s\n", x, k)
	}
	return nil
}

func (rs *cccRS) crewSelection() error {
	for _, k := range rs.crew().pkgs {
		for _, run := range k.runs[:2] {
			if run.code != 0 || strings.TrimSpace(run.out) == "" {
				return fmt.Errorf("%s exits %d: %s", run.line, run.code, run.out)
			}
		}
		for _, f := range k.files {
			if s, ok := k.sel[f]; ok {
				if s == "scenario only" || strings.HasPrefix(s, "excluded") {
					return fmt.Errorf("%s reads %q: P-134 (5e)'s -tags scenario and cross-GOOS runs are a plan gap for this suffix", f, s)
				}
				fmt.Printf("    %s: %s\n", f, s)
			}
		}
	}
	return nil
}

// cccTestEnds is each test's final Action in a go test -json output.
func cccTestEnds(out string) (map[string]string, error) {
	ends := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var ev struct{ Action, Test string }
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("go test -json line %q: %v", sc.Text(), err)
		}
		if ev.Test != "" && ev.Action != "output" && ev.Action != "run" && ev.Action != "pause" && ev.Action != "cont" {
			ends[ev.Test] = ev.Action
		}
	}
	return ends, sc.Err()
}

var cccTestFunc = regexp.MustCompile(`(?m)^func (Test\w*)\(`)

// cccVerdicts reads each changed test file's verdict from a go test -json
// output of its package: the tests it declares that passed, and any not run.
func (rs *cccRS) cccVerdicts(k *cccPkg, testJSON string) (map[string]string, error) {
	ends, err := cccTestEnds(testJSON)
	if err != nil {
		return nil, err
	}
	for t, a := range ends {
		if a == "fail" {
			return nil, fmt.Errorf("%s: test %s's final action is fail", k.dir, t)
		}
	}
	vs := map[string]string{}
	for _, f := range k.files {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := rs.r.git("show", rs.r.squash+":src/harness/"+f)
		if err != nil {
			return nil, err
		}
		var passed, notRun []string
		for _, m := range cccTestFunc.FindAllStringSubmatch(src, -1) {
			if ends[m[1]] == "pass" {
				passed = append(passed, m[1])
			} else {
				notRun = append(notRun, m[1]+" ("+cmp(ends[m[1]], "absent")+")")
			}
		}
		v := "compiled and vetted only"
		if len(passed) > 0 {
			v = fmt.Sprintf("%d tests passed", len(passed))
		}
		if len(notRun) > 0 {
			v += "; not run (" + strings.Join(notRun, ", ") + ")"
		}
		vs[f] = v
	}
	return vs, nil
}

func (rs *cccRS) crewChecks() error {
	for _, k := range rs.crew().pkgs {
		var err error
		for _, run := range k.runs[2:] {
			if run.code != 0 {
				return fmt.Errorf("%s exits %d:\n%s", run.line, run.code, run.out)
			}
			if strings.HasPrefix(run.id, "go test -json ") {
				if k.verdict, err = rs.cccVerdicts(k, run.out); err != nil {
					return err
				}
			}
		}
		for _, f := range k.files {
			if v, ok := k.verdict[f]; ok {
				fmt.Printf("    %s: %s\n", f, v)
			}
		}
	}
	return nil
}

func cmp(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// crewDoc writes the Crew fixes (P-134 (5)) block and its Crew fix output
// (P-134 (5)) parts from this run's checks, each block or part to be one
// evidence comment on the implementation PR under P-144. It only produces
// the text to publish (CCC_CREW_FIXES_OUT); crewBlock never reads it as
// evidence.
func (rs *cccRS) crewDoc() (string, error) {
	c, r := rs.crew(), rs.r
	var b, o strings.Builder
	b.WriteString("**Crew fixes (P-134 (5)).**\n\n")
	for i, x := range c.commits {
		fmt.Fprintf(&b, "%d. `%s`: %s", i+1, x, c.kinds[x])
		switch c.kinds[x] {
		case "clean Forge merge of main":
			ps, _ := r.parents(x)
			t1, _ := r.git("rev-parse", ps[0]+"^{tree}")
			t2, _ := r.git("rev-parse", ps[1]+"^{tree}")
			tt, _ := r.git("rev-parse", x+"^{tree}")
			fmt.Fprintf(&b, "; parents `%s` (tree `%s`), `%s` (tree `%s`); tree `%s`\n", ps[0], t1, ps[1], t2, tt)
		default:
			ns, err := r.nameStatus(x)
			if err != nil {
				return "", err
			}
			b.WriteString("\n")
			for _, l := range ns {
				fmt.Fprintf(&b, "   - `%s`\n", strings.Join(l, " "))
			}
			if c.kinds[x] == "crew fix (P-134 (5d))" {
				b.WriteString("   - finding: unpaired\n")
			} else {
				b.WriteString("   - entry in the implementation PR's *Lanes-end fixes (P-140)* block; no package check\n")
			}
		}
	}
	b.WriteString("\nPackage checks, in a fresh worktree of `" + r.squash + "`, with `<T>` = `" + strconv.Quote(cccListT) + "`:\n")
	for _, k := range c.pkgs {
		for _, run := range k.runs {
			parts := cccParts(run.out)
			fmt.Fprintf(&b, "- `%s` exit %d: sha256sum `%s`, count %d, parts 1 to %d of *Crew fix output (P-134 (5)) %s*\n", run.line, run.code, cccSum(run.out), len([]rune(run.out)), len(parts), run.id)
			for i, p := range parts {
				fmt.Fprintf(&o, "**Crew fix output (P-134 (5)) %s, part %d of %d.**\n```\n%s```\n\n", run.id, i+1, len(parts), p)
			}
		}
	}
	b.WriteString("\nSelections and verdicts, read from the outputs above:\n")
	for _, k := range c.pkgs {
		for _, f := range k.files {
			if s, ok := k.sel[f]; ok {
				fmt.Fprintf(&b, "%s\n", cccFileLine(f, s, k.verdict[f]))
			}
		}
	}
	c.doc = b.String() + "\n" + o.String()
	return c.doc, nil
}

func cccFileLine(f, sel, verdict string) string {
	l := "- `" + f + "`: selection `" + sel + "`"
	if verdict != "" {
		l += "; verdict `" + verdict + "`"
	}
	return l
}

// cccParts splits a canonical text at line ends into parts whose fenced
// form fits cccPartMax characters; an empty text is one empty part.
func cccParts(s string) []string {
	if s == "" {
		return []string{""}
	}
	var parts []string
	var cur strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if l == "" {
			continue
		}
		if cur.Len() > 0 && len([]rune(cur.String()))+len([]rune(l))+200 > cccPartMax {
			parts = append(parts, cur.String())
			cur.Reset()
		}
		cur.WriteString(l)
	}
	return append(parts, cur.String())
}

var cccPartRE = regexp.MustCompile("(?s)\\*\\*Crew fix output \\(P-134 \\(5\\)\\) ([^\\n]*?), part (\\d+) of (\\d+)\\.\\*\\*\\n```\\n(.*?)```\\n")
var cccNamedRE = regexp.MustCompile("(?m)^- `(GOWORK=off go -C src/harness [^`\\n]*)` exit (-?\\d+): sha256sum `([0-9a-f]{64})`, count (\\d+), parts 1 to (\\d+) of \\*Crew fix output \\(P-134 \\(5\\)\\) ([^*]+)\\*$")
var cccFileRE = regexp.MustCompile("(?m)^- `[^`\\n]+\\.go`: selection `[^`\\n]+`(?:; verdict `[^`\\n]+`)?$")

// cccIndexHead is the first line of P-144's one Crew fixes index comment on
// the implementation PR; each further line names one evidence comment.
const cccIndexHead = "Crew fixes index (P-144)"

var cccIndexRE = regexp.MustCompile(`^Evidence comment (\d+): (\*\*Crew fix.*\*\*)$`)
var cccCrewPartRE = regexp.MustCompile(`^\*\*Crew fixes \(P-134 \(5\)\), part (\d+) of (\d+)\.\*\*$`)

type cccComment struct {
	ID       int64  `json:"id"`
	IssueURL string `json:"issue_url"`
	Body     string `json:"body"`
}

// cccComments lists every issue comment of the implementation PR.
func cccComments() ([]cccComment, error) {
	api := "repos/" + cccGH + "/issues/" + cccPR + "/comments"
	cmd := exec.Command("gh", "api", "--paginate", api)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh api --paginate %s: %v: %s", api, err, strings.TrimSpace(stderr.String()))
	}
	// --paginate prints one JSON array per page.
	var all []cccComment
	for d := json.NewDecoder(bytes.NewReader(out)); d.More(); {
		var page []cccComment
		if err := d.Decode(&page); err != nil {
			return nil, fmt.Errorf("gh api --paginate %s printed no comment list: %v", api, err)
		}
		all = append(all, page...)
	}
	for i := range all {
		all[i].Body = strings.ReplaceAll(all[i].Body, "\r\n", "\n")
	}
	return all, nil
}

// crewPublished reads the Crew fixes (P-134 (5)) block and its Crew fix
// output blocks as P-144 (3) says: from the implementation PR's evidence
// comments through its one "Crew fixes index (P-144)" comment. It returns
// the block followed by each output part's comment, in the index's order.
// No comment the index does not name is read, and nothing falls back.
func (rs *cccRS) crewPublished() (string, string, error) {
	cs, err := cccComments()
	if err != nil {
		return "", "", err
	}
	byID := map[int64]cccComment{}
	var idx []cccComment
	for _, c := range cs {
		byID[c.ID] = c
		if first, _, _ := strings.Cut(c.Body, "\n"); first == cccIndexHead {
			idx = append(idx, c)
		}
	}
	if len(idx) != 1 {
		return "", "", fmt.Errorf("%d of PR %s's %d comments begin with the line %q; P-144 (3) needs exactly one", len(idx), cccPR, len(cs), cccIndexHead)
	}
	lines := strings.Split(strings.TrimRight(idx[0].Body, "\n"), "\n")[1:]
	var heads, bodies []string
	seen := map[string]bool{}
	for _, l := range lines {
		m := cccIndexRE.FindStringSubmatch(l)
		if m == nil {
			return "", "", fmt.Errorf("index comment %d: %q is not an \"Evidence comment <id>: <block heading>\" line", idx[0].ID, l)
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		c, ok := byID[id]
		switch {
		case !ok:
			return "", "", fmt.Errorf("index comment %d names comment %d, which PR %s does not have", idx[0].ID, id, cccPR)
		case !strings.HasSuffix(c.IssueURL, "/issues/"+cccPR):
			return "", "", fmt.Errorf("comment %d's issue_url %s is not PR %s's", id, c.IssueURL, cccPR)
		case !strings.HasPrefix(c.Body, m[2]+"\n"):
			return "", "", fmt.Errorf("comment %d does not begin with its index heading %s", id, m[2])
		case seen[m[2]]:
			return "", "", fmt.Errorf("index comment %d names %s twice", idx[0].ID, m[2])
		}
		seen[m[2]] = true
		heads = append(heads, m[2])
		bodies = append(bodies, strings.TrimRight(c.Body, "\n")+"\n")
	}
	// The Crew fixes block comes first: one comment, or parts 1 to n.
	const whole = "**Crew fixes (P-134 (5)).**"
	k := 0
	var blk strings.Builder
	switch {
	case len(heads) > 0 && heads[0] == whole:
		blk.WriteString(bodies[0])
		k = 1
	default:
		blk.WriteString(whole + "\n")
		total := ""
		for ; k < len(heads); k++ {
			m := cccCrewPartRE.FindStringSubmatch(heads[k])
			if m == nil {
				break
			}
			if k == 0 {
				total = m[2]
			}
			if m[1] != strconv.Itoa(k+1) || m[2] != total {
				return "", "", fmt.Errorf("index comment %d: %s is out of order", idx[0].ID, heads[k])
			}
			_, rest, _ := strings.Cut(bodies[k], "\n")
			blk.WriteString(rest)
		}
		if k == 0 || strconv.Itoa(k) != total {
			return "", "", fmt.Errorf("index comment %d does not name the Crew fixes (P-134 (5)) block's parts 1 to n first (%d of %s)", idx[0].ID, k, cmp(total, "none"))
		}
	}
	// Then each output's parts 1 to n, in the order the block names them.
	var want []string
	for _, m := range cccNamedRE.FindAllStringSubmatch(blk.String(), -1) {
		n, _ := strconv.Atoi(m[5])
		for i := 1; i <= n; i++ {
			want = append(want, fmt.Sprintf("**Crew fix output (P-134 (5)) %s, part %d of %d.**", m[6], i, n))
		}
	}
	if !slices.Equal(heads[k:], want) {
		return "", "", fmt.Errorf("index comment %d names the output parts\n%s\nthe Crew fixes block names\n%s", idx[0].ID, strings.Join(heads[k:], "\n"), strings.Join(want, "\n"))
	}
	for i, b := range bodies[k:] {
		if loc := cccPartRE.FindStringIndex(b); loc == nil || loc[0] != 0 || loc[1] != len(b) {
			return "", "", fmt.Errorf("the comment of %s holds more or less than that one fenced part", heads[k+i])
		}
	}
	doc := blk.String() + "\n" + strings.Join(bodies[k:], "\n")
	return doc, fmt.Sprintf("PR %s's index comment %d, naming %d evidence comments (%d Crew fixes, %d output parts)", cccPR, idx[0].ID, len(heads), k, len(heads)-k), nil
}
func (rs *cccRS) crewBlock() error {
	if out := os.Getenv("CCC_CREW_FIXES_OUT"); out != "" {
		doc, err := rs.crewDoc()
		if err != nil {
			return err
		}
		if err := os.WriteFile(out, []byte(doc), 0o644); err != nil {
			return err
		}
		fmt.Printf("    wrote this run's Crew fixes text to %s (to publish; not read as evidence)\n", out)
	}
	doc, src, err := rs.crewPublished()
	if err != nil {
		return err
	}
	fmt.Printf("    Crew fixes block: %s\n", src)
	blk, err := cccBlock(doc, "**Crew fixes (P-134 (5)).**")
	if err != nil {
		return err
	}
	if strings.Contains(blk, "```") || len([]rune(blk)) > cccPartMax {
		return fmt.Errorf("the Crew fixes block holds command output or %d characters", len([]rune(blk)))
	}
	var named []string
	for _, m := range regexp.MustCompile("(?m)^\\d+\\. `([0-9a-f]{40})`").FindAllStringSubmatch(blk, -1) {
		named = append(named, m[1])
	}
	if !slices.Equal(named, rs.crew().commits) {
		return fmt.Errorf("the Crew fixes block names %v, git's first-parent range after <R> is %v", named, rs.crew().commits)
	}
	for _, c := range named {
		if strings.Contains(rs.lanes, c[:7]) {
			return fmt.Errorf("the implementation PR's lanes block names %.8s, a commit after <R>", c)
		}
	}
	parts := map[string][]string{}
	for _, m := range cccPartRE.FindAllStringSubmatch(doc, -1) {
		i, _ := strconv.Atoi(m[2])
		if len([]rune(m[0])) > cccPartMax || i != len(parts[m[1]])+1 {
			return fmt.Errorf("part %s of %s is out of order, repeated or over %d characters", m[2], m[1], cccPartMax)
		}
		parts[m[1]] = append(parts[m[1]], m[4])
	}
	// The published outputs, rebuilt from their parts.
	type pubRun struct {
		line string
		code int
		out  string
	}
	pub := map[string]pubRun{}
	ns := cccNamedRE.FindAllStringSubmatch(blk, -1)
	for _, m := range ns {
		id := m[6]
		n, _ := strconv.Atoi(m[5])
		got := strings.Join(parts[id], "")
		if len(parts[id]) != n || cccSum(got) != m[3] || strconv.Itoa(len([]rune(got))) != m[4] {
			return fmt.Errorf("%s rebuilds from %d of %d parts to sha256 %s count %d, stated %s count %s", id, len(parts[id]), n, cccSum(got), len([]rune(got)), m[3], m[4])
		}
		if _, dup := pub[id]; dup {
			return fmt.Errorf("the Crew fixes block names %s twice", id)
		}
		code, _ := strconv.Atoi(m[2])
		pub[id] = pubRun{m[1], code, got}
	}
	// Every command the block names is rerun here in a fresh worktree of
	// the squash commit; the rerun must reproduce its published result.
	reran := 0
	for _, k := range rs.crew().pkgs {
		for _, run := range k.runs {
			p, ok := pub[run.id]
			if !ok {
				return fmt.Errorf("the Crew fixes block publishes no output of %s", run.id)
			}
			if p.line != run.line || p.code != run.code {
				return fmt.Errorf("%s: published `%s` exit %d, rerun `%s` exit %d", run.id, p.line, p.code, run.line, run.code)
			}
			if strings.HasPrefix(run.id, "go test -json ") {
				pe, err1 := cccTestEnds(p.out)
				re, err2 := cccTestEnds(run.out)
				if err := errors.Join(err1, err2); err != nil || !maps.Equal(pe, re) {
					return fmt.Errorf("%s: the published and rerun final actions differ (%d and %d tests, %v)", run.id, len(pe), len(re), err)
				}
			} else if cccSum(run.out) != cccSum(p.out) {
				return fmt.Errorf("%s: the rerun output's sha256 %s is not the published %s", run.id, cccSum(run.out), cccSum(p.out))
			}
			reran++
		}
	}
	if reran != len(pub) {
		return fmt.Errorf("the Crew fixes block publishes %d command outputs, the crew fixes need %d", len(pub), reran)
	}
	// Selections and verdicts follow from the published outputs alone.
	var want []string
	for _, k := range rs.crew().pkgs {
		sel, _ := cccSelect(k.files, pub["go list (untagged) "+k.dir].out, pub["go list (-tags scenario) "+k.dir].out)
		var vs map[string]string
		if t, ok := pub["go test -json "+k.dir]; ok {
			if vs, err = rs.cccVerdicts(k, t.out); err != nil {
				return err
			}
		}
		for _, f := range k.files {
			if s, ok := sel[f]; ok {
				if s != k.sel[f] || vs[f] != k.verdict[f] {
					return fmt.Errorf("%s: published outputs give %q, %q; the rerun %q, %q", f, s, vs[f], k.sel[f], k.verdict[f])
				}
				want = append(want, cccFileLine(f, s, vs[f]))
			}
		}
	}
	if got := cccFileRE.FindAllString(blk, -1); !slices.Equal(got, want) {
		return fmt.Errorf("the block's selections and verdicts read\n%s\nthe published outputs give\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	fmt.Printf("    %d published outputs rebuild to their sha256sum and count, and each rerun reproduces its exit code and output (go test -json: each test's final action)\n", len(pub))
	fmt.Printf("    %d selections and verdicts, as the published outputs give them\n", len(want))
	return nil
}

// ---- P-111 ----

type cccFleet struct {
	r1    cccRun
	prof  map[string]map[string][2]int // rev -> key -> numStmts, count
	errs  []error
	times []string
}

// fleet is the background fleet runs' result, once they have ended.
func (rs *cccRS) fleet() *cccFleet {
	cccStartFleet()
	cccBg.fleet.wait()
	return cccBg.fleetRes
}

func cccProfile(file string) (map[string][2]int, error) {
	body, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	m := map[string][2]int{}
	for _, l := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")[1:] {
		f := strings.Fields(l)
		if len(f) != 3 {
			continue
		}
		n, _ := strconv.Atoi(f[1])
		c, _ := strconv.Atoi(f[2])
		if old, ok := m[f[0]]; ok {
			c = max(c, old[1])
		}
		m[f[0]] = [2]int{n, c}
	}
	return m, nil
}

func (rs *cccRS) fleetRead() error {
	if b, err := rs.r.git("rev-parse", rs.FR+"^"); err != nil || b != rs.B {
		return fmt.Errorf("B %s is not FR^ %s (%v)", rs.B, b, err)
	}
	cccStartFleet()
	fmt.Printf("    B %s, FR %s, Rf %s; profiles and the TestFleetBranch run started\n", rs.B, rs.FR, rs.Rf)
	return nil
}

// cccFleetRuns makes P-111 (2)'s coverage profiles of B and Rf and runs
// TestFleetBranch on Rf, in fresh worktrees of B and Rf. The package's tests
// are serial and spend their time on each test's go build of stub-mcp and on
// its processes, so the three runs one after another took about 540 s of a
// filtered row's 10 minutes. The TestFleetBranch run starts at once, beside
// the crew-fix runs; the two profiles, whose TestStdioServerOutlivesStartup
// gives the stub's handshake 3 s, wait for the crew-fix runs to end and then
// run side by side: beside the crew-fix runs and the product rows, that
// handshake missed its 3 s.
func cccFleetRuns() *cccFleet {
	f := &cccFleet{prof: map[string]map[string][2]int{}}
	rs := &cccRS{quiet: true}
	if err := rs.ready(); err != nil {
		f.errs = append(f.errs, err)
		return f
	}
	wts := map[string]string{}
	for _, rev := range []string{rs.B, rs.Rf} {
		wt, err := cccWorktree(rs.r, rev)
		if err != nil {
			f.errs = append(f.errs, err)
			return f
		}
		wts[rev] = wt
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wg.Go(func() {
		f.r1 = cccGoIn(wts[rs.Rf], nil, "test", "-count=1", "-v", "-run", "^TestFleetBranch", "./internal/connect/mcp/fleet")
		mu.Lock()
		f.times = append(f.times, fmt.Sprintf("TestFleetBranch on %.8s %s", rs.Rf, f.r1.dur.Round(time.Second)))
		mu.Unlock()
	})
	cccBg.crew.wait()
	for _, rev := range []string{rs.B, rs.Rf} {
		wg.Go(func() {
			wt := wts[rev]
			out := filepath.Join(wt, "fleet-"+rev[:7]+".cover")
			run := cccGoIn(wt, nil, "test", "-count=1", "-covermode=set", "-coverpkg=./internal/connect/mcp/fleet", "-coverprofile="+out, "./internal/connect/mcp/fleet")
			mu.Lock()
			defer mu.Unlock()
			f.times = append(f.times, fmt.Sprintf("profile of %.8s %s", rev, run.dur.Round(time.Second)))
			if run.code != 0 {
				f.errs = append(f.errs, fmt.Errorf("profile of %.8s: %s exits %d:\n%s", rev, run.line, run.code, run.out))
				return
			}
			p, err := cccProfile(out)
			if err != nil {
				f.errs = append(f.errs, err)
				return
			}
			f.prof[rev] = p
		})
	}
	wg.Wait()
	slices.Sort(f.times)
	return f
}

func (rs *cccRS) fleetDiffs() error {
	r, add := rs.r, "A\t"+cccFleetT
	if got, err := r.git("diff", "--name-status", rs.FR+"^", rs.FR); err != nil || got != add {
		return fmt.Errorf("(s1) git diff --name-status FR^ FR prints %q (%v)", got, err)
	}
	cs, err := r.lines("rev-list", "--reverse", rs.FR+".."+rs.Rf)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if !strings.Contains(rs.repairs, c) {
			return fmt.Errorf("corrective commit %s is not named in the Main repairs (P-99) block", c)
		}
		if got, err := r.git("diff", "--name-status", c+"^", c); err != nil || got != "M\t"+cccFleetT {
			return fmt.Errorf("(s2) %.8s prints %q (%v)", c, got, err)
		}
	}
	if got, err := r.git("diff", "--name-status", rs.B, rs.Rf, "--", "src/harness/internal/connect/mcp/fleet"); err != nil || got != add {
		return fmt.Errorf("(s3) git diff --name-status B Rf -- fleet prints %q (%v)", got, err)
	}
	return nil
}

func (rs *cccRS) fleetRecords(record string) error {
	r := rs.r
	for _, c := range []string{rs.FR, rs.Rf} {
		if err := r.needAnc(cccSup, c, true); err != nil {
			return err
		}
	}
	res, err := r.gitx("grep", "-l", "^commit: "+cccSup, r.head, "--", cccRuns)
	if err != nil {
		return err
	}
	var recs []string
	for _, l := range strings.Split(strings.TrimSpace(res.out), "\n") {
		if b := path.Base(l); strings.HasPrefix(b, "win-") || strings.HasPrefix(b, "wsl-") {
			recs = append(recs, b)
		}
	}
	if !slices.Equal(recs, []string{record}) {
		return fmt.Errorf("lane records naming f1498b86 on their commit line: %v", recs)
	}
	rc, err := r.git("log", "--diff-filter=A", "--format=%H", r.head, "--", cccRuns+record)
	if err != nil {
		return err
	}
	for _, name := range []string{record, "lanerun-" + record} {
		head, err1 := r.git("rev-parse", r.head+":"+cccRuns+name)
		added, err2 := r.git("rev-parse", rc+":"+cccRuns+name)
		if err := errors.Join(err1, err2); err != nil || head != added || !strings.HasPrefix(rc, "660dff2c") {
			return fmt.Errorf("%s at the head is %s, added by %.8s as %s (%v)", name, head, rc, added, err)
		}
	}
	return nil
}

func (rs *cccRS) fleetLanes() error {
	sup, err := rs.entry(rs.lanes, "- **`"+cccSup+"`, P-99 (3)'s first E, superseded")
	if err != nil {
		return err
	}
	if !strings.Contains(sup, "win-f1498b8-20261217T0552Z.txt") || !strings.Contains(rs.lanes, "It is attempt 1 on `f1498b86` and the record whose exit caused FR") {
		return errors.New("the lanes block does not list f1498b86 as superseded with its record causing FR")
	}
	note, err := rs.r.lines("diff", "--name-only", rs.N+"~1", rs.N)
	if err != nil {
		return err
	}
	body, err := rs.r.git("show", rs.N+":"+note[0])
	if err != nil {
		return err
	}
	if !strings.HasSuffix(body, ", Rf "+rs.RfAtN) {
		return fmt.Errorf("N's lanebase line %q does not end with the block's Rf at N %s", body, rs.RfAtN)
	}
	return rs.r.needAnc(rs.RfAtN, rs.Rf, true)
}

func (rs *cccRS) fleetPasses(command string) error {
	f := rs.fleet()
	if f.r1.line != strings.ReplaceAll(command, "'", "") {
		return fmt.Errorf("ran %q, the scenario names %q (%v)", f.r1.line, command, errors.Join(f.errs...))
	}
	if f.r1.code != 0 || !strings.Contains(f.r1.out, "--- PASS: TestFleetBranch") || strings.Contains(f.r1.out, "--- SKIP") {
		return fmt.Errorf("%s on Rf exits %d:\n%s", command, f.r1.code, f.r1.out)
	}
	fmt.Printf("    %d --- PASS: TestFleetBranch lines, no --- SKIP (side by side: %s)\n", strings.Count(f.r1.out, "--- PASS: TestFleetBranch"), strings.Join(f.times, ", "))
	return nil
}

var cccFigureRE = regexp.MustCompile(`\*\*Figure: (\d+) \(≥ 15\)\.\*\*`)

func (rs *cccRS) fleetFigure() error {
	f := rs.fleet()
	if err := errors.Join(f.errs...); err != nil {
		return err
	}
	b, rf := f.prof[rs.B], f.prof[rs.Rf]
	var got []string
	figure := 0
	for k, v := range rf {
		file, _, _ := strings.Cut(path.Base(k), ":")
		if old, ok := b[k]; ok && old[0] == v[0] && old[1] == 0 && v[1] >= 1 && (file == "fleet.go" || file == "prompts.go") {
			got = append(got, fmt.Sprintf("%s %d 0->1", k, v[0]))
			figure += v[0]
		}
	}
	slices.Sort(got)
	sec, err := rs.entry(rs.repairs, "- **Fleet repair FR (P-111 (1), (2))")
	if err != nil {
		return err
	}
	var want []string
	for _, l := range strings.Split(sec, "\n") {
		if l = strings.TrimSpace(l); strings.HasSuffix(l, " 0->1") && strings.HasPrefix(l, "github.com/") {
			want = append(want, l)
		}
	}
	slices.Sort(want)
	m := cccFigureRE.FindStringSubmatch(sec)
	if m == nil {
		return errors.New("the fleet repair section records no figure")
	}
	stated, _ := strconv.Atoi(m[1])
	if figure < 15 || figure != stated || !slices.Equal(got, want) {
		return fmt.Errorf("profiles give figure %d over %d blocks; the block records %d over %d blocks", figure, len(got), stated, len(want))
	}
	if regexp.MustCompile(`(?m)^\s*\S+\.go:\d+:\s+\w+\s+\d+(\.\d+)?%$`).MatchString(sec) {
		return errors.New("the fleet repair section cites a go tool cover -func line")
	}
	fmt.Printf("    figure %d over %d newly covered blocks, as recorded\n", figure, len(got))
	return nil
}

func cccCrewSteps(ctx *godog.ScenarioContext, rs *cccRS) {
	ctx.Step(`^the first-parent commits from N to the head are read and each package a crew fix changes is checked in a fresh worktree of the squash commit$`, rs.crewRead)
	ctx.Step(`^every forge-architect@local commit from N to the head lies after the records commit 729f1497, is not E and is not named in the "Review fixes \(P-134\)" block$`, rs.crewArchitect)
	ctx.Step(`^every first-parent commit after 729f1497 is a clean Forge merge, a lanes-end fix the "Lanes-end fixes \(P-140\)" block names, or a crew fix of P-134 \(5d\)'s shape, none changing tools/harness-gate or fleet_branches_test\.go$`, rs.crewSuffix)
	ctx.Step(`^each changed Go file's selection is read from the untagged and "-tags scenario" go list of its package$`, rs.crewSelection)
	ctx.Step(`^each package's go vet and go test -json exit 0 with no test's final action "fail", every changed test file passing a test or reading "compiled and vetted only"$`, rs.crewChecks)
	ctx.Step(`^exactly one comment of PR 759 begins with "Crew fixes index \(P-144\)", each of its lines names an existing comment of PR 759 that begins with that heading, each heading once and each block's parts 1 to n in order, and the "Crew fixes \(P-134 \(5\)\)" block those comments publish names each commit after 729f1497 once, oldest first, holds no command output, every output part fits 60,000 characters and rebuilds to its stated sha256 and count, each rerun reproduces its published exit code and output, and its selections and verdicts are the ones the published outputs give$`, rs.crewBlock)

	ctx.Step(`^FR, B and Rf are read from the "Main repairs \(P-99\)" block and FR's diff and the records of f1498b86 are read$`, rs.fleetRead)
	ctx.Step(`^FR adds only fleet_branches_test\.go, each corrective commit changes only that file, and from B to Rf the fleet package gains only it$`, rs.fleetDiffs)
	ctx.Step(`^f1498b86 is an ancestor of FR and Rf, only "([^"]*)" names it on its commit line, and that record and its lanerun log are the blobs 660dff2c added$`, rs.fleetRecords)
	ctx.Step(`^the "Stage 5\.2 lanes \(P-71\)" block lists f1498b86 as superseded with that record causing FR, and N's lanebase Rf is the block's "Rf at N"$`, rs.fleetLanes)
	ctx.Step(`^"([^"]*)" passes on Rf with no skip$`, rs.fleetPasses)
	ctx.Step(`^P-111 \(2\)'s profiles of B and Rf give the figure the block records, at least 15, over exactly the block's newly covered blocks, citing no go tool cover -func line$`, rs.fleetFigure)
}
