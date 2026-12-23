//go:build e2e

package e2e

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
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
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"
)

// The lane-proof scenarios read PR #766 live with `gh` (no write verb) and run
// `git` in a no-checkout worktree of the PR head the live read names.

const (
	m5bvRepo    = "smartpcr/agent-plugin"
	m5bvPR      = "766"
	m5bvRuns    = "docs/stories/harness-DSH-M1/evidence/runs/"
	m5bvS43     = "7d3ca8e9e54f36bff8554a5e84fded687a26d28f"
	m5bvMRepair = "5b409f3ccf86002ad2a0ee9c3b9c047e45a204e7"
	m5bvM43     = "808d7379fd28ddb4c444bd433e52adff739b0b2a"
	m5bvL       = "b627c328402b055eeea54c0f523238ee4f5b864b"
	m5bvB       = "dc6e4ff6ef938ca981d4da138d12e7d1d3af2e26"
	m5bvMarker  = "Lanes of fabbbe88: tries ended (P-163 (4));"
	m5bvLGates  = "L's gates: **build: none, killed by a Forge.Api restart; test: none, never started.**"
	m5bvDHS51   = "docs/stories/harness-DSH-M5/evidence/DH-S-51.md"
	m5bvQ       = "975f3c46ab398502bab7bc90e3af33480b6ef680"
	// P-182: PR #766 as merged, its squash S42, the published chain's end and V.
	m5bvPRHead = "80b9f7d772ef1906c52bdc90bf4fb36835fb0bde"
	m5bvS42    = "2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f"
	m5bvD617   = "d6170e133c37c8b479462a31ec162502bfc4d92e"
	m5bvV182   = "ae15d94f0c91f5467595600d345909a94257e371"
	m5bvReview = "fix(ws-harness-dsh-m5-phase-cloud-platform-model-credentials-stage-bedrock-vertex-and-azure-entra-providers): address review comment"
)

// m5bvSeven are P-182 (3)'s review-crew commits of PR #766, oldest first.
var m5bvSeven = []string{
	"ae15d94f0c91f5467595600d345909a94257e371",
	"cc6bd07bd7f4be5fe6c5d9a1b0c8991a19f6f42f",
	"15ba0b2dd825ec1b79576c7090a1c70ad5743d8f",
	"f7d15fe56fa4632c56fdcd7bfb440eb30c2a585d",
	"1772ce1187c8549c762a42c5042e445168ed993d",
	"7be4d3fbbb10e1effd3af346a4489152d6349ad7",
	"746511d2d2f3c89e1774d7ca2a54b8ae84c85d79",
}

type m5bvComment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

func (c m5bvComment) first() string { return strings.SplitN(m5bvLF(c.Body), "\n", 2)[0] }

// m5bvLive is PR #766 as read live: its head, its description with each
// `Evidence comment <id>:` pointer line replaced by that comment's body, and
// every comment.
type m5bvLive struct {
	head, raw, body string
	comments        []m5bvComment
	byID            map[int64]m5bvComment
	dir             string
}

var (
	m5bvLiveOnce sync.Once
	m5bvLiveVal  *m5bvLive
	m5bvLiveErr  error
	m5bvDirs     []string
)

func m5bvLF(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func m5bvGh(args ...string) (string, error) {
	stdout, stderr, code, err := m5arRun(".", "gh", args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("gh %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(stderr))
	}
	return stdout, err
}

func m5bvReadLive() (*m5bvLive, error) {
	m5bvLiveOnce.Do(func() {
		_, err := m5bvGh("auth", "status")
		if err == nil {
			var n string
			n, err = m5bvGh("api", "repos/"+m5bvRepo+"/pulls/"+m5bvPR, "--jq", ".number")
			if err == nil && strings.TrimSpace(n) != m5bvPR {
				err = fmt.Errorf("pulls/%s printed %q", m5bvPR, n)
			}
		}
		if err != nil {
			m5bvLiveErr = fmt.Errorf("fail (preflight: service:github-test-repo): %w", err)
			return
		}
		m5bvLiveVal, m5bvLiveErr = m5bvFetch()
	})
	return m5bvLiveVal, m5bvLiveErr
}

func m5bvFetch() (*m5bvLive, error) {
	out, err := m5bvGh("pr", "view", m5bvPR, "--repo", m5bvRepo, "--json", "body,headRefOid")
	if err != nil {
		return nil, err
	}
	var pr struct{ Body, HeadRefOid string }
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return nil, err
	}
	lv := &m5bvLive{head: pr.HeadRefOid, raw: m5bvLF(pr.Body), byID: map[int64]m5bvComment{}}
	out, err = m5bvGh("api", "--paginate", "repos/"+m5bvRepo+"/issues/"+m5bvPR+"/comments", "--jq", ".[]")
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var c m5bvComment
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			return nil, fmt.Errorf("a listed comment: %w", err)
		}
		lv.comments = append(lv.comments, c)
	}
	// Each pointer's comment is read on its own, as P-87 (3) reads it.
	ptr := regexp.MustCompile(`^Evidence comment (\d+): `)
	lines := strings.Split(lv.raw, "\n")
	var mu sync.Mutex
	var wg sync.WaitGroup
	var errs []error
	for _, l := range lines {
		if m := ptr.FindStringSubmatch(l); m != nil {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				o, err := m5bvGh("api", "repos/"+m5bvRepo+"/issues/comments/"+id)
				var c m5bvComment
				if err == nil {
					err = json.Unmarshal([]byte(o), &c)
				}
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, fmt.Errorf("comment %s: %w", id, err))
					return
				}
				c.Body = m5bvLF(c.Body)
				lv.byID[c.ID] = c
			}(m[1])
		}
	}
	wg.Wait()
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	for i, l := range lines {
		if m := ptr.FindStringSubmatch(l); m != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			lines[i] = lv.byID[id].Body
		}
	}
	lv.body = strings.Join(lines, "\n")
	for i := range lv.comments {
		lv.comments[i].Body = m5bvLF(lv.comments[i].Body)
	}
	return lv, nil
}

