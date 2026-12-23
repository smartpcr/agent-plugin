//go:build e2e

package e2e

import (
	"bytes"
	stdcmp "cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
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

// Stage 13.1 (P-37, P-135): the verdicts of reviews/P-37.md and the row and
// findings record this e2e stage's first commit adds. The row code below is
// P-135 (3a) to (4); the same code judges the merged PR, PR #707's comments
// and the fixture repositories.

const (
	alrTop      = "account_linking_review_recovery_account_linking_security_review"
	alrBranch   = "ws/harness-DSH-M5/phase-account-linking-review-recovery-stage-account-linking-security-review"
	alrSlug     = "smartpcr/agent-plugin"
	alrPkg      = "github.com/smartpcr/agent-plugin/src/harness/"
	alrReview   = "docs/stories/harness-DSH-M5/reviews/P-37.md"
	alrFindings = "docs/stories/harness-DSH-M5/reviews/P-37-findings.md"
	alrEvidence = "docs/stories/harness-DSH-M5/evidence/DH-S-52.md"

	alrHeadF   = "## Findings (P-135 (3))"
	alrHeadC   = "## Post-review commits (P-135 (3))"
	alrHeadRow = "## Security review (P-37)"
	alrHeadOwn = "## Owner defaults (M2-C-4)"
)

// ---- git ----

// alrGit runs git in dir; its output is raw, so a CRLF in a record shows.
type alrGit struct {
	dir string
	env []string
	in  string // git's standard input
}

func (g alrGit) run(args ...string) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotepath=off"}, args...)...)
	cmd.Dir, cmd.Env = g.dir, fsdEnv(ldrGitEnv(), g.env...)
	cmd.Stdin = strings.NewReader(g.in)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ctx.Err() == nil {
		return ee.ExitCode(), so.String(), fmt.Errorf("git %s: exit %d\n%s", strings.Join(args, " "), ee.ExitCode(), fsdTail(se.String(), 10))
	}
	if err != nil {
		return -1, so.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return 0, so.String(), nil
}

func (g alrGit) out(args ...string) (string, error) {
	_, out, err := g.run(args...)
	return out, err
}

func (g alrGit) line(args ...string) (string, error) {
	out, err := g.out(args...)
	return strings.TrimSpace(out), err
}

func (g alrGit) lines(args ...string) ([]string, error) {
	out, err := g.out(args...)
	return fsdLines(out), err
}

// yes is a git question answered by exit 0 or 1.
func (g alrGit) yes(args ...string) (bool, error) {
	code, _, err := g.run(args...)
	if code == 0 || code == 1 {
		err = nil
	}
	return code == 0, err
}

func (g alrGit) changed(a, b string, specs ...string) ([]string, error) {
	return g.lines(append([]string{"diff", "--name-only", a, b, "--"}, specs...)...)
}

func alr7(sha string) string { return sha[:min(7, len(sha))] }

// ---- the review file ----

type alrCite struct {
	path string
	line int
	text string
}

type alrItem struct {
	k            int
	verdict, at  string
	cites        []alrCite
	named        []string          // tests its citations name
	events       map[string]string // test to package directory, from its pass events
	firstVerdict bool              // the verdict is the section's first line
}

type alrReviewDoc struct {
	items []alrItem
	spec  []string
}

var (
	alrItemRE    = regexp.MustCompile(`^## Item \((\d+)\)$`)
	alrVerdictRE = regexp.MustCompile(`^P-37 item \((\d+)\): (pass|fail) at ([0-9a-f]{40})$`)
	alrCiteRE    = regexp.MustCompile("^\\d+\\. `([^`:]+):(\\d+)` (\\S.*)$")
	alrTestRE    = regexp.MustCompile(`\bTest[A-Z]\w*`)
)

func alrParseReview(text string) (*alrReviewDoc, error) {
	d := &alrReviewDoc{}
	var it *alrItem
	inSpec, first := false, false
	for i, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "## "):
			it, inSpec = nil, l == "## Review pathspec"
			if m := alrItemRE.FindStringSubmatch(l); m != nil {
				k, _ := strconv.Atoi(m[1])
				d.items = append(d.items, alrItem{k: k, events: map[string]string{}})
				it, first = &d.items[len(d.items)-1], true
			} else if !inSpec {
				return nil, fmt.Errorf("line %d: unknown section %q", i+1, l)
			}
		case strings.TrimSpace(l) == "":
		case inSpec:
			d.spec = append(d.spec, l)
		case it == nil:
			return nil, fmt.Errorf("line %d stands outside every section: %q", i+1, l)
		default:
			if m := alrVerdictRE.FindStringSubmatch(l); m != nil {
				if it.verdict != "" || m[1] != strconv.Itoa(it.k) {
					return nil, fmt.Errorf("line %d: a second or misplaced verdict in Item (%d): %q", i+1, it.k, l)
				}
				it.verdict, it.at, it.firstVerdict = m[2], m[3], first
			} else if m := alrCiteRE.FindStringSubmatch(l); m != nil {
				n, _ := strconv.Atoi(m[2])
				it.cites = append(it.cites, alrCite{m[1], n, m[3]})
				it.named = append(it.named, alrTestRE.FindAllString(m[3], -1)...)
			} else {
				var e struct{ Action, Package, Test string }
				if json.Unmarshal([]byte(l), &e) != nil || e.Action != "pass" || e.Test == "" || !strings.HasPrefix(e.Package, alrPkg) {
					return nil, fmt.Errorf("line %d is no verdict, citation or pass event: %q", i+1, l)
				}
				it.events[e.Test] = "src/harness/" + strings.TrimPrefix(e.Package, alrPkg)
			}
			first = false
		}
	}
	return d, nil
}

// alrReviewed is the commit the verdicts name; r is the first commit after it
// on h's first-parent chain that writes the review file.
func alrReviewed(g alrGit, h string) (p, r string, err error) {
	text, err := g.out("show", h+":"+alrReview)
	if err != nil {
		return "", "", err
	}
	for _, l := range strings.Split(text, "\n") {
		if m := alrVerdictRE.FindStringSubmatch(l); m != nil {
			p = m[3]
			break
		}
	}
	if p == "" {
		return "", "", fmt.Errorf("%s at %s has no verdict line", alrReview, alr7(h))
	}
	chain, err := g.lines("rev-list", "--first-parent", "--no-merges", "--reverse", p+".."+h)
	if err != nil {
		return "", "", err
	}
	for _, x := range chain {
		if n, err := g.changed(x+"^", x, alrReview); err != nil {
			return "", "", err
		} else if len(n) > 0 {
			return p, x, nil
		}
	}
	return "", "", fmt.Errorf("no commit of %s..%s writes %s", alr7(p), alr7(h), alrReview)
}

// ---- findings, replies and post-review commits (P-135 (3a) to (3d)) ----

type alrComment struct {
	ID      int64     `json:"id"`
	Body    string    `json:"body"`
	Created time.Time `json:"created_at"`
}

type alrFinding struct {
	id    int64
	loc   string // <path>:<line>
	reply int64  // 0: none
	fixes []string
	class string // reviewed-file or other
}

type alrCommit struct {
	sha, email, when string
	paths            []string
	touches          bool
	finding          int64 // the finding whose reply it belongs to; 0: unpaired
}

// alrFixSpec is the fix pathspec and the review file (P-135 (3a)).
func alrFixSpec(files []string) []string {
	spec := append(slices.Clone(files), alrReview)
	for _, f := range files {
		if s := ":(glob)" + path.Dir(f) + "/*_test.go"; !slices.Contains(spec, s) {
			spec = append(spec, s)
		}
	}
	return spec
}

// alrTouches reports whether a finding's path is in the fix pathspec or is the
// review file.
func alrTouches(files []string, name string) bool {
	return name == alrReview || slices.Contains(files, name) ||
		strings.HasSuffix(name, "_test.go") && slices.ContainsFunc(files, func(f string) bool { return path.Dir(f) == path.Dir(name) })
}

func alrPostReview(g alrGit, r, h string, files []string) ([]alrCommit, error) {
	shas, err := g.lines("rev-list", "--first-parent", "--no-merges", "--reverse", r+".."+h)
	if err != nil {
		return nil, err
	}
	var cs []alrCommit
	for _, x := range shas {
		meta, err := g.line("log", "-1", "--format=%ae%n%cI", x)
		if err != nil {
			return nil, err
		}
		c := alrCommit{sha: x}
		c.email, c.when, _ = strings.Cut(meta, "\n")
		st, err := g.lines("diff", "--name-status", x+"^", x)
		if err != nil {
			return nil, err
		}
		for _, l := range st {
			c.paths = append(c.paths, strings.Split(l, "\t")[1:]...)
		}
		n, err := g.changed(x+"^", x, alrFixSpec(files)...)
		if err != nil {
			return nil, err
		}
		c.touches = len(n) > 0
		cs = append(cs, c)
	}
	return cs, nil
}

