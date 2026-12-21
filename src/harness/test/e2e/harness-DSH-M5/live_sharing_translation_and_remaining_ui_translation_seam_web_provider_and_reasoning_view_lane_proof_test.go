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
	// tlpClosing is a P-129 (B5) closing entry: the words, then its reason.
	tlpClosing = regexp.MustCompile(`(?i)^closed under (?:P-129 )?\(B5\)\s*[:;,]\s*\S.{19,}$`)
	tlpBullet  = regexp.MustCompile(`^(\s*)(?:[-*]|\d+\.) `)
)

const (
	tlpCov     = "tools/harness-gate/coverage.go"
	tlpSoffice = `/testkit/fakesoffice/cmd/soffice"`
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
	body, mergedAt         string
	own                    map[string]bool
	ownBase, ownTree       string          // P-108 (5): new files under ownTree count too
	pinR                   map[string]bool // Rs named with kind tlpKindP136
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
	fmt.Printf("    | squash %s of PR #%s\n", s.squash[:12], s.pr)
	return nil
}

// ownDiff is P-108 (5)'s own diff for Stage 10.2: the paths git diff
// --name-only base merge prints outside runs/, and new files under tree.
// tools/harness-gate/coverage.go is never in it; ownCommit judges its lines.
func (s *tlpState) ownDiff(n, base, merge, tree string) error {
	names, err := tlpGit("diff", "--name-only", base, merge)
	if err != nil {
		return err
	}
	s.own, s.ownTree = map[string]bool{}, tree
	if s.ownBase, err = tlpRev(base + "^{commit}"); err != nil {
		return err
	}
	for _, p := range tlpLines(names) {
		if !strings.HasPrefix(p, tlpRuns+"/") {
			s.own[p] = true
		}
	}
	if strconv.Itoa(len(s.own)) != n || s.own[tlpCov] {
		return fmt.Errorf("git diff --name-only %s %s prints %d paths outside runs/ (coverage.go among them: %v), want %s", base, merge, len(s.own), s.own[tlpCov], n)
	}
	return nil
}

func (s *tlpState) notOwn(p string) error {
	if own, err := s.owns(p); err != nil || own {
		return fmt.Errorf("%s counts as the stage's own diff (%v)", p, err)
	}
	return nil
}

// owns: p is one of the diff's paths, or a file under the tree that git
// ls-tree finds absent at the base. A failing ls-tree is an error, never
// proof the file is new.
func (s *tlpState) owns(p string) (bool, error) {
	if s.own[p] {
		return true, nil
	}
	if !strings.HasPrefix(p, s.ownTree) {
		return false, nil
	}
	out, err := tlpGit("ls-tree", "--name-only", s.ownBase, "--", p)
	if err != nil {
		return false, fmt.Errorf("git ls-tree %s -- %s: %v", s.ownBase[:12], p, err)
	}
	return strings.TrimSpace(out) == "", nil
}

