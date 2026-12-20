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
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Stage 3.2's crew-fix suffix (P-145): the three review-crew fixes after the
// records commit, proved on the squash commit by P-134 (5e)'s package checks
// and P-145 (3)'s coverage run, and published as evidence comments on the
// implementation PR through one "Crew fixes index (P-145)" comment (P-144).
//
// With CSU_CREW_FIXES_OUT=<dir> the suite also runs every check of the block
// and writes the comment bodies to publish (NN.md, in index order); the steps
// never read those files, only the published comments.

const (
	csuR         = "cae99e9b"
	csuArchitect = "forge-architect@local"
	csuWS        = "ws-harness-dsh-m5-phase-senders-uploads-importer-and-updater-stage-consented-session-upload-and-feedback-upload"
	csuIndexHead = "Crew fixes index (P-145)"
	csuCrewHead  = "**Crew fixes (P-145).**"
	csuCover     = "session/upload ui/feedbackui"
	csuPartMax   = 60000
	csuListT     = "{{.ImportPath}}{{range .GoFiles}} GoFiles:{{.}}{{end}}{{range .CgoFiles}} CgoFiles:{{.}}{{end}}{{range .TestGoFiles}} TestGoFiles:{{.}}{{end}}{{range .XTestGoFiles}} XTestGoFiles:{{.}}{{end}}{{range .IgnoredGoFiles}} IgnoredGoFiles:{{.}}{{end}}{{range .InvalidGoFiles}} InvalidGoFiles:{{.}}{{end}}{{with .Error}} Error:{{.Err}}{{end}}{{range .DepsErrors}} DepsErrors:{{.Err}}{{end}}"
	csuKindMerge = "clean Forge merge of main (P-57)"
	csuKindFix   = "crew fix (P-145 (1))"
	csuCrewRow   = "Windows attempt 1 on `0440c33f` ends Stage 3.2's lanes, and `changed-coverage` proves its packages in WSL (P-143)"
)

// csuSuffixShas is P-145 (1)'s suffix, oldest first.
var csuSuffixShas = []string{"e10331c0", "a4bad422", "8a5b7394"}

type csuCmd struct {
	pkg, kind string // kind: list, list -tags scenario, test, cover
	line      string
	code      int
	out       string // canonical text
}

func (c csuCmd) id(goos string) string {
	if k, ok := strings.CutPrefix(c.kind, "list -tags "); ok {
		return c.pkg + " list " + goos + " -tags " + k
	}
	return c.pkg + " " + c.kind + " " + goos
}

type csuPair struct {
	finding, reply int64
	target         string
}

type csuCrew struct {
	squash, records, host string
	chain                 []string          // first-parent records..head, oldest first
	kind                  map[string]string // commit -> csuKindMerge, csuKindFix or why neither
	ns                    map[string][]string
	pkgs                  []string            // session/upload, ...
	files                 map[string][]string // pkg -> changed .go files under src/harness
	pair                  map[string]csuPair
	cmds                  []csuCmd
}

// csuCanon is P-134 (5f)'s canonical text.
func csuCanon(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

func csuSum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func csuGo(wt string, args ...string) csuCmd {
	c := csuCmd{line: "GOWORK=off go -C src/harness " + strings.Join(args, " ")}
	cmd := exec.Command("go", append([]string{"-C", "src/harness"}, args...)...)
	cmd.Dir, cmd.Env = wt, append(os.Environ(), "GOWORK=off")
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		c.code = ee.ExitCode()
	case err != nil:
		c.code, c.out = -1, err.Error()+"\n"
		return c
	}
	c.out = csuCanon(b.String())
	c.line = strings.Replace(c.line, csuListT, "'<T>'", 1)
	return c
}

// csuFloor is F(p) for import path ip on goos: its CoverageDebt pin in
// coverage.go, or 85.
func csuFloor(cov, ip, goos string) int {
	if i := strings.Index(cov, "var CoverageDebt = map[string]int{"); i >= 0 {
		body := cov[i:]
		if j := strings.Index(body, "\n}"); j >= 0 {
			body = body[:j]
		}
		pins := map[string]int{}
		for _, m := range regexp.MustCompile(`(?m)^\s*"([^"]+)":\s*(\d+),`).FindAllStringSubmatch(body, -1) {
			pins[m[1]], _ = strconv.Atoi(m[2])
		}
		if f, ok := pins[ip+"@"+goos]; ok {
			return f
		}
		if f, ok := pins[ip]; ok {
			return f
		}
	}
	return 85
}

// crewShape is P-134 (5d)'s suffix shape with P-145 (1)'s workstream.
func csuCrewShape(r *csuRepo, c string) ([]string, error) {
	out, err := r.git("log", "-1", "--format=%ae%n%P%n%s", c)
	if err != nil {
		return nil, err
	}
	f := strings.SplitN(out, "\n", 3)
	ns, err := r.lines("diff", "--name-status", c+"^", c)
	if err != nil || len(f) != 3 {
		return nil, errors.Join(err, fmt.Errorf("%.8s: no author, parents and subject", c))
	}
	want := "fix(" + csuWS + "): address review comment"
	if f[0] != csuArchitect || len(strings.Fields(f[1])) != 1 || f[2] != want {
		return nil, fmt.Errorf("%.8s: author %s, parents %q, subject %q", c, f[0], f[1], f[2])
	}
	for _, l := range ns {
		x := strings.Split(l, "\t")
		p := x[len(x)-1]
		if len(x) != 2 || (x[0] != "M" && x[0] != "A") || !(strings.HasPrefix(p, "src/harness/") || strings.HasPrefix(p, "docs/")) ||
			strings.HasPrefix(p, csuRuns+"/") || strings.Contains(p, "tools/harness-gate") || strings.HasSuffix(p, "/fleet_branches_test.go") {
			return nil, fmt.Errorf("%.8s: %q is outside P-134 (5d)'s shape", c, l)
		}
	}
	if len(ns) == 0 {
		return nil, fmt.Errorf("%.8s changes nothing", c)
	}
	return ns, nil
}