// m5bvBlock is the `### <title>` section of the resolved description, up to the
// next `### ` heading.
func (lv *m5bvLive) block(title string) string {
	var b strings.Builder
	in := false
	for _, l := range strings.Split(lv.body, "\n") {
		if strings.HasPrefix(l, "### ") {
			in = strings.TrimSpace(l[4:]) == title
		}
		if in {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// m5bvGit runs git in the checkout of the PR head.
type m5bvGit string

func (g m5bvGit) run(args ...string) (string, int, error) {
	stdout, stderr, code, err := m5arRun(string(g), "git", append([]string{"--no-pager"}, args...)...)
	if err == nil && code > 1 {
		err = fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(stderr))
	}
	return strings.TrimRight(m5bvLF(stdout), "\n"), code, err
}

func (g m5bvGit) out(args ...string) (string, error) {
	o, code, err := g.run(args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s: exit %d", strings.Join(args, " "), code)
	}
	return o, err
}

func (g m5bvGit) lines(args ...string) ([]string, error) {
	o, err := g.out(args...)
	if o == "" {
		return nil, err
	}
	return strings.Split(o, "\n"), err
}

func (g m5bvGit) ancestor(a, b string) (int, error) {
	_, code, err := g.run("merge-base", "--is-ancestor", a, b)
	return code, err
}

// m5bvGitCheckout fetches origin/main and the PR head ref with git alone and
// makes a no-checkout worktree of that head, once per suite. It reads nothing
// from the GitHub API, so the Git-only scenario needs no gh.
var (
	m5bvCheckOnce sync.Once
	m5bvCheckDir  m5bvGit
	m5bvCheckErr  error
)

func m5bvGitCheckout() (m5bvGit, error) {
	m5bvCheckOnce.Do(func() {
		root, err := m5clRepoRoot()
		if err != nil {
			m5bvCheckErr = err
			return
		}
		g := m5bvGit(root)
		var head string
		if _, err = g.out("fetch", "--quiet", "origin", "main"); err == nil {
			if _, err = g.out("fetch", "--quiet", "origin", "refs/pull/"+m5bvPR+"/head"); err == nil {
				head, err = g.out("rev-parse", "FETCH_HEAD^{commit}")
			}
		}
		if err != nil {
			m5bvCheckErr = err
			return
		}
		dir, err := os.MkdirTemp("", "m5bv-pr766-")
		if err != nil {
			m5bvCheckErr = err
			return
		}
		os.Remove(dir)
		if _, err = g.out("worktree", "add", "--no-checkout", "--detach", dir, head); err != nil {
			m5bvCheckErr = err
			return
		}
		m5bvDirs = append(m5bvDirs, dir)
		m5bvCheckDir = m5bvGit(dir)
	})
	return m5bvCheckDir, m5bvCheckErr
}

// checkout is the git checkout of the PR head, checked to be the live
// headRefOid.
func (s *m5bvState) checkout() (m5bvGit, error) {
	lv, err := m5bvReadLive()
	if err != nil {
		return "", err
	}
	s.live = lv
	g, err := m5bvGitCheckout()
	if err != nil {
		return "", err
	}
	if h, err := g.out("rev-parse", "HEAD"); err != nil || h != lv.head {
		return "", fmt.Errorf("the checkout's HEAD %q is not the live headRefOid %s (%v)", h, lv.head, err)
	}
	return g, nil
}

func m5bvRemoveCheckouts() {
	root, err := m5clRepoRoot()
	if err != nil {
		return
	}
	for _, d := range m5bvDirs {
		m5bvGit(root).run("worktree", "remove", "--force", d)
	}
}

// m5bvChk collects every failed clause of a step.
type m5bvChk struct{ bad []string }

func (c *m5bvChk) failf(f string, a ...any) { c.bad = append(c.bad, fmt.Sprintf(f, a...)) }

func (c *m5bvChk) must(ok bool, f string, a ...any) {
	if !ok {
		c.failf(f, a...)
	}
}

func (c *m5bvChk) err(what string) error {
	if len(c.bad) == 0 {
		return nil
	}
	return fmt.Errorf("%s: %d clause(s) failed\n%s", what, len(c.bad), strings.Join(c.bad, "\n"))
}

func (s *m5bvState) chk() *m5bvChk { return &m5bvChk{bad: s.notes} }

// m5bvNamed is the 40-hex hash the lanes block gives on a `<label> = ` line.
func m5bvNamed(block, re string) string {
	if m := regexp.MustCompile(re).FindStringSubmatch(block); m != nil {
		return m[1]
	}
	return ""
}

func (s *m5bvState) namedE() error {
	lv, err := m5bvReadLive()
	if err != nil {
		return err
	}
	s.live = lv
	s.e = m5bvNamed(lv.block("Stage 4.2 lanes (P-74)"), "(?m)^- \\*\\*E = `([0-9a-f]{40})`")
	if s.e == "" {
		return errors.New("the Stage 4.2 lanes (P-74) block names no E")
	}
	_, err = s.checkout()
	return err
}

func (s *m5bvState) liveAndCheckout() error {
	if err := s.namedE(); err != nil {
		return err
	}
	_, err := s.checkout()
	return err
}

// m5bvCleanMerge is P-141 (3c)'s clean-Forge-merge test of c, whose first
// parent must be prev when prev is set.
func m5bvCleanMerge(g m5bvGit, c, prev string) (bool, string, error) {
	par, err := g.out("rev-list", "--parents", "-n", "1", c)
	if err != nil {
		return false, "", err
	}
	p := strings.Fields(par)[1:]
	ae, err := g.out("log", "-1", "--format=%ae", c)
	if err != nil {
		return false, "", err
	}
	switch {
	case len(p) != 2:
		return false, fmt.Sprintf("%d parent(s), author %s", len(p), ae), nil
	case prev != "" && p[0] != prev:
		return false, "parent 1 is not the commit before it", nil
	case ae != "forge-merger@local":
		return false, "author " + ae, nil
	}
	if code, err := g.ancestor(p[1], "origin/main"); err != nil || code != 0 {
		return false, "parent 2 is not an ancestor of origin/main", err
	}
	mt, code, err := g.run("merge-tree", "--write-tree", p[0], p[1])
	if err != nil {
		return false, "", err
	}
	tree, err := g.out("rev-parse", c+"^{tree}")
	if err != nil {
		return false, "", err
	}
	if code != 0 || strings.SplitN(mt, "\n", 2)[0] != tree {
		return false, fmt.Sprintf("merge-tree exit %d does not print its tree", code), nil
	}
	return true, "", nil
}

// m5bvLink is one commit of a first-parent chain with its P-57 class.
type m5bvLink struct {
	c, why string
	clean  bool
}

// m5bvChain classes every commit of `rev-list --first-parent from..HEAD`,
// oldest first, each against the commit before it.
func m5bvChain(g m5bvGit, from string) ([]m5bvLink, error) { return m5bvChainTo(g, from, "HEAD") }

func m5bvChainTo(g m5bvGit, from, to string) ([]m5bvLink, error) {
	cs, err := g.lines("rev-list", "--first-parent", "--reverse", from+".."+to)
	if err != nil {
		return nil, err
	}
	var out []m5bvLink
	prev := from
	for _, c := range cs {
		ok, why, err := m5bvCleanMerge(g, c, prev)
		if err != nil {
			return nil, err
		}
		out = append(out, m5bvLink{c, why, ok})
		prev = c
	}
	return out, nil
}

// m5bvFirstDirty is the first link that is not a clean Forge merge, or nil.
func m5bvFirstDirty(ch []m5bvLink) *m5bvLink {
	for i := range ch {
		if !ch[i].clean {
			return &ch[i]
		}
	}
	return nil
}

// m5bvV is P-175 (5)'s V: the first commit after dc6e4ff6 that is not a clean
// Forge merge of main, or "none", with every commit of that chain classed.
func m5bvV(g m5bvGit) (string, string, []m5bvLink, error) {
	ch, err := m5bvChain(g, m5bvB)
	if err != nil {
		return "", "", nil, err
	}
	if d := m5bvFirstDirty(ch); d != nil {
		return d.c, d.why, ch, nil
	}
	return "none", "", ch, nil
}

// m5bvMerged: the checkout is PR #766 as merged (P-182): its head is 80b9f7d7
// and main holds its squash S42.
func m5bvMerged(g m5bvGit) bool {
	h, err := g.out("rev-parse", "HEAD")
	if err != nil || h != m5bvPRHead {
		return false
	}
	code, err := g.ancestor(m5bvS42, "origin/main")
	return err == nil && code == 0
}

// m5bvReviewFix is P-182 (3)'s class `review-crew fix (P-182)`: one of the
// seven, with one parent, its author forge-architect@local and its subject.
func m5bvReviewFix(g m5bvGit, c string) (bool, string) {
	if !slices.Contains(m5bvSeven, c) {
		return false, "not one of P-182's seven"
	}
	par, err := g.out("rev-list", "--parents", "-n", "1", c)
	if err != nil || len(strings.Fields(par)) != 2 {
		return false, fmt.Sprintf("parents %q (%v)", par, err)
	}
	as, err := g.out("log", "-1", "--format=%ae%n%s", c)
	if err != nil || as != "forge-architect@local\n"+m5bvReview {
		return false, fmt.Sprintf("author and subject %q (%v)", as, err)
	}
	return true, ""
}

// m5bvMergedRest is P-182 (3)'s check in git of the chain after the published
// Lanes end chain: each commit of d6170e13..HEAD is a clean Forge merge or one
// of the seven, all seven are there, and S42 has the PR head's tree.
func m5bvMergedRest(g m5bvGit, c *m5bvChk) {
	fp, _ := g.lines("rev-list", "--first-parent", "HEAD")
	c.must(slices.Contains(fp, m5bvD617), "d6170e13 is not on the PR head's first-parent chain")
	rest, err := m5bvChainTo(g, m5bvD617, "HEAD")
	if err != nil {
		c.failf("the chain after d6170e13: %v", err)
		return
	}
	n := 0
	for _, l := range rest {
		if l.clean {
			continue
		}
		ok, why := m5bvReviewFix(g, l.c)
		c.must(ok, "commit %s after d6170e13 is neither a clean Forge merge (%s) nor a review-crew fix (P-182): %s", l.c[:8], l.why, why)
		if ok {
			n++
		}
	}
	c.must(n == len(m5bvSeven), "%d of P-182's seven review-crew fixes are on the chain after d6170e13", n)
	t1, e1 := g.out("rev-parse", m5bvS42+"^{tree}")
	t2, e2 := g.out("rev-parse", m5bvPRHead+"^{tree}")
	c.must(e1 == nil && e2 == nil && t1 == t2, "S42's tree %s is not the PR head's tree %s", t1, t2)
}

// m5bvOutBlock is one rebuilt `**Changed coverage output (P-163): ...**` block.
type m5bvOutBlock struct {
	title, header, text string
	parts               []m5bvComment
	bad                 []string
}

var m5bvPartRe = regexp.MustCompile(`^(\*\*Changed coverage output \(P-163\): .*\*\*)(?:, part (\d+) of (\d+))?$`)

// m5bvFence is the text of a part's `text` fence; an empty fence is "".
func m5bvFence(body string) (string, bool) {
	_, rest, ok := strings.Cut(body, "```text\n")
	if !ok {
		return "", false
	}
	if rest == "```" || strings.HasPrefix(rest, "```\n") {
		return "", true
	}
	i := strings.LastIndex(rest, "\n```")
	if i < 0 {
		return "", false
	}
	return rest[:i], true
}

// outBlocks is every output block of the PR: those posted as comments and
// those written inline in the description (each as a part with ID 0).
func (lv *m5bvLive) outBlocks() map[string]*m5bvOutBlock {
	cs := slices.Clone(lv.comments)
	lines := strings.Split(lv.raw, "\n")
	for i := 0; i < len(lines); i++ {
		if !m5bvPartRe.MatchString(lines[i]) {
			continue
		}
		j := i + 1
		for j < len(lines) && lines[j] != "```text" {
			j++
		}
		k := j + 1
		for k < len(lines) && lines[k] != "```" {
			k++
		}
		if k >= len(lines) {
			break
		}
		cs = append(cs, m5bvComment{Body: strings.Join(lines[i:k+1], "\n")})
		i = k
	}
	return m5bvOutBlocks(cs)
}

// m5bvOutBlocks rebuilds every output block of the listed comments: its parts
// are put in their `part i of n` order (a single part is 1 of 1), the header is
// part 1's, and a missing, repeated or disagreeing part is recorded as bad.
func m5bvOutBlocks(cs []m5bvComment) map[string]*m5bvOutBlock {
	m := map[string]*m5bvOutBlock{}
	nums := map[*m5bvOutBlock][][2]int{}
	for _, c := range cs {
		mm := m5bvPartRe.FindStringSubmatch(c.first())
		if mm == nil {
			continue
		}
		b := m[mm[1]]
		if b == nil {
			b = &m5bvOutBlock{title: mm[1]}
			m[mm[1]] = b
		}
		i, n := 1, 1
		if mm[2] != "" {
			i, _ = strconv.Atoi(mm[2])
			n, _ = strconv.Atoi(mm[3])
		}
		b.parts = append(b.parts, c)
		nums[b] = append(nums[b], [2]int{i, n})
	}
	for _, b := range m {
		ns := nums[b]
		idx := make([]int, len(b.parts))
		for k := range idx {
			idx[k] = k
		}
		slices.SortStableFunc(idx, func(x, y int) int { return ns[x][0] - ns[y][0] })
		parts := make([]m5bvComment, len(idx))
		for k, x := range idx {
			parts[k] = b.parts[x]
			if ns[x][0] != k+1 || ns[x][1] != len(idx) {
				b.bad = append(b.bad, fmt.Sprintf("comment %d is part %d of %d, read as part %d of %d", b.parts[x].ID, ns[x][0], ns[x][1], k+1, len(idx)))
			}
		}
		b.parts = parts
		var texts []string
		for k, p := range b.parts {
			h, _, _ := strings.Cut(p.Body, "```text\n")
			if k == 0 {
				b.header = h
			}
			t, ok := m5bvFence(p.Body)
			if !ok {
				b.bad = append(b.bad, fmt.Sprintf("part %d holds no closed text fence", k+1))
			}
			texts = append(texts, t)
		}
		if b.text = strings.Join(texts, "\n"); b.text != "" {
			b.text += "\n"
		}
	}
	return m
}

// check is P-163 (4f)'s read-back: parts 1 to n are each present once, part 1
// names a sha256sum and a character count, the rebuilt text's equal them, and
// no part holds more than 60,000 characters.
func (b *m5bvOutBlock) check(c *m5bvChk) {
	for _, why := range b.bad {
		c.failf("%s: %s", b.title, why)
	}
	for _, p := range b.parts {
		c.must(utf8.RuneCountInString(p.Body) <= 60000, "%s: comment %d holds %d characters", b.title, p.ID, utf8.RuneCountInString(p.Body))
	}
	sum := m5bvNamed(b.header, "(?m)^- sha256sum: `([0-9a-f]{64})`")
	n := m5bvNamed(b.header, `(?m)^- characters: (\d+)$`)
	c.must(sum != "" && n != "", "%s: part 1 names no sha256sum or no character count", b.title)
	got := sha256.Sum256([]byte(b.text))
	c.must(hex.EncodeToString(got[:]) == sum, "%s: rebuilt sha256 %x, part 1 names %s", b.title, got, sum)
	c.must(strconv.Itoa(utf8.RuneCountInString(b.text)) == n, "%s: rebuilt %d characters, part 1 names %s", b.title, utf8.RuneCountInString(b.text), n)
}

// --- P-127 ---

func (s *m5bvState) p127Commands() error {
	g, err := s.checkout()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	code, err := g.ancestor(m5bvS43, "HEAD")
	c.must(err == nil && code == 0, "merge-base --is-ancestor S43 HEAD exited %d (%v)", code, err)
	base, err := g.out("merge-base", "origin/main", "HEAD")
	if err != nil {
		return err
	}
	d, err := g.out("diff", "--name-only", base, "HEAD", "--", "tools")
	c.must(err == nil && d == "", "the branch's tools diff prints %q (%v)", d, err)
	_, code, err = g.run("diff", "--quiet", m5bvS43, "HEAD", "--", "tools/harness-gate/modcheck/default_build_test.go", "tools/harness-gate/modcheck/testdata/default_cloud_modules.golden")
	c.must(err == nil && code == 0, "git diff --quiet S43 HEAD of the two modcheck files exited %d (%v)", code, err)
	chain, err := g.lines("rev-list", "--first-parent", "--reverse", m5bvMRepair[:8]+"..HEAD")
	if err != nil {
		return err
	}
	m43 := ""
	for _, x := range chain {
		if code, err := g.ancestor(m5bvS43, x); err == nil && code == 0 {
			m43 = x
			break
		}
	}
	c.must(m43 != "", "no first-parent commit after 5b409f3c holds S43")
	if m43 != "" {
		cs, err := g.lines("rev-list", "--first-parent", "--no-merges", m43+"..HEAD")
		if err != nil {
			return err
		}
		for _, x := range cs {
			d, err := g.out("diff", "--name-only", x+"~1", x, "--", "tools")
			c.must(err == nil && d == "", "commit %s after M43 changes tools/: %q (%v)", x[:8], d, err)
		}
	}
	subj, err := g.out("log", "-1", "--format=%s", m5bvS43)
	c.must(err == nil && strings.HasSuffix(subj, "(#812)"), "S43's subject %q does not end (#812)", subj)
	ns, err := g.out("diff", "--name-status", m5bvS43+"^1", m5bvS43)
	c.must(err == nil && ns == "A\ttools/harness-gate/modcheck/default_build_test.go\nA\ttools/harness-gate/modcheck/testdata/default_cloud_modules.golden", "S43's name-status is %q", ns)
	gr, err := g.out("grep", "-n", "-F", `"docs/harness/libs"`, "HEAD", "--", "tools/harness-gate/modules_gate_test.go")
	c.must(err == nil && strings.Count(gr, "\n") == 0 && strings.Contains(gr, "[]string{"), "the modules gate's libs grep prints %q (%v)", gr, err)
	lanes := s.live.block("Stage 4.2 lanes (P-74)")
	c.must(strings.Contains(lanes, m5bvS43), "the lanes block does not name S43 by its hash")
	c.must(m43 != "" && strings.Contains(lanes, m43), "the lanes block does not name M43 %s", m43)
	c.must(strings.Contains(lanes, "git diff --name-only $(git merge-base origin/main HEAD) HEAD -- tools") && strings.Contains(lanes, "prints nothing"), "the lanes block does not name the empty tools diff")
	c.must(strings.Contains(strings.Join(strings.Fields(lanes), " "), strings.Join(strings.Fields(gr), " ")), "the lanes block does not quote the grep's slice line %q", gr)
	if s44 := m5bvNamed(lanes, "S44 is `([0-9a-f]{8})`"); s44 == "" {
		c.failf("the lanes block names no S44")
	} else {
		code, _ := g.ancestor(s44, "HEAD")
		c.must(code == 0, "S44 %s is not on the head", s44)
		via := m5bvNamed(lanes, "It arrived through `([0-9a-f]{8})`")
		if ok, why, err := m5bvCleanMerge(g, via, ""); via == "" || err != nil || !ok {
			c.failf("S44 did not arrive by a clean Forge merge of main (%q: %s %v)", via, why, err)
		}
	}
	s.notes = c.bad
	return nil
}

func (s *m5bvState) p127Held() error { return s.chk().err("P-127") }

// --- Both lanes (P-74, P-163) ---

func (s *m5bvState) bothLanesRead() error {
	g, err := s.checkout()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	lanes := s.live.block("Stage 4.2 lanes (P-74)")
	sOut, err := g.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Operator Test Gate Commit on Main")
	if err != nil || len(sOut) != 1 {
		return fmt.Errorf("S: %q (%v)", sOut, err)
	}
	S, M, E := sOut[0], m5bvNamed(lanes, "(?m)^- M = `([0-9a-f]{40})`"), s.e
	c.must(M != "" && M != S, "M %q is S or unnamed", M)
	// An unnamed M is already recorded above; its git checks would only add noise.
	if M != "" {
		code, _ := g.ancestor(S, M)
		c.must(code == 0, "S is not an ancestor of M (exit %d)", code)
		code, _ = g.ancestor(S, M+"^1")
		c.must(code == 1, "S is already an ancestor of M^1 (exit %d)", code)
		if ok, why, err := m5bvCleanMerge(g, M, ""); err != nil || !ok {
			c.failf("M %.8s is not a clean Forge merge (%s %v) and the description has no Agent merge (P-66 (3)) block", M, why, err)
		}
		code, _ = g.ancestor(M, E)
		c.must(code == 0 && E != M, "M is not a strict ancestor of E")
	}
	ae, _ := g.out("log", "-1", "--format=%ae", E)
	c.must(ae == "forge-engineer@local", "E's author is %q", ae)
	_, code, _ := g.run("diff", "--quiet", E+"^1", E)
	c.must(code == 1, "git diff --quiet E^1 E exited %d, want 1", code)
	s9, _ := g.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Harness Gate Tests Within the Per Iteration Limit")
	for _, a := range append(s9, m5bvMRepair) {
		code, _ := g.ancestor(a, E)
		c.must(code == 0, "%s is not an ancestor of E", a[:8])
	}
	marker := strings.Contains(lanes, "\n"+m5bvMarker) || strings.HasPrefix(lanes, m5bvMarker)
	sum := s.summary()
	fixes := m5bvFixes(sum)
	x := m5bvX(sum)
	after, err := g.lines("rev-list", "--first-parent", "--reverse", E+"..HEAD")
	if err != nil {
		return err
	}
	merged := m5bvMerged(g)
	prev := E
	for _, cm := range after {
		ok, _, err := m5bvCleanMerge(g, cm, prev)
		if err != nil {
			return err
		}
		prev = cm
		if ok {
			continue
		}
		if rf, _ := m5bvReviewFix(g, cm); merged && rf {
			continue
		}
		ns, err := g.lines("diff", "--name-status", cm+"~1", cm)
		if err != nil {
			c.failf("commit %s after E: %v", cm[:8], err)
			continue
		}
		if m5bvEvidenceOnly(ns, E[:7]) {
			continue
		}
		if pk, listed := fixes[cm]; marker && listed && m5bvFixOK(g, cm, ns, pk, x) {
			continue
		}
		c.failf("commit %s after E is no clean Forge merge, review-crew fix (P-182), evidence commit or listed (4e) fix: %s", cm[:8], strings.Join(ns, "; "))
	}
	s.notes = c.bad
	s.bothLanesRecords(g, c, marker, sum, E)
	m5bvOverlap(g, c, S, E, s.live.block("Stage 3.12 files (P-85)"))
	s.notes = c.bad
	return nil
}

// m5bvOverlap is P-85's Stage 3.12 file check: no file of S is in E's net diff
// (bar P-96 (2)'s coverage.go deletion), and every file of S that a stage
// commit or a merge's resolution touched is listed with that commit.
func m5bvOverlap(g m5bvGit, c *m5bvChk, S, E, f312 string) {
	F, err := g.lines("diff", "--no-renames", "--name-only", S+"^1", S)
	if err != nil || len(F) == 0 {
		c.failf("S's files: %v", err)
		return
	}
	base, _ := g.out("merge-base", "origin/main", E)
	net, _ := g.lines("diff", "--no-renames", "--name-only", base, E)
	for _, f := range net {
		if !slices.Contains(F, f) {
			continue
		}
		ns, _ := g.out("diff", "--numstat", base, E, "--", f)
		u0, _ := g.out("diff", "-U0", base, E, "--", f)
		dl := regexp.MustCompile(`(?m)^-[^-].*$`).FindAllString(u0, -1)
		ok := f == "tools/harness-gate/coverage.go" && ns == "0\t1\t"+f && len(dl) == 1 && strings.Contains(dl[0], "testkit/fakesoffice/cmd/soffice")
		c.must(ok, "Stage 3.12 file %s is in E's net diff from %s", f, base[:8])
	}
	listed := func(cm, f string) bool {
		for _, l := range strings.Split(f312, "\n") {
			if strings.HasPrefix(l, "- `"+cm+"`") {
				return strings.Contains(l, "`"+f+"`")
			}
		}
		return false
	}
	own, _ := g.lines("rev-list", "--first-parent", "--no-merges", E, "--not", "origin/main")
	for _, cm := range own {
		fs, _ := g.lines("diff-tree", "--no-commit-id", "--no-renames", "--name-only", "-r", cm)
		for _, f := range fs {
			c.must(!slices.Contains(F, f) || listed(cm, f), "stage commit %s changed Stage 3.12 file %s and the Stage 3.12 files block does not list it", cm[:8], f)
		}
	}
	merges, _ := g.lines("rev-list", "--first-parent", "--merges", E, "--not", "origin/main")
	for _, m := range merges {
		par, _ := g.out("rev-list", "--parents", "-n", "1", m)
		p := strings.Fields(par)
		if len(p) != 3 {
			continue
		}
		mt, _, err := g.run("merge-tree", "--write-tree", p[1], p[2])
		if err != nil {
			c.failf("merge-tree of %s: %v", m[:8], err)
			continue
		}
		res, _ := g.lines("diff", "--no-renames", "--name-only", strings.SplitN(mt, "\n", 2)[0], m)
		for _, f := range res {
			c.must(!slices.Contains(F, f) || listed(m, f), "merge %s's resolution changed Stage 3.12 file %s and the Stage 3.12 files block does not list it", m[:8], f)
		}
	}
}

// lanesEnd checks the tries-ended reading's C1, L with its chain, and E's
// refusals.
func (s *m5bvState) lanesEnd(g m5bvGit, c *m5bvChk, sum, E string) {
	lanes, le := s.live.block("Stage 4.2 lanes (P-74)"), s.live.block("Lanes end (P-163)")
	mk := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(m5bvMarker) + ` .*; end record ((?:win|wsl)-([0-9a-f]{7})-\d{8}T\d{4}Z\.txt) in ([0-9a-f]{40}) \(P-167 \(3\)\)\.$`).FindStringSubmatch(lanes)
	if mk == nil {
		c.failf("the marker line names no end record T1 and C1")
	} else {
		t1, c1 := mk[1], mk[3]
		c.must(mk[2] == E[:7], "the end record %s is not E's", t1)
		add, _ := g.lines("log", "--format=%H", "--diff-filter=A", "HEAD", "--", m5bvRuns+t1)
		c.must(slices.Equal(add, []string{c1}), "the add log of %s prints %q, want C1 %s", t1, add, c1)
		par, _ := g.out("rev-list", "--parents", "-n", "1", c1)
		c.must(len(strings.Fields(par)) == 2, "C1 has %d parents", len(strings.Fields(par))-1)
		ns, _ := g.lines("diff", "--name-status", c1+"~1", c1)
		ok := slices.Contains(ns, "A\t"+m5bvRuns+t1)
		for _, l := range ns {
			ok = ok && strings.HasPrefix(l, "A\t"+m5bvRuns) && strings.Contains(path.Base(l), "-"+E[:7]+"-")
		}
		c.must(ok, "C1's diff is %q, not only added -%s- runs files with the end record", ns, E[:7])
		code, _ := g.ancestor(c1, "HEAD")
		c.must(code == 0, "C1 is not an ancestor of HEAD")
	}
	// L: the newest commit of E^..HEAD that is E or a listed (4e) fix.
	fixes, x := m5bvFixes(sum), m5bvX(sum)
	cs, _ := g.lines("rev-list", "--first-parent", E+"^..HEAD")
	var L string
	for _, cm := range cs {
		if cm == E {
			L = cm
			break
		}
		if pk, ok := fixes[cm]; ok {
			if ns, err := g.lines("diff", "--name-status", cm+"~1", cm); err == nil && m5bvFixOK(g, cm, ns, pk, x) {
				L = cm
				break
			}
		}
	}
	named := m5bvNamed(le, "(?m)^- L = c `([0-9a-f]{40})`")
	c.must(L != "" && named == L, "the Lanes end block names L %q, the chain's L is %q", named, L)
	if L == "" {
		return
	}
	if L != m5bvL {
		c.must(regexp.MustCompile(`(?m)^- L's gates: .*build[^;]*pass`).MatchString(le), "L %s has no recorded passing result", L[:8])
	}
	// For PR #766 as merged (P-182 (3)), the published chain ends at d6170e13
	// and the rest is checked in git.
	merged, to := m5bvMerged(g), "HEAD"
	if merged {
		to = m5bvD617
		code, _ := g.ancestor(L, m5bvD617)
		c.must(code == 0, "L %s is not an ancestor of d6170e13", L[:8])
	}
	ch, err := m5bvChainTo(g, L, to)
	if err != nil {
		c.failf("the chain from L: %v", err)
	}
	for _, l := range ch {
		ns, _ := g.lines("diff", "--name-status", l.c+"~1", l.c)
		ent := regexp.MustCompile("(?m)^\\s+- `" + l.c + "`: (.*)$").FindStringSubmatch(le)
		switch {
		case l.clean:
			c.must(ent != nil && strings.Contains(ent[1], "clean Forge merge of `main` (P-57)"), "the Lanes end chain does not list %s as a clean Forge merge of main (P-57)", l.c[:8])
		case m5bvEvidenceOnly(ns, E[:7]):
			c.must(ent != nil && strings.Contains(ent[1], "P-104 (3)"), "the Lanes end chain does not list evidence commit %s (P-104 (3))", l.c[:8])
		default:
			c.failf("commit %s after L is neither a clean Forge merge (%s) nor an evidence-only commit, and the Lanes end chain lists it: %v", l.c[:8], l.why, ent != nil)
		}
	}
	if merged {
		m5bvMergedRest(g, c)
	}
	// Refusals: every lockbusy log of a target on this branch is listed with its
	// P-64 (5) entry (the runs/ directory is shared with other stages).
	lr := s.live.block("Lock refusals (P-64)")
	fs, _ := g.lines("ls-tree", "-r", "--name-only", "HEAD", "--", m5bvRuns)
	ours := map[string]bool{}
	if own, err := g.lines("rev-list", "--first-parent", "HEAD", "--not", "origin/main"); err == nil {
		for _, h := range own {
			ours[h[:7]] = true
		}
	}
	bound, n := 0, 0
	for _, f := range fs {
		b := path.Base(f)
		if !strings.HasPrefix(b, "lockbusy-") || !ours[m5bvNamed(b, `^lockbusy-(?:win|wsl)-([0-9a-f]{7})-`)] {
			continue
		}
		n++
		row := regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(b) + "`.*$").FindString(lr)
		cells := strings.Split(strings.Trim(row, "| "), " | ")
		pid := slices.ContainsFunc(cells, func(x string) bool { return regexp.MustCompile(`^\d+( \(|$)`).MatchString(x) })
		log := slices.ContainsFunc(cells, func(x string) bool { return strings.HasPrefix(x, "`E:\\work\\lanes\\lanerun-") })
		c.must(len(cells) >= 10 && pid && log, "%s has no Lock refusals row with its holder pid and --log", b)
		c.must(len(cells) >= 10 && strings.HasPrefix(cells[len(cells)-1], "held"), "%s's row has no held disposition", b)
		if strings.Contains(b, "-"+E[:7]+"-") && strings.Contains(row, "bound reached") {
			bound++
		}
	}
	rows := regexp.MustCompile("(?m)^\\| `(lockbusy-[^`]+)`").FindAllStringSubmatch(lr, -1)
	for _, r := range rows {
		c.must(slices.Contains(fs, m5bvRuns+r[1]), "the Lock refusals block lists %s, which is not committed", r[1])
	}
	c.must(n == len(rows), "%d lockbusy logs carry a target of this branch, the Lock refusals block lists %d", n, len(rows))
	c.must(bound <= 1, "%d refusals of E are marked bound reached", bound)
}