func (s *tlpState) prRead() error {
	out, err := exec.Command("gh", "pr", "view", s.pr, "--json", "body,headRefOid,mergedAt,state").Output()
	if err != nil {
		return fmt.Errorf("gh pr view %s: %v", s.pr, err)
	}
	var pr struct{ Body, HeadRefOid, MergedAt, State string }
	if err := json.Unmarshal(out, &pr); err != nil {
		return err
	}
	if pr.State != "MERGED" || pr.Body == "" {
		return fmt.Errorf("PR #%s is %s with a %d-byte description", s.pr, pr.State, len(pr.Body))
	}
	s.body, s.head, s.mergedAt = strings.ReplaceAll(pr.Body, "\r\n", "\n"), pr.HeadRefOid, pr.MergedAt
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
// row's item number and its R cell. The named Rs are ordered by their place on
// E's first-parent chain, and each must be on it.
func (s *tlpState) reviewRead(title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	var named []string
	if s.item, named, err = tlpReviewItems(b); err != nil {
		return err
	}
	chain, err := tlpGit("rev-list", "--first-parent", s.e)
	if err != nil {
		return err
	}
	at := map[string]int{}
	for i, c := range tlpLines(chain) {
		at[c] = i
	}
	for _, h := range named {
		if _, ok := at[h]; !ok {
			return fmt.Errorf("the R %s is not on E's first-parent chain", h[:12])
		}
	}
	s.rs = slices.Clone(named)
	slices.SortFunc(s.rs, func(a, b string) int { return at[b] - at[a] })
	s.pinR = map[string]bool{}
	for _, m := range tlpKind.FindAllStringSubmatch(b, -1) {
		if m[2] == tlpKindP136 && slices.Contains(s.rs, m[1]) {
			s.pinR[m[1]] = true
		}
	}
	fmt.Printf("    | Rs, oldest first: %q\n", tlpShort(s.rs))
	if len(s.rs) == 0 {
		return fmt.Errorf("the %q block names no R", title)
	}
	return nil
}

// tlpReviewItems reads the rows of the tables whose last header cell is "R":
// item number to R cell, and the full hashes named, in order. A repeated item
// fails.
func tlpReviewItems(b string) (map[int]string, []string, error) {
	items := map[int]string{}
	var named []string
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
				return nil, nil, fmt.Errorf("row %q has no item number", l)
			}
			if _, dup := items[n]; dup {
				return nil, nil, fmt.Errorf("item %d has two rows", n)
			}
			cell := cells[len(cells)-1]
			items[n] = cell
			if h := tlpHash40.FindString(cell); h != "" && !slices.Contains(named, h) {
				if _, err := tlpRev(h + "^{commit}"); err != nil {
					return nil, nil, fmt.Errorf("item %d names %s, not a commit", n, h)
				}
				named = append(named, h)
			}
		}
	}
	return items, named, nil
}

func (s *tlpState) itemsNamed() error { return tlpItemsNamed(s.item) }

// tlpItemsNamed: item 8 names an R in full; items 4 to 7 each name an R in
// full or are a P-129 (B5) closing entry with its reason.
func tlpItemsNamed(items map[int]string) error {
	if tlpHash40.FindString(items[8]) == "" {
		return fmt.Errorf("item 8's R cell %q names no full hash", items[8])
	}
	for n := 4; n <= 7; n++ {
		c, ok := items[n]
		if !ok {
			return fmt.Errorf("the block has no item %d", n)
		}
		if tlpHash40.FindString(c) == "" && !tlpClosing.MatchString(c) {
			return fmt.Errorf("item %d's R cell %q is neither an R nor a closing entry with its reason", n, c)
		}
	}
	return nil
}

func (s *tlpState) rsShaped(author string) error {
	for _, r := range s.rs {
		if err := s.ownCommit(r, author, s.pinR[r]); err != nil {
			return err
		}
	}
	return nil
}