type csuComment struct {
	ID        int64     `json:"id"`
	IssueURL  string    `json:"issue_url"`
	CreatedAt time.Time `json:"created_at"`
	Body      string    `json:"body"`
}

func csuComments(pr int) ([]csuComment, error) {
	api := fmt.Sprintf("repos/%s/issues/%d/comments", csuRepoID, pr)
	cmd := exec.Command("gh", "api", "--paginate", api)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh api --paginate %s: %v: %s", api, err, strings.TrimSpace(stderr.String()))
	}
	var all []csuComment
	for d := json.NewDecoder(bytes.NewReader(out)); d.More(); {
		var page []csuComment
		if err := d.Decode(&page); err != nil {
			return nil, fmt.Errorf("gh api --paginate %s: %v", api, err)
		}
		all = append(all, page...)
	}
	for i := range all {
		all[i].Body = strings.ReplaceAll(all[i].Body, "\r\n", "\n")
	}
	return all, nil
}

// csuPairs is P-135 (3c): each commit belongs to the first "> Re: " reply
// created at or after its committer time; the reply names its finding.
func csuPairs(r *csuRepo, cs []csuComment, fixes []string) (map[string]csuPair, error) {
	var replies []csuComment
	for _, c := range cs {
		if strings.HasPrefix(c.Body, "> Re: ") {
			replies = append(replies, c)
		}
	}
	sort.SliceStable(replies, func(i, j int) bool { return replies[i].CreatedAt.Before(replies[j].CreatedAt) })
	out := map[string]csuPair{}
	for _, x := range fixes {
		ct, err := r.git("log", "-1", "--format=%cI", x)
		if err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339, ct)
		if err != nil {
			return nil, err
		}
		for _, rp := range replies {
			if rp.CreatedAt.Before(at) {
				continue
			}
			first, _, _ := strings.Cut(strings.TrimPrefix(rp.Body, "> Re: "), "\n")
			target, _, _ := strings.Cut(first, " — ")
			p := csuPair{reply: rp.ID, target: target}
			for _, f := range cs {
				if strings.HasPrefix(f.Body, "`"+target+"` — ") {
					p.finding = f.ID
				}
			}
			out[x] = p
			break
		}
	}
	return out, nil
}

var csuCrewBg struct {
	once sync.Once
	done chan struct{}
	c    *csuCrew
	err  error
}

func csuStartCrew(t *testing.T) {
	csuCrewBg.once.Do(func() {
		csuCrewBg.done = make(chan struct{})
		out := os.Getenv("CSU_CREW_FIXES_OUT")
		done := csuCrewBg.done
		go func() {
			defer close(done)
			csuCrewBg.c, csuCrewBg.err = csuCrewRun(t, out)
		}()
		t.Cleanup(func() { <-done })
	})
}