var alrFindingRE = regexp.MustCompile("^`([^`]*:\\d+)` \u2014 ")

// alrPair reads the findings of the comments created at or before merged,
// gives each commit to the first reply created at or after its committer time
// and classes each finding. It reads no author.
func alrPair(comments []alrComment, merged time.Time, commits []alrCommit, files []string) ([]alrFinding, []alrCommit, error) {
	cs := slices.DeleteFunc(slices.Clone(comments), func(c alrComment) bool { return c.Created.After(merged) })
	slices.SortStableFunc(cs, func(a, b alrComment) int {
		return stdcmp.Or(a.Created.Compare(b.Created), stdcmp.Compare(a.ID, b.ID))
	})
	first := func(c alrComment) string {
		l, _, _ := strings.Cut(c.Body, "\n")
		return strings.TrimSuffix(l, "\r")
	}
	var fs []alrFinding
	var replies []alrComment
	for _, c := range cs {
		m := alrFindingRE.FindStringSubmatch(first(c))
		if m == nil {
			continue
		}
		f := alrFinding{id: c.ID, loc: m[1]}
		if i := slices.IndexFunc(cs, func(x alrComment) bool { return strings.HasPrefix(first(x), "> Re: "+f.loc+" \u2014 ") }); i >= 0 {
			f.reply = cs[i].ID
			replies = append(replies, cs[i])
		}
		fs = append(fs, f)
	}
	slices.SortStableFunc(replies, func(a, b alrComment) int { return a.Created.Compare(b.Created) })
	out := slices.Clone(commits)
	for i := range out {
		at, err := time.Parse(time.RFC3339, out[i].when)
		if err != nil {
			return nil, nil, err
		}
		j := slices.IndexFunc(replies, func(r alrComment) bool { return !r.Created.Before(at) })
		if j < 0 {
			continue
		}
		for k := range fs {
			if fs[k].reply == replies[j].ID {
				fs[k].fixes = append(fs[k].fixes, out[i].sha)
				if out[i].finding == 0 {
					out[i].finding = fs[k].id
				}
			}
		}
	}
	for k := range fs {
		fs[k].class = "other"
		fixed := slices.ContainsFunc(out, func(c alrCommit) bool { return c.touches && slices.Contains(fs[k].fixes, c.sha) })
		if fixed || alrTouches(files, fs[k].loc[:strings.LastIndex(fs[k].loc, ":")]) {
			fs[k].class = "reviewed-file"
		}
	}
	return fs, out, nil
}

// ---- the findings record (P-135 (4)) ----

// alrEntry is one expected record line: its fields in the groups (4) (e)
// compares, pairing, class and the others.
type alrEntry struct{ id, line, pair, class, rest string }

var (
	alrFindingLine = regexp.MustCompile("^(\\d+) (`[^`]*:\\d+`) (reviewed-file|other) (reply (?:\\d+|none) fixes (?:[0-9a-f]{7}(?:,[0-9a-f]{7})*|none))$")
	alrCommitLine  = regexp.MustCompile(`^([0-9a-f]{7}) (\S+ \S+) (paired \d+|unpaired) (reviewed-files (?:yes|no))((?: .*)?)$`)
)

func alrFindingEntry(l string) (alrEntry, bool) {
	m := alrFindingLine.FindStringSubmatch(l)
	if m == nil {
		return alrEntry{}, false
	}
	return alrEntry{m[1], l, m[4], m[3], m[2]}, true
}

func alrCommitEntry(l string) (alrEntry, bool) {
	m := alrCommitLine.FindStringSubmatch(l)
	if m == nil {
		return alrEntry{}, false
	}
	return alrEntry{m[1], l, m[3], m[4], m[2] + m[5]}, true
}

type alrSection struct {
	name, head string
	parse      func(string) (alrEntry, bool)
	want       []alrEntry // none: the section holds the line "none"
}

func alrSections(fs []alrFinding, cs []alrCommit) ([2]alrSection, error) {
	s := [2]alrSection{{"findings", alrHeadF, alrFindingEntry, nil}, {"commits", alrHeadC, alrCommitEntry, nil}}
	add := func(i int, l string) error {
		e, ok := s[i].parse(l)
		if !ok {
			return fmt.Errorf("the expected line %q does not match P-135 (4)'s format", l)
		}
		s[i].want = append(s[i].want, e)
		return nil
	}
	for _, f := range fs {
		reply, fixes := "none", "none"
		if f.reply != 0 {
			reply = strconv.FormatInt(f.reply, 10)
		}
		if len(f.fixes) > 0 {
			var short []string
			for _, x := range f.fixes {
				short = append(short, alr7(x))
			}
			fixes = strings.Join(short, ",")
		}
		if err := add(0, fmt.Sprintf("%d `%s` %s reply %s fixes %s", f.id, f.loc, f.class, reply, fixes)); err != nil {
			return s, err
		}
	}
	for _, c := range cs {
		// P-135 (4) writes the finding's id as <comment id> and a reply's as
		// <reply id>, so a commit is paired to its finding's id.
		pair, yes := "unpaired", "no"
		if c.finding != 0 {
			pair = fmt.Sprintf("paired %d", c.finding)
		}
		if c.touches {
			yes = "yes"
		}
		if err := add(1, strings.TrimRight(fmt.Sprintf("%s %s %s %s reviewed-files %s %s", alr7(c.sha), c.email, c.when, pair, yes, strings.Join(c.paths, "; ")), " ")); err != nil {
			return s, err
		}
	}
	return s, nil
}

func alrRecord(s [2]alrSection) string {
	var parts []string
	for _, x := range s {
		b := x.head + "\n"
		for _, e := range x.want {
			b += e.line + "\n"
		}
		if len(x.want) == 0 {
			b += "none\n"
		}
		parts = append(parts, b)
	}
	return strings.Join(parts, "\n")
}

// alrRecordTokens is (4) (e): every difference of the record got from the
// expected record, in the plan's order. A line that does not match its
// section's format names no entry.
func alrRecordTokens(got string, want [2]alrSection) []string {
	var toks, unknown, heads []string
	seen := [2]map[string][]alrEntry{{}, {}}
	var order [2][]string
	cur, started := -1, false
	for i, l := range strings.Split(got, "\n") {
		l = strings.TrimRight(l, " \t\r")
		if strings.HasPrefix(l, "## ") {
			heads = append(heads, l)
			cur = slices.IndexFunc(want[:], func(s alrSection) bool { return s.head == l })
			started = started || cur >= 0
			continue
		}
		if l == "" || !started {
			continue
		}
		known := false
		if cur >= 0 {
			e, ok := want[cur].parse(l)
			if l == "none" {
				e, ok = alrEntry{id: "none-" + want[cur].name}, true
			}
			if len(want[cur].want) == 0 {
				known = ok && l == "none"
			} else {
				known = ok && slices.ContainsFunc(want[cur].want, func(w alrEntry) bool { return w.id == e.id })
			}
			if known {
				seen[cur][e.id] = append(seen[cur][e.id], e)
				order[cur] = append(order[cur], e.id)
			}
		}
		if !known {
			unknown = append(unknown, fmt.Sprintf("unknown line %d", i+1))
		}
	}
	for i, s := range want {
		entries := s.want
		if len(entries) == 0 {
			entries = []alrEntry{{id: "none-" + s.name}}
		}
		for _, w := range entries {
			g := seen[i][w.id]
			switch {
			case len(g) == 0:
				toks = append(toks, "unlisted "+w.id)
			case len(g) > 1:
				toks = append(toks, "duplicate "+w.id)
			default:
				for _, f := range []struct{ name, got, want string }{
					{"mispaired", g[0].pair, w.pair}, {"misclassed", g[0].class, w.class}, {"misrecorded", g[0].rest, w.rest},
				} {
					if f.got != f.want {
						toks = append(toks, f.name+" "+w.id)
					}
				}
			}
		}
	}
	toks = append(toks, unknown...)
	for i, s := range want {
		once := func(id string) bool { return len(seen[i][id]) != 1 }
		var exp []string
		for _, w := range s.want {
			exp = append(exp, w.id)
		}
		if len(exp) > 0 && !slices.Equal(slices.DeleteFunc(order[i], once), slices.DeleteFunc(exp, once)) {
			toks = append(toks, "misordered "+s.name)
		}
	}
	if !slices.Equal(heads, []string{alrHeadF, alrHeadC}) {
		toks = append(toks, "sections")
	}
	if len(toks) == 0 && got != alrRecord(want) {
		toks = append(toks, "layout")
	}
	return toks
}

