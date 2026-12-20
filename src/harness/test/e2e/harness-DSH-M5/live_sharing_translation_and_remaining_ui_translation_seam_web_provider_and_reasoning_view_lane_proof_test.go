//go:build e2e

package e2e

// Stage 10.2's repo-evidence scenarios (P-129, P-136): they read the merged
// PR's head H, its description (gh pr view) and the committed records under
// docs/stories/harness-DSH-M1/evidence/runs/ against this clone's git
// history, and run the fence regression test in temporary detached worktrees.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

const (
	tlpFeature  = "live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view_lane_proof.feature"
	tlpRuns     = "docs/stories/harness-DSH-M1/evidence/runs"
	tlpModule   = "github.com/smartpcr/agent-plugin/src/harness"
	tlpKindP136 = "repair (P-108 (5b), P-136)"
)

var (
	tlpHash40 = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	// tlpKind is a commit hash followed, within its own phrase, by "kind `<k>`".
	tlpKind = regexp.MustCompile("([0-9a-f]{8,40})`?[^`|]{0,60}kind `([^`]+)`")
	// tlpIsE is an entry's sentence naming its commit E, as "**R3 is E**".
	tlpIsE      = regexp.MustCompile(`\*\*(?:R\d*|G) is E\*\*`)
	tlpCurrentE = regexp.MustCompile("Current E: [^`]*`([0-9a-f]{40})`")
	// tlpPin is P-136 (1)'s grep for the ui/transcript key, bare or per platform.
	tlpPin = `src/harness/internal/ui/transcript(@[^"]*)?"`
)

// tlpSuite is what TestE2E sets before godog runs.
var tlpSuite struct {
	t    *testing.T
	repo string
}

type tlpRun struct {
	dir, out string
	exit     int
}

type tlpState struct {
	main, squash, pr, head string
	body                   string
	own                    map[string]bool
	e                      string
	rs                     []string       // named Rs, oldest first
	item                   map[int]string // review item -> its R cell
	cmd                    string
	run                    tlpRun
	wts                    []string
	r2                     string
}

// Background.

func (s *tlpState) preflight() error {
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	shallow, err := tlpGit("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("this clone is shallow; the checks need the full history (git fetch --unshallow)")
	}
	return nil
}