// csuCrewRun lists records..head and runs the checks in a fresh worktree of
// the squash commit: both go list selections of each changed package and the
// coverage command; with out set, also each package's go test -json, and it
// writes the comment bodies to out.
func csuCrewRun(t *testing.T, out string) (*csuCrew, error) {
	csuOnce.Do(func() { csuRepoV, csuRepoErr = csuOpen() })
	if csuRepoErr != nil {
		return nil, csuRepoErr
	}
	r := csuRepoV
	c := &csuCrew{kind: map[string]string{}, ns: map[string][]string{}, files: map[string][]string{}}
	var err error
	if c.records, err = r.full(csuR); err != nil {
		return nil, err
	}
	if c.squash, err = r.git("log", "origin/main", "-1", "--format=%H", "--fixed-strings", "--grep", fmt.Sprintf("[impl] Consented Session Upload and Feedback Upload (#%d)", r.pr)); err != nil || c.squash == "" {
		return nil, errors.Join(err, errors.New("origin/main holds no squash commit of the stage's PR"))
	}
	if c.chain, err = r.lines("rev-list", "--reverse", "--first-parent", c.records+".."+r.head); err != nil {
		return nil, err
	}
	prev := c.records
	var fixes []string
	for _, x := range c.chain {
		merr := r.cleanMerge(x, prev)
		ns, ferr := csuCrewShape(r, x)
		switch {
		case merr == nil:
			c.kind[x] = csuKindMerge
		case ferr == nil && slices.Contains(csuSuffixShas, x[:8]):
			c.kind[x], c.ns[x] = csuKindFix, ns
			fixes = append(fixes, x)
			for _, l := range ns {
				p := strings.TrimPrefix(strings.Split(l, "\t")[1], "src/harness/")
				if pkg, ok := strings.CutPrefix(path.Dir(p), "internal/"); ok && strings.HasSuffix(p, ".go") && !slices.Contains(c.files[pkg], p) {
					c.files[pkg] = append(c.files[pkg], p)
				}
			}
		default:
			c.kind[x] = fmt.Sprintf("neither: %v; %v", merr, ferr)
		}
		prev = x
	}
	for p := range c.files {
		c.pkgs = append(c.pkgs, p)
	}
	sort.Strings(c.pkgs)
	cs, err := csuComments(r.pr)
	if err != nil {
		return nil, err
	}
	if c.pair, err = csuPairs(r, cs, fixes); err != nil {
		return nil, err
	}
	wt, err := r.worktree(t, c.squash)
	if err != nil {
		return nil, err
	}
	// The go commands wait for the head's five-package run (csuPkgs).
	if csuPkgs.done != nil {
		<-csuPkgs.done
	}
	env := csuGo(wt, "env", "GOOS", "GOARCH")
	if env.code != 0 {
		return nil, fmt.Errorf("go env GOOS GOARCH: %s", env.out)
	}
	c.host = strings.Join(strings.Fields(env.out), " ")
	c.cmds = csuCrewCmds(wt, c.pkgs, out)
	if out != "" {
		if err := csuWriteDoc(r, c, out); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// csuCrewCmds runs, in wt, both go list selections of each package (and, with
// out set, its go test -json) in parallel beside the coverage command, and
// returns them by package, the coverage command last. It joins every
// goroutine it starts before it returns.
func csuCrewCmds(wt string, pkgs []string, out string) []csuCmd {
	var wg sync.WaitGroup
	byPkg := make([][]csuCmd, len(pkgs))
	for i, p := range pkgs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l0, l1 := csuGo(wt, "list", "-e", "-f", csuListT, "./internal/"+p), csuGo(wt, "list", "-e", "-tags", "scenario", "-f", csuListT, "./internal/"+p)
			l0.pkg, l0.kind, l1.pkg, l1.kind = p, "list", p, "list -tags scenario"
			byPkg[i] = append(byPkg[i], l0, l1)
			if out != "" {
				tj := csuGo(wt, "test", "-count=1", "-json", "./internal/"+p)
				tj.pkg, tj.kind = p, "test"
				byPkg[i] = append(byPkg[i], tj)
			}
		}()
	}
	cov := csuGo(wt, "test", "-tags=", "-count=1", "-cover", "./internal/session/upload", "./internal/ui/feedbackui")
	cov.pkg, cov.kind = csuCover, "cover"
	wg.Wait()
	var cmds []csuCmd
	for _, b := range byPkg {
		cmds = append(cmds, b...)
	}
	return append(cmds, cov)
}

func (c *csuCrew) cmd(pkg, kind string) (csuCmd, bool) {
	for _, x := range c.cmds {
		if x.pkg == pkg && x.kind == kind {
			return x, true
		}
	}
	return csuCmd{}, false
}

// csuSelect is P-134 (5e) (e0): each changed file's selection from the
// package's untagged and -tags scenario go list lines.
func csuSelect(files []string, untagged, scenario, goos, goarch string) (map[string]string, error) {
	lists := func(out string) (map[string][]string, error) {
		m := map[string][]string{}
		f := strings.Fields(out)
		if len(f) == 0 {
			return nil, errors.New("go list printed nothing")
		}
		for _, x := range f[1:] {
			k, v, _ := strings.Cut(x, ":")
			if k == "Error" || k == "DepsErrors" || k == "InvalidGoFiles" {
				return nil, fmt.Errorf("go list prints %s", x)
			}
			m[v] = append(m[v], k)
		}
		return m, nil
	}
	un, err := lists(untagged)
	sc, err2 := lists(scenario)
	if err = errors.Join(err, err2); err != nil {
		return nil, err
	}
	built := func(ks []string) bool {
		return slices.ContainsFunc(ks, func(k string) bool { return k != "IgnoredGoFiles" })
	}
	sel := map[string]string{}
	for _, f := range files {
		b := path.Base(f)
		switch {
		case built(un[b]):
			sel[f] = "built on " + goos + "/" + goarch
		case built(sc[b]):
			sel[f] = "built on " + goos + "/" + goarch + " with -tags scenario"
		default:
			return nil, fmt.Errorf("%s is in %v untagged and %v with -tags scenario: P-134 (5e) (e2x)/(e3) is a plan gap for this suffix", f, un[b], sc[b])
		}
	}
	return sel, nil
}