// ---- the row (P-135 (4)) ----

// alrCase is one merged review: the PR's commits p, r, h, its squash s, main,
// the e2e branch's first commit c and tip, and the PR's comments.
type alrCase struct {
	g                   alrGit
	files               []string
	p, r, h, s, main, c string
	tip, record         string
	comments            []alrComment
	merged              time.Time
	findings            []alrFinding
	commits             []alrCommit
	want                [2]alrSection
	review              string   // the review file at h
	spec                []string // its review pathspec
	before, after       []string // the tokens (a) to (d) and (f) to (h)
}

func (c *alrCase) read() (err error) {
	if c.review, err = c.g.out("show", c.h+":"+alrReview); err != nil {
		return err
	}
	_, spec, ok := strings.Cut(c.review, "\n## Review pathspec\n")
	if c.spec = fsdLines(spec); !ok || len(c.spec) == 0 {
		return fmt.Errorf("%s at %s has no review pathspec", alrReview, alr7(c.h))
	}
	commits, err := alrPostReview(c.g, c.r, c.h, c.files)
	if err != nil {
		return err
	}
	if c.findings, c.commits, err = alrPair(c.comments, c.merged, commits, c.files); err != nil {
		return err
	}
	c.want, err = alrSections(c.findings, c.commits)
	return err
}

type alrHit struct {
	sha   string
	names []string
}

// hits lists, oldest first, each first-parent commit of the range a..b whose
// diff against its first parent prints a path of specs. It is one git walk:
// main's chain is long and a process per commit outlasts go test's timeout.
func (g alrGit) hits(a, b string, specs ...string) ([]alrHit, error) {
	ls, err := g.lines(append([]string{"log", "--first-parent", "--diff-merges=first-parent", "--reverse", "--name-only", "--format=commit %H", a + ".." + b, "--"}, specs...)...)
	var hs []alrHit
	for _, l := range ls {
		if sha, ok := strings.CutPrefix(l, "commit "); ok {
			hs = append(hs, alrHit{sha: sha})
		} else {
			hs[len(hs)-1].names = append(hs[len(hs)-1].names, l)
		}
	}
	return hs, err
}

// intervening lists (4) (v)'s commits that change the review pathspec: the
// branch's without the post-review commits, then main's up to c^ without the
// squash.
func (c *alrCase) intervening() ([]alrHit, error) {
	branch, err := c.g.hits(c.p, c.h, c.spec...)
	if err != nil {
		return nil, err
	}
	branch = slices.DeleteFunc(branch, func(x alrHit) bool {
		return slices.ContainsFunc(c.commits, func(k alrCommit) bool { return k.sha == x.sha })
	})
	main, err := c.g.hits(c.p, c.c+"^", c.spec...)
	if err != nil {
		return nil, err
	}
	return append(branch, slices.DeleteFunc(main, func(x alrHit) bool { return x.sha == c.s })...), nil
}

// facts gives every token but the record's. read ran before it.
func (c *alrCase) facts() error {
	var why []string
	for k := 1; k <= 5; k++ {
		if !slices.Contains(strings.Split(c.review, "\n"), fmt.Sprintf("P-37 item (%d): pass at %s", k, c.p)) {
			why = append(why, fmt.Sprintf("verdict %d", k))
		}
	}
	diff, err := c.g.changed(c.p, c.tip, c.spec...)
	if err != nil {
		return err
	}
	for _, f := range diff {
		why = append(why, "diff "+f)
	}
	later, err := c.g.changed(c.r, c.h, alrReview)
	if err != nil {
		return err
	}
	if len(later) > 0 {
		why = append(why, "review file changed")
	}
	onMain, err := c.g.yes("merge-base", "--is-ancestor", c.s, c.main)
	if err != nil {
		return err
	}
	same, err := c.g.yes("diff", "--exit-code", "--quiet", c.h, c.s, "--", alrReview)
	if err != nil {
		return err
	}
	if !onMain || !same {
		why = append(why, "squash")
	}
	c.before, why = why, nil
	for _, f := range c.findings {
		if f.class == "reviewed-file" {
			why = append(why, fmt.Sprintf("finding %d", f.id))
		}
	}
	for _, k := range c.commits {
		if k.touches {
			why = append(why, "commit "+alr7(k.sha))
		}
	}
	chain, err := c.intervening()
	if err != nil {
		return err
	}
	for _, x := range chain {
		for _, n := range x.names {
			why = append(why, fmt.Sprintf("changed %s %s", alr7(x.sha), n))
		}
	}
	c.after = why
	return nil
}

// verdict is the text every item of the row reads. facts ran before it.
func (c *alrCase) verdict() string {
	why := slices.Concat(c.before, alrRecordTokens(c.record, c.want), c.after)
	if len(why) == 0 {
		return "pass"
	}
	return "fail (" + strings.Join(why, "; ") + ")"
}

const alrGap = "plan gap to report: P-37 items (1) to (5) read "

// judge compares the row of PR n with the one P-135 (4) gives. gap is the plan
// gap a failed review is reported as, whether or not the row says so.
func (c *alrCase) judge(n int, row string) (gap string, err error) {
	v := c.verdict()
	if v != "pass" {
		gap = alrGap + v
	}
	if want := c.row(n, v); row != want {
		return gap, fmt.Errorf("the row is\n%s\nwant\n%s", row, want)
	}
	if full := malFullSHA.FindAllString(row, -1); !slices.Equal(full, []string{c.p}) {
		return gap, fmt.Errorf("the row names the full commits %q, want p alone", full)
	}
	return gap, nil
}

func (c *alrCase) row(n int, verdict string) string {
	b := fmt.Sprintf("P-37 review of Stage 5.4's files (P-135): reviewer Forge's review crew on #%d (Stage 13.1), verdicts by Stage 13.1's agent in reviews/P-37.md at %s; reviewed commit %s; files: %s",
		n, alr7(c.r), c.p, strings.Join(c.files, ", "))
	for k := 1; k <= 5; k++ {
		b += fmt.Sprintf("; (%d) %s", k, verdict)
	}
	return b + "."
}

// alrRowOf is the one line of the evidence file's P-37 section, which must
// stand directly above the owner defaults.
func alrRowOf(text string) (string, error) {
	if n := strings.Count("\n"+text, "\n"+alrHeadRow+"\n"); n != 1 {
		return "", fmt.Errorf("%s has %d sections %q, want 1", alrEvidence, n, alrHeadRow)
	}
	_, sec, _ := strings.Cut("\n"+text, "\n"+alrHeadRow+"\n")
	body, next, _ := strings.Cut(sec, "\n## ")
	if ls := fsdLines(body); len(ls) != 1 {
		return "", fmt.Errorf("the section %q holds %d lines, want the row alone", alrHeadRow, len(ls))
	} else if !strings.HasPrefix("## "+next, alrHeadOwn+"\n") {
		return "", fmt.Errorf("the section %q is not directly above %q", alrHeadRow, alrHeadOwn)
	} else {
		return ls[0], nil
	}
}

// ---- the merged PR ----

type alrSuite struct {
	once    sync.Once
	err     error
	g       alrGit
	n       int
	s, h    string
	p, r    string
	doc     *alrReviewDoc
	ghReads []string
}

var alr = &alrSuite{}

func (s *alrSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *alrSuite) fetch(n int) (string, error) {
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", n)
	if _, err := s.g.out("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", n, ref), "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return "", fmt.Errorf("fail (preflight: service:git): %w", err)
	}
	return s.g.line("rev-parse", "--verify", "-q", ref+"^{commit}")
}

var alrPRNum = regexp.MustCompile(`\(#(\d+)\)$`)