func (s *tlpState) squashOnMain(title string) error {
	var err error
	if s.main, err = tlpRev("refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("origin/main: %v", err)
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(strings.TrimSuffix(title, "(#<n>)")) + `\(#(\d+)\)$`)
	out, err := tlpGit("log", "--first-parent", "--format=%H %s", s.main)
	if err != nil {
		return err
	}
	var found []string
	for _, l := range tlpLines(out) {
		sha, subj, _ := strings.Cut(l, " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			s.squash, s.pr = sha, m[1]
			found = append(found, sha)
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("origin/main %s holds %d first-parent commits %q, want one", s.main[:12], len(found), title)
	}
	names, err := tlpGit("diff", "--name-only", s.squash+"^", s.squash)
	if err != nil {
		return err
	}
	s.own = map[string]bool{}
	for _, p := range tlpLines(names) {
		if !strings.HasPrefix(p, tlpRuns+"/") {
			s.own[p] = true
		}
	}
	fmt.Printf("    | squash %s of PR #%s: %d own-diff paths\n", s.squash[:12], s.pr, len(s.own))
	return nil
}

func (s *tlpState) prRead() error {
	out, err := exec.Command("gh", "pr", "view", s.pr, "--json", "body,headRefOid,state").Output()
	if err != nil {
		return fmt.Errorf("gh pr view %s: %v", s.pr, err)
	}
	var pr struct{ Body, HeadRefOid, State string }
	if err := json.Unmarshal(out, &pr); err != nil {
		return err
	}
	if pr.State != "MERGED" || pr.Body == "" {
		return fmt.Errorf("PR #%s is %s with a %d-byte description", s.pr, pr.State, len(pr.Body))
	}
	s.body, s.head = strings.ReplaceAll(pr.Body, "\r\n", "\n"), pr.HeadRefOid
	if _, err := tlpRev(s.head + "^{commit}"); err != nil {
		if _, err := tlpGit("fetch", "--no-tags", "--quiet", "origin", "refs/pull/"+s.pr+"/head"); err != nil {
			return err
		}
		if got, _ := tlpRev("FETCH_HEAD"); got != s.head {
			return fmt.Errorf("refs/pull/%s/head is %s, gh names %s", s.pr, got, s.head)
		}
	}
	fmt.Printf("    | H %s\n", s.head)
	return nil
}

func (s *tlpState) eNamed(repairs, lanes string) error {
	rb, err := s.block(repairs)
	if err != nil {
		return err
	}
	for _, l := range tlpLines(rb) {
		if tlpIsE.MatchString(l) {
			if h := tlpHash40.FindString(l); h != "" {
				s.e = h
			}
		}
	}
	if s.e == "" {
		return fmt.Errorf("the %q block names no commit as E", repairs)
	}
	lb, err := s.block(lanes)
	if err != nil {
		return err
	}
	m := tlpCurrentE.FindStringSubmatch(lb)
	if m == nil || m[1] != s.e {
		return fmt.Errorf("the %q block's current E is %q, the %q block's E is %s", lanes, m, repairs, s.e)
	}
	if !tlpAncestor(s.e, s.head) {
		return fmt.Errorf("E %s is not an ancestor of H", s.e[:12])
	}
	fmt.Printf("    | E %s\n", s.e)
	return nil
}

// Scenario: Review findings are fixed in repair commits before any lane (P-129).

// reviewRead reads every table of the block whose last column is "R": each
// row's item number and its R cell.
func (s *tlpState) reviewRead(title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	s.item = map[int]string{}
	inR := false
	for _, l := range tlpLines(b) {
		cells := tlpCells(l)
		switch {
		case len(cells) == 0:
			inR = false
		case cells[0] == "Item":
			inR = cells[len(cells)-1] == "R"
		case inR && !strings.HasPrefix(cells[0], "---"):
			n, err := strconv.Atoi(cells[0])
			if err != nil {
				return fmt.Errorf("row %q has no item number", l)
			}
			cell := cells[len(cells)-1]
			s.item[n] = cell
			if h := tlpHash40.FindString(cell); h != "" && !slices.Contains(s.rs, h) {
				if _, err := tlpRev(h + "^{commit}"); err != nil {
					return fmt.Errorf("item %d names %s, not a commit", n, h)
				}
				s.rs = append(s.rs, h)
			}
		}
	}
	slices.SortStableFunc(s.rs, func(a, b string) int {
		if tlpAncestor(a, b) {
			return -1
		}
		return 1
	})
	fmt.Printf("    | Rs, oldest first: %q\n", tlpShort(s.rs))
	if len(s.rs) == 0 {
		return fmt.Errorf("the %q block names no R", title)
	}
	return nil
}

func (s *tlpState) itemsNamed() error {
	if tlpHash40.FindString(s.item[8]) == "" {
		return fmt.Errorf("item 8's R cell %q names no full hash", s.item[8])
	}
	for n := 4; n <= 7; n++ {
		c, ok := s.item[n]
		if !ok {
			return fmt.Errorf("the block has no item %d", n)
		}
		if tlpHash40.FindString(c) == "" && !strings.Contains(strings.ToLower(c), "clos") {
			return fmt.Errorf("item %d's R cell %q is neither an R nor a closing entry", n, c)
		}
	}
	return nil
}

func (s *tlpState) rsShaped(author string) error {
	for _, r := range s.rs {
		if err := s.ownCommit(r, author); err != nil {
			return err
		}
	}
	return nil
}

// ownCommit is one parent, author, and a diff of own-diff paths only, none under runs/.
func (s *tlpState) ownCommit(c, author string) error {
	if ps := tlpParents(c); len(ps) != 1 {
		return fmt.Errorf("%s has %d parents", c[:12], len(ps))
	}
	if a := tlpAuthor(c); a != author {
		return fmt.Errorf("%s is authored %q, not %q", c[:12], a, author)
	}
	names, err := tlpGit("diff", "--name-only", c+"^", c)
	if err != nil {
		return err
	}
	for _, p := range tlpLines(names) {
		if !s.own[p] {
			return fmt.Errorf("%s changes %s, outside the stage's own diff", c[:12], p)
		}
	}
	return nil
}

func (s *tlpState) rsBetween(g string) error {
	for _, r := range s.rs {
		if !tlpAncestor(g, r) || !tlpAncestor(r, s.e) {
			return fmt.Errorf("R %s: %s is its ancestor %v, it is E's ancestor %v", r[:12], g, tlpAncestor(g, r), tlpAncestor(r, s.e))
		}
	}
	return nil
}

func (s *tlpState) lanebaseKept(name, g string) error {
	p := tlpRuns + "/" + name
	if _, err := tlpGit("cat-file", "-e", g+":"+p); err != nil {
		return fmt.Errorf("%s holds no %s", g, p)
	}
	for _, r := range s.rs {
		if out, code, err := tlpGitExit("diff", "--exit-code", g, r, "--", p); err != nil || code != 0 {
			return fmt.Errorf("%s differs between %s and R %s: %v %s", name, g, r[:12], err, out)
		}
	}
	return nil
}

func (s *tlpState) eNot(g string) error {
	full, err := tlpRev(g + "^{commit}")
	if err != nil {
		return err
	}
	if full == s.e {
		return fmt.Errorf("E is %s", g)
	}
	return nil
}

func (s *tlpState) item8Changes(a, b, dir, g string) error {
	r8 := tlpHash40.FindString(s.item[8])
	out, err := tlpGit("diff", "--name-only", g, r8, "--", dir)
	if err != nil {
		return err
	}
	got := tlpLines(out)
	for _, f := range []string{dir + a, dir + b} {
		if !slices.Contains(got, f) {
			return fmt.Errorf("git diff --name-only %s %s -- %s lists %q, not %s", g, r8[:12], dir, got, f)
		}
	}
	return nil
}

func (s *tlpState) declaresOnce(file, text string) error {
	out, err := tlpGit("grep", "-h", "-c", "-F", text, s.e, "--", file)
	if err != nil || strings.TrimSpace(out) != "1" {
		return fmt.Errorf("git grep -c %q in E's %s printed %q (%v), want 1", text, file, strings.TrimSpace(out), err)
	}
	return nil
}

func (s *tlpState) runInE(cmd string) error {
	s.cmd = cmd
	wt, err := s.worktree(s.e)
	if err != nil {
		return err
	}
	s.run = tlpGo(wt, cmd)
	return nil
}

func (s *tlpState) runInG(g, file string) error {
	wt, err := s.worktree(g)
	if err != nil {
		return err
	}
	src, err := tlpGit("show", s.e+":"+file)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(wt, filepath.FromSlash(file)), []byte(src), 0o644); err != nil {
		return err
	}
	st, err := tlpGitIn(wt, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if ls := tlpLines(st); len(ls) != 1 || !strings.HasSuffix(ls[0], " "+file) {
		return fmt.Errorf("the worktree of %s differs from it in %q, not only in %s", g, ls, file)
	}
	s.run = tlpGo(wt, s.cmd)
	return nil
}

func (s *tlpState) passed(line string) error {
	ok := regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(tlpPkg(s.cmd)) + `\s`)
	if s.run.exit != 0 || !regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(line)+` \(`).MatchString(s.run.out) || !ok.MatchString(s.run.out) {
		return fmt.Errorf("in %s: exit %d, want 0 with %q and the ok line of %s:\n%s", s.run.dir, s.run.exit, line, tlpPkg(s.cmd), tlpTail(s.run.out))
	}
	return nil
}

