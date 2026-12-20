//go:build e2e

package e2e

// Stage 10.2's lanes-end scenario (P-141), its git clauses as P-150 (5)
// reads them: the lanes-end fixes after the records commit, and the eight
// commits after H' (two clean merges, the resolved merge 1a14008f by (1b) and
// the crew-fix suffix by P-134 (5d)'s shape).

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

type tpfState struct {
	s    *tlpState
	tail []string
	done map[string]bool // tail commits a step has proved
}

func (p *tpfState) fixes(author, records, title string) error {
	out, err := tlpGit("log", "--first-parent", "--no-merges", "--author="+author, "--format=%H", records+".."+p.s.head)
	if err != nil {
		return err
	}
	got := tlpLines(out)
	slices.Reverse(got)
	b, err := p.s.block(title)
	if err != nil {
		return err
	}
	var listed []string
	for _, l := range tlpLines(b) {
		if f := tmrFix.FindStringSubmatch(l); f != nil {
			listed = append(listed, f[1])
		}
	}
	if len(got) == 0 || !slices.Equal(got, listed) {
		return fmt.Errorf("git log --author=%s %s..H prints %d commits %q; the %q block lists %q", author, records, len(got), got, title, listed)
	}
	fmt.Printf("    | %d lanes-end fixes, the last %s\n", len(got), got[len(got)-1][:12])
	return nil
}

func (p *tpfState) chain(h0, list string) error {
	out, err := tlpGit("rev-list", "--first-parent", h0+".."+p.s.head)
	if err != nil {
		return err
	}
	p.tail, p.done = tlpLines(out), map[string]bool{}
	want := strings.Split(list, ", ")
	if len(p.tail) != len(want) {
		return fmt.Errorf("git rev-list --first-parent %s..H prints %d commits; want %d", h0, len(p.tail), len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(p.tail[i], w) {
			return fmt.Errorf("commit %d of %s..H is %s; want %s", i+1, h0, p.tail[i][:12], w)
		}
	}
	return nil
}

func (p *tpfState) full(c string) (string, error) {
	for _, t := range p.tail {
		if strings.HasPrefix(t, c) {
			return t, nil
		}
	}
	return "", fmt.Errorf("%s is not in the tail", c)
}

// cleanMerges: each is Forge's two-parent merge whose second parent is on
// origin/main and whose tree is the one merge-tree writes, exiting 0.
func (p *tpfState) cleanMerges(a, b string) error {
	for _, c := range []string{a, b} {
		c, err := p.full(c)
		if err != nil {
			return err
		}
		ps := tlpParents(c)
		if len(ps) != 2 || tlpAuthor(c) != tlaMerger || !tlpAncestor(ps[1], p.s.main) {
			return fmt.Errorf("%s: %d parents, author %q", c[:12], len(ps), tlpAuthor(c))
		}
		out, code, err := tlpGitExit("merge-tree", "--write-tree", ps[0], ps[1])
		tree, _ := tlpRev(c + "^{tree}")
		if err != nil || code != 0 || tlpLines(out)[0] != tree {
			return fmt.Errorf("merge-tree of %s's parents exits %d and prints %q; its tree is %s (%v)", c[:12], code, tlpLines(out), tree, err)
		}
		p.done[c] = true
	}
	return nil
}

// resolved is P-150 (1b): Forge's merge of H' and a commit on origin/main
// whose merge-tree exits 1, writes tree t and conflicts only in file, and
// the merge differs from t only in file.
func (p *tpfState) resolved(short, h0, t, file string) error {
	c, err := p.full(short)
	if err != nil {
		return err
	}
	ps := tlpParents(c)
	if len(ps) != 2 || !strings.HasPrefix(ps[0], h0) || tlpAuthor(c) != tlaMerger || !tlpAncestor(ps[1], p.s.main) {
		return fmt.Errorf("%s: parents %q, author %q", c[:12], ps, tlpAuthor(c))
	}
	// P-150 (1b)'s command is "git merge-tree --write-tree --name-only
	// 1a14008f^1 1a14008f^2": merge-tree writes those names into the conflict
	// markers, so the tree it prints depends on them.
	out, code, err := tlpGitExit("merge-tree", "--write-tree", "--name-only", short+"^1", short+"^2")
	if err != nil || code != 1 {
		return fmt.Errorf("merge-tree --name-only of %s's parents exits %d (%v)", c[:12], code, err)
	}
	if got := tpfConflicts(out); len(got) != 2 || got[0] != t || got[1] != file {
		return fmt.Errorf("merge-tree of %s's parents prints tree and conflicts %q; want %s and %s", c[:12], got, t, file)
	}
	diff, err := tlpGit("diff", "--name-only", t, c)
	if err != nil || strings.TrimSpace(diff) != file {
		return fmt.Errorf("git diff --name-only %s %s prints %q (%v)", t[:12], c[:12], diff, err)
	}
	p.done[c] = true
	return nil
}

// tpfConflicts reads merge-tree --name-only output: the tree line and the
// conflicted file names up to the blank line before the messages.
func tpfConflicts(out string) []string {
	var got []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if l == "" {
			break
		}
		got = append(got, l)
	}
	return got
}

func (p *tpfState) kept(file, t string) error {
	want, err := tlpGit("show", t+":"+file)
	if err != nil {
		return err
	}
	got, err := tlpGit("show", p.s.squash+":"+file)
	if err != nil {
		return err
	}
	if tpfStripMarkers(want) != got {
		return fmt.Errorf("%s at the squash %s is not %s's file less its conflict marker lines", file, p.s.squash[:12], t[:12])
	}
	return nil
}