// launch3Admitted is P-141 (3c) for launch 3's passes: each host's run head H'
// is on the PR head's first-parent chain and every commit after it is a clean
// Forge merge of main. For PR #766 as merged, (3c) is read over H'..d6170e13:
// V = ae15d94f voids launch 3 only as proof of the PR head (P-182 (2)).
func (s *m5bvState) launch3Admitted(g m5bvGit, c *m5bvChk, sum string) {
	fp, _ := g.lines("rev-list", "--first-parent", "HEAD")
	to := "HEAD"
	if m5bvMerged(g) {
		to = m5bvD617
	}
	for _, h := range []string{"Windows", "WSL"} {
		hp := m5bvNamed(sum, "\\*\\*"+h+", launch 3\\*\\* \\(head H `([0-9a-f]{40})`")
		if hp == "" || !slices.Contains(fp, hp) {
			c.failf("%s launch 3's run head %q is not on the PR head's first-parent chain", h, hp)
			continue
		}
		code, _ := g.ancestor(hp, to)
		c.must(code == 0, "%s launch 3's run head %s is not an ancestor of %s", h, hp[:8], to)
		ch, err := m5bvChainTo(g, hp, to)
		if d := m5bvFirstDirty(ch); err != nil {
			c.failf("the chain from %s launch 3's run head: %v", h, err)
		} else if d != nil {
			c.failf("P-141 (3c) voids %s launch 3's pass on %s: %s is not a clean Forge merge of main (%s)", h, hp[:8], d.c[:8], d.why)
		}
	}
}

// m5bvEvidenceOnly: only added lane files of E under runs/, or R100 moves of them
// to runs/interrupted/.
func m5bvEvidenceOnly(ns []string, sha7 string) bool {
	if len(ns) == 0 {
		return false
	}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		switch {
		case len(f) == 2 && f[0] == "A" && strings.HasPrefix(f[1], m5bvRuns) && strings.Contains(path.Base(f[1]), "-"+sha7+"-"):
		case len(f) == 3 && f[0] == "R100" && strings.HasPrefix(f[1], m5bvRuns) && f[2] == m5bvRuns+"interrupted/"+path.Base(f[1]) && strings.Contains(path.Base(f[1]), "-"+sha7+"-"):
		default:
			return false
		}
	}
	return true
}

// m5bvFixes are the (4e) fix entries `<hash>: <file> (A|M), ..., answers ...`
// of the summary, with the package directories each names.
func m5bvFixes(sum string) map[string][]string {
	m := map[string][]string{}
	for _, mm := range regexp.MustCompile("(?m)^- `([0-9a-f]{40}): (.*)`$").FindAllStringSubmatch(sum, -1) {
		for _, f := range regexp.MustCompile(`(src/harness/\S+_test\.go) \([AM]\)`).FindAllStringSubmatch(mm[2], -1) {
			m[mm[1]] = append(m[mm[1]], strings.TrimPrefix(path.Dir(f[1]), "src/harness/"))
		}
		if !strings.Contains(mm[2], "(P-170 (2b))") && len(slices.Compact(slices.Sorted(slices.Values(m[mm[1]])))) > 1 {
			m[mm[1]] = nil
		}
	}
	return m
}

// m5bvX are the summary's packages of X.
func m5bvX(sum string) map[string]bool {
	x := map[string]bool{}
	for _, mm := range regexp.MustCompile(`changed-coverage: github\.com/smartpcr/agent-plugin/src/harness/(\S+) `).FindAllStringSubmatch(sum, -1) {
		x[mm[1]] = true
	}
	return x
}

func m5bvFixOK(g m5bvGit, c string, ns, pkgs []string, x map[string]bool) bool {
	par, _ := g.out("rev-list", "--parents", "-n", "1", c)
	ae, _ := g.out("log", "-1", "--format=%ae", c)
	if len(strings.Fields(par)) != 2 || ae != "forge-engineer@local" || len(pkgs) == 0 {
		return false
	}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		if len(f) != 2 || (f[0] != "A" && f[0] != "M") || !strings.HasSuffix(f[1], "_test.go") {
			return false
		}
		dir := strings.TrimPrefix(path.Dir(f[1]), "src/harness/")
		if !x[dir] || !slices.Contains(pkgs, dir) {
			return false
		}
		src, err := g.out("show", c+":"+f[1])
		if err != nil || regexp.MustCompile(`(?m)^//go:build `).MatchString(src) {
			return false
		}
	}
	return true
}

// summary is the coverage summary block: its two pinned parts and any
// continuation parts, in order.
func (s *m5bvState) summary() string {
	var b strings.Builder
	for _, id := range []int64{7925808981, 7936875069} {
		b.WriteString(s.live.byID[id].Body + "\n")
	}
	for _, c := range m5bvContinuations(s.live.comments) {
		b.WriteString(c.Body + "\n")
	}
	return b.String()
}

func m5bvContinuations(cs []m5bvComment) []m5bvComment {
	var out []m5bvComment
	for _, c := range cs {
		if strings.HasPrefix(c.first(), "**Changed coverage (P-163), continuation part ") {
			out = append(out, c)
		}
	}
	return out
}

func (s *m5bvState) bothLanesRecords(g m5bvGit, c *m5bvChk, marker bool, sum, E string) {
	files, err := g.lines("ls-tree", "-r", "--name-only", "HEAD", "--", m5bvRuns)
	if err != nil {
		c.failf("ls-tree runs: %v", err)
		return
	}
	sha7 := E[:7]
	var lane, outer []string
	for _, f := range files {
		b := path.Base(f)
		if strings.HasPrefix(b, "win-"+sha7+"-") || strings.HasPrefix(b, "wsl-"+sha7+"-") {
			lane = append(lane, f)
		}
		if strings.HasPrefix(b, "lanerun-") && strings.Contains(b, "-"+sha7+"-") && !strings.HasSuffix(b, "-inner.txt") && !strings.Contains(f, "/interrupted/") {
			outer = append(outer, f)
		}
	}
	end := m5bvNamed(sum+s.live.block("Lanes end (P-163)"), `end record (?:win|wsl)-[0-9a-f]{7}-(\d{8}T\d{4}Z)\.txt`)
	if marker {
		s.lanesEnd(g, c, sum, E)
		s.launch3Admitted(g, c, sum)
		c.must(len(lane) > 0, "no lane record of E is committed")
		for _, f := range append(slices.Clone(lane), outer...) {
			st := m5bvNamed(path.Base(f), `-(\d{8}T\d{4}Z)`)
			c.must(end != "" && st <= end, "%s is stamped after the end record %s", path.Base(f), end)
		}
		le := s.live.block("Lanes end (P-163)")
		c.must(strings.Contains(le, m5bvMarker), "the Lanes end (P-163) block does not hold the marker line")
		for _, h := range []string{"Windows", "WSL"} {
			c.must(regexp.MustCompile("(?m)^- "+h+" launch \\d+ outcome: `\\(iii\\) \\d of 3 -> \\(i\\) by P-170 \\(2\\)`").MatchString(sum), "no %s changed-coverage pass by P-170 (2)", h)
		}
		s.settledLines(c, sum)
		m5bvSummaryCites(c, sum, s.live.outBlocks())
		m5bvFloors(g, c, sum, s.live.outBlocks())
		m5bvGoChecks(c, sum, s.live.outBlocks())
		m5bvOwnChecks(g, c, sum, s.live.outBlocks())
	}
	for _, f := range lane {
		txt, err := g.out("show", "HEAD:"+f)
		if err != nil {
			c.failf("%s: %v", f, err)
			continue
		}
		c.must(strings.Contains(txt, "commit: "+E), "%s does not name E on its commit: line", path.Base(f))
		for _, bad := range []string{"TestBuiltinProfilesCompose", "remove its CoverageDebt entry", "(CoverageDebt pin)", "no //dsh:scenario directive"} {
			c.must(!strings.Contains(txt, bad), "%s holds %q", path.Base(f), bad)
		}
	}
	q, qerr := g.out("log", "-1", "--format=%cI", m5bvQ)
	qt, perr := time.Parse(time.RFC3339, q)
	c.must(qerr == nil && perr == nil, "Q %s's committer time %q: %v %v", m5bvQ[:8], q, qerr, perr)
	for _, f := range outer {
		txt, _ := g.out("show", "HEAD:"+f)
		c.must(strings.Contains(txt, `lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`), "%s holds no lock line", path.Base(f))
		c.must(len(regexp.MustCompile(`(?m)^lanerun: acquired after \S+ s`).FindAllString(txt, -1)) == 1, "%s does not hold one acquired line", path.Base(f))
		st, err := time.Parse("20060102T1504Z", m5bvNamed(path.Base(f), `-(\d{8}T\d{4}Z)`))
		if err != nil || st.Before(qt) {
			continue
		}
		// A log written from the rollout queues between its lock and acquired lines.
		_, mid, _ := strings.Cut(txt, `lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`)
		mid, _, _ = strings.Cut(mid, "lanerun: acquired after ")
		c.must(regexp.MustCompile(`(?m)^lanerun: queue \S+ head `).MatchString(mid), "%s: no lanerun: queue <dir> head line before its acquired line", path.Base(f))
		c.must(len(regexp.MustCompile(`(?m)^lanerun: queue state .* lane lock free$`).FindAllString(mid, -1)) == 1, "%s: not exactly one queue state ... lane lock free line", path.Base(f))
		c.must(!regexp.MustCompile(`(?m)(lane lock busy$|^lanerun: not acquired within|^lanerun: queue busy after)`).MatchString(mid), "%s: a busy or not-acquired line before its acquired line", path.Base(f))
	}
	for _, b := range s.live.outBlocks() {
		b.check(c)
	}
	for _, id := range []int64{7925808981, 7936875069} {
		c.must(utf8.RuneCountInString(s.live.byID[id].Body) <= 60000, "summary part %d exceeds 60,000 characters", id)
	}
}

// m5bvSummaryCites reconciles the summary with the output blocks it cites:
// each cited block exists, an `evidence comment N` is one of its parts, a
// quoted exit, character count or sha256sum is its header's, a quoted
// `changed-coverage:` line is a line of the block cited last before it (or,
// after `no `, starts none of its lines), a quoted `ok` line is a line of the
// block cited on its line, a settled or pin-met entry cites only exit-0 blocks,
// and launch 1's diagnostic `go test` of each host is published and quoted.
func m5bvSummaryCites(c *m5bvChk, sum string, blocks map[string]*m5bvOutBlock) {
	const t = `(\*\*Changed coverage output \(P-163\): [^*\n]+\*\*)`
	get := func(title string) *m5bvOutBlock {
		b := blocks[title]
		c.must(b != nil, "the summary cites %s, which no output block holds", title)
		return b
	}
	exit := func(b *m5bvOutBlock) string { return m5bvNamed(b.header, `(?m)^- exit: (\d+)`) }
	for _, m := range regexp.MustCompile(`evidence comment (\d+), `+t).FindAllStringSubmatch(sum, -1) {
		if b := get(m[2]); b != nil {
			id, _ := strconv.ParseInt(m[1], 10, 64)
			c.must(slices.ContainsFunc(b.parts, func(p m5bvComment) bool { return p.ID == id }), "%s: evidence comment %s is none of its parts", m[2], m[1])
		}
	}
	for _, m := range regexp.MustCompile(t+`(?: \(exit |, exit )(\d+)`).FindAllStringSubmatch(sum, -1) {
		if b := get(m[1]); b != nil {
			c.must(exit(b) == m[2], "the summary quotes %s at exit %s, its header at exit %s", m[1], m[2], exit(b))
		}
	}
	titleRe := regexp.MustCompile(t)
	quoteRe := regexp.MustCompile("`(changed-coverage: [^`]*)`")
	for _, q := range quoteRe.FindAllStringSubmatchIndex(sum, -1) {
		line := sum[q[2]:q[3]]
		ts := titleRe.FindAllString(sum[:q[0]], -1)
		if len(ts) == 0 {
			c.failf("the summary quotes %q before citing any output block", line)
			continue
		}
		b := get(ts[len(ts)-1])
		if b == nil {
			continue
		}
		lines := strings.Split(strings.TrimRight(b.text, "\n"), "\n")
		if strings.HasSuffix(sum[:q[0]], "no ") {
			c.must(!slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, line) }), "%s holds a %q line the summary says it lacks", b.title, line)
			continue
		}
		c.must(slices.Contains(lines, line), "the summary quotes %q, which is no line of %s", line, b.title)
	}
	for _, l := range strings.Split(sum, "\n") {
		ts := titleRe.FindAllString(l, -1)
		for _, q := range regexp.MustCompile("`(ok  \t[^`]*)`").FindAllStringSubmatch(l, -1) {
			if len(ts) == 0 {
				c.failf("the summary quotes %q with no output block on its line", q[1])
				continue
			}
			if b := get(ts[0]); b != nil {
				c.must(slices.Contains(strings.Split(b.text, "\n"), q[1]), "the summary quotes %q, which is no line of %s", q[1], b.title)
			}
		}
		if regexp.MustCompile("`(settled|pin met) \\(P-170 \\(2[ab]\\)\\)").MatchString(l) {
			for _, tt := range ts {
				if b := get(tt); b != nil && regexp.MustCompile(` settle-(2a|2b|profile) `).MatchString(tt) {
					c.must(exit(b) == "0", "a settled or pin-met entry rests on %s, exit %s", tt, exit(b))
				}
			}
		}
	}
	// Launch 1's (iii) diagnostic: one `go test` of each host, exit and quotes as published.
	diag := regexp.MustCompile("exited (\\d+) with `([^`]+)`.*Output block: "+t+" \\((\\d+) characters, sha256sum `([0-9a-f]{64})`\\)").FindAllStringSubmatch(sum, -1)
	hosts := map[string]int{}
	for _, m := range diag {
		b := get(m[3])
		if b == nil {
			continue
		}
		h := m5bvNamed(m[3], `: cb92bc5 (windows|linux) go-test internal/\S+ launch 1\*\*$`)
		hosts[h]++
		c.must(h != "", "%s is not a launch 1 go-test block", m[3])
		c.must(exit(b) == m[1] && m[1] != "0", "%s: the summary says exit %s, its header %s", m[3], m[1], exit(b))
		c.must(m5bvNamed(b.header, `(?m)^- characters: (\d+)$`) == m[4] && m5bvNamed(b.header, "(?m)^- sha256sum: `([0-9a-f]{64})`") == m[5], "%s: the summary's characters or sha256sum differ from its header", m[3])
		c.must(strings.Contains(b.text, m[2]), "%s holds no %q", m[3], m[2])
		if f := m5bvNamed(m[0], "\\(`(FAIL<TAB>[^`]*)`\\)"); f != "" {
			c.must(slices.Contains(strings.Split(b.text, "\n"), strings.ReplaceAll(f, "<TAB>", "\t")), "%s holds no line %q", m[3], f)
		}
	}
	c.must(hosts["windows"] == 1 && hosts["linux"] == 1, "launch 1's diagnostic go test blocks by host: %v, want one each", hosts)
}