func (s *tlpState) failedNoBuild(line string) error {
	if strings.Contains(s.run.out, "[build failed]") || strings.Contains(s.run.out, "[setup failed]") {
		return fmt.Errorf("in %s the package did not build:\n%s", s.run.dir, tlpTail(s.run.out))
	}
	if s.run.exit != 1 || !regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(line)+` \(`).MatchString(s.run.out) {
		return fmt.Errorf("in %s: exit %d, want 1 with %q:\n%s", s.run.dir, s.run.exit, line, tlpTail(s.run.out))
	}
	return nil
}

func (s *tlpState) gFiles(sha7, gate, cover, p129 string) error {
	var gates, covers int
	for _, p := range s.runsAt(s.head) {
		b := path.Base(p)
		if strings.HasPrefix(b, p129) {
			return fmt.Errorf("H holds %s", p)
		}
		if !strings.Contains(b, "-"+sha7+"-") {
			continue
		}
		switch {
		case strings.HasPrefix(b, gate):
			gates++
		case strings.HasPrefix(b, cover):
			covers++
		case regexp.MustCompile(`^(win|wsl|lanerun|lockbusy|lockturn)-`).MatchString(b):
			return fmt.Errorf("H holds the lane file %s", p)
		}
	}
	if gates > 1 || covers != 1 {
		return fmt.Errorf("H holds %d %s logs (at most 1) and %d %s logs (exactly 1)", gates, gate, covers, cover)
	}
	return nil
}