// csuReadings is P-134 (5e) (e4) for one package's (e1) run: each changed
// file's claim, and one line per test, every test the -json stream names and
// every func Test of the package's test files Go lists at the squash commit,
// with its final Action. A fail is an error.
func csuReadings(r *csuRepo, squash, pkg string, files []string, untagged, stream string) (map[string]string, []string, error) {
	ends, last := map[string]string{}, map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(stream))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var ev struct{ Action, Test, Output string }
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, nil, fmt.Errorf("go test -json line %q: %v", sc.Text(), err)
		}
		if ev.Test == "" {
			continue
		}
		if _, ok := ends[ev.Test]; !ok {
			ends[ev.Test] = ""
		}
		switch ev.Action {
		case "output":
			if l := strings.TrimSpace(ev.Output); l != "" && !strings.HasPrefix(l, "--- ") && !strings.HasPrefix(l, "=== ") {
				last[ev.Test] = l
			}
		case "pass", "fail", "skip":
			ends[ev.Test] = ev.Action
		}
	}
	defs := map[string][]string{}
	for _, x := range strings.Fields(untagged) {
		k, f, _ := strings.Cut(x, ":")
		if !strings.HasSuffix(f, "_test.go") || (k != "TestGoFiles" && k != "XTestGoFiles" && k != "IgnoredGoFiles") {
			continue
		}
		src, err := r.file(squash, "src/harness/internal/"+pkg+"/"+f)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`).FindAllStringSubmatch(src, -1) {
			if m[1] != "TestMain" {
				defs[f] = append(defs[f], m[1])
				if _, ok := ends[m[1]]; !ok {
					ends[m[1]] = ""
				}
			}
		}
	}
	reading := func(t string) (string, error) {
		switch ends[t] {
		case "pass":
			return "passed", nil
		case "skip":
			return "not run (skip: " + last[t] + ")", nil
		case "fail":
			return "", fmt.Errorf("test %s's final action is fail: a plan gap under P-145 (2)", t)
		}
		return "not run (not built)", nil
	}
	names := slices.Sorted(maps.Keys(ends))
	var tests []string
	for _, t := range names {
		v, err := reading(t)
		if err != nil {
			return nil, nil, err
		}
		tests = append(tests, csuTestLine(pkg, t, v))
	}
	vs := map[string]string{}
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			vs[f] = "compiled and vetted; proved by its package's (e1) run"
			continue
		}
		fs := defs[path.Base(f)]
		passed := 0
		for _, t := range fs {
			if ends[t] == "pass" {
				passed++
			}
		}
		if passed == 0 {
			vs[f] = "compiled and vetted only"
		} else {
			vs[f] = fmt.Sprintf("compiled and vetted; %d of its %d tests passed", passed, len(fs))
		}
	}
	return vs, tests, nil
}

func csuTestLine(pkg, t, reading string) string {
	return "- `internal/" + pkg + "` `" + t + "`: " + reading
}

var csuCoverRE = regexp.MustCompile(`(?m)^ok\s+(\S+)\s+\S+\s+coverage: (\d+(?:\.\d+)?)% of statements`)

// csuFigures is each package's figure in a cover output, by import path.
func csuFigures(out string) map[string]string {
	m := map[string]string{}
	for _, x := range csuCoverRE.FindAllStringSubmatch(out, -1) {
		m[x[1]] = x[2]
	}
	return m
}

// csuParts splits a canonical text at line ends so each part's comment fits.
func csuParts(s string) []string {
	if s == "" {
		return []string{""}
	}
	var parts []string
	var cur strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if l == "" {
			continue
		}
		if cur.Len() > 0 && len([]rune(cur.String()))+len([]rune(l))+1500 > csuPartMax {
			parts = append(parts, cur.String())
			cur.Reset()
		}
		cur.WriteString(l)
	}
	return append(parts, cur.String())
}

// csuFence is one backtick longer than the longest backtick run, at least 3.
func csuFence(s string) string {
	n := 2
	for _, m := range regexp.MustCompile("`+").FindAllString(s, -1) {
		n = max(n, len(m))
	}
	return strings.Repeat("`", n+1)
}

func csuFileLine(f, sel, verdict string) string {
	return "- `" + f + "`: selection `" + sel + "`; verdict `" + verdict + "`"
}

func csuCoverLine(p, fig string, floor int) string {
	return fmt.Sprintf("- `internal/%s`: %s%% at or over F(p) %d: pass (3i)", p, fig, floor)
}

func csuCmdLine(x csuCmd, goos string, parts int) string {
	return fmt.Sprintf("- `%s` exit %d: sha256sum `%s`, count %d, parts 1 to %d of *Crew fix output (P-145): %s*", x.line, x.code, csuSum(x.out), len([]rune(x.out)), parts, x.id(goos))
}