// m5bvTitleHead is the sha7 run head an output block's title names.
var m5bvTitleHead = regexp.MustCompile(`^\*\*Changed coverage output \(P-163\): ([0-9a-f]{7}) `)

// m5bvFloors: a run head's floor is the one `go` line of src/harness/go.mod at
// that head. Each summary `Floor:` names the floor of its head (R of launches 1
// and 2, H of launch 3), every block command of a head that sets GOTOOLCHAIN
// sets it to that floor, and each settle-go-version block prints it.
func m5bvFloors(g m5bvGit, c *m5bvChk, sum string, blocks map[string]*m5bvOutBlock) {
	floors := map[string]string{}
	floorOf := func(head string) string {
		if f, ok := floors[head[:7]]; ok {
			return f
		}
		mod, err := g.out("show", head+":src/harness/go.mod")
		gl := regexp.MustCompile(`(?m)^go (1\.\d+\.\d+)[ \t]*$`).FindAllStringSubmatch(mod, -1)
		c.must(err == nil && len(gl) == 1, "git show %s:src/harness/go.mod holds %d go lines (%v), want one", head[:7], len(gl), err)
		f := ""
		if len(gl) == 1 {
			f = gl[0][1]
		}
		floors[head[:7]] = f
		return f
	}
	R := m5bvNamed(sum, "R = `([0-9a-f]{40})`")
	H3 := m5bvNamed(sum, "- Settle rounds of launch 3 \\(P-170 \\(2s\\)\\) on H `([0-9a-f]{40})`")
	c.must(R != "" && H3 != "", "the summary names no rerun head R (%q) or launch 3 head H (%q)", R, H3)
	named := map[string]bool{}
	for _, l := range strings.Split(sum, "\n") {
		m := regexp.MustCompile("Floor: `go ?(1\\.\\d+\\.\\d+)`").FindStringSubmatch(l)
		if m == nil {
			continue
		}
		head := m5bvNamed(l, "\\bH `([0-9a-f]{40})`")
		if head == "" && R != "" && strings.Contains(l, "`git show R:src/harness/go.mod`") {
			head = R
		}
		if head == "" {
			c.failf("the summary's floor line names no run head: %q", l)
			continue
		}
		c.must(m[1] == floorOf(head), "the summary's floor go %s for %s is not the go line go %s of its src/harness/go.mod", m[1], head[:7], floorOf(head))
		named[head] = true
	}
	c.must(named[R] && named[H3], "the summary does not name the floor of both R and launch 3's H: %v", named)
	tcRe := regexp.MustCompile(`GOTOOLCHAIN='?go(1\.\d+\.\d+)\b`)
	n := 0
	for title, b := range blocks {
		head := m5bvTitleHead.FindStringSubmatch(title)
		if head == nil {
			c.failf("%s names no run head", title)
			continue
		}
		f := floorOf(head[1])
		for _, m := range tcRe.FindAllStringSubmatch(m5bvNamed(b.header, "(?m)^- command: `(.*)`"), -1) {
			c.must(m[1] == f, "%s sets GOTOOLCHAIN=go%s, not its head's floor go%s", title, m[1], f)
			n++
		}
		if strings.Contains(title, " sv settle-go-version ") {
			// A supervisor block logs the supervised command and its exit, not its output.
			c.must(regexp.MustCompile(`(?m)^lanerun: command .*\bGOTOOLCHAIN=go`+regexp.QuoteMeta(f)+` go version$`).MatchString(b.text) && regexp.MustCompile(`(?m)^lanerun: exit 0$`).MatchString(b.text), "%s does not log go version run under GOTOOLCHAIN=go%s exiting 0", title, f)
		} else if strings.Contains(title, " settle-go-version ") {
			c.must(regexp.MustCompile(`(?m)^go version go`+regexp.QuoteMeta(f)+` `).MatchString(b.text), "%s does not print go version go%s", title, f)
		}
	}
	c.must(n > 0, "no output block command sets GOTOOLCHAIN")
}

// m5bvGoCheckCmd is P-168 (2)'s check of the WSL go before a launch's build.
const m5bvGoCheckCmd = "wsl.exe -d Ubuntu-24.04 -- env PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin sh -c 'command -v go && go version'"

// m5bvGoChecks: each WSL launch from 2 on (P-168 came with plan revision #862,
// after launch 1) has a passed `go check (P-168 (2))` entry quoting P-168
// (2)'s command and citing its go-check block, which ran that command, exited
// 0 and printed `/usr/local/go/bin/go` and a `go version go1.` line; no
// go-check block goes uncited.
func m5bvGoChecks(c *m5bvChk, sum string, blocks map[string]*m5bvOutBlock) {
	gcRe := regexp.MustCompile(`\*\*Changed coverage output \(P-163\): ([0-9a-f]{7}) linux go-check launch (\d+)\*\*`)
	cited := map[string]bool{}
	for _, l := range strings.Split(sum, "\n") {
		m := gcRe.FindStringSubmatch(l)
		if m == nil || !strings.Contains(l, "P-168 (2)") {
			continue
		}
		cited[m[0]] = true
		c.must(strings.Contains(l, "`go check (P-168 (2)): passed`") || strings.Contains(l, "It exited 0 and printed `/usr/local/go/bin/go` and a `go version go1.` line"), "the go check entry citing %s does not record it passed", m[0])
		c.must(strings.Contains(l, "`"+m5bvGoCheckCmd+"`"), "the go check entry citing %s does not quote P-168 (2)'s command", m[0])
		b := blocks[m[0]]
		if b == nil {
			c.failf("the summary cites %s, which no output block holds", m[0])
			continue
		}
		c.must(m5bvNamed(b.header, "(?m)^- command: `([^`]*)`") == m5bvGoCheckCmd, "%s did not run P-168 (2)'s command", m[0])
		c.must(m5bvNamed(b.header, `(?m)^- exit: (\d+)`) == "0", "%s did not exit 0", m[0])
		ls := strings.Split(b.text, "\n")
		c.must(slices.Contains(ls, "/usr/local/go/bin/go"), "%s holds no line /usr/local/go/bin/go", m[0])
		c.must(slices.ContainsFunc(ls, func(s string) bool { return strings.HasPrefix(s, "go version go1.") }), "%s holds no line beginning go version go1.", m[0])
	}
	runRe := regexp.MustCompile(`^\*\*Changed coverage output \(P-163\): ([0-9a-f]{7}) linux run launch (\d+)\*\*$`)
	launches := 0
	for title := range blocks {
		if m := runRe.FindStringSubmatch(title); m != nil && m[2] != "1" {
			launches++
			gc := "**Changed coverage output (P-163): " + m[1] + " linux go-check launch " + m[2] + "**"
			c.must(cited[gc], "WSL launch %s has no passed go check (P-168 (2)) entry citing %s", m[2], gc)
		}
		if gcRe.MatchString(title) {
			c.must(cited[title], "%s is cited by no go check (P-168 (2)) entry", title)
		}
	}
	c.must(launches > 0, "no WSL run block of launch 2 or later")
}

// m5bvOwnChecks: each binary of a package of X that a run block reports failed
// has an own-check block (P-170 (0)) cited in the summary, as has each settle
// (2b) attempt followed by another. Each own-check is rebuilt: its binary's
// top-level `--- FAIL:` lines, panic and build or setup failure counts are the
// run block's; B is an ancestor of H and origin/main; its diff B..H is git's;
// each failing test's defining file is git grep's, outside that diff; and
// `not-own-only (P-170 (0)): yes` holds exactly when every failure is not own.
func m5bvOwnChecks(g m5bvGit, c *m5bvChk, sum string, blocks map[string]*m5bvOutBlock) {
	x := m5bvX(sum)
	const mod = "github.com/smartpcr/agent-plugin/src/harness/"
	want := map[string]bool{}
	njRe := regexp.MustCompile(`(?m)^changed-coverage: \S+ not judged \(test binary ` + regexp.QuoteMeta(mod) + `(\S+)\.test failed\)$`)
	runRe := regexp.MustCompile(`^\*\*Changed coverage output \(P-163\): ([0-9a-f]{7}) (windows|linux) run launch (\d+)\*\*$`)
	for title, b := range blocks {
		if m := runRe.FindStringSubmatch(title); m != nil {
			for _, q := range njRe.FindAllStringSubmatch(b.text, -1) {
				if x[q[1]] {
					want["**Changed coverage output (P-163): "+m[1]+" "+m[2]+" own-check "+q[1]+" launch "+m[3]+"**"] = true
				}
			}
		}
		if m := regexp.MustCompile(`^(.* settle-2b \S+ attempt )(\d+)( launch \d+\*\*)$`).FindStringSubmatch(title); m != nil && m[2] != "1" {
			k, _ := strconv.Atoi(m[2])
			prev := m[1] + strconv.Itoa(k-1) + m[3]
			checked := false
			for _, o := range blocks {
				checked = checked || (strings.Contains(o.title, " own-check ") && strings.Contains(m5bvNamed(o.header, `(?m)^- checks \(P-170 \(0\)\): (.*)$`), prev))
			}
			c.must(checked, "%s follows %s, which no own-check block checks", title, prev)
		}
	}
	c.must(len(want) > 0, "no run block reports a failed binary of a package of X")
	ocRe := regexp.MustCompile(`(?m)^(.*)\n\s*- Own-check block: (\*\*Changed coverage output \(P-163\): [0-9a-f]{7} (?:windows|linux) own-check (\S+) launch \d+\*\*) \(comment (\d+)\)`)
	cited := map[string]bool{}
	for _, m := range ocRe.FindAllStringSubmatch(sum, -1) {
		cited[m[2]] = true
		b := blocks[m[2]]
		if b == nil {
			c.failf("the summary cites %s, which no output block holds", m[2])
			continue
		}
		id, _ := strconv.ParseInt(m[4], 10, 64)
		c.must(slices.ContainsFunc(b.parts, func(p m5bvComment) bool { return p.ID == id }), "%s: comment %s is none of its parts", m[2], m[4])
		c.must(m5bvNamed(b.header, `(?m)^- exit: (\d+)`) == "0", "%s did not exit 0", m[2])
		pkg := m[3]
		chk := regexp.MustCompile("(?m)^- checks \\(P-170 \\(0\\)\\): the binary `" + regexp.QuoteMeta(pkg) + "\\.test` output in (\\*\\*[^*\\n]+\\*\\*) \\(comment (\\d+)\\)$").FindStringSubmatch(b.header)
		H := m5bvNamed(b.header, "(?m)^- run head: `([0-9a-f]{40})`$")
		if chk == nil || H == "" {
			c.failf("%s names no checked binary %s.test output or run head", m[2], pkg)
			continue
		}
		rb := blocks[chk[1]]
		if rb == nil || !strings.HasPrefix(chk[1], "**Changed coverage output (P-163): "+H[:7]+" ") {
			c.failf("%s checks %s, which is no output block of its run head %s", m[2], chk[1], H[:7])
			continue
		}
		rid, _ := strconv.ParseInt(chk[2], 10, 64)
		c.must(slices.ContainsFunc(rb.parts, func(p m5bvComment) bool { return p.ID == rid }), "%s: comment %s is none of %s's parts", m[2], chk[2], chk[1])
		// The binary's output in the run block: its FAIL header to the next result or changed-coverage line.
		rl := strings.Split(rb.text, "\n")
		start := slices.IndexFunc(rl, func(l string) bool {
			return strings.HasPrefix(l, "FAIL ") && strings.HasSuffix(l, ": "+mod+pkg+".test")
		})
		var seg []string
		if start >= 0 {
			for _, l := range rl[start+1:] {
				if regexp.MustCompile(`^(ok|FAIL) +src/harness|^changed-coverage: `).MatchString(l) {
					break
				}
				seg = append(seg, l)
			}
		}
		c.must(start >= 0 && len(seg) > 0, "%s holds no failed output of %s.test", chk[1], pkg)
		var fails, tests []string
		panics, builds := 0, 0
		for _, l := range seg {
			if strings.HasPrefix(l, "--- FAIL: ") {
				fails = append(fails, l)
				tests = append(tests, m5bvNamed(l, `^--- FAIL: (\S+) \(`))
			}
			if strings.HasPrefix(l, "panic:") {
				panics++
			}
			if strings.Contains(l, "[build failed]") || strings.Contains(l, "[setup failed]") {
				builds++
			}
		}
		ol := strings.Split(strings.TrimRight(b.text, "\n"), "\n")
		at := func(prefix string) int {
			return slices.IndexFunc(ol, func(l string) bool { return strings.HasPrefix(l, prefix) })
		}
		i := at("top-level --- FAIL: lines: ")
		c.must(i >= 0 && ol[i] == fmt.Sprintf("top-level --- FAIL: lines: %d", len(fails)) && i+len(fails) < len(ol), "%s's top-level --- FAIL: count is not the %d of %s", m[2], len(fails), chk[1])
		for k, f := range fails {
			c.must(i >= 0 && i+1+k < len(ol) && strings.TrimSpace(ol[i+1+k]) == f, "%s does not list %q from %s", m[2], f, chk[1])
		}
		c.must(slices.Contains(ol, fmt.Sprintf("panic: lines: %d", panics)) && slices.Contains(ol, fmt.Sprintf("[build failed] or [setup failed] lines: %d", builds)), "%s's panic or build/setup counts are not %d, %d of %s", m[2], panics, builds, chk[1])
		mb := at("$ git ") // the merge-base command; B is printed on the next line
		B := ""
		if mb >= 0 && strings.Contains(ol[mb], " merge-base origin/main "+H) && mb+1 < len(ol) {
			B = ol[mb+1]
		}
		if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(B) {
			c.failf("%s prints no merge base B of origin/main and %s", m[2], H[:7])
			continue
		}
		for _, d := range []string{H, "origin/main"} {
			code, err := g.ancestor(B, d)
			c.must(err == nil && code == 0, "%s: B %s is not an ancestor of %s", m[2], B[:8], d)
		}
		diff, err := g.lines("diff", "--name-only", "--no-renames", B, H)
		c.must(err == nil, "git diff %s %s: %v", B[:8], H[:8], err)
		di := slices.IndexFunc(ol, func(l string) bool { return strings.HasSuffix(l, " diff --name-only --no-renames "+B+" "+H) })
		var listed []string
		if di >= 0 {
			for _, l := range ol[di+1:] {
				if strings.HasPrefix(l, "exit: ") {
					break
				}
				listed = append(listed, l)
			}
		}
		c.must(di >= 0 && slices.Equal(listed, diff), "%s's diff B..H is not git's %d paths", m[2], len(diff))
		own := false
		for _, t := range tests {
			defs, err := g.lines("grep", "-l", "-E", "^func "+regexp.QuoteMeta(t)+`\(`, H, "--", "src/harness/"+pkg)
			if err != nil || len(defs) != 1 {
				c.failf("%s: test %s is defined in %d files at %s (%v)", m[2], t, len(defs), H[:7], err)
				continue
			}
			f := strings.TrimPrefix(defs[0], H+":")
			mine := slices.Contains(diff, f)
			own = own || mine
			verdict := "no; not own"
			if mine {
				verdict = "yes; own"
			}
			c.must(slices.Contains(ol, "test "+t+": defined in "+f+"; in the diff B..H: "+verdict), "%s does not classify %s as defined in %s, %s", m[2], t, f, verdict)
			c.must(mine || strings.Contains(m[1], t), "the summary does not record %s as not own beside %s", t, m[2])
		}
		yes := len(fails) > 0 && panics == 0 && builds == 0 && !own
		c.must(ol[len(ol)-1] == "not-own-only (P-170 (0)): "+map[bool]string{true: "yes", false: "no"}[yes], "%s's last line %q is not its rebuilt classification not-own-only %v", m[2], ol[len(ol)-1], yes)
		c.must(!yes || strings.Contains(m[1], "(not own: "), "the summary does not classify %s's failure as not own", m[2])
	}
	for w := range want {
		c.must(cited[w], "a binary of X failed but the summary cites no own-check block %s", w)
	}
}