func (s *alrSuite) setup() error {
	s.g = alrGit{dir: "."}
	top, err := s.g.line("rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:git): %w", err)
	}
	s.g.dir = filepath.FromSlash(top)
	if sh, err := s.g.line("rev-parse", "--is-shallow-repository"); err != nil || sh != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if _, err := s.g.out("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: service:git): %w", err)
	}
	adds, err := s.g.lines("log", "--first-parent", "--reverse", "--diff-filter=A", "--format=%H %s", "origin/main", "--", alrReview)
	if err != nil {
		return err
	}
	if len(adds) == 0 {
		return fmt.Errorf("no commit of origin/main adds %s", alrReview)
	}
	var subject string
	s.s, subject, _ = strings.Cut(adds[0], " ")
	m := alrPRNum.FindStringSubmatch(subject)
	if m == nil {
		return fmt.Errorf("%s added the review file but %q names no PR", alr7(s.s), subject)
	}
	s.n, _ = strconv.Atoi(m[1])
	if s.h, err = s.fetch(s.n); err != nil {
		return err
	}
	if s.p, s.r, err = alrReviewed(s.g, s.h); err != nil {
		return err
	}
	text, err := s.g.out("show", s.h+":"+alrReview)
	if err != nil {
		return err
	}
	fmt.Printf("    | PR #%d: h %s, s %s, p %s, r %s\n", s.n, s.h, alr7(s.s), s.p, alr7(s.r))
	s.doc, err = alrParseReview(text)
	return err
}

func (s *alrSuite) gh(v any, args ...string) error {
	fmt.Printf("    $ gh %s\n", strings.Join(args, " "))
	s.ghReads = append(s.ghReads, strings.Join(args, " "))
	code, out, se, err := ldrExec(2*time.Minute, s.g.dir, ldrGitEnv(), "gh", args...)
	if err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh %s: exit %d %v\n%s", args[0], code, err, fsdTail(se, 10))
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal([]byte(out), v)
}

type alrPR struct {
	State, HeadRefOid, HeadRefName string
	MergedAt                       time.Time
	MergeCommit                    struct{ Oid string }
}

// comments reads PR n and every comment on it.
func (s *alrSuite) comments(n int) (pr alrPR, cs []alrComment, err error) {
	if err = s.gh(nil, "auth", "status"); err != nil {
		return
	}
	if err = s.gh(&pr, "pr", "view", strconv.Itoa(n), "--repo", alrSlug, "--json", "state,headRefOid,headRefName,mergedAt,mergeCommit"); err != nil {
		return
	}
	var pages [][]alrComment
	if err = s.gh(&pages, "api", "--paginate", "--slurp", fmt.Sprintf("repos/%s/issues/%d/comments", alrSlug, n)); err != nil {
		return
	}
	cs = slices.Concat(pages...)
	fmt.Printf("    | PR #%d %s at %s, %d comments\n", n, pr.State, pr.MergedAt.Format(time.RFC3339), len(cs))
	return
}

// firstCommit finds the e2e stage's commit that added the findings record and
// the tip of its branch: HEAD, or the e2e PR's head once main holds its squash.
func (s *alrSuite) firstCommit() (c, tip string, err error) {
	find := func(at string) (string, error) {
		adds, err := s.g.lines("log", "--reverse", "--diff-filter=A", "--format=%H", at, "--", alrFindings)
		if err != nil {
			return "", err
		}
		if len(adds) == 0 {
			return "", fmt.Errorf("no commit up to %s adds %s: the row was never recorded", alr7(at), alrFindings)
		}
		return adds[0], nil
	}
	if tip, err = s.g.line("rev-parse", "HEAD"); err != nil {
		return
	}
	if c, err = find(tip); err != nil {
		return
	}
	merged, err := s.g.yes("merge-base", "--is-ancestor", c, "origin/main")
	if err != nil || !merged {
		return c, tip, err
	}
	subject, err := s.g.line("log", "-1", "--format=%s", c)
	if err != nil {
		return
	}
	m := alrPRNum.FindStringSubmatch(subject)
	if m == nil {
		return c, tip, nil
	}
	n, _ := strconv.Atoi(m[1])
	if tip, err = s.fetch(n); err != nil {
		return
	}
	c, err = find(tip)
	return
}

// ---- scenario steps ----

type alrState struct {
	broken []string            // cited lines not at p
	failed map[string]string   // cited test to what its run at p gave
	hits   map[string][]string // first-parent commit of p..h to the review-pathspec paths it changes
	later  []string
	dir    []string

	pr       alrPR
	kase     *alrCase
	plain    *alrCase // the fixture without the changes to cited files
	status   []string
	row      string
	findings []alrFinding
	commits  []alrCommit
	comments []alrComment

	fix    *alrFixture
	noDiff string
}

func (st *alrState) readCites() error {
	files := map[string][]string{} // none: not at p
	for _, it := range alr.doc.items {
		for _, c := range it.cites {
			ls, read := files[c.path]
			if !read {
				if text, err := alr.g.out("show", alr.p+":"+c.path); err == nil {
					ls = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
				}
				files[c.path] = ls
			}
			if c.line < 1 || c.line > len(ls) || strings.TrimSpace(ls[c.line-1]) == "" {
				st.broken = append(st.broken, fmt.Sprintf("(%d) %s:%d", it.k, c.path, c.line))
				continue
			}
			fmt.Printf("    | (%d) %s:%d %s\n", it.k, c.path, c.line, strings.TrimSpace(ls[c.line-1]))
		}
	}
	return nil
}

// runCited runs each package's cited tests once in a fresh worktree of p.
func (st *alrState) runCited() error {
	st.failed = map[string]string{}
	pkgs := map[string][]string{}
	var dirs []string
	for _, it := range alr.doc.items {
		for t, d := range it.events {
			if !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
			if !slices.Contains(pkgs[d], t) {
				pkgs[d] = append(pkgs[d], t)
			}
		}
	}
	slices.Sort(dirs)
	tmp, err := os.MkdirTemp("", "alr-")
	if err != nil {
		return err
	}
	defer (&ldrSuite{root: alr.g.dir}).removeWorktree(tmp)
	wt := filepath.Join(tmp, "wt")
	if _, err := alr.g.out("worktree", "add", "-q", "--detach", wt, alr.p); err != nil {
		return err
	}
	if err := ldrCleanWorktree(wt, alr.p); err != nil {
		return err
	}
	for _, d := range dirs {
		slices.Sort(pkgs[d])
		args := []string{"-C", "src/harness", "test", "-json", "-count=1", "-run", "^(" + strings.Join(pkgs[d], "|") + ")$", "./" + strings.TrimPrefix(d, "src/harness/")}
		fmt.Printf("    $ GOWORK=off go %s\n", strings.Join(args, " "))
		code, out, se, err := ldrExec(8*time.Minute, wt, ldrGoEnv(), "go", args...)
		if err != nil {
			return err
		}
		last := map[string]string{}
		for _, l := range fsdLines(out) {
			var e struct{ Action, Test string }
			if json.Unmarshal([]byte(l), &e) == nil && slices.Contains([]string{"pass", "fail", "skip"}, e.Action) {
				last[e.Test] = e.Action
			}
		}
		fmt.Printf("    | exit %d: %v\n", code, last)
		for _, t := range pkgs[d] {
			if code != 0 || last[t] != "pass" {
				st.failed[t] = fmt.Sprintf("exit %d, result %q %s", code, last[t], fsdTail(se, 5))
			}
		}
	}
	return nil
}

func (st *alrState) fiveItems() error {
	var ks []int
	for _, it := range alr.doc.items {
		ks = append(ks, it.k)
		if it.verdict != "pass" || it.at != alr.p || !it.firstVerdict {
			return fmt.Errorf("Item (%d) opens with verdict %q at %q (first line %v), want pass at %s", it.k, it.verdict, it.at, it.firstVerdict, alr.p)
		}
	}
	if !slices.Equal(ks, []int{1, 2, 3, 4, 5}) {
		return fmt.Errorf("the Item sections are %v, want 1 to 5", ks)
	}
	return nil
}

func (st *alrState) citesHold() error {
	if len(st.broken) > 0 {
		return fmt.Errorf("cited lines not at %s: %s", alr.p, strings.Join(st.broken, ", "))
	}
	for _, it := range alr.doc.items {
		if len(it.cites) == 0 {
			return fmt.Errorf("Item (%d) cites nothing", it.k)
		}
		for _, c := range it.cites {
			if c.path == alrReview || !alrTouches(malP37Files, c.path) {
				return fmt.Errorf("Item (%d) cites %s, no P-37 file and no test file of a P-37 file's package", it.k, c.path)
			}
		}
	}
	return nil
}