func (s *tlpState) gAdders(mark string) error {
	oldest := s.rs[0]
	for _, p := range s.runsAt(s.head) {
		if !strings.Contains(path.Base(p), mark) {
			continue
		}
		adder, err := tlpAdder(s.head, p)
		if err != nil {
			return err
		}
		if adder == oldest || !tlpAncestor(adder, oldest) {
			return fmt.Errorf("%s was added by %s, not before the oldest R %s", p, adder[:12], oldest[:12])
		}
		fmt.Printf("    | %s added by %s\n", path.Base(p), adder[:12])
	}
	return nil
}

func (s *tlpState) supersededKept() error {
	for _, r := range s.rs {
		if r == s.e {
			continue
		}
		said := regexp.MustCompile("`" + r[:8] + "[0-9a-f]*` is superseded")
		for _, p := range s.runsAt(s.head) {
			if !strings.Contains(path.Base(p), "-"+r[:7]+"-") {
				continue
			}
			adder, err := tlpAdder(s.head, p)
			if err != nil {
				return err
			}
			was, _ := tlpRev(adder + ":" + p)
			now, _ := tlpRev(s.head + ":" + p)
			if was == "" || was != now {
				return fmt.Errorf("%s at H is %s, %s added %s", p, now, adder[:12], was)
			}
			if !strings.Contains(s.body, path.Base(p)) || !said.MatchString(s.body) {
				return fmt.Errorf("the description does not name %s under the superseded R %s", path.Base(p), r[:12])
			}
			fmt.Printf("    | %s kept, superseded R %s\n", path.Base(p), r[:8])
		}
	}
	return nil
}

// Scenario: The ui/transcript pin leaves only through R2 (P-136).

func (s *tlpState) r2Named(lanes, repairs, kind, plain string) error {
	var named []string
	for _, title := range []string{lanes, repairs} {
		b, err := s.block(title)
		if err != nil {
			return err
		}
		var here []string
		for _, m := range tlpKind.FindAllStringSubmatch(b, -1) {
			if m[2] == kind && len(m[1]) == 40 && !slices.Contains(here, m[1]) {
				here = append(here, m[1])
			}
		}
		if len(here) != 1 {
			return fmt.Errorf("the %q block names %q with kind %q, want one commit", title, here, kind)
		}
		named = append(named, here[0])
		for _, m := range tlpKind.FindAllStringSubmatch(b, -1) {
			if strings.HasPrefix(here[0], m[1]) && m[2] == plain {
				return fmt.Errorf("the %q block also names R2 %s with kind %q", title, m[1], plain)
			}
		}
	}
	if named[0] != named[1] {
		return fmt.Errorf("the blocks name %s and %s as R2", named[0][:12], named[1][:12])
	}
	s.r2 = named[0]
	fmt.Printf("    | R2 %s\n", s.r2)
	return nil
}

func (s *tlpState) r2Shaped(author, r string) error {
	if !tlpAncestor(r, s.r2) {
		return fmt.Errorf("%s is not an ancestor of R2", r)
	}
	return s.ownCommit(s.r2, author)
}

func (s *tlpState) r2Deletes(key, cov, dir string) error {
	numstat, err := tlpGit("diff", "--numstat", s.r2+"^", s.r2, "--", dir)
	if err != nil {
		return err
	}
	at, _, _ := tlpGitExit("grep", "-n", "-E", tlpPin, s.r2+"^", "--", cov)
	if strings.TrimSpace(at) == "" {
		if strings.TrimSpace(numstat) != "" {
			return fmt.Errorf("R2's parent holds no %s key, yet R2 changes %s: %q", key, dir, numstat)
		}
		return nil
	}
	if want := "0\t1\t" + cov; strings.TrimSpace(numstat) != want {
		return fmt.Errorf("git diff --numstat R2^ R2 -- %s prints %q, want %q", dir, numstat, want)
	}
	adds, dels, err := tlpU0(s.r2+"^", s.r2, cov)
	if err != nil {
		return err
	}
	if len(adds) != 0 || len(dels) != 1 || !regexp.MustCompile(tlpPin).MatchString(dels[0]) || !strings.Contains(dels[0], key) {
		return fmt.Errorf("R2 adds %q and deletes %q, want only the %s entry line", adds, dels, key)
	}
	return nil
}