// settledLines: each package launch 3 left not judged has its settled or pin-met
// line resting on an output block of that host that holds its deciding line.
func (s *m5bvState) settledLines(c *m5bvChk, sum string) {
	blocks := s.live.outBlocks()
	floor := m5bvNamed(sum, "Floor: `go (1\\.\\d+\\.\\d+)`")
	c.must(floor != "", "the summary names no floor")
	// Launch 3's entries: from its settle rounds to its host outcomes.
	l3 := sum
	if i := strings.Index(l3, "- Settle rounds of launch 3"); i >= 0 {
		l3 = l3[i:]
	} else {
		c.failf("the summary holds no settle rounds of launch 3")
	}
	if j := strings.Index(l3, "- Windows launch 3 outcome:"); j >= 0 {
		l3 = l3[:j]
	}
	// P-182 (1): one leading `& 'C:\Windows\System32\wsl.exe'` or
	// `C:\Windows\System32\wsl.exe` token is read as `wsl.exe`, then P-170 (2s)
	// (p4)'s literal prefix applies.
	wslRe := regexp.MustCompile(`^wsl\.exe -d Ubuntu-24\.04 --exec (\S+) lanerun --hold (\d+)m --tree-state \S+ --log \S+ -- (.*)$`)
	wslTok := func(cmd string) string {
		for _, t := range []string{`& 'C:\Windows\System32\wsl.exe' `, `C:\Windows\System32\wsl.exe `} {
			if r, ok := strings.CutPrefix(cmd, t); ok {
				return "wsl.exe " + r
			}
		}
		return cmd
	}
	for _, h := range []string{"windows", "linux"} {
		c.must(strings.Contains(l3, "- "+h+": `toolchain check (P-170 (2h)): passed`"), "%s: no launch 3 toolchain check passed entry", h)
		gv := blocks["**Changed coverage output (P-163): b6cf12a "+h+" settle-go-version launch 3**"]
		c.must(gv != nil && strings.Contains(gv.header, "- exit: 0\n") && regexp.MustCompile(`(?m)^go version go`+regexp.QuoteMeta(floor)+` `).MatchString(gv.text), "%s: no settle-go-version block of launch 3 with exit 0 and go version go%s", h, floor)
		for title, b := range blocks {
			if !strings.Contains(title, " "+h+" settle-2") || !strings.HasSuffix(title, "launch 3**") {
				continue
			}
			cmd := m5bvNamed(b.header, "(?m)^- command: `(.*)`$")
			env := strings.Contains(cmd, "GOWORK=off") && strings.Contains(cmd, "GOTOOLCHAIN=go"+floor)
			if h == "windows" {
				env = strings.HasPrefix(cmd, "$env:GOWORK='off'; $env:GOTOOLCHAIN='go"+floor+"'; ")
			}
			c.must(env, "%s: its command does not set GOWORK=off and GOTOOLCHAIN=go%s", title, floor)
			if h != "linux" {
				continue
			}
			w := "45"
			if strings.Contains(title, " settle-2a ") {
				w = "20"
			}
			m := wslRe.FindStringSubmatch(wslTok(cmd))
			c.must(m != nil && m[2] == w && strings.HasPrefix(m[3], "env PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin "), "%s: its command is not P-170 (2s) (p4)'s supervised form with --hold %sm", title, w)
			swept := m5bvNamed(b.header, `(?m)^- cleanup: tree ended \(swept (\d+)\)$`)
			exit := m5bvNamed(b.header, `(?m)^- exit: (\d+)$`)
			c.must(swept != "", "%s: no cleanup: tree ended line", title)
			sv := blocks[strings.Replace(title, " linux settle-", " linux sv settle-", 1)]
			if sv == nil {
				c.failf("%s: no sv block", title)
				continue
			}
			body, last, _ := strings.Cut(strings.TrimSuffix(sv.text, "\n"), "\nsha256: ")
			c.must(m5bvDigest(body+"\n") == last && !strings.Contains(last, "\n"), "%s: its sv block's sha256: line does not match", title)
			c.must(strings.Contains(sv.text, "lanerun: swept "+swept+" processes\n") && strings.Contains(sv.text, "lanerun: exit "+exit+"\n"), "%s: its sv block lacks swept %s or exit %s", title, swept, exit)
			for _, bad := range []string{"lanerun: tree not emptied:", "lanerun: tree-state error:", "lanerun: set-up error:"} {
				c.must(!strings.Contains(sv.text, bad), "%s: its sv block holds %q", title, bad)
			}
		}
	}
	c.must(strings.Contains(l3, "`supervisor build (P-170 (2s)) launch 3: passed`"), "no supervisor build passed entry for launch 3")
	if b := blocks["**Changed coverage output (P-163): b6cf12a linux settle-supervisor launch 3**"]; b == nil || !strings.Contains(b.header, "- exit: 0\n") || strings.Contains(b.header, "cleanup:") || blocks["**Changed coverage output (P-163): b6cf12a linux sv settle-supervisor launch 3**"] != nil {
		c.failf("launch 3's settle-supervisor block is missing, not exit 0, or has a cleanup: line or sv block")
	}
	rounds := regexp.MustCompile("`round \\d+ \\(P-170 \\(2s\\)\\) linux launch 3: ([a-z ]+)`").FindAllStringSubmatch(l3, -1)
	c.must(len(rounds) > 0, "no round entry of launch 3")
	for _, r := range rounds {
		c.must(r[1] == "clean", "a launch 3 round reads %q", r[1])
	}
	const oc = "**Changed coverage output (P-163): b6cf12a "
	exit0 := func(b *m5bvOutBlock) bool { return b != nil && m5bvNamed(b.header, `(?m)^- exit: (\d+)`) == "0" }
	// cites: the entry names the block by a part's evidence comment, exit 0.
	cites := func(rest, title string) bool {
		m := regexp.MustCompile(`evidence comment (\d+), ` + regexp.QuoteMeta(title) + ` \(exit 0[,)]`).FindStringSubmatch(rest)
		return m != nil
	}
	to2b := map[string]bool{}
	for _, mm := range regexp.MustCompile("(?m)^\\s*- (windows|linux) (internal/\\S+): its profile lists statements \\(evidence comment \\d+, \\*\\*[^*]+\\*\\*\\)").FindAllStringSubmatch(l3, -1) {
		b := blocks[fmt.Sprintf(oc+"%s settle-profile %s launch 3**", mm[1], mm[2])]
		c.must(exit0(b) && strings.HasPrefix(b.text, "mode: set\n") && len(strings.Split(strings.TrimRight(b.text, "\n"), "\n")) > 1, "%s %s: sent to (2b), but its settle-profile block is not exit 0 with statement lines", mm[1], mm[2])
		to2b[mm[1]+" "+mm[2]] = true
	}
	for _, mm := range regexp.MustCompile("(?m)^\\s*- (windows|linux) (internal/\\S+): `(settled|pin met) \\(P-170 \\((2[ab])\\)\\)([^`]*)`(.*)$").FindAllStringSubmatch(l3, -1) {
		h, p, kind, rest := mm[1], mm[2], mm[4], mm[6]
		switch kind {
		case "2a":
			pt := fmt.Sprintf(oc+"%s settle-profile %s launch 3**", h, p)
			at := fmt.Sprintf(oc+"%s settle-2a %s launch 3**", h, p)
			pb, ab := blocks[pt], blocks[at]
			c.must(mm[3] == "settled" && strings.HasPrefix(rest, ". Deciding line `mode: set`"), "%s %s: a (2a) entry that is not settled on the deciding line `mode: set`", h, p)
			c.must(exit0(pb) && pb.text == "mode: set\n" && cites(rest, pt), "%s %s settled (2a) does not cite, at exit 0, a settle-profile block holding only `mode: set`", h, p)
			cmd := ""
			if ab != nil {
				cmd = m5bvNamed(ab.header, "(?m)^- command: `(.*)`$")
			}
			c.must(exit0(ab) && cites(rest, at), "%s %s settled (2a) does not cite its settle-2a go test at exit 0", h, p)
			for _, f := range []string{"-run '^$'", "-covermode=set", "-coverprofile=", " ./" + p + " "} {
				c.must(strings.Contains(cmd, f), "%s: its go test command lacks %q", at, f)
			}
		case "2b":
			c.must(to2b[h+" "+p], "%s %s: a (2b) entry for a package (2a) did not send to (2b)", h, p)
			bt := m5bvNamed(rest, `evidence comment \d+, (\*\*Changed coverage output \(P-163\): b6cf12a \S+ settle-2b \S+ attempt \d+ launch 3\*\*)`)
			b := blocks[bt]
			c.must(bt == fmt.Sprintf(oc+"%s settle-2b %s attempt %s launch 3**", h, p, m5bvNamed(bt, ` attempt (\d+) `)) && b != nil && exit0(b), "%s %s (2b): its entry cites no settle-2b block of its own of exit 0 (%q)", h, p, bt)
			if b == nil {
				continue
			}
			if k, _ := strconv.Atoi(m5bvNamed(bt, ` attempt (\d+) `)); k > 1 {
				prev := blocks[strings.Replace(bt, fmt.Sprintf(" attempt %d ", k), fmt.Sprintf(" attempt %d ", k-1), 1)]
				c.must(prev != nil && !exit0(prev), "%s: attempt %d without a failed attempt %d", bt, k, k-1)
			}
			imp := "github.com/smartpcr/agent-plugin/src/harness/" + p
			re := regexp.MustCompile(`^ok[ \t]+` + regexp.QuoteMeta(imp) + `[ \t]+[0-9.]+s[ \t]+coverage: ([0-9]+\.[0-9])% of statements in ` + regexp.QuoteMeta(imp) + `$`)
			var okl []string
			for _, l := range strings.Split(strings.TrimRight(b.text, "\n"), "\n") {
				if regexp.MustCompile(`^ok[ \t]`).MatchString(l) {
					okl = append(okl, l)
				}
			}
			c.must(len(okl) == 1 && strings.Contains(b.header, "-coverpkg="+imp), "%s: not one ok line, or no -coverpkg=%s", bt, imp)
			if len(okl) != 1 {
				continue
			}
			c.must(strings.Contains(rest, "`"+okl[0]+"`"), "%s %s (2b): its entry does not quote the block's ok line %q", h, p, okl[0])
			m := re.FindStringSubmatch(okl[0])
			c.must(m != nil, "%s: its ok line %q is not of %s", bt, okl[0], imp)
			if m == nil {
				continue
			}
			x, _ := strconv.ParseFloat(m[1], 64)
			c.must(m5bvNamed(mm[5], `own-test figure ([0-9]+\.[0-9])`) == m[1], "%s %s (2b): its entry's own-test figure is not the block's %s", h, p, m[1])
			f, ferr := strconv.ParseFloat(m5bvNamed(mm[5], `>= ([0-9]+(?:\.[0-9])?)`), 64)
			ok := (mm[3] == "settled" && x >= 85.1) || (mm[3] == "pin met" && ferr == nil && x <= 85.0 && x >= f+0.1-1e-9)
			c.must(ok, "%s %s %s (2b): the block's figure %s does not meet it", h, p, mm[3], m[1])
		}
	}
	for k := range to2b {
		c.must(regexp.MustCompile("(?m)^\\s*- "+regexp.QuoteMeta(k)+": `(settled|pin met) \\(P-170 \\(2b\\)\\)").MatchString(l3), "%s was sent to (2b) and has no (2b) entry", k)
	}
	// Every launch-3 entry is settled or pin met, and every package a launch-3
	// run left not judged has one.
	entries := map[string]bool{}
	for _, mm := range regexp.MustCompile("(?m)^\\s*- (windows|linux) (internal/\\S+): `([^`]*)`").FindAllStringSubmatch(l3, -1) {
		c.must(regexp.MustCompile(`^(settled \(P-170 \(2a\)\)|pin met \(P-170 \(2b\)\))`).MatchString(mm[3]), "%s %s: launch 3 entry %q is neither settled nor pin met", mm[1], mm[2], mm[3])
		entries[mm[1]+" "+mm[2]] = true
	}
	for _, h := range []string{"windows", "linux"} {
		run := blocks["**Changed coverage output (P-163): b6cf12a "+h+" run launch 3**"]
		if run == nil {
			c.failf("no %s run block of launch 3", h)
			continue
		}
		for _, mm := range regexp.MustCompile(`(?m)^changed-coverage: github\.com/smartpcr/agent-plugin/src/harness/(\S+) not judged`).FindAllStringSubmatch(run.text, -1) {
			c.must(entries[h+" "+mm[1]], "%s %s was not judged in launch 3's run and has no settled or pin met entry", h, mm[1])
		}
	}
}

func (s *m5bvState) bothLanesHeld() error { return s.chk().err("P-74, P-163") }

// --- P-96 ---

func (s *m5bvState) p96Read() error {
	g, err := s.checkout()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	E := s.e
	gr, _, err := g.run("grep", "-F", "testkit/fakesoffice/cmd/soffice", E, "--", "tools/harness-gate/coverage.go")
	c.must(err == nil && gr == "", "E holds the soffice entry: %q (%v)", gr, err)
	old, err := g.out("rev-parse", "43b525e4^{commit}")
	if err != nil {
		return err
	}
	c.must(E != old && E != m5bvMRepair, "E is 43b525e4 or 5b409f3c")
	code, _ := g.ancestor(old, E)
	c.must(code == 0, "43b525e4 is not an ancestor of E")
	mr := s.live.block("Main repairs (P-96)")
	c.must(strings.Contains(mr, "Case **(i)**") && !strings.Contains(mr, "Case **(ii)**"), "the Main repairs block does not name exactly case (i)")
	m := m5bvNamed(mr, "\\(m\\) = `([0-9a-f]{7,40})")
	c.must(m != "" && strings.HasPrefix(m5bvMRepair, m), "the block's (m) is %q", m)
	lg, _ := g.out("log", "--first-parent", "--no-merges", "--format=%H", "-S", "testkit/fakesoffice/cmd/soffice", old+".."+E, "--", "tools/harness-gate/coverage.go")
	c.must(lg == m5bvMRepair, "the -S log prints %q, want (m)", lg)
	par, _ := g.out("rev-list", "--parents", "-n", "1", m5bvMRepair)
	c.must(len(strings.Fields(par)) == 2, "(m) has %d parents", len(strings.Fields(par))-1)
	ns, _ := g.out("diff", "--numstat", m5bvMRepair+"^", m5bvMRepair)
	c.must(ns == "0\t1\ttools/harness-gate/coverage.go", "(m)'s numstat is %q", ns)
	u0, _ := g.lines("diff", "-U0", m5bvMRepair+"^", m5bvMRepair)
	var del, add int
	for _, l := range u0 {
		switch {
		case strings.HasPrefix(l, "---"), strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			del++
			c.must(strings.Contains(l, "testkit/fakesoffice/cmd/soffice"), "(m) deletes %q", l)
		case strings.HasPrefix(l, "+"):
			add++
		}
	}
	c.must(del == 1 && add == 0, "(m)'s -U0 diff deletes %d and adds %d lines", del, add)
	c.must(strings.Count(mr, "--- PASS") == 6 && regexp.MustCompile(`(?m)^\s*ok\s+github\.com/smartpcr/agent-plugin/tools/harness-gate\s`).MatchString(mr) && strings.Contains(mr, "Exit code: **0**"), "the block's P-93 (1) output is not six --- PASS lines, ok and exit 0")
	code, _ = g.ancestor(m5bvMRepair, E)
	c.must(code == 0, "(m) is not an ancestor of E")
	f312 := s.live.block("Stage 3.12 files (P-85)")
	c.must(regexp.MustCompile("(?m)^- `"+m5bvMRepair+"`.*`tools/harness-gate/coverage\\.go`").MatchString(f312), "the Stage 3.12 files block does not list (m) with coverage.go")
	rec, _, err := g.run("grep", "-n", "-E", "^commit: 43b525e4", "HEAD", "--", m5bvRuns)
	c.must(err == nil && rec == "", "a record names 43b525e4 on its commit: line: %q", rec)
	s.notes = c.bad
	return nil
}