// ownCommit is one parent, author, and a diff of own-diff paths only, none
// under runs/. coverage.go may lose only the soffice line and, when pin is
// set (R2, P-136 (1)), the ui/transcript entry line.
func (s *tlpState) ownCommit(c, author string, pin bool) error {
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
		if p == tlpCov {
			adds, dels, err := tlpU0(c+"^", c, tlpCov)
			if err != nil {
				return err
			}
			for _, d := range dels {
				if !strings.Contains(d, tlpSoffice) && !(pin && regexp.MustCompile(tlpPin).MatchString(d)) {
					return fmt.Errorf("%s deletes %q from %s", c[:12], d, tlpCov)
				}
			}
			if len(adds) != 0 {
				return fmt.Errorf("%s adds %q to %s", c[:12], adds, tlpCov)
			}
			continue
		}
		if own, err := s.owns(p); err != nil {
			return err
		} else if !own {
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
	runs, err := s.runsAt(s.head)
	if err != nil {
		return err
	}
	for _, p := range runs {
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
	runs, err := s.runsAt(s.head)
	if err != nil {
		return err
	}
	for _, p := range runs {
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

// supersededKept reads every runs/ file any commit of H added under a
// superseded R's sha7: each is at H with the blob its adder added, the body
// says the R is superseded, and the file is named under a bullet naming the R.
func (s *tlpState) supersededKept() error {
	added, err := tlpGit("log", "--diff-filter=A", "--name-only", "--format=", s.head, "--", tlpRuns+"/")
	if err != nil {
		return err
	}
	for _, r := range s.rs {
		if r == s.e {
			continue
		}
		if !tlpSaysSuperseded(s.body, r) {
			return fmt.Errorf("the description names %s nowhere as superseded", r[:12])
		}
		for _, p := range tlpLines(added) {
			if !strings.Contains(path.Base(p), "-"+r[:7]+"-") {
				continue
			}
			adder, err := tlpAdder(s.head, p)
			if err != nil {
				return err
			}
			was, err := tlpRev(adder + ":" + p)
			if err != nil {
				return err
			}
			if now, err := tlpRev(s.head + ":" + p); err != nil || was != now {
				return fmt.Errorf("%s at H is %q (%v); %s added %s", p, now, err, adder[:12], was)
			}
			if !tlpListedUnder(s.body, path.Base(p), r) {
				return fmt.Errorf("the description does not name %s under a bullet naming the superseded R %s", path.Base(p), r[:12])
			}
			fmt.Printf("    | %s kept, superseded R %s\n", path.Base(p), r[:8])
		}
	}
	return nil
}

// tlpSaysSuperseded: a bullet line whose first full hash is r affirms, after
// it and before any other full hash, that it is superseded; "superseded by R
// `r`" on another's line, "not superseded" and a later clause about another
// commit do not count.
func tlpSaysSuperseded(body, r string) bool {
	for _, l := range tlpLines(body) {
		if !tlpBullet.MatchString(l) || tlpHash40.FindString(l) != r {
			continue
		}
		_, after, _ := strings.Cut(l, r)
		if loc := tlpHash40.FindStringIndex(after); loc != nil {
			after = after[:loc[0]]
		}
		if tlpAffirms(after, "superseded") {
			return true
		}
	}
	return false
}

var tlpNegated = regexp.MustCompile(`(?i)(\bnot|\bnever|\bno longer|n't|\bnor|\bno)\s+(?:been\s+|be\s+|yet\s+|read\s+as\s+)?$`)

// tlpAffirms: text affirms phrase and never denies it (tlpClaims), so a text
// that both claims and negates it ("not covered (P-125) ...; covered (P-125)")
// affirms nothing.
func tlpAffirms(text, phrase string) bool {
	yes, no := tlpClaims(text, phrase)
	return yes && !no
}

// tlpClaims reads each whole-word occurrence of phrase in text (case,
// backticks and bold ignored; "uncovered" or "10 held" never match "covered"
// or "0 held"): yes when one has no negation ("not", "never", "no longer",
// "n't", "nor", "no") right before it, no when one has.
func tlpClaims(text, phrase string) (yes, no bool) {
	t := strings.ToLower(strings.NewReplacer("`", "", "**", "").Replace(text))
	phrase = strings.ToLower(phrase)
	word := func(s string, i int) bool {
		if i < 0 || i >= len(s) {
			return false
		}
		c := s[i]
		return c == '_' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
	}
	for from := 0; phrase != ""; {
		i := strings.Index(t[from:], phrase)
		if i < 0 {
			return yes, no
		}
		at, end := from+i, from+i+len(phrase)
		from = at + 1
		if word(t, at-1) && word(phrase, 0) || word(t, end) && word(phrase, len(phrase)-1) {
			continue
		}
		if tlpNegated.MatchString(t[:at]) {
			no = true
		} else {
			yes = true
		}
	}
	return yes, no
}

// tlpListedUnder: a line of body names file as a whole name, and it or one of
// its enclosing bullets within the same heading's section names r in full.
func tlpListedUnder(body, file, r string) bool {
	name := regexp.MustCompile(`(^|[^A-Za-z0-9._-])` + regexp.QuoteMeta(file) + `($|[^A-Za-z0-9._-])`)
	ls := tlpLines(body)
	for i, l := range ls {
		if !name.MatchString(l) {
			continue
		}
		if strings.Contains(l, r) {
			return true
		}
		depth := len(l) - len(strings.TrimLeft(l, " \t")) + 1
		if m := tlpBullet.FindStringSubmatch(l); m != nil {
			depth = len(m[1])
		}
		for j := i - 1; j >= 0 && depth > 0 && !strings.HasPrefix(ls[j], "#"); j-- {
			m := tlpBullet.FindStringSubmatch(ls[j])
			if m == nil || len(m[1]) >= depth {
				continue
			}
			if strings.Contains(ls[j], r) {
				return true
			}
			depth = len(m[1])
		}
	}
	return false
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
	return s.ownCommit(s.r2, author, true)
}

// r2Deletes reads git grep's exit status on R2's parent: 0, R2 deletes the
// entry line; 1, the repairs block must say a merge of main brought the
// deletion, and R2 changes nothing under dir.
func (s *tlpState) r2Deletes(key, cov, repairs, dir string) error {
	numstat, err := tlpGit("diff", "--numstat", s.r2+"^", s.r2, "--", dir)
	if err != nil {
		return err
	}
	at, code, err := tlpGitExit("grep", "-n", "-E", tlpPin, s.r2+"^", "--", cov)
	if err != nil || code > 1 {
		return fmt.Errorf("git grep -n -E %q R2^ -- %s exits %d (%v): %s", tlpPin, cov, code, err, at)
	}
	if code == 1 {
		b, err := s.block(repairs)
		if err != nil {
			return err
		}
		said := slices.ContainsFunc(tlpLines(b), func(l string) bool {
			return strings.Contains(l, s.r2[:8]) && strings.Contains(l, "merge of `main`") && strings.Contains(l, "already")
		})
		if !said || strings.TrimSpace(numstat) != "" {
			return fmt.Errorf("R2's parent holds no %s key; the %q block says a merge of main brought the deletion: %v; R2 changes %s: %q", key, repairs, said, dir, numstat)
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
	n, err := tlpGateRange(hb, s.head, cov, soffice, key)
	if err != nil {
		return fmt.Errorf("<hb>..H: %w", err)
	}
	fmt.Printf("    | %s..H deletes %d line(s) of %s\n", hb[:12], n, cov)
	return nil
}

// tlpGateRange: from a to b nothing under tools/harness-gate changes but cov,
// which adds no line and deletes at most its soffice line and its key entry
// line, each once (tlpDeletesOnce), as git diff --numstat agrees.
func tlpGateRange(a, b, cov, soffice, key string) (int, error) {
	ns, err := tlpGit("diff", "--name-only", a, b, "--", "tools/harness-gate")
	if err != nil {
		return 0, err
	}
	for _, n := range tlpLines(ns) {
		if n != cov {
			return 0, fmt.Errorf("%s changes", n)
		}
	}
	adds, dels, err := tlpU0(a, b, cov)
	if err != nil {
		return 0, err
	}
	if err := tlpDeletesOnce(adds, dels, soffice, key); err != nil {
		return 0, fmt.Errorf("%s: %w", cov, err)
	}
	numstat, err := tlpGit("diff", "--numstat", a, b, "--", cov)
	if err != nil {
		return 0, err
	}
	want := ""
	if len(dels) > 0 {
		want = fmt.Sprintf("0\t%d\t%s", len(dels), cov)
	}
	if strings.TrimSpace(numstat) != want {
		return 0, fmt.Errorf("git diff --numstat -- %s prints %q, want %q", cov, numstat, want)
	}
	return len(dels), nil
}

// tlpDeletesOnce: no added line, and each deleted line is the soffice entry
// or the key's pin entry, each at most once.
func tlpDeletesOnce(adds, dels []string, soffice, key string) error {
	seen := map[string]int{}
	for _, d := range dels {
		switch {
		case strings.Contains(d, "/"+soffice+`"`):
			seen[soffice]++
		case regexp.MustCompile(tlpPin).MatchString(d) && strings.Contains(d, key):
			seen[key]++
		default:
			return fmt.Errorf("deletes %q", d)
		}
	}
	if len(adds) != 0 || seen[soffice] > 1 || seen[key] > 1 {
		return fmt.Errorf("adds %q and deletes %v", adds, seen)
	}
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
	runs, err := s.runsAt(s.head)
	if err != nil {
		return err
	}
	if !slices.Contains(runs, tlpRuns+"/"+rec) {
		return fmt.Errorf("H's runs/ holds no %s", rec)
	}
	return nil
}

func (s *tlpState) noRecord(a, b string) error {
	runs, err := s.runsAt(s.head)
	if err != nil {
		return err
	}
	for _, p := range runs {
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

func (s *tlpState) runsAt(rev string) ([]string, error) {
	out, err := tlpGit("ls-tree", "-r", "--name-only", rev, "--", tlpRuns+"/")
	return tlpLines(out), err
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
	ctx.Step(`^the stage's own diff is the (\d+) paths git diff --name-only "([0-9a-f]+)" "([0-9a-f]+)" prints outside runs/, and new files under "([^"]*)"$`, s.ownDiff)
	ctx.Step(`^"([^"]*)" is not in the stage's own diff$`, s.notOwn)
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
	ctx.Step(`^R2 deletes only the "([^"]*)" entry line of "([^"]*)", or its parent no longer holds it, the "([^"]*)" block says a merge of main brought the deletion, and R2 changes nothing under "([^"]*)"$`, s.r2Deletes)
	ctx.Step(`^H's "([^"]*)" holds no bare or platform-qualified "([^"]*)" key$`, s.noPinAtH)
	ctx.Step(`^from H's merge base with origin/main to H, "([^"]*)" adds no line and deletes at most its "([^"]*)" line and its "([^"]*)" entry line, each once, matching its numstat, and nothing else under tools/harness-gate changes$`, s.rangeDeletes)
	ctx.Step(`^the "([^"]*)" block lists "([^"]*)" as attempt 1 of the superseded E "([0-9a-f]+)", and H's runs/ holds that record$`, s.recordListed)
	ctx.Step(`^H's runs/ holds no "([^"]*)" record or "([^"]*)" log$`, s.noRecord)
	tmrSteps(ctx, s)
	tlaSteps(ctx, s)
	tpfSteps(ctx, s)
	tpcSteps(ctx, s)
	tprSteps(ctx, s)
	tqrSteps(ctx, s)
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

const tlpFixHash = "7a96e67525d305c586f088d59a9113020236f0c0"

func TestTlpItemsNamedRejectsALooseClosingCell(t *testing.T) {
	items := map[int]string{8: "R3 `" + tlpFixHash + "`"}
	for n := 4; n <= 7; n++ {
		items[n] = "R `" + tlpFixHash + "`"
	}
	if err := tlpItemsNamed(items); err != nil {
		t.Fatalf("four Rs and item 8: %v", err)
	}
	for _, cell := range []string{
		"not closed",
		"closed under (B5)",
		"closed under (B5): ok",
		"enclosed in item 9",
	} {
		items[6] = cell
		if tlpItemsNamed(items) == nil {
			t.Errorf("item 6 %q passed as a closing entry", cell)
		}
	}
	items[6] = "closed under P-129 (B5): the finding does not hold on E's diff"
	if err := tlpItemsNamed(items); err != nil {
		t.Errorf("a closing entry with its reason failed: %v", err)
	}
}

func TestTlpReviewItemsRejectsADuplicateItemRow(t *testing.T) {
	b := "| Item | Finding | Fix | File | R |\n|---|---|---|---|---|\n" +
		"| 4 | a | b | c | closed under (B5): the finding does not hold on E |\n" +
		"| 4 | a | b | c | closed under (B5): the finding does not hold on E |\n"
	if _, _, err := tlpReviewItems(b); err == nil || !strings.Contains(err.Error(), "item 4 has two rows") {
		t.Fatalf("a repeated item 4 gave %v", err)
	}
}

func TestTlpReviewItemsSkipsTablesNotEndingInR(t *testing.T) {
	b := "| Item | Finding | Commit |\n|---|---|---|\n| 4 | a | x |\n\n" +
		"| Item | Finding | R |\n|---|---|---|\n| 5 | a | closed under (B5): the finding does not hold on E |\n"
	items, _, err := tlpReviewItems(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := items[4]; ok || len(items) != 1 {
		t.Fatalf("items %v: the Commit table was read", items)
	}
}

func TestTlpListedUnderNeedsTheRInTheBulletAncestry(t *testing.T) {
	file := "p125-7a96e67-20261219T1727Z.txt"
	under := "- **R `" + tlpFixHash + "`**, kind repair\n" +
		"  - P-125 cover:\n" +
		"        - Log `" + file + "`\n"
	if !tlpListedUnder(under, file, tlpFixHash) {
		t.Error("a file under the R's bullet was not found")
	}
	sibling := "- **R `" + tlpFixHash + "`**, kind repair\n" +
		"- **R3 `26ce9971145cd11bc8c3612201dcc8346a20c3e8`**\n" +
		"  - Log `" + file + "`\n"
	if tlpListedUnder(sibling, file, tlpFixHash) {
		t.Error("a file under a sibling bullet counted as under the R")
	}
	if tlpListedUnder("Log `"+file+"`\n", file, tlpFixHash) {
		t.Error("a file named under no bullet counted as under the R")
	}
	prefixed := "- **R `" + tlpFixHash + "`**\n  - Log `lanerun-" + file + "`\n"
	if tlpListedUnder(prefixed, file, tlpFixHash) {
		t.Error("another record whose name ends in the file counted as the file")
	}
	crossed := "- **R `" + tlpFixHash + "`**\n### Lanes end (P-141)\n  - Log `" + file + "`\n"
	if tlpListedUnder(crossed, file, tlpFixHash) {
		t.Error("a file under the next heading counted as under the R")
	}
}

func TestTlpSaysSupersededBindsTheRAsSubject(t *testing.T) {
	g := "ff8ac4235e7bacb47269d4976777b118f9dbe3ed"
	other := "    - Superseded by R `" + tlpFixHash + "` (P-129 (B3)), about G `" + g + "`.\n"
	if tlpSaysSuperseded(other, tlpFixHash) {
		t.Error("\"superseded by R\" on G's line counted as R superseded")
	}
	if tlpSaysSuperseded("R `"+tlpFixHash+"` (superseded by R2)\n", tlpFixHash) {
		t.Error("a line that is no bullet counted")
	}
	if !tlpSaysSuperseded("- **Lane records of earlier E = R `"+tlpFixHash+"` (superseded by R2, then R3):**\n", tlpFixHash) {
		t.Error("the R's own bullet saying it is superseded was not found")
	}
	if tlpSaysSuperseded("- R `"+tlpFixHash+"` is not superseded\n", tlpFixHash) {
		t.Error("\"is not superseded\" counted")
	}
	if tlpSaysSuperseded("- R `"+tlpFixHash+"` is E; R2 `"+g+"` is superseded\n", tlpFixHash) {
		t.Error("a later clause about another commit counted")
	}
}

func TestTlpAffirmsRejectsNegation(t *testing.T) {
	for text, want := range map[string]bool{
		"it is **`covered (P-125)`** with the line":              true,
		"but G is never `covered (P-125)` (P-129 (A1))":          false,
		"the gate is not covered (P-125)":                        false,
		"not covered (P-125) on run 1; covered (P-125) on run 2": false,
		"covered (P-125) on run 2; never covered (P-125) on 1":   false,
		"was no longer read as superseded":                       false,
		"it is uncovered (P-125) now":                            false,
		"a recovered (P-125) gate":                               false,
		"unsuperseded":                                           false,
		"superseded, then covered (P-125)":                       true,
	} {
		phrase := "covered (p-125)"
		if strings.Contains(text, "superseded") {
			phrase = "superseded"
		}
		if got := tlpAffirms(text, phrase); got != want {
			t.Errorf("tlpAffirms(%q) = %v", text, got)
		}
	}
	if !tlpAffirms("Current E: 0 held refusals.", "0 held refusals") || tlpAffirms("Current E: 10 held refusals.", "0 held refusals") {
		t.Error("a count read inside a larger number")
	}
	if yes, no := tlpClaims("not covered (P-125); covered (P-125)", "covered (P-125)"); !yes || !no {
		t.Errorf("a contradictory claim read as yes %v, no %v", yes, no)
	}
}