func (s *tlpState) noPinAtH(cov, _ string) error {
	if out, code, err := tlpGitExit("grep", "-n", "-E", tlpPin, s.head, "--", cov); err != nil || code != 1 {
		return fmt.Errorf("git grep -n -E %q H -- %s exits %d (%v): %s", tlpPin, cov, code, err, out)
	}
	return nil
}

func (s *tlpState) rangeDeletes(cov, soffice, key string) error {
	hb, err := tlpGit("merge-base", s.main, s.head)
	if err != nil {
		return err
	}
	hb = strings.TrimSpace(hb)
	adds, dels, err := tlpU0(hb, s.head, cov)
	if err != nil {
		return err
	}
	seen := map[string]int{}
	for _, d := range dels {
		switch {
		case strings.Contains(d, "/"+soffice+`"`):
			seen[soffice]++
		case regexp.MustCompile(tlpPin).MatchString(d) && strings.Contains(d, key):
			seen[key]++
		default:
			return fmt.Errorf("%s..H deletes %q from %s", hb[:12], d, cov)
		}
	}
	if len(adds) != 0 || seen[soffice] > 1 || seen[key] > 1 {
		return fmt.Errorf("%s..H adds %q and deletes %v from %s", hb[:12], adds, seen, cov)
	}
	numstat, err := tlpGit("diff", "--numstat", hb, s.head, "--", cov)
	if err != nil {
		return err
	}
	want := ""
	if len(dels) > 0 {
		want = fmt.Sprintf("0\t%d\t%s", len(dels), cov)
	}
	if strings.TrimSpace(numstat) != want {
		return fmt.Errorf("git diff --numstat %s H -- %s prints %q, want %q", hb[:12], cov, numstat, want)
	}
	fmt.Printf("    | %s..H deletes %d line(s) of %s\n", hb[:12], len(dels), cov)
	return nil
}

func (s *tlpState) recordListed(lanes, rec, e string) error {
	b, err := s.block(lanes)
	if err != nil {
		return err
	}
	standalone := regexp.MustCompile(`(^|[^-\w])` + regexp.QuoteMeta(rec))
	listed := slices.ContainsFunc(tlpLines(b), func(l string) bool {
		return standalone.MatchString(l) && strings.Contains(l, "attempt 1")
	})
	if !listed || !strings.Contains(b, "`"+e+"` is superseded") {
		return fmt.Errorf("the %q block lists %s as attempt 1 %v, says E %s is superseded %v", lanes, rec, listed, e, strings.Contains(b, "`"+e+"` is superseded"))
	}
	if !slices.Contains(s.runsAt(s.head), tlpRuns+"/"+rec) {
		return fmt.Errorf("H's runs/ holds no %s", rec)
	}
	return nil
}

func (s *tlpState) noRecord(a, b string) error {
	for _, p := range s.runsAt(s.head) {
		if base := path.Base(p); strings.HasPrefix(base, a) || strings.HasPrefix(base, b) {
			return fmt.Errorf("H holds %s", p)
		}
	}
	return nil
}

// Helpers.