func (s *m5bvState) p96Held() error {
	c := s.chk()
	lanes := s.live.block("Stage 4.2 lanes (P-74)")
	if strings.Contains(lanes, m5bvMarker) {
		c.must(strings.Contains(s.live.block("Lanes end (P-163)"), "soffice figure (P-96 (4)): moved to Stage 17.1 (P-163 (6) (d'))"), "the Lanes end block does not move the soffice figure to Stage 17.1")
	} else {
		c.failf("the lanes block holds no tries-ended marker, and the soffice coverage figure reading of E's records is not built here")
	}
	lr := s.live.block("Lock refusals (P-64)")
	for f, t := range map[string]string{"lockbusy-win-43b525e-20261216T0514Z.txt": "43b525e4", "lockbusy-win-43b525e-20261216T1559Z.txt": "43b525e4", "lockbusy-win-972bac2-20261216T0103Z.txt": "972bac29"} {
		ok := false
		for _, l := range strings.Split(lr, "\n") {
			if strings.Contains(l, f) {
				ok = strings.Contains(l, "`"+t+"`") && !strings.Contains(l, "fabbbe8")
				break
			}
		}
		c.must(ok, "the Lock refusals block does not list %s under %s apart from E", f, t)
	}
	held := m5bvNamed(lr, `\*\*(\d+) held refusals`)
	n := strings.Count(lr, "| `lockbusy-win-fabbbe8-")
	c.must(held != "" && held == strconv.Itoa(n), "E's held refusal count %q is not its %d listed refusals", held, n)
	return c.err("P-96")
}

// --- P-102 ---

func (s *m5bvState) p102Read() error {
	g, err := s.checkout()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	E := s.e
	lanes := s.live.block("Stage 4.2 lanes (P-74)")
	s9, err := g.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Harness Gate Tests Within the Per Iteration Limit")
	if err != nil || len(s9) != 1 {
		return fmt.Errorf("S9 is not one hash: %q (%v)", s9, err)
	}
	for _, a := range []string{s9[0], m5bvMRepair} {
		code, _ := g.ancestor(a, E)
		c.must(code == 0, "%s is not an ancestor of E", a[:8])
	}
	c.must(!strings.HasPrefix(E, "5b409f3c") && !strings.HasPrefix(E, "515c3723"), "E is 5b409f3c or 515c3723")
	ae, _ := g.out("log", "-1", "--format=%ae", E)
	code, _ := g.ancestor(s9[0], E+"^1")
	d, _ := g.out("diff", "--name-only", E+"^1", E)
	c.must(ae == "forge-engineer@local" && code == 0 && d == m5bvDHS51, "E is not G: author %s, S9 on parent 1 exit %d, diff %q", ae, code, d)
	base, _ := g.out("merge-base", "origin/main", E)
	ep, _ := g.out("diff", "--name-only", base, E, "--", "src/harness/internal/tools/endpoint")
	c.must(ep == "", "the endpoint diff prints %q", ep)
	cs, err := g.lines("rev-list", "--first-parent", m5bvMRepair+".."+E)
	if err != nil {
		return err
	}
	var earlier []string
	for i := len(cs) - 1; i >= 0; i-- {
		cm := cs[i]
		ok, _, err := m5bvCleanMerge(g, cm, "")
		if err != nil {
			return err
		}
		short := cm[:8]
		ns, _ := g.lines("diff", "--name-status", cm+"~1", cm)
		switch {
		case ok:
			c.must(strings.Contains(lanes, "`"+short+"`: `ungated (P-57)`"), "clean merge %s is not listed ungated (P-57)", short)
		case m5bvLogCommit(ns, append(earlier, m5bvMRepair[:7])):
			c.must(cm != E && regexp.MustCompile("`"+short+"[0-9a-f]*`: `log commit \\(P-104 \\(5\\)\\)`").MatchString(lanes), "evidence commit %s is not listed log commit (P-104 (5))", short)
		default:
			c.must(regexp.MustCompile("(?m)^\\s*- `"+short+"[0-9a-f]*`: .*Forge result").MatchString(lanes), "commit %s is not listed with its Forge result", short)
			nm, _ := g.lines("rev-list", "--parents", "-n", "1", cm)
			if len(nm) == 1 && len(strings.Fields(nm[0])) == 2 {
				t, _ := g.out("diff", "--name-only", cm+"~1", cm, "--", "tools", "src/harness/internal/tools/endpoint")
				c.must(t == "", "stage commit %s changes %q", short, t)
			}
		}
		earlier = append(earlier, cm[:7])
	}
	c.must(strings.Contains(lanes, "`515c3723`: `ungated (P-57)`"), "515c3723 is not listed ungated (P-57)")
	s.notes = c.bad
	return nil
}

// m5bvLogCommit: only added runs/ files, or R100 archiving moves, whose names
// carry the sha7 of (m) or of an earlier commit of the range.
func m5bvLogCommit(ns []string, shas []string) bool {
	if len(ns) == 0 {
		return false
	}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		var name string
		switch {
		case len(f) == 2 && f[0] == "A" && strings.HasPrefix(f[1], m5bvRuns):
			name = path.Base(f[1])
		case len(f) == 3 && f[0] == "R100" && strings.HasPrefix(f[1], m5bvRuns) && strings.HasPrefix(f[2], m5bvRuns+"interrupted/"):
			name = path.Base(f[1])
		default:
			return false
		}
		if !slices.ContainsFunc(shas, func(s string) bool { return strings.Contains(name, "-"+s+"-") }) {
			return false
		}
	}
	return true
}

func (s *m5bvState) p102Held() error {
	c := s.chk()
	g, err := s.checkout()
	if err != nil {
		return err
	}
	lanes := s.live.block("Stage 4.2 lanes (P-74)")
	E, E7 := s.e, s.e[:7]
	// E's own entry in the chain: its candidate line and the lines under it.
	ls := strings.Split(lanes, "\n")
	ei := slices.IndexFunc(ls, func(l string) bool {
		return regexp.MustCompile("^  - G\\d* = `" + E + "`").MatchString(l)
	})
	var entry string
	if ei < 0 {
		c.failf("the lanes block has no candidate entry for E %s", E[:8])
	} else {
		entry = strings.Join(m5bvSub(ls, ei), "\n")
		c.must(strings.Contains(ls[ei], "**Status: E.** (H) met, (T) met."), "E's entry line does not read **Status: E.** (H) met, (T) met.")
	}
	c.must(regexp.MustCompile("(?m)^\\s*- `build-\\d+-\\d+\\.log` \\(\\d+ lines, SHA-256 `[0-9A-F]{64}`\\): .*`harness-gate: PASSED all 3 gates`; Forge reports the build gate passed").MatchString(entry), "E's entry does not record its build gate passed")
	c.must(regexp.MustCompile("`test-\\d+-\\d+\\.log` \\(\\d+ lines, SHA-256 `[0-9A-F]{64}`\\)[^\n]*\n(?:[^\n]*\n){0,3}[^\n]*green under P-125 \\(1\\) \\(P-129 \\(A2\\)\\)").MatchString(entry), "E's entry has no green under P-125 (1) (P-129 (A2)) attestation under its run")
	// (T) on E is met only by replacement (P-127 (3), P-142 (5)): E's test log ran
	// no tools/harness-gate section, and a passing committed gatetest log of E is
	// named in E's entry.
	c.must(strings.Contains(entry, "(no `tools/harness-gate` section, P-127 (3))"), "E's entry does not record that its test log holds no tools/harness-gate section")
	gt := m5bvNamed(entry, "(?m)^\\s*- \\(T\\) P-52 `tools/harness-gate`: \\*\\*met\\*\\* [^\n]*`(gatetest-"+E7+"-\\d{8}T\\d{4}Z\\.txt)`")
	c.must(gt != "", "E's entry does not record (T) met by a gatetest-%s- log", E7)
	c.must(strings.Contains(entry, "file: `"+m5bvRuns+gt+"`") && strings.Contains(entry, "Verdict: **passing.**") && strings.Contains(entry, "`commit: "+E+"`"), "E's entry does not list %s as committed, passing and of E", gt)
	if gt != "" {
		_, err := g.out("cat-file", "-e", "HEAD:"+m5bvRuns+gt)
		c.must(err == nil, "%s, named in E's entry, is not committed", gt)
	}
	code, _ := g.ancestor(m5bvS43, E)
	c.must(code == 0, "S43 is not an ancestor of E, so (T) is not replaceable by a gatetest log")
	first, _ := g.lines("rev-list", "--first-parent", "--reverse", m5bvMRepair+".."+E)
	var holds string
	for _, cm := range first {
		if code, _ := g.ancestor(m5bvS43, cm); code == 0 {
			holds = cm
			break
		}
	}
	c.must(strings.HasPrefix(holds, m5bvM43), "the first commit after (m) holding S43 is %q, not M43 %s", holds, m5bvM43)
	mb, _ := g.out("merge-base", "origin/main", E)
	td, terr := g.out("diff", "--name-only", mb, E, "--", "tools")
	c.must(terr == nil && td == "", "E's tools diff against its merge base prints %q (%v)", td, terr)
	m5bvGatetest(g, c, E)
	m5bvModcheckRepair(g, c, lanes, E)
	gf := s.live.block("Gate failures outside the diff")
	for _, w := range []string{"(m) `5b409f3c`", "go test -count=1 -timeout 30m", "TestConnectionsBounded", "endpoint_test.go:755", "tools/harness-gate", "not accepted and is not a lane attempt"} {
		c.must(strings.Contains(gf, w), "the Gate failures outside the diff block does not hold %q", w)
	}
	// Every head whose test gate is recorded red has its failure paragraph; each
	// TestConnectionsBounded failure names its head, failing line and retry
	// result, and a head still red after the retry is never E unless covered.
	paras := regexp.MustCompile(`(?m)^\*\*`).Split(gf, -1)
	for _, m := range regexp.MustCompile("(?m)^\\s*- `([0-9a-f]{8,40})`: .*Forge result: test gate red").FindAllStringSubmatch(lanes, -1) {
		short := m[1][:8]
		c.must(slices.ContainsFunc(paras, func(p string) bool { return regexp.MustCompile("^[^\n]*test gate on [^\n]*`" + short).MatchString(p) }), "red head %s has no paragraph in the Gate failures block", short)
	}
	for _, p := range paras {
		if !strings.Contains(p, "--- FAIL: TestConnectionsBounded") {
			continue
		}
		head := m5bvNamed(p, "^[^\n]*test gate on [^`\n]*`([0-9a-f]{7,40})`")
		c.must(head != "" && regexp.MustCompile(`endpoint_test\.go:\d+: `).MatchString(p), "a TestConnectionsBounded failure names no head or failing line")
		passed := regexp.MustCompile(`(?i)passe[sd] on (Forge's normal )?retry`).MatchString(p)
		c.must(passed || strings.Contains(p, "no retry commit was made") || strings.Contains(p, "covered (P-125)"), "the TestConnectionsBounded failure on %s records no retry result", head)
		if !passed && head != "" {
			c.must(!strings.HasPrefix(s.e, head) || strings.Contains(p, "covered (P-125)"), "E %s stayed red on TestConnectionsBounded without covered (P-125)", head)
		}
	}
	return c.err("P-102")
}

// m5bvModcheckRepair is P-126 (3)'s attribution on the range (m)..E. Each own
// commit changes no tools/ or endpoint path. A candidate's committed gatetest
// log that fails modcheck's default-build test calls for a commit listed
// `modcheck repair (P-126 (3))` that changes only src/harness files, with the
// failure's three attributing lines and the `git grep` line quoted in the
// block; with no such failure, no repair is listed.
func m5bvModcheckRepair(g m5bvGit, c *m5bvChk, lanes, E string) {
	own, err := g.lines("rev-list", "--first-parent", "--no-merges", m5bvMRepair+".."+E)
	c.must(err == nil && len(own) > 0, "rev-list --no-merges (m)..E: %q (%v)", own, err)
	for _, cm := range own {
		d, err := g.out("diff", "--name-only", cm+"~1", cm, "--", "tools", "src/harness/internal/tools/endpoint")
		c.must(err == nil && d == "", "own commit %s changes %q (%v)", cm[:8], d, err)
	}
	fs, _ := g.lines("ls-tree", "-r", "--name-only", "HEAD", "--", m5bvRuns)
	testRe := regexp.MustCompile(`(?m)^--- FAIL: (?:TestDefaultBuildHasNoCloudModule|TestDefaultBuildFilterUsesTheRegistry)\b.*$`)
	diagRe := regexp.MustCompile(`(?m)^\s*default_build_test\.go:\d+: .*$`)
	pkgRe := regexp.MustCompile(`(?m)^FAIL\tgithub\.com/smartpcr/agent-plugin/tools/harness-gate/modcheck\b.*$`)
	var failing int
	for _, cd := range regexp.MustCompile("(?m)^  - G\\d* = `([0-9a-f]{40})`").FindAllStringSubmatch(lanes, -1) {
		for _, f := range fs {
			if !strings.HasPrefix(path.Base(f), "gatetest-"+cd[1][:7]+"-") {
				continue
			}
			t, _ := g.out("show", "HEAD:"+f)
			t = m5bvLF(t)
			if !testRe.MatchString(t) && !pkgRe.MatchString(t) {
				continue
			}
			failing++
			for _, l := range []string{testRe.FindString(t), diagRe.FindString(t), pkgRe.FindString(t)} {
				c.must(l != "" && strings.Contains(lanes, "`"+strings.TrimSpace(l)+"`"), "%s fails modcheck, and the block does not quote its attributing line %q", path.Base(f), l)
			}
			c.must(regexp.MustCompile("`git grep[^`]*`[^\n]*default_build_test\\.go").MatchString(lanes), "%s fails modcheck, and the block has no git grep line placing the test in default_build_test.go", path.Base(f))
		}
	}
	repairs := regexp.MustCompile("(?m)^\\s*- `([0-9a-f]{8,40})`: [^\n]*modcheck repair \\(P-126 \\(3\\)\\)").FindAllStringSubmatch(lanes, -1)
	if failing == 0 {
		c.must(len(repairs) == 0 && !strings.Contains(lanes, "modcheck repair (P-126 (3))"), "no candidate's gatetest log fails modcheck, yet the block lists a modcheck repair (P-126 (3))")
		return
	}
	c.must(len(repairs) > 0, "%d candidate gatetest log(s) fail modcheck and no commit is listed modcheck repair (P-126 (3))", failing)
	for _, r := range repairs {
		cm := slices.IndexFunc(own, func(o string) bool { return strings.HasPrefix(o, r[1]) })
		c.must(cm >= 0, "modcheck repair %s is not an own commit of (m)..E", r[1])
		if cm < 0 {
			continue
		}
		d, _ := g.lines("diff", "--name-only", own[cm]+"~1", own[cm])
		c.must(len(d) > 0 && !slices.ContainsFunc(d, func(f string) bool { return !strings.HasPrefix(f, "src/harness/") }), "modcheck repair %s changes %q, not only src/harness files", r[1], d)
	}
}

// m5bvGatetest checks E's committed gatetest log.
func m5bvGatetest(g m5bvGit, c *m5bvChk, E string) {
	fs, _ := g.lines("ls-tree", "-r", "--name-only", "HEAD", "--", m5bvRuns)
	var logs []string
	for _, f := range fs {
		if strings.HasPrefix(path.Base(f), "gatetest-"+E[:7]+"-") {
			logs = append(logs, f)
		}
	}
	c.must(len(logs) > 0, "no gatetest-%s- log is committed", E[:7])
	for _, f := range logs {
		t, _ := g.out("show", "HEAD:"+f)
		ls := strings.Split(strings.TrimRight(m5bvLF(t), "\n"), "\n")
		c.must(strings.Contains(t, "commit: "+E) && strings.Contains(t, "tree: clean") && regexp.MustCompile(`(?m)^ok\s+github\.com/smartpcr/agent-plugin/tools/harness-gate\s`).MatchString(t) && !regexp.MustCompile(`(?m)^(FAIL|panic:)`).MatchString(t) && ls[len(ls)-1] == "exit: 0", "%s is not E's clean green gatetest log", path.Base(f))
	}
}

// --- P-142 ---