func (st *alrState) testsPass() error {
	for _, it := range alr.doc.items {
		if len(it.events) == 0 {
			return fmt.Errorf("Item (%d) has no pass event", it.k)
		}
		for _, t := range it.named {
			if it.events[t] == "" {
				return fmt.Errorf("Item (%d) names %s without its pass event", it.k, t)
			}
		}
		for t := range it.events {
			if !slices.Contains(it.named, t) {
				fmt.Printf("    | note: Item (%d) has a pass event of %s, which no citation of the item names\n", it.k, t)
			}
			if why := st.failed[t]; why != "" {
				return fmt.Errorf("%s does not pass at %s: %s", t, alr7(alr.p), why)
			}
		}
	}
	return nil
}

func (st *alrState) perCommit() error {
	chain, err := alr.g.lines("rev-list", "--first-parent", "--reverse", alr.p+".."+alr.h)
	if err != nil {
		return err
	}
	st.hits = map[string][]string{}
	for _, x := range chain {
		n, err := alr.g.changed(x+"^1", x, alr.doc.spec...)
		if err != nil {
			return err
		}
		if len(n) > 0 {
			st.hits[x] = n
		}
		fmt.Printf("    | %s: %d review-pathspec paths\n", alr7(x), len(n))
	}
	return nil
}

func (st *alrState) reviewLater() (err error) {
	if st.later, err = alr.g.changed(alr.r, alr.h, alrReview); err != nil {
		return err
	}
	st.dir, err = alr.g.lines("ls-tree", "--name-only", alr.h, path.Dir(alrReview)+"/")
	return err
}

func (st *alrState) specHolds() error {
	want := slices.Clone(malP37Files)
	ls, err := alr.g.lines("grep", "-E", `^func Test[A-Z][A-Za-z0-9_]*\(`, alr.p, "--", "src/harness/internal/*_test.go")
	if err != nil {
		return err
	}
	in := map[string][]string{} // package directory and test to its files
	for _, l := range ls {
		file, fn, _ := strings.Cut(strings.TrimPrefix(l, alr.p+":"), ":func ")
		name, _, _ := strings.Cut(fn, "(")
		in[path.Dir(file)+" "+name] = append(in[path.Dir(file)+" "+name], file)
	}
	for _, it := range alr.doc.items {
		for _, c := range it.cites {
			want = append(want, c.path)
		}
		for t, d := range it.events {
			fs := in[d+" "+t]
			if len(fs) != 1 {
				return fmt.Errorf("%s is in %d test files of %s at %s, want 1", t, len(fs), d, alr7(alr.p))
			}
			want = append(want, fs[0])
		}
	}
	slices.Sort(want)
	if want = slices.Compact(want); !slices.Equal(alr.doc.spec, want) {
		return fmt.Errorf("the review pathspec is\n%s\nwant\n%s", strings.Join(alr.doc.spec, "\n"), strings.Join(want, "\n"))
	}
	return nil
}

func (st *alrState) reviewCommit() error {
	d, err := alr.g.lines("diff", "--name-status", alr.r+"^", alr.r)
	if err != nil {
		return err
	}
	if len(d) != 1 || !strings.HasSuffix(d[0], "\t"+alrReview) {
		return fmt.Errorf("r %s changes %q, want the review file alone", alr7(alr.r), d)
	}
	if len(st.later) > 0 {
		return fmt.Errorf("a commit after r %s changed the review file", alr7(alr.r))
	}
	return nil
}

func (st *alrState) noRecordYet() error {
	if slices.Contains(st.dir, alrFindings) || !slices.Contains(st.dir, alrReview) {
		return fmt.Errorf("h %s holds %q", alr7(alr.h), st.dir)
	}
	return nil
}

func (st *alrState) onlyPostReview() error {
	post, err := alr.g.lines("rev-list", "--first-parent", "--no-merges", alr.r+".."+alr.h)
	if err != nil {
		return err
	}
	for x, names := range st.hits {
		if !slices.Contains(post, x) {
			return fmt.Errorf("%s, no post-review commit, changes %q after p", alr7(x), names)
		}
	}
	if len(st.hits) == 0 {
		return nil
	}
	text, err := os.ReadFile(filepath.Join(alr.g.dir, filepath.FromSlash(alrEvidence)))
	if err != nil {
		return err
	}
	row, err := alrRowOf(strings.ReplaceAll(string(text), "\r\n", "\n"))
	if err != nil {
		return err
	}
	for k := 1; k <= 5; k++ {
		if !strings.Contains(row, fmt.Sprintf("; (%d) fail (", k)) {
			return fmt.Errorf("a post-review commit changes the review pathspec but item (%d) is not fail:\n%s", k, row)
		}
	}
	return nil
}

func (st *alrState) mergedPR() (err error) {
	if err = alr.ready(); err != nil {
		return err
	}
	if st.pr, st.comments, err = alr.comments(alr.n); err != nil {
		return err
	}
	if st.pr.State != "MERGED" || st.pr.HeadRefName != alrBranch || st.pr.HeadRefOid != alr.h || st.pr.MergeCommit.Oid != alr.s {
		return fmt.Errorf("PR #%d is %+v, want it merged from %s with head %s as %s", alr.n, st.pr, alrBranch, alr.h, alr.s)
	}
	k := &alrCase{g: alr.g, files: malP37Files, p: alr.p, r: alr.r, h: alr.h, s: alr.s, main: "origin/main", comments: st.comments, merged: st.pr.MergedAt}
	if k.c, k.tip, err = alr.firstCommit(); err == nil {
		fmt.Printf("    | c %s, e2e branch tip %s\n", k.c, alr7(k.tip))
	}
	st.kase = k
	return err
}

func (st *alrState) readC() (err error) {
	k := st.kase
	if st.status, err = k.g.lines("diff", "--name-status", k.c+"^", k.c); err != nil {
		return err
	}
	if k.record, err = k.g.out("show", k.c+":"+alrFindings); err != nil {
		return err
	}
	text, err := k.g.out("show", k.c+":"+alrEvidence)
	if err != nil {
		return err
	}
	st.row, err = alrRowOf(text)
	fmt.Printf("    | %s\n    | %s\n", strings.Join(st.status, "\n    | "), st.row)
	return err
}

func (st *alrState) listPR() error {
	err := st.kase.read()
	fmt.Printf("    | %d findings, %d post-review commits\n", len(st.kase.findings), len(st.kase.commits))
	return err
}

func (st *alrState) cDiff() error {
	k := st.kase
	if want := []string{"M\t" + alrEvidence, "A\t" + alrFindings}; !slices.Equal(st.status, want) {
		return fmt.Errorf("c %s prints %q, want %q", alr7(k.c), st.status, want)
	}
	if ok, err := k.g.yes("merge-base", "--is-ancestor", k.c+"^", "origin/main"); err != nil || !ok {
		return fmt.Errorf("c %s is not the branch's first commit: its parent is not on origin/main (%v)", alr7(k.c), err)
	}
	return nil
}

func (st *alrState) recordEqual() error {
	if want := alrRecord(st.kase.want); st.kase.record != want {
		return fmt.Errorf("the record gives %q; it is\n%s\nwant\n%s", alrRecordTokens(st.kase.record, st.kase.want), st.kase.record, want)
	}
	return nil
}

func (st *alrState) rowHolds() error {
	if err := st.kase.facts(); err != nil {
		return err
	}
	gap, err := st.kase.judge(alr.n, st.row)
	fmt.Printf("    | P-135 (4) gives every item: %s\n", st.kase.verdict())
	if gap != "" {
		fmt.Printf("    | %s\n", gap)
	}
	return err
}

func (st *alrState) stage54() error {
	m := &malState{}
	if err := m.p37Row(alrEvidence); err != nil {
		return err
	}
	if m.row != st.row {
		return fmt.Errorf("Stage 5.4's check reads another row than c's:\n%s", m.row)
	}
	m.head = st.kase.tip
	check := m.diffReviewed()
	for _, f := range []func() error{m.printsNothing, m.namesCommitInFull, func() error { return m.itemsAre("pass") }} {
		if check == nil {
			check = f()
		}
	}
	if pass := st.row == st.kase.row(alr.n, "pass"); (check == nil) != pass {
		return fmt.Errorf("the row passes %v but Stage 5.4's check says: %v", pass, check)
	}
	return nil
}

func (st *alrState) noBody() error {
	for _, r := range alr.ghReads {
		if strings.HasPrefix(r, "pr view") && strings.Contains(r, "body") {
			return fmt.Errorf("gh %s reads the PR body", r)
		}
	}
	return nil
}