func (s *tlpState) block(title string) (string, error) {
	if s.body == "" {
		return "", errors.New("the PR description was not read")
	}
	head := "### " + title
	var out []string
	in := false
	for _, l := range tlpLines(s.body) {
		if strings.HasPrefix(l, "### ") || strings.HasPrefix(l, "## ") {
			if in {
				break
			}
			in = strings.TrimSpace(l) == head
		}
		if in {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return "", fmt.Errorf("PR #%s's description has no %q heading", s.pr, head)
	}
	return strings.Join(out, "\n"), nil
}

func (s *tlpState) runsAt(rev string) []string {
	out, _ := tlpGit("ls-tree", "-r", "--name-only", rev, "--", tlpRuns+"/")
	return tlpLines(out)
}

// worktree checks c out in a fresh detached worktree, removed after the scenario.
func (s *tlpState) worktree(c string) (string, error) {
	root, err := os.MkdirTemp("", "tlp-"+c[:7]+"-")
	if err != nil {
		return "", err
	}
	wt := filepath.Join(root, "w")
	s.wts = append(s.wts, root)
	if _, err := tlpGit("-c", "core.longpaths=true", "worktree", "add", "--detach", wt, c); err != nil {
		return "", err
	}
	return wt, nil
}

func (s *tlpState) dispose() {
	for _, root := range s.wts {
		_, _ = tlpGit("worktree", "remove", "--force", filepath.Join(root, "w"))
		_ = os.RemoveAll(root)
	}
}

// tlpGo runs a "[VAR=v ...] go ..." line, its single-quoted words unquoted, in dir.
func tlpGo(dir, line string) tlpRun {
	var words []string
	for i, part := range strings.Split(line, "'") {
		if i%2 == 1 {
			words = append(words, part)
		} else {
			words = append(words, strings.Fields(part)...)
		}
	}
	env := os.Environ()
	for len(words) > 0 && strings.Contains(words[0], "=") {
		env, words = append(env, words[0]), words[1:]
	}
	c := exec.Command(words[0], words[1:]...)
	c.Dir, c.Env = dir, env
	var buf bytes.Buffer
	c.Stdout, c.Stderr = &buf, &buf
	err := c.Run()
	r := tlpRun{dir: dir, out: buf.String()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	case err != nil:
		r.exit, r.out = -1, err.Error()
	}
	fmt.Printf("    | %s in %s: exit %d\n", line, dir, r.exit)
	return r
}

// tlpPkg is the import path of the command's last argument, ./internal/<dir>/.
func tlpPkg(cmd string) string {
	f := strings.Fields(cmd)
	return tlpModule + "/" + strings.Trim(strings.TrimPrefix(f[len(f)-1], "./"), "/")
}

// tlpU0 is the added and deleted lines of git diff -U0 a b -- file.
func tlpU0(a, b, file string) (adds, dels []string, err error) {
	out, err := tlpGit("diff", "-U0", a, b, "--", file)
	for _, l := range tlpLines(out) {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			adds = append(adds, l[1:])
		case strings.HasPrefix(l, "-"):
			dels = append(dels, l[1:])
		}
	}
	return adds, dels, err
}

func tlpCells(l string) []string {
	t := strings.TrimSpace(l)
	if !strings.HasPrefix(t, "|") {
		return nil
	}
	var cells []string
	for _, c := range strings.Split(strings.Trim(t, "|"), "|") {
		cells = append(cells, strings.TrimSpace(c))
	}
	return cells
}

func tlpAdder(head, p string) (string, error) {
	out, err := tlpGit("log", "--diff-filter=A", "--format=%H", head, "--", p)
	ls := tlpLines(out)
	if err != nil || len(ls) == 0 {
		return "", fmt.Errorf("no commit of H adds %s: %v", p, err)
	}
	return ls[len(ls)-1], nil
}

func tlpGitIn(dir string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func tlpGit(args ...string) (string, error) { return tlpGitIn(tlpSuite.repo, args...) }

func tlpGitExit(args ...string) (string, int, error) {
	c := exec.Command("git", append([]string{"-C", tlpSuite.repo}, args...)...)
	var buf bytes.Buffer
	c.Stdout, c.Stderr = &buf, &buf
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return buf.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, err
	}
	return buf.String(), 0, nil
}

func tlpRev(rev string) (string, error) {
	out, err := tlpGit("rev-parse", "--verify", "--quiet", rev)
	return strings.TrimSpace(out), err
}

func tlpParents(c string) []string {
	out, _ := tlpGit("rev-list", "--no-walk", "--parents", c)
	if f := strings.Fields(out); len(f) > 0 {
		return f[1:]
	}
	return nil
}

func tlpAuthor(c string) string {
	out, _ := tlpGit("log", "-1", "--format=%ae", c)
	return strings.TrimSpace(out)
}

func tlpAncestor(a, b string) bool {
	_, code, err := tlpGitExit("merge-base", "--is-ancestor", a, b)
	return err == nil && code == 0
}

func tlpLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func tlpShort(cs []string) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c[:min(12, len(c))]
	}
	return out
}

func tlpTail(s string) string {
	ls := tlpLines(s)
	return strings.Join(ls[max(0, len(ls)-20):], "\n")
}