func (s *m5bvState) p142Read() error {
	g, err := s.checkout()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	E := s.e
	g2s, _ := g.lines("log", "--first-parent", "--no-merges", "--format=%H", "-S", "Lane evidence base (P-142)", m5bvMRepair[:8]+"..HEAD", "--", m5bvDHS51)
	if len(g2s) != 1 {
		return fmt.Errorf("the -S log prints %q, want one hash", g2s)
	}
	g2 := g2s[0]
	par, _ := g.out("rev-list", "--parents", "-n", "1", g2)
	ae, _ := g.out("log", "-1", "--format=%ae", g2)
	ns, _ := g.out("diff", "--name-status", g2+"^1", g2)
	c.must(len(strings.Fields(par)) == 2 && ae == "forge-engineer@local" && ns == "M\t"+m5bvDHS51, "G2 %s: parents %q, author %s, name-status %q", g2[:8], par, ae, ns)
	const base = "Lane evidence base (P-142): G a88ed931c09f34bb205ac58034ae8719fd13cf8d superseded (its iteration-20 raw test logs are gone), S43 7d3ca8e9e54f36bff8554a5e84fded687a26d28f."
	u0, _ := g.lines("diff", "-U0", g2+"^1", g2)
	var adds, dels []string
	for _, l := range u0 {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			adds = append(adds, l[1:])
		case strings.HasPrefix(l, "-"):
			dels = append(dels, l[1:])
		}
	}
	c.must(len(adds) == 1 && adds[0] == base && len(dels) == 0, "G2's -U0 diff adds %q and removes %q", adds, dels)
	code, _ := g.ancestor(m5bvS43, g2+"^1")
	c.must(code == 0, "S43 is not an ancestor of G2^1")
	mb, _ := g.out("merge-base", "origin/main", g2)
	t, _ := g.out("diff", "--name-only", mb, g2, "--", "tools")
	c.must(t == "", "G2's tools diff prints %q", t)
	gr, _ := g.lines("grep", "-n", "-F", "-e", "Lane evidence base (P-104): ", "-e", "Lane evidence base (P-142): ", "-e", "## Steps", E, "--", m5bvDHS51)
	ok := len(gr) == 3
	if ok {
		var n [3]int
		var txt [3]string
		for i, l := range gr {
			f := strings.SplitN(l, ":", 4)
			n[i], _ = strconv.Atoi(f[2])
			txt[i] = f[3]
		}
		ok = n[1] == n[0]+1 && n[2] == n[0]+2 && strings.HasPrefix(txt[0], "Lane evidence base (P-104): ") && txt[1] == base && txt[2] == "## Steps"
	}
	c.must(ok, "E's base-line grep prints %q", gr)
	code, _ = g.ancestor(g2, E)
	c.must(code == 0 && !strings.HasPrefix(E, "a88ed931"), "G2 is not on E or E is a88ed931")
	fs, _ := g.lines("ls-tree", "-r", "--name-only", "HEAD", "--", m5bvRuns)
	var gs []string
	for _, f := range fs {
		if strings.Contains(path.Base(f), "-a88ed93-") {
			gs = append(gs, path.Base(f))
		}
	}
	c.must(slices.Equal(gs, []string{"gatetest-a88ed93-20261220T0015Z.txt"}), "the files carrying -a88ed93- are %q", gs)
	m5bvGatetest(g, c, E)
	s.notes = c.bad
	return nil
}

func (s *m5bvState) p142Held() error {
	c := s.chk()
	lanes := s.live.block("Stage 4.2 lanes (P-74)")
	c.must(strings.Contains(lanes, "gatetest-a88ed93-20261220T0015Z.txt"), "the block does not name G's gatetest log")
	c.must(strings.Contains(lanes, "`d060d2a8`: `log commit (P-104 (5))`"), "the block does not list d060d2a8 as a log commit")
	ls := strings.Split(lanes, "\n")
	cands := regexp.MustCompile("(?m)^\\s*- `([0-9a-f]{8,40})`: iteration commit \\(iteration \\d+\\), candidate (G\\d*)\\b").FindAllStringSubmatch(lanes, -1)
	c.must(len(cands) > 0, "the chain lists no candidate")
	var e int
	for _, cd := range cands {
		label := cd[2]
		i := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "  - "+label+" = `"+cd[1]) })
		if i < 0 {
			c.failf("candidate %s %s has no entry", label, cd[1][:8])
			continue
		}
		entry := strings.Join(m5bvSub(ls, i), "\n")
		if strings.Contains(ls[i], "**`superseded (P-142)`.**") {
			c.must(strings.Contains(entry, "(H) not judgeable") && !strings.HasPrefix(s.e, cd[1]), "superseded candidate %s is E or has no (H) not judgeable reason", label)
			continue
		}
		isE := strings.Contains(entry, "**Status: E.**")
		if isE {
			e++
			c.must(strings.HasPrefix(s.e, cd[1]), "candidate %s has status E but is not E", label)
		}
		m5bvRunsOf(c, label, ls, i, isE)
	}
	c.must(e == 1, "%d candidate entries have status E", e)
	return c.err("P-142")
}

// m5bvSub is line i with the lines nested under it.
func m5bvSub(ls []string, i int) []string {
	ind := len(ls[i]) - len(strings.TrimLeft(ls[i], " "))
	j := i + 1
	for j < len(ls) && (strings.TrimSpace(ls[j]) == "" || len(ls[j])-len(strings.TrimLeft(ls[j], " ")) > ind) {
		j++
	}
	return ls[i:j]
}

// m5bvRunsOf checks a candidate's recorded raw-log test runs (P-142 (3)). A
// green entry (P-129 (A2b)) names exactly one run, `test-` or `test-retry-`,
// attested green; a `test-` run states no retry log exists, and only a
// `test-retry-` run may carry one `information only: test-<n>-….log
// (P-129 (A2b))` line, with nothing under it and naming no other log. A red
// entry (P-142 (3a)) names two runs; under each it records, independently,
// the go list package count, result-line count, last line and package
// multiset result; exactly one of P-129 (A2)'s attestation and the first
// offending line; each quoted `--- FAIL:` line with an error line and its
// package's `FAIL` line under it; and each failing package's other-run line
// (`ok`, or `FAIL` where the other run failed it too). A red E has its
// multiset equal under both runs.
func m5bvRunsOf(c *m5bvChk, label string, ls []string, i int, isE bool) {
	sub := m5bvSub(ls, i)
	runRe := regexp.MustCompile("^\\s*- `(test(?:-retry)?-\\d+-\\d+\\.log)` \\((\\d+) lines, SHA-256 `([0-9A-F]{64})`")
	infoRe := regexp.MustCompile("^\\s*- information only: `?(test-\\d+-\\d+\\.log)`? \\(P-129 \\(A2b\\)\\)\\.?$")
	type run struct{ name, body string }
	var runs []run
	var build bool
	var info []int
	for k, l := range sub {
		if m := runRe.FindStringSubmatch(l); m != nil {
			body := strings.Join(m5bvSub(sub, k), "\n")
			c.must(regexp.MustCompile(`(?m)\d+ result lines`).MatchString(body) && strings.Contains(body, "Last line: `"), "%s's run %s does not record its result-line count and last line", label, m[1])
			runs = append(runs, run{m[1], body})
		}
		if strings.Contains(l, "information only") {
			c.must(infoRe.MatchString(l), "%s: information-only line not of P-129 (A2b)'s form: %q", label, l)
			c.must(len(m5bvSub(sub, k)) == 1, "%s: lines sit under its information-only line", label)
			info = append(info, k)
		}
		if regexp.MustCompile("^\\s*- `build-\\d+-\\d+\\.log` \\(\\d+ lines, SHA-256 `[0-9A-F]{64}`\\): .*`harness-gate: PASSED all 3 gates`; Forge reports the build gate passed").MatchString(l) {
			build = true
		}
	}
	c.must(build, "%s records no passing build log with its SHA-256", label)
	all := strings.Join(sub, "\n")
	switch len(runs) {
	case 1:
		r := runs[0]
		retry := strings.HasPrefix(r.name, "test-retry-")
		c.must(strings.Contains(r.body, "green under P-125 (1) (P-129 (A2))"), "%s's one run %s is not attested green under P-125 (1) (P-129 (A2))", label, r.name)
		if !retry {
			c.must(strings.Contains(all, "No retry log exists"), "%s names one first run but does not state that no retry log exists", label)
		}
		c.must(len(info) == 0 || (retry && len(info) == 1), "%s: %d information-only line(s) on a %s run", label, len(info), r.name)
		named := regexp.MustCompile("test(?:-retry)?-\\d+-\\d+\\.log").FindAllString(all, -1)
		for _, n := range named {
			c.must(n == r.name || (len(info) == 1 && n == infoRe.FindStringSubmatch(sub[info[0]])[1]), "%s's green entry names raw log %s beside its one run %s", label, n, r.name)
		}
	case 2:
		c.must(strings.HasPrefix(runs[0].name, "test-") && !strings.HasPrefix(runs[0].name, "test-retry-") && strings.HasPrefix(runs[1].name, "test-retry-"), "%s's two runs %s, %s are not a run and its retry", label, runs[0].name, runs[1].name)
		c.must(len(info) == 0, "%s: an information-only line on a red entry", label)
		failRe := regexp.MustCompile("^\\s*- `--- FAIL: [^`]+`$")
		pkgRe := regexp.MustCompile("^\\s*- `FAIL[\\t ]+([a-z0-9./_-]+)(?:[\\t ][^`]*)?`$")
		errRe := regexp.MustCompile("^\\s*- `[\\t ]+\\S[^`]*`$")
		otherRe := regexp.MustCompile("^\\s*- other run: `(ok|FAIL)[\\t ]+([a-z0-9./_-]+)(?:[\\t ][^`]*)?`$")
		fails := make([]map[string]bool, len(runs))
		other := make([]map[string]string, len(runs))
		for ri, r := range runs {
			c.must(regexp.MustCompile(`go list[^\n]*\b\d+ packages`).MatchString(r.body), "%s's red run %s records no go list package count", label, r.name)
			eq := strings.Contains(r.body, "package multiset equal to go list (P-142 (3a))")
			c.must(eq || regexp.MustCompile(`(?i)(missing|duplicate)[^\n]*package`).MatchString(r.body), "%s's red run %s records no package multiset result", label, r.name)
			c.must(!isE || eq, "E's red run %s does not have its package multiset equal to go list", r.name)
			att := strings.Contains(r.body, "no panic, build or setup failure, or kill message (P-129 (A2))")
			off := regexp.MustCompile("first offending line: `[^`]+`").MatchString(r.body)
			c.must(att != off, "%s's red run %s records not exactly one of P-129 (A2)'s attestation and its first offending line", label, r.name)
			fails[ri], other[ri] = map[string]bool{}, map[string]string{}
			rl := strings.Split(r.body, "\n")
			nf := 0
			for k, l := range rl {
				if m := otherRe.FindStringSubmatch(l); m != nil {
					other[ri][m[2]] = m[1]
				}
				if !failRe.MatchString(l) {
					continue
				}
				nf++
				var pkgs []string
				errs := 0
				for _, u := range m5bvSub(rl, k)[1:] {
					if m := pkgRe.FindStringSubmatch(u); m != nil {
						pkgs = append(pkgs, m[1])
					} else if errRe.MatchString(u) {
						errs++
					}
				}
				c.must(errs > 0, "%s's red run %s quotes %s with no error line under it", label, r.name, strings.TrimSpace(l))
				c.must(len(pkgs) == 1, "%s's red run %s quotes %s with %d package FAIL lines under it, want one", label, r.name, strings.TrimSpace(l), len(pkgs))
				for _, p := range pkgs {
					fails[ri][p] = true
				}
			}
			c.must(nf > 0 || off, "%s's red run %s quotes no --- FAIL: line and no first offending line", label, r.name)
		}
		// Each failing package's other-run line: `ok` where the other run passed it, `FAIL` where it failed in both.
		for ri, r := range runs {
			for p := range fails[ri] {
				st, ok := other[ri][p]
				c.must(ok, "%s's red run %s quotes no other-run line of its failing package %s", label, r.name, p)
				c.must(!ok || (st == "FAIL") == fails[1-ri][p], "%s's red run %s quotes the other run's %s line of %s, which run %s contradicts", label, r.name, st, p, runs[1-ri].name)
			}
			for p := range other[ri] {
				c.must(fails[ri][p], "%s's red run %s quotes an other-run line of %s, which it did not fail", label, r.name, p)
			}
		}
	default:
		c.failf("%s names %d test runs", label, len(runs))
	}
}

// --- P-175 ---

type m5bvPin struct{ id, created, digest string }

// m5bvPinLine is P-175's *Pinned evidence* line of the committed plan.
func m5bvPinLine() (string, error) {
	root, err := m5clRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M5", "implementation-plan.md"))
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(m5bvLF(string(b)), "\n") {
		if strings.Contains(l, "Pinned evidence.** Read on 2026-12-22") {
			return l, nil
		}
	}
	return "", errors.New("the plan holds no P-175 Pinned evidence line")
}

// m5bvPins reads P-175 *Pinned evidence*'s 23 output-comment entries.
func m5bvPins() ([]m5bvPin, error) {
	l, err := m5bvPinLine()
	if err != nil {
		return nil, err
	}
	var out []m5bvPin
	for _, m := range regexp.MustCompile("`(\\d{10})` (\\d{4}-\\d\\d-\\d\\dT\\d\\d:\\d\\d:\\d\\dZ) `([0-9a-f]{64})`").FindAllStringSubmatch(l, -1) {
		out = append(out, m5bvPin{m[1], m[2], m[3]})
	}
	return out, nil
}

// m5bvSumPins are the pinned summary parts: part 1's updated_at and digest, and
// part 2's created_at, character count and digest.
type m5bvSumPins struct {
	p1Updated, p1Digest, p2Created, p2Digest string
	p2Chars                                  int
}

func m5bvSummaryPins() (m5bvSumPins, error) {
	l, err := m5bvPinLine()
	if err != nil {
		return m5bvSumPins{}, err
	}
	m := regexp.MustCompile("`7925808981`, `updated_at` (\\S+Z), digest `([0-9a-f]{64})`; and `7936875069`, `created_at` (\\S+Z), `updated_at` \\S+Z \\(the \\*Deviation\\* entry\\), ([0-9,]+) characters ending in one newline, digest `([0-9a-f]{64})`").FindStringSubmatch(l)
	if m == nil {
		return m5bvSumPins{}, errors.New("the Pinned evidence line does not pin the two summary parts")
	}
	n, err := strconv.Atoi(strings.ReplaceAll(m[4], ",", ""))
	return m5bvSumPins{m[1], m[2], m[3], m[5], n}, err
}

// m5bvRound is one settle round of launch 3 as the summary records it.
type m5bvRound struct {
	n            int
	lo, hi       int64
	start, wEnd  string
	pubLo, pubHi string
}