// csuWriteDoc writes the Crew fixes (P-145) block and its output parts, one
// comment body per file, after checking every command it names passed.
func csuWriteDoc(r *csuRepo, c *csuCrew, dir string) error {
	goos, goarch, _ := strings.Cut(c.host, " ")
	var b strings.Builder
	var outs []string
	b.WriteString(csuCrewHead + "\n\n")
	fmt.Fprintf(&b, "Squash `%s`, head `%s`, records commit `%s`. Host (`go env GOOS GOARCH`): `%s`.\n\n", c.squash, r.head, c.records, c.host)
	b.WriteString("Commits of `git rev-list --first-parent " + c.records + ".." + r.head + "`, oldest first:\n")
	for i, x := range c.chain {
		fmt.Fprintf(&b, "%d. `%s`: %s", i+1, x, c.kind[x])
		switch c.kind[x] {
		case csuKindMerge:
			_, ps, _ := r.commit(x)
			t1, _ := r.git("rev-parse", ps[0]+"^{tree}")
			t2, _ := r.git("rev-parse", ps[1]+"^{tree}")
			tt, _ := r.git("rev-parse", x+"^{tree}")
			fmt.Fprintf(&b, "; parents `%s` (tree `%s`), `%s` (tree `%s`); tree `%s`; `git merge-tree --write-tree` of its parents exits 0 with that tree\n", ps[0], t1, ps[1], t2, tt)
		case csuKindFix:
			subj, _ := r.git("log", "-1", "--format=%s", x)
			fmt.Fprintf(&b, "; author `%s`; subject `%s`\n", csuArchitect, subj)
			for _, l := range c.ns[x] {
				fmt.Fprintf(&b, "   - name-status `%s`\n", strings.ReplaceAll(l, "\t", " "))
			}
			p := c.pair[x]
			if p.finding == 0 {
				return fmt.Errorf("%.8s is unpaired", x)
			}
			fmt.Fprintf(&b, "   - finding (P-135 (3c)): comment `%d` (`%s`), reply `%d`\n", p.finding, p.target, p.reply)
		default:
			return fmt.Errorf("%.8s is %s", x, c.kind[x])
		}
	}
	b.WriteString("\nPackage checks (P-134 (5e)) in a fresh worktree of `" + c.squash + "`, `<T>` being `" + csuListT + "`:\n")
	add := func(x csuCmd) {
		parts := csuParts(x.out)
		fmt.Fprintln(&b, csuCmdLine(x, goos, len(parts)))
		fence := csuFence(x.out)
		for i, p := range parts {
			var o strings.Builder
			fmt.Fprintf(&o, "**Crew fix output (P-145): %s, part %d of %d.**\n", x.id(goos), i+1, len(parts))
			if i == 0 {
				fmt.Fprintf(&o, "squash `%s`; host `%s`; command `%s`; exit %d; sha256sum `%s`; count %d\n", c.squash, c.host, x.line, x.code, csuSum(x.out), len([]rune(x.out)))
			}
			o.WriteString(fence + "\n" + p + fence + "\n")
			outs = append(outs, o.String())
		}
	}
	var sels, tests []string
	for _, p := range c.pkgs {
		l0, _ := c.cmd(p, "list")
		l1, _ := c.cmd(p, "list -tags scenario")
		tj, _ := c.cmd(p, "test")
		for _, x := range []csuCmd{l0, l1, tj} {
			if x.code != 0 {
				return fmt.Errorf("%s exits %d:\n%s", x.line, x.code, x.out)
			}
			add(x)
		}
		sel, err := csuSelect(c.files[p], l0.out, l1.out, goos, goarch)
		if err != nil {
			return err
		}
		vs, ts, err := csuReadings(r, c.squash, p, c.files[p], l0.out, tj.out)
		if err != nil {
			return err
		}
		for _, f := range c.files[p] {
			sels = append(sels, csuFileLine(f, sel[f], vs[f]))
		}
		tests = append(tests, ts...)
	}
	b.WriteString("\nSelections and verdicts, read from the outputs above:\n" + strings.Join(sels, "\n") + "\n")
	b.WriteString("\nTests (P-134 (5e) (e4)), each test each package's `go test -json` names or its listed test files define, with its final `Action`:\n" + strings.Join(tests, "\n") + "\n")
	cov, _ := c.cmd(csuCover, "cover")
	if cov.code != 0 {
		return fmt.Errorf("%s exits %d:\n%s", cov.line, cov.code, cov.out)
	}
	b.WriteString("\nCoverage (P-145 (3)), in the same worktree:\n")
	add(cov)
	figs := csuFigures(cov.out)
	covGo, err := r.file(c.squash, csuCov)
	if err != nil {
		return err
	}
	for _, p := range strings.Fields(csuCover) {
		ip := "github.com/smartpcr/agent-plugin/src/harness/internal/" + p
		fl := csuFloor(covGo, ip, goos)
		f, _ := strconv.ParseFloat(figs[ip], 64)
		if figs[ip] == "" || f < float64(fl) {
			return fmt.Errorf("%s: figure %q under F(p) %d: P-145 (3ii) applies", p, figs[ip], fl)
		}
		fmt.Fprintln(&b, csuCoverLine(p, figs[ip], fl))
	}
	if n := len([]rune(b.String())); n > csuPartMax {
		return fmt.Errorf("the Crew fixes block holds %d characters", n)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for i, body := range append([]string{b.String()}, outs...) {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.md", i)), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// ---- Reading the published evidence (P-144 (3) with #762) ---------------------

type csuPub struct {
	line string
	code int
	sum  string
	n    int
	text string
}

type csuPublished struct {
	index        int64
	block        string
	goos, goarch string
	outs         map[string]csuPub // output id -> rebuilt output
}

var (
	csuPubOnce sync.Once
	csuPubV    *csuPublished
	csuPubErr  error
)

var (
	csuIndexRE = regexp.MustCompile(`^Evidence comment (\d+): (\*\*Crew fix.*\*\*)$`)
	csuPartRE  = regexp.MustCompile(`^\*\*Crew fix output \(P-145\): (.+), part (\d+) of (\d+)\.\*\*$`)
	csuHdrRE   = regexp.MustCompile("^squash `([0-9a-f]{40})`; host `([^`]+)`; command `(.+)`; exit (-?\\d+); sha256sum `([0-9a-f]{64})`; count (\\d+)$")
	csuNamedRE = regexp.MustCompile("(?m)^- `(GOWORK=off go -C src/harness [^\\n]*)` exit (-?\\d+): sha256sum `([0-9a-f]{64})`, count (\\d+), parts 1 to (\\d+) of \\*Crew fix output \\(P-145\\): ([^*]+)\\*$")
	csuHostRE  = regexp.MustCompile("Host \\(`go env GOOS GOARCH`\\): `(\\S+) (\\S+)`")
)

func csuReadPublished(pr int, squash string) (*csuPublished, error) {
	cs, err := csuComments(pr)
	if err != nil {
		return nil, err
	}
	byID := map[int64]csuComment{}
	var idx []csuComment
	for _, c := range cs {
		byID[c.ID] = c
		if first, _, _ := strings.Cut(c.Body, "\n"); first == csuIndexHead {
			idx = append(idx, c)
		}
	}
	if len(idx) != 1 {
		return nil, fmt.Errorf("%d of #%d's %d comments begin with the line %q; P-145 (4) needs exactly one", len(idx), pr, len(cs), csuIndexHead)
	}
	pub := &csuPublished{index: idx[0].ID, outs: map[string]csuPub{}}
	var heads, bodies []string
	for _, l := range strings.Split(strings.TrimRight(idx[0].Body, "\n"), "\n")[1:] {
		m := csuIndexRE.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("index comment %d: %q is not an \"Evidence comment <id>: <block heading>\" line", idx[0].ID, l)
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		c, ok := byID[id]
		switch {
		case !ok:
			return nil, fmt.Errorf("index comment %d names comment %d, which #%d does not have", idx[0].ID, id, pr)
		case !strings.HasSuffix(c.IssueURL, "/issues/"+strconv.Itoa(pr)):
			return nil, fmt.Errorf("comment %d's issue_url %s is not #%d's", id, c.IssueURL, pr)
		case !strings.HasPrefix(c.Body, m[2]+"\n"):
			return nil, fmt.Errorf("comment %d does not begin with its index heading %s", id, m[2])
		case slices.Contains(heads, m[2]):
			return nil, fmt.Errorf("index comment %d names %s twice", idx[0].ID, m[2])
		case len([]rune(c.Body)) > csuPartMax:
			return nil, fmt.Errorf("comment %d holds %d characters", id, len([]rune(c.Body)))
		}
		heads, bodies = append(heads, m[2]), append(bodies, strings.TrimRight(c.Body, "\n"))
	}
	if len(heads) == 0 || heads[0] != csuCrewHead {
		return nil, fmt.Errorf("index comment %d does not name the %s comment first", idx[0].ID, csuCrewHead)
	}
	pub.block = bodies[0] + "\n"
	if strings.Contains(pub.block, "```") {
		return nil, errors.New("the Crew fixes (P-145) block holds command output")
	}
	m := csuHostRE.FindStringSubmatch(pub.block)
	if m == nil {
		return nil, errors.New("the Crew fixes (P-145) block records no go env GOOS GOARCH")
	}
	pub.goos, pub.goarch = m[1], m[2]
	// Each named output: parts 1 to n, in order, rebuilt and checked.
	var want []string
	named := csuNamedRE.FindAllStringSubmatch(pub.block, -1)
	for _, n := range named {
		k, _ := strconv.Atoi(n[5])
		for i := 1; i <= k; i++ {
			want = append(want, fmt.Sprintf("**Crew fix output (P-145): %s, part %d of %d.**", n[6], i, k))
		}
	}
	if !slices.Equal(heads[1:], want) {
		return nil, fmt.Errorf("index comment %d names the output parts\n%s\nthe block names\n%s", idx[0].ID, strings.Join(heads[1:], "\n"), strings.Join(want, "\n"))
	}
	at := 1
	for _, n := range named {
		k, _ := strconv.Atoi(n[5])
		var lines []string
		for i := 0; i < k; i++ {
			ls := strings.Split(bodies[at+i], "\n")[1:]
			if i == 0 {
				h := csuHdrRE.FindStringSubmatch(cmpOr(strings.Join(ls[:min(1, len(ls))], ""), "-"))
				if h == nil || h[1] != squash || h[2] != m[1]+" "+m[2] || h[3] != n[1] || h[4] != n[2] || h[5] != n[3] || h[6] != n[4] {
					return nil, fmt.Errorf("part 1 of %s does not carry the squash, host, command, exit, sha256sum and count the block names", n[6])
				}
				ls = ls[1:]
			}
			if len(ls) < 2 || ls[0] != ls[len(ls)-1] || strings.Trim(ls[0], "`") != "" || len(ls[0]) < 3 {
				return nil, fmt.Errorf("part %d of %s is not one fenced block", i+1, n[6])
			}
			lines = append(lines, ls[1:len(ls)-1]...)
		}
		at += k
		text := ""
		if len(lines) > 0 {
			text = strings.Join(lines, "\n") + "\n"
		}
		code, _ := strconv.Atoi(n[2])
		cnt, _ := strconv.Atoi(n[4])
		if csuSum(text) != n[3] || len([]rune(text)) != cnt {
			return nil, fmt.Errorf("%s rebuilds to sha256sum %s count %d, the block states %s count %d", n[6], csuSum(text), len([]rune(text)), n[3], cnt)
		}
		if _, dup := pub.outs[n[6]]; dup {
			return nil, fmt.Errorf("the block names %s twice", n[6])
		}
		pub.outs[n[6]] = csuPub{line: n[1], code: code, sum: n[3], n: cnt, text: text}
	}
	return pub, nil
}

// crewRead waits for the squash-commit runs and reads the published block.
func (s *csuState) crewRead() (*csuCrew, *csuPublished, error) {
	csuStartCrew(csuOuterT)
	<-csuCrewBg.done
	if csuCrewBg.err != nil {
		return nil, nil, csuCrewBg.err
	}
	c := csuCrewBg.c
	csuPubOnce.Do(func() { csuPubV, csuPubErr = csuReadPublished(csuRepoV.pr, c.squash) })
	if csuPubErr != nil {
		return c, nil, csuPubErr
	}
	return c, csuPubV, nil
}

func (s *csuState) crewIndexed() error {
	c, p, err := s.crewRead()
	if err != nil {
		return err
	}
	fmt.Printf("    #%d's index comment %d names the Crew fixes (P-145) block and %d output parts; squash %.8s, host %s\n", s.r.pr, p.index, len(p.outs), c.squash, p.goos)
	return nil
}

// crewListed: the block lists records..head once each, oldest first, with
// its case as git gives it, and each suffix commit with its name-status and
// its P-135 (3c) finding.
func (s *csuState) crewListed() error {
	c, p, err := s.crewRead()
	if err != nil {
		return err
	}
	var fixes []string
	for _, x := range c.chain {
		if c.kind[x] != csuKindMerge && c.kind[x] != csuKindFix {
			return fmt.Errorf("%.8s after %s is %s", x, csuR, c.kind[x])
		}
		if c.kind[x] == csuKindFix {
			fixes = append(fixes, x[:8])
		}
	}
	if !slices.Equal(fixes, csuSuffixShas) {
		return fmt.Errorf("the crew fixes after %s are %v, P-145 (1)'s suffix is %v", csuR, fixes, csuSuffixShas)
	}
	re := regexp.MustCompile("(?m)^(\\d+)\\. `([0-9a-f]{40})`: ([^;\\n]+)")
	got := re.FindAllStringSubmatch(p.block, -1)
	if len(got) != len(c.chain) {
		return fmt.Errorf("the block lists %d commits, git's first-parent %s..%.8s has %d", len(got), csuR, s.r.head, len(c.chain))
	}
	for i, g := range got {
		x := c.chain[i]
		if g[1] != strconv.Itoa(i+1) || g[2] != x || g[3] != c.kind[x] {
			return fmt.Errorf("the block's entry %s reads %s %q, git gives %s %q", g[1], g[2], g[3], x, c.kind[x])
		}
		if c.kind[x] != csuKindFix {
			continue
		}
		entry := p.block[strings.Index(p.block, g[0]):]
		if j := regexp.MustCompile(`\n\d+\. |\n\n`).FindStringIndex(entry); j != nil {
			entry = entry[:j[0]+1]
		}
		for _, l := range c.ns[x] {
			if !strings.Contains(entry, "   - name-status `"+strings.ReplaceAll(l, "\t", " ")+"`\n") {
				return fmt.Errorf("the block's entry of %.8s lacks its name-status line %q", x, l)
			}
		}
		pr := c.pair[x]
		want := fmt.Sprintf("   - finding (P-135 (3c)): comment `%d` (`%s`), reply `%d`", pr.finding, pr.target, pr.reply)
		if pr.finding == 0 || !strings.Contains(entry, want+"\n") {
			return fmt.Errorf("%.8s pairs with finding %d by reply %d; the block's entry reads\n%s", x, pr.finding, pr.reply, entry)
		}
		fmt.Printf("    %.8s: %s, answering finding %d (%s)\n", x, csuKindFix, pr.finding, pr.target)
	}
	return nil
}

// crewChecks: every (5e) command the block names exited 0, the selections and
// verdicts follow from the rebuilt outputs, and this run's go list reproduces
// them in a fresh worktree of the squash commit.
func (s *csuState) crewChecks() error {
	c, p, err := s.crewRead()
	if err != nil {
		return err
	}
	var want, wantTests []string
	ids := map[string]bool{}
	for _, pkg := range c.pkgs {
		get := func(kind string) (csuPub, error) {
			id := (csuCmd{pkg: pkg, kind: kind}).id(p.goos)
			ids[id] = true
			x, ok := p.outs[id]
			if !ok || x.code != 0 {
				return x, fmt.Errorf("the block names no passing output %q (exit %d)", id, x.code)
			}
			return x, nil
		}
		l0, err := get("list")
		l1, err2 := get("list -tags scenario")
		tj, err3 := get("test")
		if err = errors.Join(err, err2, err3); err != nil {
			return err
		}
		sel, err := csuSelect(c.files[pkg], l0.text, l1.text, p.goos, p.goarch)
		if err != nil {
			return err
		}
		vs, ts, err := csuReadings(s.r, c.squash, pkg, c.files[pkg], l0.text, tj.text)
		if err != nil {
			return fmt.Errorf("%s: %w", pkg, err)
		}
		wantTests = append(wantTests, ts...)
		for _, f := range c.files[pkg] {
			want = append(want, csuFileLine(f, sel[f], vs[f]))
			fmt.Printf("    %s: %s; %s\n", f, sel[f], vs[f])
		}
		for kind, pubd := range map[string]csuPub{"list": l0, "list -tags scenario": l1} {
			re, _ := c.cmd(pkg, kind)
			if re.code != 0 || re.line != pubd.line || (runtimeGOOS(c) == p.goos && csuSum(re.out) != pubd.sum) {
				return fmt.Errorf("%s: this run's `%s` exits %d with sha256sum %s; published `%s` %s", pkg, re.line, re.code, csuSum(re.out), pubd.line, pubd.sum)
			}
		}
	}
	got := regexp.MustCompile("(?m)^- `[^`\\n]+\\.go`: selection `[^`\\n]+`; verdict `[^`\\n]+`$").FindAllString(p.block, -1)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the block's selections and verdicts read\n%s\nthe published outputs give\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	gotTests := regexp.MustCompile("(?m)^- `internal/[^`\\n]+` `Test[^`\\n]*`: [^\\n]+$").FindAllString(p.block, -1)
	if len(wantTests) == 0 || !slices.Equal(gotTests, wantTests) {
		return fmt.Errorf("the block's (e4) test readings read\n%s\nthe published go test -json outputs give\n%s", strings.Join(gotTests, "\n"), strings.Join(wantTests, "\n"))
	}
	fmt.Printf("    %d (e4) test readings follow from the rebuilt go test -json outputs\n", len(wantTests))
	ids[(csuCmd{pkg: csuCover, kind: "cover"}).id(p.goos)] = true
	for id := range p.outs {
		if !ids[id] {
			return fmt.Errorf("the block names an output %q that no check of P-145 (2) or (3) makes", id)
		}
	}
	fmt.Printf("    %d published outputs rebuild to their sha256sum and count; this run's go list on %.8s reproduces each selection\n", len(p.outs), c.squash)
	return nil
}

func runtimeGOOS(c *csuCrew) string { g, _, _ := strings.Cut(c.host, " "); return g }

// crewCoverage is P-145 (3)'s pass: the published cover run exits 0 with each
// package at or over F(p) at the squash commit, and this run's rerun does too.
func (s *csuState) crewCoverage() error {
	c, p, err := s.crewRead()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(c.chain, func(x string) bool { return c.kind[x] == csuKindFix }) {
		return nil
	}
	covGo, err := s.r.file(c.squash, csuCov)
	if err != nil {
		return err
	}
	id := (csuCmd{pkg: csuCover, kind: "cover"}).id(p.goos)
	pubd, ok := p.outs[id]
	want := "GOWORK=off go -C src/harness test -tags= -count=1 -cover ./internal/session/upload ./internal/ui/feedbackui"
	if !ok || pubd.code != 0 || pubd.line != want {
		return fmt.Errorf("the block names no passing %q output of `%s`", id, want)
	}
	re, _ := c.cmd(csuCover, "cover")
	pf, rf := csuFigures(pubd.text), csuFigures(re.out)
	for _, pkg := range strings.Fields(csuCover) {
		ip := "github.com/smartpcr/agent-plugin/src/harness/internal/" + pkg
		fl := csuFloor(covGo, ip, p.goos)
		f, _ := strconv.ParseFloat(pf[ip], 64)
		if pf[ip] == "" || f < float64(fl) {
			return fmt.Errorf("%s: the published figure %q is under F(p) %d", pkg, pf[ip], fl)
		}
		if !strings.Contains(p.block, csuCoverLine(pkg, pf[ip], fl)+"\n") {
			return fmt.Errorf("the block does not read %q", csuCoverLine(pkg, pf[ip], fl))
		}
		rfl := csuFloor(covGo, ip, runtimeGOOS(c))
		g, _ := strconv.ParseFloat(rf[ip], 64)
		if re.code != 0 || rf[ip] == "" || g < float64(rfl) {
			return fmt.Errorf("%s: this run's `%s` exits %d with figure %q, F(p) %d:\n%s", pkg, re.line, re.code, rf[ip], rfl, re.out)
		}
		fmt.Printf("    %s: published %s%% on %s, rerun %s%% on %s, F(p) %d\n", pkg, pf[ip], p.goos, rf[ip], runtimeGOOS(c), fl)
	}
	return nil
}

// crewNamed reports whether c is a suffix commit the published block lists.
func (s *csuState) crewNamed(c string) error {
	crew, p, err := s.crewRead()
	if err != nil {
		return err
	}
	if crew.kind[c] != csuKindFix {
		return fmt.Errorf("%.8s is %s", c, cmpOr(crew.kind[c], "not after "+csuR))
	}
	if n := strings.Count(p.block, "`"+c+"`: "+csuKindFix); n != 1 {
		return fmt.Errorf("the Crew fixes (P-145) block names %.8s %d times", c, n)
	}
	return nil
}

// h0 is P-145 (5)'s H0: the head, or the first parent of the suffix's
// oldest commit on the first-parent chain.
func (s *csuState) h0() (string, []string, error) {
	c, _, err := s.crewRead()
	if c == nil {
		return "", nil, err
	}
	var suffix []string
	for _, x := range c.chain {
		if c.kind[x] == csuKindFix {
			suffix = append(suffix, x)
		}
	}
	if len(suffix) == 0 {
		return s.r.head, nil, nil
	}
	_, ps, err := s.r.commit(suffix[0])
	if err != nil {
		return "", nil, err
	}
	return ps[0], suffix, nil
}