func InitializeScenario_live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view_lane_proof(ctx *godog.ScenarioContext) {
	s := &tlpState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})
	ctx.Step(`^git and gh are available and this clone has full history$`, s.preflight)
	ctx.Step(`^origin/main holds exactly one squash commit "([^"]*)"$`, s.squashOnMain)
	ctx.Step(`^that PR's head H and description are read with gh pr view$`, s.prRead)
	ctx.Step(`^E is the commit the "([^"]*)" block names last as E, and the "([^"]*)" block names it as the current E$`, s.eNamed)

	ctx.Step(`^each R the "([^"]*)" block names is read against git$`, s.reviewRead)
	ctx.Step(`^item 8 names the full hash of an R, and items 4 to 7 each name an R or a closing entry with its reason$`, s.itemsNamed)
	ctx.Step(`^each named R has one parent, is authored "([^"]*)" and changes only own-diff paths, none under runs/$`, s.rsShaped)
	ctx.Step(`^"([0-9a-f]+)" is an ancestor of each named R, and each named R is an ancestor of E$`, s.rsBetween)
	ctx.Step(`^"([^"]*)" is the same at "([0-9a-f]+)" and at each named R$`, s.lanebaseKept)
	ctx.Step(`^E is not "([0-9a-f]+)"$`, s.eNot)
	ctx.Step(`^item 8's R changes both "([^"]*)" and "([^"]*)" in "([^"]*)" since "([0-9a-f]+)"$`, s.item8Changes)
	ctx.Step(`^E's "([^"]*)" declares "([^"]*)" exactly once$`, s.declaresOnce)
	ctx.Step(`^"([^"]*)" runs in a fresh detached worktree of E$`, s.runInE)
	ctx.Step(`^it exits 0 with "([^"]*)" and the package's ok line$`, s.passed)
	ctx.Step(`^the same command runs in a fresh detached worktree of "([0-9a-f]+)" into which only E's "([^"]*)" is written$`, s.runInG)
	ctx.Step(`^it exits 1 with "([^"]*)" and no build failure$`, s.failedNoBuild)
	ctx.Step(`^H's runs/ holds no win, wsl, lanerun, lockbusy or lockturn file of "([0-9a-f]+)", at most one "([^"]*)" log, exactly one "([^"]*)" log and no "([^"]*)" file$`, s.gFiles)
	ctx.Step(`^the commit adding each "([^"]*)" file is an ancestor of the oldest named R$`, s.gAdders)
	ctx.Step(`^every runs/ file carrying the sha7 of a superseded R is at H byte for byte as its commit added it, and the description names it under that superseded R$`, s.supersededKept)

	ctx.Step(`^R2 is the one commit both the "([^"]*)" and "([^"]*)" blocks name with kind "([^"]*)" and neither names with kind "([^"]*)"$`, s.r2Named)
	ctx.Step(`^R2 has one parent, is authored "([^"]*)", holds "([0-9a-f]+)" and changes only own-diff paths$`, s.r2Shaped)
	ctx.Step(`^R2 deletes only the "([^"]*)" entry line of "([^"]*)", or its parent no longer holds it and R2 changes nothing under "([^"]*)"$`, s.r2Deletes)
	ctx.Step(`^H's "([^"]*)" holds no bare or platform-qualified "([^"]*)" key$`, s.noPinAtH)
	ctx.Step(`^from H's merge base with origin/main to H, "([^"]*)" adds no line and deletes at most its "([^"]*)" line and its "([^"]*)" entry line, each once, matching its numstat$`, s.rangeDeletes)
	ctx.Step(`^the "([^"]*)" block lists "([^"]*)" as attempt 1 of the superseded E "([0-9a-f]+)", and H's runs/ holds that record$`, s.recordListed)
	ctx.Step(`^H's runs/ holds no "([^"]*)" record or "([^"]*)" log$`, s.noRecord)
}

func TestE2E_live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view_lane_proof(t *testing.T) {
	tlpSuite.t = t
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: git): the repository root: %v", err)
	}
	tlpSuite.repo = filepath.FromSlash(strings.TrimSpace(string(top)))
	suite := godog.TestSuite{
		Name:                "live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view_lane_proof",
		ScenarioInitializer: InitializeScenario_live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view_lane_proof,
		Options:             &godog.Options{Format: "pretty", Paths: []string{tlpFeature}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 10.2 lane-proof scenarios failed")
	}
}