// m5bvRounds reads rounds 1 and 2 of launch 3 from the summary's part 2: the
// start, the block range and count, the later wrapper end and the publishing
// window.
func m5bvRounds(p2 string) (map[int]*m5bvRound, error) {
	rs := map[int]*m5bvRound{}
	get := func(k string) *m5bvRound {
		n, _ := strconv.Atoi(k)
		if rs[n] == nil {
			rs[n] = &m5bvRound{}
		}
		return rs[n]
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*- Round (\d) (?:\(\(2b\) attempt 1\) )?started (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)`).FindAllStringSubmatch(p2, -1) {
		get(m[1]).start = m[2]
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*- Reading of round (\d): (\d+) blocks in comments (\d+) to (\d+)\.`).FindAllStringSubmatch(p2, -1) {
		r := get(m[1])
		r.n, _ = strconv.Atoi(m[2])
		r.lo, _ = strconv.ParseInt(m[3], 10, 64)
		r.hi, _ = strconv.ParseInt(m[4], 10, 64)
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*- \(u2\) for round (\d): its wrappers ended at (\d\d:\d\d:\d\dZ) \(WSL\) and (\d\d:\d\d:\d\dZ) \(Windows\), and it was read and published in the same iteration \([^)]*?(\d\d:\d\d:\d\dZ) to (\d\d:\d\d:\d\dZ)\)`).FindAllStringSubmatch(p2, -1) {
		r := get(m[1])
		r.wEnd, r.pubLo, r.pubHi = max(m[2], m[3]), m[4], m[5]
	}
	for _, k := range []int{1, 2} {
		r := rs[k]
		if r == nil || len(r.start) < 11 || r.n == 0 || r.wEnd == "" {
			return nil, fmt.Errorf("the summary does not record round %d of launch 3 in full", k)
		}
		day := r.start[:11]
		r.wEnd, r.pubLo, r.pubHi = day+r.wEnd, day+r.pubLo, day+r.pubHi
	}
	return rs, nil
}

func m5bvDigest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (s *m5bvState) p175Given() error {
	lv, err := m5bvReadLive()
	if err != nil {
		return err
	}
	s.live = lv
	pins, err := m5bvPins()
	if err != nil {
		return err
	}
	if len(pins) != 23 {
		return fmt.Errorf("P-175 pins %d output comments, want 23", len(pins))
	}
	return nil
}

func (s *m5bvState) p175Listed() error {
	pins, _ := m5bvPins()
	sp, err := m5bvSummaryPins()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	all := map[string]m5bvComment{}
	for _, cm := range s.live.comments {
		all[strconv.FormatInt(cm.ID, 10)] = cm
	}
	p1, p2 := all["7925808981"], all["7936875069"]
	rounds, err := m5bvRounds(p2.Body)
	if err != nil {
		c.failf("%v", err)
		rounds = map[int]*m5bvRound{}
	}
	var pinned []m5bvComment
	inRound := map[int][]m5bvComment{}
	for _, p := range pins {
		cm, ok := all[p.id]
		if !ok {
			c.failf("pinned comment %s is not listed", p.id)
			continue
		}
		pinned = append(pinned, cm)
		c.must(cm.UpdatedAt == cm.CreatedAt && cm.CreatedAt == p.created && m5bvDigest(cm.Body) == p.digest, "pinned comment %s: created %s updated %s digest %s, pinned %s %s", p.id, cm.CreatedAt, cm.UpdatedAt, m5bvDigest(cm.Body), p.created, p.digest)
		for k, r := range rounds {
			if cm.ID >= r.lo && cm.ID <= r.hi {
				inRound[k] = append(inRound[k], cm)
			}
		}
	}
	// Launch 3's run outputs, read before round 1 started.
	var runEnd string
	for _, cm := range s.live.comments {
		if regexp.MustCompile(`^\*\*Changed coverage output \(P-163\): b6cf12a (windows|linux) run launch 3\*\*`).MatchString(cm.first()) {
			runEnd = max(runEnd, cm.CreatedAt)
		}
	}
	c.must(runEnd != "", "no run output block of launch 3 is listed")
	prevEnd := runEnd
	for _, k := range []int{1, 2} {
		r := rounds[k]
		if r == nil {
			continue
		}
		bs := inRound[k]
		// Every listed launch-3 output in the round's range is one of its pinned blocks.
		for _, cm := range s.live.comments {
			if cm.ID >= r.lo && cm.ID <= r.hi && strings.Contains(cm.first(), " launch 3**") && !slices.ContainsFunc(bs, func(b m5bvComment) bool { return b.ID == cm.ID }) {
				c.failf("round %d's range holds unpinned block %d", k, cm.ID)
			}
		}
		c.must(len(bs) == r.n, "round %d: %d pinned blocks in comments %d to %d, the summary says %d", k, len(bs), r.lo, r.hi, r.n)
		var lo, hi string
		for _, b := range bs {
			c.must(strings.HasSuffix(b.first(), " launch 3**"), "round %d block %d is not of launch 3", k, b.ID)
			// (d1): no output of the round existed before its later wrapper ended.
			c.must(b.CreatedAt > r.wEnd, "(d1) round %d block %d created %s, not after its wrappers ended %s", k, b.ID, b.CreatedAt, r.wEnd)
			if lo == "" || b.CreatedAt < lo {
				lo = b.CreatedAt
			}
			hi = max(hi, b.CreatedAt)
		}
		c.must(lo == r.pubLo && hi == r.pubHi, "round %d's blocks were created %s to %s, the summary says %s to %s", k, lo, hi, r.pubLo, r.pubHi)
		// (d3): a round starts only after the one before it was published.
		c.must(r.start > prevEnd && r.start < r.wEnd, "(d3) round %d started %s, not after %s and before its wrappers ended %s", k, r.start, prevEnd, r.wEnd)
		prevEnd = hi
	}
	// (d2)
	for _, b := range m5bvOutBlocks(pinned) {
		b.check(c)
	}
	// (d3): (2s) *Order* calls for no attempt 2 and no round 3.
	for _, cm := range s.live.comments {
		f := cm.first()
		c.must(!(strings.Contains(f, " launch 3**") && regexp.MustCompile(` attempt [2-9]\d* launch 3\*\*`).MatchString(f)), "comment %d names a later attempt of launch 3", cm.ID)
	}
	c.must(!regexp.MustCompile(`(?m)Round [3-9] `).MatchString(p2.Body), "the summary records a round 3 of launch 3")
	// (d4) the two summary parts, against the plan's pins.
	c.must(p1.UpdatedAt == sp.p1Updated && m5bvDigest(p1.Body) == sp.p1Digest, "7925808981: updated %s digest %s, pinned %s %s", p1.UpdatedAt, m5bvDigest(p1.Body), sp.p1Updated, sp.p1Digest)
	c.must(p2.CreatedAt == sp.p2Created, "7936875069 created %s, pinned %s", p2.CreatedAt, sp.p2Created)
	c.must(strings.Contains(p1.first(), "part 1 of 2") && strings.Contains(p2.first(), "part 2 of 2"), "the summary parts' first lines do not name part 1 of 2 and part 2 of 2")
	const standing = "Standing (P-175): launch 3's reading of iteration 43 stands; its measurements, host outcomes, action (launch 3): (4) proved and final assessment are kept as recorded."
	r := []rune(p2.Body)
	ok := len(r) > sp.p2Chars
	if ok {
		rest := strings.TrimSuffix(string(r[sp.p2Chars:]), "\n")
		ok = strings.HasSuffix(string(r[:sp.p2Chars]), "\n") && m5bvDigest(string(r[:sp.p2Chars])) == sp.p2Digest && rest == standing
	}
	c.must(ok, "7936875069 is not its pinned %d characters followed directly by the Standing (P-175) line as its last line", sp.p2Chars)
	s.notes = c.bad
	return nil
}

func (s *m5bvState) p175Held() error {
	c := s.chk()
	g, err := s.checkout()
	if err != nil {
		return err
	}
	sp, err := m5bvSummaryPins()
	if err != nil {
		return err
	}
	v, _, _, err := m5bvV(g)
	if err != nil {
		return err
	}
	conts := m5bvContinuations(s.live.comments)
	c.must(!regexp.MustCompile(`(?m)^\*\*Changed coverage \(P-163\), continuation part `).MatchString(s.live.raw), "the description holds a continuation part")
	raw := strings.Split(s.live.raw, "\n")
	at := slices.IndexFunc(raw, func(l string) bool { return strings.HasPrefix(l, "Evidence comment 7936875069: ") })
	c.must(at >= 0, "the description holds no pointer line of 7936875069")
	for j, cm := range conts {
		hd := fmt.Sprintf("**Changed coverage (P-163), continuation part %d (P-175).**", j+1)
		c.must(cm.first() == hd, "continuation %d's first line is %q, want part %d", cm.ID, cm.first(), j+1)
		c.must(j == 0 || cm.CreatedAt >= conts[j-1].CreatedAt, "continuation %d was created before part %d", cm.ID, j)
		c.must(utf8.RuneCountInString(cm.Body) <= 60000, "continuation %d exceeds 60,000 characters", cm.ID)
		c.must(at >= 0 && at+1+j < len(raw) && raw[at+1+j] == fmt.Sprintf("Evidence comment %d: %s", cm.ID, hd), "the pointer line of continuation part %d does not follow directly after the pointer of 7936875069 or of part %d", j+1, j)
	}
	pinned := map[int64]bool{7925808981: true, 7936875069: true}
	pins, _ := m5bvPins()
	for _, p := range pins {
		id, _ := strconv.ParseInt(p.id, 10, 64)
		pinned[id] = true
	}
	later := regexp.MustCompile(`^\*\*Changed coverage (output \(P-163\):|\(P-163\)\.\*\*|\(P-163\), continuation part )`)
	launch := regexp.MustCompile(`launch (\d+)`)
	runRe := regexp.MustCompile(`^\*\*Changed coverage output \(P-163\): ([0-9a-f]{7}) (?:windows|linux) run launch (\d+)\*\*`)
	sum := s.summary()
	heads := map[int]string{3: m5bvNamed(sum, "\\*\\*Windows, launch 3\\*\\* \\(head H `([0-9a-f]{40})`")}
	ks := map[int]bool{}
	for _, cm := range s.live.comments {
		if m := runRe.FindStringSubmatch(cm.first()); m != nil {
			k, _ := strconv.Atoi(m[2])
			if k >= 4 {
				h, err := g.out("rev-parse", m[1]+"^{commit}")
				c.must(err == nil && (heads[k] == "" || heads[k] == h), "launch %d's run head %s is not one commit", k, m[1])
				heads[k] = h
			}
		}
		if pinned[cm.ID] || cm.CreatedAt <= sp.p2Created || !later.MatchString(cm.first()) {
			continue
		}
		k := 0
		if m := launch.FindStringSubmatch(cm.first()); m != nil {
			k, _ = strconv.Atoi(m[1])
		}
		c.must(k != 3, "comment %d of %s names launch 3: %q", cm.ID, cm.CreatedAt, cm.first())
		if k >= 4 {
			ks[k] = true
		}
	}
	first := map[string]bool{}
	if fp, err := g.lines("rev-list", "--first-parent", "HEAD"); err == nil {
		for _, h := range fp {
			first[h] = true
		}
	}
	for k := range ks {
		c.must(v != "none", "a comment is of launch %d though V is none", k)
		rs := regexp.MustCompile(fmt.Sprintf(`(?m)reason \(launch %d\): (.*)$`, k)).FindAllStringSubmatch(sum, -1)
		h := heads[k]
		c.must(len(rs) == 1, "launch %d's entry holds %d reason lines", k, len(rs))
		c.must(h != "" && first[h], "launch %d's run head %q is not on the PR head's first-parent chain", k, h)
		if len(rs) != 1 || h == "" {
			continue
		}
		r1 := regexp.MustCompile(fmt.Sprintf(`^P-141 \(3c\) void of launch %d, V = ([0-9a-f]{7,40})`, k-1)).FindStringSubmatch(rs[0][1])
		r2 := regexp.MustCompile(fmt.Sprintf(`^continuation of launch %d, action \(([23])\)$`, k-1)).FindStringSubmatch(rs[0][1])
		switch {
		case r1 != nil:
			// (r1): V' is the first non-clean commit after launch k-1's run head,
			// listed by GitHub's compare, and launch k runs on V' or later.
			b := heads[k-1]
			if k == 4 {
				b = m5bvB
			}
			ch, err := m5bvChain(g, b)
			d := m5bvFirstDirty(ch)
			c.must(err == nil && d != nil && strings.HasPrefix(d.c, r1[1]), "launch %d's reason names V = %s, the first non-clean commit after %s is %v", k, r1[1], b, d)
			if k == 4 {
				c.must(strings.HasPrefix(v, r1[1]), "launch 4's reason names V = %s, the checkout's V is %s", r1[1], v)
			}
			cmp, err := m5bvGh("api", "repos/"+m5bvRepo+"/compare/"+b+"..."+s.live.head, "--jq", ".commits[].sha")
			c.must(err == nil && regexp.MustCompile(`(?m)^`+r1[1]).MatchString(cmp), "GitHub's compare %s...%s does not list V %s (%v)", b[:8], s.live.head[:8], r1[1], err)
			code, _ := g.ancestor(r1[1], h)
			c.must(code == 0, "launch %d's run head %s is not V %s or later", k, h[:8], r1[1])
		case r2 != nil && k > 4:
			if r2[1] == "3" {
				c.must(h == heads[k-1], "launch %d continues action (3) on %s, not launch %d's run head", k, h[:8], k-1)
			}
		default:
			c.failf("launch %d's reason %q is neither (r1) nor (r2)", k, rs[0][1])
		}
	}
	if v == "none" {
		c.must(len(conts) == 0, "V is none, yet %d continuation parts exist", len(conts))
	}
	// P-182 (2): PR #766 merged with V = ae15d94f, so no launch 4 is made.
	if v == m5bvV182 && m5bvMerged(g) {
		c.must(len(conts) == 0, "PR #766 is merged with V = ae15d94f, yet %d continuation parts exist", len(conts))
		for _, cm := range s.live.comments {
			m := launch.FindStringSubmatch(cm.first())
			if !later.MatchString(cm.first()) || m == nil {
				continue
			}
			k, _ := strconv.Atoi(m[1])
			c.must(k < 4, "PR #766 is merged with V = ae15d94f, yet comment %d is of launch %d: %q", cm.ID, k, cm.first())
		}
	}
	p2 := s.live.byID[7936875069].Body
	le := s.live.block("Lanes end (P-163)")
	c.must(strings.Contains(p2, m5bvLGates) && strings.Contains(p2, "No passing result is claimed for L."), "7936875069 does not hold L's gates and its sentence")
	c.must(strings.Contains(le, m5bvLGates) && strings.Contains(le, "No passing result is claimed for L, and no Forge gate result on a head holding c has been recorded yet."), "the Lanes end block does not hold L's gates and its sentence")
	c.must(strings.Contains(s.live.byID[7925808981].Body, "(b): closed on the operator's note above."), "7925808981 does not hold (b): closed on the operator's note above.")
	for _, l := range strings.Split(p2+"\n"+le, "\n") {
		if strings.Contains(l, "b627c328") && regexp.MustCompile(`(?i)(build|test)[^.;]*\b(passed|green)\b`).MatchString(l) && !strings.Contains(l, "No passing result") {
			c.failf("a line enters a passing Forge result for b627c328: %q", l)
		}
	}
	return c.err("P-175")
}

// --- L (P-175 (4)) ---

func (s *m5bvState) lCheckout() error {
	_, err := m5bvGitCheckout()
	return err
}

func (s *m5bvState) lRead() error {
	g, err := m5bvGitCheckout()
	if err != nil {
		return err
	}
	c := &m5bvChk{}
	code, err := g.ancestor(m5bvL, "HEAD")
	c.must(err == nil && code == 0, "L is not an ancestor of HEAD (exit %d)", code)
	fs, err := g.lines("diff", "--name-only", m5bvL+"^", m5bvL)
	if err != nil {
		return err
	}
	for _, f := range fs {
		c.must(strings.HasSuffix(f, "_test.go"), "L's diff lists %s", f)
	}
	v, why, ch, err := m5bvV(g)
	if err != nil {
		return err
	}
	merged := m5bvMerged(g)
	n := 0
	for _, l := range ch {
		cls := "clean Forge merge of main (P-57)"
		if !l.clean {
			cls = "not a clean Forge merge: " + l.why
			if ok, _ := m5bvReviewFix(g, l.c); merged && ok {
				cls = "review-crew fix (P-182): " + l.why
				n++
			}
		}
		fmt.Printf("    %s: %s\n", l.c, cls)
	}
	fmt.Printf("    V (P-175 (5)) = %s %s\n", v, why)
	if merged {
		// P-182 (3): for PR #766 as merged, V is ae15d94f and the seven from V
		// to 746511d2 are review-crew fixes, never a plan gap.
		c.must(v == m5bvV182, "PR #766 is merged and V is %s, want %s", v, m5bvV182)
		c.must(n == len(m5bvSeven), "%d of P-182's seven are classed review-crew fixes after dc6e4ff6", n)
	}
	s.notes = c.bad
	return nil
}

func (s *m5bvState) lHeld() error { return s.chk().err("P-175 (4)") }

func m5bvLaneSteps(ctx *godog.ScenarioContext, s *m5bvState) {
	ctx.Step(`^the live PR #766 description and a full-history checkout of its head$`, s.liveAndCheckout)
	ctx.Step(`^the P-127 git commands run on that head$`, s.p127Commands)
	ctx.Step(`^S43 is on the head, the branch and every commit after M43 change no tools/ path, S43 added only the two modcheck files, and the lanes block names S43, M43, the empty diff and S44$`, s.p127Held)

	ctx.Step(`^the commit chain from S through M and E to the head and E's lane records are read$`, s.bothLanesRead)
	ctx.Step(`^M brings S as a clean merge, E is G, every commit after E is a clean merge, one of PR #766's seven review-crew fixes \(P-182\), an evidence commit or a listed coverage fix, and E's lane files and coverage passes meet the tries-ended reading$`, s.bothLanesHeld)

	ctx.Step(`^the soffice entry, \(m\) and the Main repairs, Lanes end and Lock refusals blocks are read$`, s.p96Read)
	ctx.Step(`^E holds no soffice entry, \(m\) is the one-line deletion on E's history, the figure is moved to Stage 17\.1 and the three old refusals are not counted for E$`, s.p96Held)

	ctx.Step(`^S9, E and each first-parent commit from \(m\) to E are read$`, s.p102Read)
	ctx.Step(`^S9 and \(m\) are on E, E is G, every merge is listed ungated, every evidence commit is listed as a log commit, E's gates are recorded green and no stage commit changed tools/ or the endpoint package$`, s.p102Held)

	ctx.Step(`^G2 and E's evidence base lines and the runs files are read$`, s.p142Read)
	ctx.Step(`^G2 adds only the P-142 base line above Steps, G has only its gatetest log, the block lists G superseded and E's one green run, and E's gatetest log passed$`, s.p142Held)

	ctx.Step(`^the live PR #766 comments and description with the pinned evidence of P-175$`, s.p175Given)
	ctx.Step(`^every comment is listed and each pinned comment's digest is computed$`, s.p175Listed)
	ctx.Step(`^the pinned comments are unchanged, their rounds and blocks meet \(d1\) to \(d4\), no later launch exists without its reason or after the merged PR's V, and L's gates claim no pass$`, s.p175Held)

	ctx.Step(`^a full-history checkout of PR #766's head with origin/main fetched$`, s.lCheckout)
	ctx.Step(`^L's ancestry and diff are read and each first-parent commit after dc6e4ff6 is classed$`, s.lRead)
	ctx.Step(`^L is on the head, its diff lists only test files, and the first commit that is not a clean Forge merge is reported as V, which for the merged PR is ae15d94f with the seven review-crew fixes after it$`, s.lHeld)
}