// tpfStripMarkers drops the lines that begin "<<<<<<< " or ">>>>>>> " and the
// lines that are exactly "=======".
func tpfStripMarkers(s string) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		t := strings.TrimRight(l, "\r\n")
		if strings.HasPrefix(t, "<<<<<<< ") || strings.HasPrefix(t, ">>>>>>> ") || t == "=======" {
			continue
		}
		b.WriteString(l)
	}
	return b.String()
}

func (p *tpfState) suffix(n int, author, subject, fleet string) error {
	var rest []string
	for _, c := range p.tail {
		if !p.done[c] {
			rest = append(rest, c)
		}
	}
	if len(rest) != n {
		return fmt.Errorf("%d tail commits are no merge P-150 (1) or (1b) admits; want %d", len(rest), n)
	}
	for _, c := range rest {
		ns, err := tlpGit("diff", "--name-status", c+"^", c)
		if err != nil {
			return err
		}
		subj, err := tlpGit("log", "-1", "--format=%s", c)
		if err != nil {
			return err
		}
		if err := tpfSuffixShape(len(tlpParents(c)), tlpAuthor(c), strings.TrimSpace(subj), author, subject, fleet, tlpLines(ns)); err != nil {
			return fmt.Errorf("%s: %v", c[:12], err)
		}
	}
	return nil
}

// tpfSuffixShape is P-134 (5d)'s shape of a crew-fix suffix commit.
func tpfSuffixShape(parents int, author, subj, wantAuthor, wantSubj, fleet string, ns []string) error {
	if parents != 1 || author != wantAuthor || subj != wantSubj || len(ns) == 0 {
		return fmt.Errorf("%d parents, author %q, subject %q, %d changes", parents, author, subj, len(ns))
	}
	for _, l := range ns {
		st, f, _ := strings.Cut(l, "\t")
		if (st != "M" && st != "A") || !(strings.HasPrefix(f, "src/harness/") || strings.HasPrefix(f, "docs/")) ||
			strings.HasPrefix(f, tlpRuns+"/") || strings.Contains(f, "tools/harness-gate") || f == fleet {
			return fmt.Errorf("changes %q", l)
		}
	}
	return nil
}

func tpfSteps(ctx *godog.ScenarioContext, s *tlpState) {
	p := &tpfState{s: s}
	ctx.Step(`^git log --first-parent --no-merges --author="([^"]*)" "([0-9a-f]+)"\.\.H prints, oldest first, exactly the fixes the "([^"]*)" block lists$`, p.fixes)
	ctx.Step(`^git rev-list --first-parent "([0-9a-f]+)"\.\.H prints exactly "([^"]*)"$`, p.chain)
	ctx.Step(`^"([0-9a-f]+)" and "([0-9a-f]+)" are clean Forge merges of main$`, p.cleanMerges)
	ctx.Step(`^"([0-9a-f]+)" is Forge's merge of "([0-9a-f]+)" and a commit on origin/main whose merge-tree exits 1 with tree "([0-9a-f]+)" and conflicts only in "([^"]*)", and differs from that tree only there$`, p.resolved)
	ctx.Step(`^the squash's "([^"]*)" is "([0-9a-f]+)"'s with its conflict marker lines removed$`, p.kept)
	ctx.Step(`^the other (\d+) are crew fixes: one parent, authored "([^"]*)", subject "([^"]*)", only M or A lines under src/harness/ or docs/, none under runs/ or tools/harness-gate and none "([^"]*)"$`, p.suffix)
}

func TestTpfStripMarkersKeepsBothSides(t *testing.T) {
	in := "a\n<<<<<<< .our\nb\n=======\nc\n>>>>>>> .their\nd ======= e\n"
	if got := tpfStripMarkers(in); got != "a\nb\nc\nd ======= e\n" {
		t.Fatalf("got %q", got)
	}
}

func TestTpfConflictsStopsAtTheMessages(t *testing.T) {
	out := "20f80b48\nsrc/harness/internal/ui/msg/msg.go\n\nAuto-merging x\nCONFLICT (content): y\n"
	if got := tpfConflicts(out); !slices.Equal(got, []string{"20f80b48", "src/harness/internal/ui/msg/msg.go"}) {
		t.Fatalf("got %q", got)
	}
}

func TestTpfSuffixShapeRejectsEachDeparture(t *testing.T) {
	const a, s, fleet = "forge-architect@local", "fix(ws): address review comment", "src/harness/internal/connect/mcp/fleet/fleet_branches_test.go"
	ok := []string{"M\tsrc/harness/internal/ui/msg/msg.go"}
	if err := tpfSuffixShape(1, a, s, a, s, fleet, ok); err != nil {
		t.Fatalf("a crew fix: %v", err)
	}
	for name, ns := range map[string][]string{
		"a deletion":       {"D\tsrc/harness/internal/ui/msg/msg.go"},
		"a runs/ record":   {"A\t" + tlpRuns + "/win-1234567-x.txt"},
		"a gate path":      {"M\ttools/harness-gate/coverage.go"},
		"the fleet test":   {"M\t" + fleet},
		"a path elsewhere": {"M\t.github/workflows/ci.yml"},
	} {
		if tpfSuffixShape(1, a, s, a, s, fleet, ns) == nil {
			t.Errorf("%s passed", name)
		}
	}
	if tpfSuffixShape(2, a, s, a, s, fleet, ok) == nil || tpfSuffixShape(1, "forge-engineer@local", s, a, s, fleet, ok) == nil || tpfSuffixShape(1, a, "fix: other", a, s, fleet, ok) == nil {
		t.Error("a merge, another author or another subject passed")
	}
}