// PR #707's head at merge and Stage 5.4's last implementation iteration.
const (
	alr707R = "da0fd378"
	alr707H = "0d60d1d8"
)

func (st *alrState) read707() (err error) {
	if err = alr.ready(); err != nil {
		return err
	}
	if st.pr, st.comments, err = alr.comments(707); err != nil {
		return err
	}
	h, err := alr.fetch(707)
	if err != nil {
		return err
	}
	if h != st.pr.HeadRefOid || !strings.HasPrefix(h, alr707H) {
		return fmt.Errorf("PR #707's head is %s, fetched %s, want %s", st.pr.HeadRefOid, h, alr707H)
	}
	st.commits, err = alrPostReview(alr.g, alr707R, h, malP37Files)
	return err
}

func (st *alrState) pair707() (err error) {
	st.findings, st.commits, err = alrPair(st.comments, st.pr.MergedAt, st.commits, malP37Files)
	return err
}

func (st *alrState) pairs(tb *godog.Table) error {
	var got []string
	for _, f := range st.findings {
		fix := "none"
		if len(f.fixes) > 0 {
			var s []string
			for _, x := range f.fixes {
				s = append(s, ldrShort(x))
			}
			fix = strings.Join(s, ",")
		}
		got = append(got, path.Base(f.loc)+" "+fix+" "+f.class)
	}
	var want []string
	for _, r := range tb.Rows[1:] {
		want = append(want, r.Cells[0].Value+" "+r.Cells[1].Value+" "+r.Cells[2].Value)
	}
	fmt.Printf("    | %s\n", strings.Join(got, "\n    | "))
	if !slices.Equal(got, want) {
		return fmt.Errorf("the pairing is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return nil
}

func (st *alrState) nonePending() error {
	for _, c := range st.commits {
		if c.finding == 0 {
			return fmt.Errorf("%s is unpaired", alr7(c.sha))
		}
	}
	return nil
}

func (st *alrState) anyAuthor() error {
	cs := slices.Clone(st.commits)
	for i := range cs {
		cs[i].email, cs[i].finding = fmt.Sprintf("someone-%d@else", i), 0
	}
	fs, out, err := alrPair(st.comments, st.pr.MergedAt, cs, malP37Files)
	if err != nil {
		return err
	}
	if a, b := fmt.Sprint(fs), fmt.Sprint(st.findings); a != b {
		return fmt.Errorf("with other authors the findings are\n%s\nnot\n%s", a, b)
	}
	for i := range out {
		if out[i].finding != st.commits[i].finding {
			return fmt.Errorf("%s is paired by its author", alr7(out[i].sha))
		}
	}
	return nil
}

// ---- the fixture repository ----

var alrFixFiles = []string{"a/a.go"}

// alrFixture writes its commits with git fast-import, one git process for many
// commits: a git commit each would cost the suite minutes.
type alrFixture struct {
	g     alrGit
	now   time.Time
	in    strings.Builder
	names []string // the commits; the one at i has mark i+1
	sha   map[string]string
	tip   map[string]string            // branch to its last commit's name
	tree  map[string]map[string]string // branch to its files
	err   error
}

// write commits the branch's files, a minute after the commit before it.
func (f *alrFixture) write(as, branch string, parents ...string) {
	f.now = f.now.Add(time.Minute)
	f.names = append(f.names, as)
	f.tip[branch] = as
	fmt.Fprintf(&f.in, "commit refs/heads/%s\nmark :%d\ncommitter f <f@fixture> %d +0000\ndata %d\n%s\n", branch, len(f.names), f.now.Unix(), len(as), as)
	for i, p := range parents {
		at := f.sha[p]
		if at == "" {
			at = fmt.Sprintf(":%d", slices.Index(f.names, p)+1)
		}
		fmt.Fprintf(&f.in, "%s %s\n", []string{"from", "merge"}[i], at)
	}
	f.in.WriteString("deleteall\n")
	for name, text := range f.tree[branch] {
		fmt.Fprintf(&f.in, "M 100644 inline %s\ndata %d\n%s\n", name, len(text), text)
	}
	fmt.Fprintf(&f.in, "\nget-mark :%d\n", len(f.names))
}

// commit changes files, given as name, text, name, text, on the branch.
func (f *alrFixture) commit(as, branch string, files ...string) {
	for i := 0; i < len(files); i += 2 {
		f.tree[branch][files[i]] = files[i+1]
	}
	if at := f.tip[branch]; at != "" {
		f.write(as, branch, at)
	} else {
		f.write(as, branch)
	}
}

func (f *alrFixture) branch(name, from string) {
	f.tip[name], f.tree[name] = f.tip[from], maps.Clone(f.tree[from])
}

// flush runs the commits written so far and reads their names' SHAs.
func (f *alrFixture) flush() {
	if f.err != nil {
		return
	}
	g := f.g
	g.in = f.in.String()
	f.in.Reset()
	var got []string
	if got, f.err = g.lines("fast-import", "--quiet"); f.err != nil {
		return
	}
	todo := f.names[len(f.sha):]
	if len(got) != len(todo) {
		f.err = fmt.Errorf("fast-import gave %d commits, want %d", len(got), len(todo))
		return
	}
	for i, as := range todo {
		f.sha[as] = got[i]
	}
}

// alrFix builds the scenario's repository in dir; cited says whether main
// changes and restores the cited files. post adds commits on the branch stage
// after main's merges and returns the PR's comments; record edits the
// committed findings record.
func alrFix(dir string, cited bool, post func(*alrFixture) []alrComment, record func(string) string) (*alrFixture, *alrCase, error) {
	f := &alrFixture{sha: map[string]string{}, tip: map[string]string{}, tree: map[string]map[string]string{"main": {}}, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	// GIT_DIR and the rest are set so that an inherited one cannot point the
	// fixture's commits at this checkout.
	f.g = alrGit{dir: dir, env: []string{
		"GIT_DIR=" + filepath.Join(dir, ".git"), "GIT_WORK_TREE=" + dir, "GIT_INDEX_FILE=" + filepath.Join(dir, ".git", "index"),
		"GIT_CONFIG_GLOBAL=" + filepath.Join(dir, ".git", "no-global"), "GIT_CONFIG_NOSYSTEM=1",
	}}
	_, f.err = f.g.out("init", "-q", "-b", "main")
	f.commit("p", "main", "a/a.go", "package a\n", "a/a_test.go", "package a\n", "a/b_test.go", "package a\n")
	f.flush()
	review := ""
	for k := 1; k <= 5; k++ {
		review += fmt.Sprintf("## Item (%d)\n\nP-37 item (%d): pass at %s\n\n", k, k, f.sha["p"])
	}
	f.branch("stage", "main")
	f.commit("r", "stage", alrReview, review+"## Review pathspec\n\na/a.go\na/a_test.go\n")
	merge := func(as, mainAs, file, text string) {
		f.commit(mainAs, "main", file, text)
		f.tree["stage"][file] = text
		f.write(as, "stage", f.tip["stage"], mainAs)
	}
	if cited {
		merge("M1", "ma", "a/a.go", "package a // changed\n")
		merge("M2", "mb", "a/a.go", "package a\n")
	}
	merge("M3", "mc", "a/b_test.go", "package a // changed\n")
	var comments []alrComment
	if post != nil {
		comments = post(f)
	}
	merged := f.now
	f.tree["main"] = maps.Clone(f.tree["stage"])
	f.commit("s", "main")
	if cited {
		f.commit("m1", "main", "a/a_test.go", "package a // changed\n")
		f.commit("m2", "main", "a/a_test.go", "package a\n")
	}
	if f.flush(); f.err != nil {
		return nil, nil, f.err
	}
	k := &alrCase{g: f.g, files: alrFixFiles, p: f.sha["p"], r: f.sha["r"], h: f.sha[f.tip["stage"]], s: f.sha["s"], main: "main", comments: comments, merged: merged}
	if err := k.read(); err != nil {
		return nil, nil, err
	}
	k.record = alrRecord(k.want)
	if record != nil {
		k.record = record(k.record)
	}
	f.branch("e2e", "main")
	f.commit("c", "e2e", alrFindings, k.record)
	f.flush()
	k.c, k.tip = f.sha["c"], f.sha["c"]
	return f, k, errors.Join(f.err, k.facts())
}

type alrMade struct {
	f   *alrFixture
	k   *alrCase
	err error
}

// alrMakes builds each fixture review once. The test starts them all at its
// start, beside the cited tests: together they take over a hundred git
// processes, which one after another could outlast go test's timeout.
var alrMakes map[string]func() alrMade

func alrFixtures(t *testing.T) map[string]func() alrMade {
	all := maps.Clone(alrReviews)
	maps.Copy(all, alrPlain)
	m := map[string]func() alrMade{}
	for name, c := range all {
		m[name] = sync.OnceValue(func() (x alrMade) {
			if x.f, x.k, x.err = alrFix(t.TempDir(), c.cited, c.post, c.record); x.err == nil && c.off {
				x.k.main = x.f.sha["mc"]
				x.err = x.k.facts()
			}
			return x
		})
	}
	return m
}

func (st *alrState) citedFixture() error {
	x := alrMakes["restored"]()
	st.fix, st.kase = x.f, x.k
	return x.err
}

func (st *alrState) plainFixture() error {
	x := alrMakes["plain"]()
	st.plain = x.k
	return x.err
}

func (st *alrState) runFixtures() (err error) {
	k := st.kase
	st.noDiff, err = k.g.out("diff", "--name-only", k.p, k.c+"^", "--", "a/a.go", "a/a_test.go")
	fmt.Printf("    | with the changes: %s\n    | without: %s\n", k.verdict(), st.plain.verdict())
	return err
}

func (st *alrState) endsEqual() error {
	if st.noDiff != "" || len(st.kase.before) != 0 {
		return fmt.Errorf("the diff from p to c^ prints %q and (a) to (d) give %q", st.noDiff, st.kase.before)
	}
	return nil
}

func (st *alrState) changedTokens() error {
	return alrReads(st.kase, st.fix.names7("fail (changed <M1> a/a.go; changed <M2> a/a.go; changed <ma> a/a.go; changed <mb> a/a.go; changed <m1> a/a_test.go; changed <m2> a/a_test.go)"))
}

// names7 writes each commit's sha7 for its name in angle brackets.
func (f *alrFixture) names7(text string) string {
	for as, sha := range f.sha {
		text = strings.ReplaceAll(text, "<"+as+">", alr7(sha))
	}
	return text
}

// alrReads checks that each of the row's five items reads want, that the row
// saying so is taken and its opposite refused, and that a fail, and only a
// fail, is reported as a plan gap naming its tokens.
func alrReads(k *alrCase, want string) error {
	row := k.row(1, k.verdict())
	for i := 1; i <= 5; i++ {
		end := fmt.Sprintf("; (%d) ", i+1)
		if i == 5 {
			end = "."
		}
		if !strings.Contains(row, fmt.Sprintf("; (%d) %s%s", i, want, end)) {
			return fmt.Errorf("item (%d) does not read %q:\n%s", i, want, row)
		}
	}
	wantGap, opposite := alrGap+want, "pass"
	if want == "pass" {
		wantGap, opposite = "", "fail (squash)"
	}
	if gap, err := k.judge(1, row); err != nil || gap != wantGap {
		return fmt.Errorf("the plan gap is %q (%v), want %q", gap, err, wantGap)
	}
	if gap, err := k.judge(1, k.row(1, opposite)); err == nil || gap != wantGap {
		return fmt.Errorf("a row that reads %q is taken (%v), its plan gap %q, want %q", opposite, err, gap, wantGap)
	}
	return nil
}

// ---- failures #820 does not show ----

func alrFindingAt(f *alrFixture, id int64, loc string) alrComment {
	return alrComment{id, "`" + loc + "` \u2014 a bug\nmore", f.now}
}

func alrReplyAt(f *alrFixture, id int64, loc string) alrComment {
	return alrComment{id, "> Re: " + loc + " \u2014 a bug\n\nfixed", f.now}
}

type alrReviewCase struct {
	cited  bool // main changes and restores the cited files
	post   func(*alrFixture) []alrComment
	record func(string) string
	off    bool // the squash is not on main
}

// alrPlain are the fixtures of scenario 5 and of the record's differences.
var alrPlain = map[string]alrReviewCase{
	"restored": {cited: true},
	"plain":    {},
	"two findings": {post: func(f *alrFixture) []alrComment {
		a := alrFindingAt(f, 11, "a/a.go:3")
		f.commit("x", "stage", "a/a.go", "package a // fixed\n", "b.go", "package b\n")
		cs := []alrComment{a, alrReplyAt(f, 21, "a/a.go:3"), alrFindingAt(f, 12, "b.go:4")}
		f.commit("y", "stage", "c.go", "package c\n")
		return cs
	}},
}

// alrReviews are the fixture reviews the feature's table names.
var alrReviews = map[string]alrReviewCase{
	"an unpaired fix elsewhere": {post: func(f *alrFixture) []alrComment { f.commit("x", "stage", "b.go", "package b\n"); return nil }},
	"a finding elsewhere, answered": {post: func(f *alrFixture) []alrComment {
		a := alrFindingAt(f, 1, "b.go:2")
		f.commit("x", "stage", "b.go", "package b\n")
		return []alrComment{a, alrReplyAt(f, 2, "b.go:2")}
	}},
	"a comment made after the merge": {post: func(f *alrFixture) []alrComment {
		a := alrFindingAt(f, 1, "a/a.go:1")
		a.Created = a.Created.Add(time.Hour)
		return []alrComment{a}
	}},
	"a finding on an uncited test of the package": {post: func(f *alrFixture) []alrComment {
		return []alrComment{alrFindingAt(f, 1, "a/b_test.go:1")}
	}},
	"a finding elsewhere whose fix changes a cited file": {post: func(f *alrFixture) []alrComment {
		a := alrFindingAt(f, 1, "b.go:2")
		f.commit("x", "stage", "a/a.go", "package a // fixed\n")
		return []alrComment{a, alrReplyAt(f, 2, "b.go:2")}
	}},
	"a fix after the last reply": {post: func(f *alrFixture) []alrComment {
		cs := []alrComment{alrFindingAt(f, 1, "b.go:2"), alrReplyAt(f, 2, "b.go:2")}
		f.commit("x", "stage", "a/c_test.go", "package a\n")
		return cs
	}},
	"a verdict taken back": {post: func(f *alrFixture) []alrComment {
		f.commit("x", "stage", alrReview, strings.Replace(f.tree["stage"][alrReview], "item (3): pass", "item (3): fail", 1))
		return nil
	}},
	"a record that hides the finding": {post: func(f *alrFixture) []alrComment {
		return []alrComment{alrFindingAt(f, 1, "a/a.go:1")}
	}, record: func(string) string { return alrHeadF + "\nnone\n\n" + alrHeadC + "\nnone\n" }},
	"a squash that is not on main": {off: true},
}

// alrTable runs check on each row of a two-column table and requires that the
// table names every case of all once.
func alrTable(tb *godog.Table, all map[string]string, check func(c, want string) (string, error)) error {
	var errs []error
	left := maps.Clone(all)
	for _, r := range tb.Rows[1:] {
		name := r.Cells[0].Value
		c, ok := left[name]
		if !ok {
			errs = append(errs, fmt.Errorf("%s: no such case, or named twice", name))
			continue
		}
		delete(left, name)
		got, err := check(c, r.Cells[1].Value)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		fmt.Printf("    | %s: %s\n", name, got)
	}
	if len(left) > 0 {
		errs = append(errs, fmt.Errorf("the table leaves out %q", slices.Sorted(maps.Keys(left))))
	}
	return errors.Join(errs...)
}

func (st *alrState) reviewsRead(tb *godog.Table) error {
	names := map[string]string{}
	for n := range alrReviews {
		names[n] = n
	}
	return alrTable(tb, names, func(name, want string) (string, error) {
		x := alrMakes[name]()
		if x.err != nil {
			return "", x.err
		}
		return x.k.verdict(), alrReads(x.k, x.f.names7(want))
	})
}

// recordsRead gives the row code records that differ from the expected one: of
// a review with two findings and two commits, and of one with none.
func (st *alrState) recordsRead(tb *godog.Table) error {
	two, plain := alrMakes["two findings"](), alrMakes["plain"]()
	if err := errors.Join(two.err, plain.err); err != nil {
		return err
	}
	f, k, none := two.f, two.k, plain.k
	f1, f2 := f.names7("11 `a/a.go:3` reviewed-file reply 21 fixes <x>\n"), "12 `b.go:4` other reply none fixes none\n"
	c1 := f.names7("<x> f@fixture " + k.commits[0].when + " paired 11 reviewed-files yes a/a.go; b.go\n")
	c2 := f.names7("<y> f@fixture " + k.commits[1].when + " unpaired reviewed-files no c.go\n")
	secF, secC := alrHeadF+"\n"+f1+f2, alrHeadC+"\n"+c1+c2
	rec, bare := secF+"\n"+secC, alrHeadF+"\nnone\n\n"+alrHeadC+"\nnone\n"
	if k.record != rec || none.record != bare {
		return fmt.Errorf("the expected records are\n%s\n%s\nwant\n%s\n%s", k.record, none.record, rec, bare)
	}
	edit := func(old, new string) string { return strings.Replace(rec, old, new, 1) }
	all := map[string]string{
		"no difference":                 rec,
		"a finding missing":             edit(f2, ""),
		"a finding twice":               edit(f1, f1+strings.Replace(f1, "21", "22", 1)),
		"another reply":                 edit("reply 21", "reply 22"),
		"another class":                 edit("`a/a.go:3` reviewed-file", "`a/a.go:3` other"),
		"another line":                  edit("a/a.go:3", "a/a.go:5"),
		"another reply, class and line": edit(f1, "11 `a/a.go:4` other reply none fixes none\n"),
		"a commit unpaired":             edit("paired 11", "unpaired"),
		"a commit's class":              edit("reviewed-files yes", "reviewed-files no"),
		"a commit's paths":              edit("a/a.go; b.go", "b.go"),
		"a finding the PR has not":      edit(f2, f2+"13 `z.go:1` other reply none fixes none\n"),
		"none beside entries":           edit(f2, f2+"none\n"),
		"a line off the format":         edit("reply none fixes none", "reply none"),
		"findings swapped":              edit(f1+f2, f2+f1),
		"commits swapped":               edit(c1+c2, c2+c1),
		"sections reversed":             secC + "\n" + secF,
		"a heading missing":             edit(alrHeadC+"\n", ""),
		"a heading more":                rec + "## Notes\nseen\n",
		"a trailing space":              edit("fixes none\n", "fixes none \n"),
		"CRLF line ends":                strings.ReplaceAll(rec, "\n", "\r\n"),
		"no final newline":              strings.TrimSuffix(rec, "\n"),
		"a line above the headings":     "note\n" + rec,
		"a blank line missing":          edit("\n\n", "\n"),
		"no entries: no difference":     bare,
		"no entries: none missing":      strings.Replace(bare, "none\n", "", 1),
		"no entries: none twice":        bare + "none\n",
		"no entries: a finding instead": strings.Replace(bare, "none\n", f1, 1),
	}
	noEntries := map[string]bool{}
	for name, text := range all {
		noEntries[text] = strings.HasPrefix(name, "no entries: ")
	}
	err := alrTable(tb, all, func(text, tokens string) (string, error) {
		// (e) stands after (b)'s token and before (f)'s and (g)'s.
		c, want := *k, []string{"diff a/a.go", tokens, "finding 11", "commit <x>"}
		if noEntries[text] {
			c, want = *none, []string{tokens}
		}
		c.record = text
		reads := "pass"
		if want = slices.DeleteFunc(want, func(t string) bool { return t == "no token" }); len(want) > 0 {
			reads = f.names7("fail (" + strings.Join(want, "; ") + ")")
		}
		return c.verdict(), alrReads(&c, reads)
	})
	if err != nil {
		return err
	}
	// The merged review itself, had its record held one line more.
	real := *st.kase
	real.record = strings.Replace(real.record, alrHeadF+"\n", alrHeadF+"\nmore\n", 1)
	gap, err := real.judge(alr.n, st.row)
	fmt.Printf("    | PR #%d with a line more: %s\n", alr.n, gap)
	if err == nil || !strings.Contains(gap, "unknown line 2") {
		return fmt.Errorf("the merged review's row is taken with an unknown record line (gap %q)", gap)
	}
	return nil
}

func (st *alrState) rowPlace() error {
	good := "# R\n\n## Manual checks register\n\n" + alrHeadRow + "\n\nthe row\n\n" + alrHeadOwn + "\n\n| D |\n"
	if row, err := alrRowOf(good); err != nil || row != "the row" {
		return fmt.Errorf("the section in its place gives %q, %v", row, err)
	}
	for name, text := range map[string]string{
		"missing":   strings.Replace(good, alrHeadRow, "## Review", 1),
		"longer":    strings.Replace(good, "the row", "the row\nanother", 1),
		"misplaced": strings.Replace(good, alrHeadOwn, "## Open list\n\n"+alrHeadOwn, 1),
		"repeated":  good + "\n" + alrHeadRow + "\n\nthe row\n",
	} {
		if row, err := alrRowOf(text); err == nil {
			return fmt.Errorf("a %s section gives the row %q", name, row)
		}
	}
	return nil
}

func InitializeScenario_account_linking_review_recovery_account_linking_security_review(ctx *godog.ScenarioContext) {
	st := &alrState{}
	(&fsdTrace{kw: alrKW}).register(ctx)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("the review file at the PR head and the commit p its verdicts name", alr.ready)
	step("each Item section is read and each cited line is read at p with git show", st.readCites)
	step("each cited test runs in a fresh worktree of p", st.runCited)
	step(`there are five Item sections, each opening with the line "pass at p" for the same full p`, st.fiveItems)
	step("each citation names a line that exists at p in a P-37 file or a test file of its package", st.citesHold)
	step("each test a section names has its pass event in that section and passes at p", st.testsPass)

	step("p, r, the PR head h and the review pathspec of the review file at r", alr.ready)
	step("each first-parent commit of p..h is compared with its first parent over the review pathspec", st.perCommit)
	step("the review file is compared from r to h and the reviews directory is listed at h", st.reviewLater)
	step("the review pathspec is the 13 P-37 files, the cited paths and the file of each cited test", st.specHolds)
	step("r changes one path, the review file, and no later commit up to h changes it", st.reviewCommit)
	step("h holds no findings record", st.noRecordYet)
	step("only post-review commits change a review-pathspec path, and any that does fails every item of the row", st.onlyPostReview)

	step("Stage 13.1's merged PR read with gh and the e2e stage's first commit c", st.mergedPR)
	step("the diff of c, the row and the findings record at c are read", st.readC)
	step("the findings, replies and post-review commits are listed from the PR's comments and commits", st.listPR)
	step("c starts from main and changes exactly DH-S-52.md, modified, and P-37-findings.md, added", st.cDiff)
	step("the record equals the expected record byte for byte", st.recordEqual)
	step("the row is the one line of its section, names p as its only full commit and gives each item the text of P-135 (4)", st.rowHolds)
	step(`Stage 5.4's check "Review outcome covers the merged files" agrees with the row on the e2e branch`, st.stage54)
	step("no gh read asked for the PR body", st.noBody)
	step("a P-37 section that is missing, repeated, misplaced or longer than its row is refused", st.rowPlace)
	step("on fixture reviews the row code gives all five items these texts, reports each fail as a plan gap and refuses the opposite row:", st.reviewsRead)
	step("a findings record with one of these differences gives these tokens in the failed row and its plan gap:", st.recordsRead)

	step("PR 707's comments read with gh and the post-review commits of da0fd378..0d60d1d8", st.read707)
	step("the pairing code runs on them with da0fd378 in r's place", st.pair707)
	step("the seven findings have these fixing commits and classes:", st.pairs)
	step("no commit is unpaired", st.nonePending)
	step("the pairing and classes are the same when every commit has another author", st.anyAuthor)

	step("a fixture repository where main changes and restores a cited file on both sides of the squash", st.citedFixture)
	step("the same fixture without the changes to cited files", st.plainFixture)
	step("the row code runs P-135 (4) on both with an empty comment list", st.runFixtures)
	step("the diff from p to main's tip over the review pathspec prints nothing and no diff token is given", st.endsEqual)
	step("all five items name M1, M2, ma, mb, m1 and m2 as changed, in that order, and no other commit", st.changedTokens)
	step("without those changes all five items read pass", func() error { return alrReads(st.plain, "pass") })
}

var alrKW map[string][]string

func TestE2E_account_linking_review_recovery_account_linking_security_review(t *testing.T) {
	alrMakes = alrFixtures(t)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, m := range alrMakes {
		wg.Go(func() { m() })
	}
	var err error
	if alrKW, err = fsdKeywords(alrTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                alrTop,
		ScenarioInitializer: InitializeScenario_account_linking_review_recovery_account_linking_security_review,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{alrTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the account linking security review scenarios failed")
	}
}
