//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// P-150 (1), (1b) and P-134 (5e) (e1), (e4): the crew-fix summary's commit
// list, findings, merge checks, package checks, selections, verdicts and
// test lines, each rebuilt from git, #764's comments and the outputs.

const (
	tpiT        = "{{.ImportPath}}{{range .GoFiles}} GoFiles:{{.}}{{end}}{{range .CgoFiles}} CgoFiles:{{.}}{{end}}{{range .TestGoFiles}} TestGoFiles:{{.}}{{end}}{{range .XTestGoFiles}} XTestGoFiles:{{.}}{{end}}{{range .IgnoredGoFiles}} IgnoredGoFiles:{{.}}{{end}}{{range .InvalidGoFiles}} InvalidGoFiles:{{.}}{{end}}{{with .Error}} Error:{{.Err}}{{end}}{{range .DepsErrors}} DepsErrors:{{.Err}}{{end}}"
	tpiCover    = "GOWORK=off go -C src/harness test -tags= -count=1 -cover"
	tpiInternal = "src/harness/internal/"
	tpiTests    = "Tests (P-134 (5e) (e4)), each test each package's `go test -json` names or its listed test files define, with its final `Action`:"
	tpiSels     = "Selections and verdicts, read from the outputs above:"
)

var (
	tpiHead    = regexp.MustCompile("^Squash `([0-9a-f]{40})`, head `([0-9a-f]{40})`, records commit `([0-9a-f]{40})`, H' `([0-9a-f]{40})`\\. Host \\(`go env GOOS GOARCH`\\): `(\\S+) (\\S+)`\\.$")
	tpiEntry   = regexp.MustCompile("^(\\d+)\\. `([0-9a-f]{40})`: (.+)$")
	tpiClean   = regexp.MustCompile("^clean Forge merge of main \\(P-57\\); parents `([0-9a-f]{40})`, `([0-9a-f]{40})`; tree `([0-9a-f]{40})`; `git merge-tree --write-tree` of its parents exits 0 with that tree$")
	tpiLanes   = regexp.MustCompile("^lanes-end fix of P-141 \\(1a\\); fix (\\d+) of #(\\d+)'s \\*Lanes-end fixes \\(P-141\\)\\* block; author `([^`]+)`; no \\(5e\\) check$")
	tpiMerger  = regexp.MustCompile("^merger-resolved merge \\(P-150 \\(1b\\)\\); its six checks in \\*Crew fix output \\(P-150\\): (.+)\\*$")
	tpiCrew    = regexp.MustCompile("^crew fix \\(P-150 \\(1\\)\\); author `([^`]+)`; subject `(.+)`$")
	tpiFinding = regexp.MustCompile("^   - finding \\(P-135 \\(3c\\)\\): (?:comment `(\\d+)` \\(`([^`]*:\\d+)`\\), reply `(\\d+)`|unpaired)$")
	tpiLoc     = regexp.MustCompile("^`([^`]*:\\d+)` — ")
	tpiTestFn  = regexp.MustCompile(`(?m)^func (Test(?:[A-Z0-9_]\w*)?)\(`)
)

// g runs git through the fixture's fake when one is set.
func (r *tprState) g(args ...string) (string, int) {
	run := r.git
	if run == nil {
		run = tlpGitExit
	}
	out, code, err := run(args...)
	if err != nil {
		return err.Error(), -1
	}
	return out, code
}

// tpiSection is the summary's lines after the line head, up to a blank line.
func tpiSection(summary, head string) ([]string, error) {
	ls := tlpLines(summary)
	i := slices.Index(ls, head)
	if i < 0 {
		return nil, fmt.Errorf("the summary has no line %q", head)
	}
	ls = ls[i+1:]
	if end := slices.Index(ls, ""); end >= 0 {
		ls = ls[:end]
	}
	return ls, nil
}

// tpiRuns is where the lane records are committed.
const tpiRuns = "docs/stories/harness-DSH-M1/evidence/runs/"

// commits checks the summary's squash line and its commit list against git
// rev-list, each entry's kind against the commit, and each crew fix's finding.
// The list starts at rec, which must also be the newest non-merge commit on H's
// first-parent chain adding a lane file, so the summary cannot move its own
// boundary and drop the entries before it.
func (r *tprState) commits(rec string) error {
	var h []string
	for _, l := range tlpLines(r.summary) {
		if m := tpiHead.FindStringSubmatch(l); m != nil {
			if h != nil {
				return errors.New("the summary has two squash lines")
			}
			h = m
		}
	}
	if h == nil || h[1] != r.s.squash || h[2] != r.s.head {
		return fmt.Errorf("the summary's squash line %q does not name the squash %s and H %s", h, r.s.squash, r.s.head)
	}
	r.host = h[5] + " " + h[6]
	added, code := r.g("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", "-1", h[2], "--", tpiRuns)
	if !strings.HasPrefix(h[3], rec) || code != 0 || strings.TrimSpace(added) != h[3] {
		return fmt.Errorf("the summary's records commit %s is not %s, the newest first-parent non-merge commit adding a file under runs/ (%q)", h[3], rec, strings.TrimSpace(added))
	}
	sec, err := tpiSection(r.summary, fmt.Sprintf("Commits of `git rev-list --first-parent %s..%s`, oldest first:", h[3][:8], h[2]))
	if err != nil {
		return err
	}
	out, code := r.g("rev-list", "--first-parent", "--reverse", h[3]+".."+h[2])
	if code != 0 {
		return fmt.Errorf("git rev-list %s..%s: %s", h[3], h[2], out)
	}
	if r.fixes == nil {
		b, err := r.s.block("Lanes-end fixes (P-141)")
		if err != nil {
			return err
		}
		for _, l := range tlpLines(b) {
			if f := tmrFix.FindStringSubmatch(l); f != nil {
				r.fixes = append(r.fixes, f[1])
			}
		}
	}
	var got []string
	lanes := 0
	for i := 0; i < len(sec); i++ {
		e := tpiEntry.FindStringSubmatch(sec[i])
		if e == nil || e[1] != strconv.Itoa(len(got)+1) {
			return fmt.Errorf("commit line %q is not entry %d", sec[i], len(got)+1)
		}
		c := e[2]
		got = append(got, c)
		var subs []string
		for i+1 < len(sec) && strings.HasPrefix(sec[i+1], "   - ") {
			i++
			subs = append(subs, sec[i])
		}
		lg, code := r.g("log", "-1", "--format=%P%n%T%n%ae%n%cI%n%s", c)
		f := strings.SplitN(lg, "\n", 5)
		if code != 0 || len(f) != 5 {
			return fmt.Errorf("git log %s: %s", c, lg)
		}
		parents, tree, author, date, subject := strings.Fields(f[0]), f[1], f[2], f[3], strings.TrimSuffix(f[4], "\n")
		bad := true
		if m := tpiClean.FindStringSubmatch(e[3]); m != nil {
			mt, mc := r.g("merge-tree", "--write-tree", m[1], m[2])
			_, anc := r.g("merge-base", "--is-ancestor", m[2], "origin/main")
			bad = len(subs) > 0 || !slices.Equal(parents, m[1:3]) || tree != m[3] || mc != 0 || strings.TrimSpace(mt) != m[3] || anc != 0
		} else if m := tpiLanes.FindStringSubmatch(e[3]); m != nil {
			lanes++
			bad = len(subs) > 0 || m[1] != strconv.Itoa(lanes) || m[2] != r.s.pr || len(parents) != 1 || author != m[3] || m[3] != "forge-engineer@local" || lanes > len(r.fixes) || r.fixes[lanes-1] != c
			if c != h[4] && lanes == len(r.fixes) {
				return fmt.Errorf("the last lanes-end fix %s is not H' %s", c, h[4])
			}
		} else if m := tpiMerger.FindStringSubmatch(e[3]); m != nil {
			bad = len(subs) > 0 || len(parents) != 2 || author != "forge-merger@local" || m[1] != "merge "+c[:8]+" "+h[5] || r.merger != ""
			r.merger = c
		} else if m := tpiCrew.FindStringSubmatch(e[3]); m != nil {
			if bad = len(parents) != 1 || author != m[1] || m[1] != "forge-architect@local" || subject != m[2]; !bad {
				if err := r.crew(c, parents[0], date, subs); err != nil {
					return fmt.Errorf("entry %s %s: %v", e[1], c[:8], err)
				}
			}
		}
		if bad {
			return fmt.Errorf("entry %s %s reads %q; git prints parents %q, tree %s, author %s, subject %q", e[1], c[:8], e[3], parents, tree, author, subject)
		}
	}
	if !slices.Equal(got, tlpLines(out)) || lanes != len(r.fixes) {
		return fmt.Errorf("the commit list holds %q with %d lanes-end fixes; git rev-list prints %q and the block lists %d", tlpShort(got), lanes, tlpShort(tlpLines(out)), len(r.fixes))
	}
	return nil
}

// crew checks a crew fix's name-status lines against git and its one finding.
func (r *tprState) crew(c, parent, date string, subs []string) error {
	ns, code := r.g("diff", "--name-status", parent, c)
	var want, paths []string
	for _, l := range tlpLines(ns) {
		st, p, _ := strings.Cut(l, "\t")
		want, paths = append(want, "   - name-status `"+st+" "+p+"`"), append(paths, p)
	}
	if code != 0 || len(subs) != len(want)+1 || !slices.Equal(subs[:len(want)], want) {
		return fmt.Errorf("its lines %q are not git's name-status %q and one finding", subs, want)
	}
	f := tpiFinding.FindStringSubmatch(subs[len(want)])
	if f == nil {
		return fmt.Errorf("its last line %q is not a finding", subs[len(want)])
	}
	if err := r.finding(f[1], f[2], f[3], date, paths); err != nil {
		return err
	}
	for _, p := range paths {
		if !slices.Contains(r.changed, p) {
			r.changed = append(r.changed, p)
		}
	}
	return nil
}

// tpiReply is a finding on #pr and its reply (P-135 (3b)).
type tpiReply struct {
	loc   string
	c, rp tprComment
	at    time.Time
}

// replies are #pr's findings with their replies, ordered by the reply's
// created_at (P-135 (3b), (3c)). A finding is a comment made at or before
// mergedAt whose first line begins with a backticked location and " — "; its
// reply is the earliest comment made at or before mergedAt, not before it,
// whose first line is "> Re: <loc> — " and a prefix of the finding's text
// ending in an ellipsis, so the two distinct `:0` findings keep their own
// replies.
func (r *tprState) replies() ([]tpiReply, error) {
	if r.pairs != nil {
		return r.pairs, nil
	}
	merged, err := time.Parse(time.RFC3339, r.s.mergedAt)
	if err != nil {
		return nil, fmt.Errorf("PR #%s's mergedAt %q: %v", r.s.pr, r.s.mergedAt, err)
	}
	type cm struct {
		c           tprComment
		t           time.Time
		first, body string
	}
	var cs []cm
	for _, c := range r.cs {
		t, err := time.Parse(time.RFC3339, c.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("comment %d's created_at %q: %v", c.ID, c.CreatedAt, err)
		}
		if strings.HasSuffix(c.IssueURL, "/issues/"+r.s.pr) && !t.After(merged) {
			body := strings.ReplaceAll(c.Body, "\r\n", "\n")
			first, _, _ := strings.Cut(body, "\n")
			cs = append(cs, cm{c, t, first, body})
		}
	}
	slices.SortStableFunc(cs, func(a, b cm) int { return a.t.Compare(b.t) })
	pairs := []tpiReply{}
	for _, f := range cs {
		m := tpiLoc.FindStringSubmatch(f.first)
		if m == nil {
			continue
		}
		rest := strings.TrimPrefix(f.body, m[0])
		for _, o := range cs {
			q, ok1 := strings.CutPrefix(o.first, "> Re: "+m[1]+" — ")
			q, ok2 := strings.CutSuffix(q, "…")
			if ok1 && ok2 && q != "" && strings.HasPrefix(rest, q) && o.c.ID != f.c.ID && !o.t.Before(f.t) {
				pairs = append(pairs, tpiReply{m[1], f.c, o.c, o.t})
				break
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b tpiReply) int { return a.at.Compare(b.at) })
	r.pairs = pairs
	return pairs, nil
}

// finding: the commit at time at belongs to the first reply created at or
// after it (P-135 (3c)), or is unpaired when none is; the summary must name
// that reply and its finding (cid, loc, rid all empty for unpaired). A
// paired finding is on a file the fix changes or `:0`, and made before it.
func (r *tprState) finding(cid, loc, rid, at string, paths []string) error {
	pairs, err := r.replies()
	if err != nil {
		return err
	}
	tf, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return fmt.Errorf("committer time %q: %v", at, err)
	}
	i := slices.IndexFunc(pairs, func(p tpiReply) bool { return !p.at.Before(tf) })
	if i < 0 {
		if cid != "" {
			return fmt.Errorf("no reply on #%s is made at or after the fix (%s) and before the merge, so it is unpaired, not comment %s and reply %s", r.s.pr, at, cid, rid)
		}
		return nil
	}
	p := pairs[i]
	if i+1 < len(pairs) && pairs[i+1].rp.ID == p.rp.ID {
		return fmt.Errorf("reply %d answers findings %d and %d alike", p.rp.ID, p.c.ID, pairs[i+1].c.ID)
	}
	if strconv.FormatInt(p.c.ID, 10) != cid || strconv.FormatInt(p.rp.ID, 10) != rid || p.loc != loc {
		return fmt.Errorf("the fix at %s belongs to reply %d of comment %d (`%s`), the first reply made at or after it (P-135 (3c)), not to %q %q %q", at, p.rp.ID, p.c.ID, p.loc, cid, loc, rid)
	}
	file := loc[:strings.LastIndex(loc, ":")]
	if (file == "" && loc != ":0") || (file != "" && !slices.Contains(paths, file)) {
		return fmt.Errorf("finding %s is at %s, not `:0` or a file the fix changes %q", cid, loc, paths)
	}
	if tc, _ := time.Parse(time.RFC3339, p.c.CreatedAt); tf.Before(tc) {
		return fmt.Errorf("finding %s at %s is made after the fix at %s", cid, p.c.CreatedAt, at)
	}
	return nil
}

// tpiSum is the sha256sum of a file's lines joined by LF with no final
// newline, the merge output's convention, and the line count.
func tpiSum(ls []string) string {
	sum := sha256.Sum256([]byte(strings.Join(ls, "\n")))
	return fmt.Sprintf("sha256sum %s, %d lines", hex.EncodeToString(sum[:]), len(ls))
}

// merge reruns the merger-resolved merge's six checks and requires its output
// to be exactly what they print now.
func (r *tprState) merge() error {
	if r.host == "" {
		return errors.New("the commit list was not read")
	}
	if r.merger == "" {
		return nil
	}
	m, goos := r.merger, strings.Fields(r.host)[0]
	var b strings.Builder
	run := func(show string, args ...string) (string, int) {
		out, code := r.g(args...)
		fmt.Fprintf(&b, "$ %s\nexit %d\n%s", show, code, out)
		return out, code
	}
	lg, c1 := run("git log -1 --format=%ae%n%P "+m, "log", "-1", "--format=%ae%n%P", m)
	ls := tlpLines(lg)
	if c1 != 0 || len(ls) != 2 || ls[0] != "forge-merger@local" || len(strings.Fields(ls[1])) != 2 {
		return fmt.Errorf("merge %s: author and parents %q", m, ls)
	}
	p2 := strings.Fields(ls[1])[1]
	_, c2 := run("git merge-base --is-ancestor "+p2+" origin/main", "merge-base", "--is-ancestor", p2, "origin/main")
	mt, c3 := run("git merge-tree --write-tree --name-only "+m+"^1 "+m+"^2", "merge-tree", "--write-tree", "--name-only", m+"^1", m+"^2")
	mls := append(tlpLines(mt), "")
	tree, conflicted := mls[0], mls[1:slices.Index(mls, "")]
	diff, c4 := run("git diff --name-only "+tree+" "+m, "diff", "--name-only", tree, m)
	if c2 != 0 || c3 != 1 || c4 != 0 || len(conflicted) == 0 || !slices.Equal(tlpLines(diff), conflicted) {
		return fmt.Errorf("merge %s: second parent on origin/main exit %d, merge-tree exit %d with conflicts %q, diff against %s %q", m, c2, c3, conflicted, tree, tlpLines(diff))
	}
	for _, f := range conflicted {
		src, c5 := r.g("show", r.s.squash+":"+f)
		at := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
		fmt.Fprintf(&b, "$ git show %s:%s\nexit %d\n%s\n", r.s.squash, f, c5, tpiSum(at))
		res, c6 := r.g("show", tree+":"+f)
		all := strings.Split(strings.TrimSuffix(res, "\n"), "\n")
		kept := slices.DeleteFunc(slices.Clone(all), func(l string) bool {
			return strings.HasPrefix(l, "<<<<<<< ") || l == "=======" || strings.HasPrefix(l, ">>>>>>> ")
		})
		removed := len(all) - len(kept)
		fmt.Fprintf(&b, "$ git show %s:%s (lines starting \"<<<<<<< \", equal to \"=======\" or starting \">>>>>>> \" removed)\nexit %d\n%s, %d removed\nequal\n", tree, f, c6, tpiSum(kept), removed)
		if c5 != 0 || c6 != 0 || tpiSum(at) != tpiSum(kept) {
			return fmt.Errorf("merge %s: the squash's %s is not %s's with its conflict marker lines removed", m, f, tree)
		}
	}
	name := "merge " + m[:8] + " " + goos
	o, ok := r.outs[name]
	if !ok || o.cmd != "P-150 (1b) checks of "+m[:8] || o.exit != "0" || o.text != b.String() {
		return fmt.Errorf("output %q (command %q, exit %s) is not the checks git reproduces:\n%s\nwant:\n%s", name, o.cmd, o.exit, o.text, b.String())
	}
	return nil
}

type tpiEvent struct{ Action, Package, Test, Output string }

// tpiList reads one `go list -e -f <T>` line: the import path, then only
// file tokens; an InvalidGoFiles, Error or DepsErrors token is (e1)'s plan gap.
func tpiList(o tprOut, p string) (map[string]string, error) {
	ls := tlpLines(o.text)
	f := strings.Fields(strings.Join(ls, " "))
	if len(ls) != 1 || len(f) == 0 || f[0] != tprPkg+p {
		return nil, fmt.Errorf("%s's list output %q is not one line for %s", p, o.text, tprPkg+p)
	}
	kinds := map[string]string{}
	for _, t := range f[1:] {
		k, v, _ := strings.Cut(t, ":")
		if !slices.Contains([]string{"GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles", "IgnoredGoFiles"}, k) {
			return nil, fmt.Errorf("%s's list token %q is a plan gap of (e1)", p, t)
		}
		kinds[v] = k
	}
	return kinds, nil
}

// packages checks the outputs' squash and host, the 18 package checks, the
// cover command's packages, that no output is unaccounted for, and the
// selection, verdict and test lines the outputs derive.
func (r *tprState) packages() error {
	if r.host == "" {
		return errors.New("the commit list was not read")
	}
	goos, arch, _ := strings.Cut(r.host, " ")
	var pkgs, files []string
	for _, p := range r.changed {
		if rel, ok := strings.CutPrefix(p, tpiInternal); ok && strings.HasSuffix(p, ".go") {
			files = append(files, rel)
			if !slices.Contains(pkgs, path.Dir(rel)) {
				pkgs = append(pkgs, path.Dir(rel))
			}
		}
	}
	slices.Sort(pkgs)
	sec, err := tpiSection(r.summary, "Package checks (P-134 (5e)) in a fresh worktree of `"+r.s.squash+"`, `<T>` being `"+tpiT+"`:")
	if err != nil || len(sec) != 3*len(pkgs) {
		return fmt.Errorf("want 3 package check lines for each of %q: %d lines (%v)", pkgs, len(sec), err)
	}
	names := []string{"six packages cover " + goos}
	for i, p := range pkgs {
		for j, c := range [3][2]string{
			{"GOWORK=off go -C src/harness list -e -f '<T>' ./internal/" + p, p + " list " + goos},
			{"GOWORK=off go -C src/harness list -e -tags scenario -f '<T>' ./internal/" + p, p + " list " + goos + " -tags scenario"},
			{"GOWORK=off go -C src/harness test -count=1 -json ./internal/" + p, p + " test " + goos},
		} {
			m := tprCmd.FindStringSubmatch(sec[3*i+j])
			o, ok := r.outs[c[1]]
			if m == nil || m[1] != c[0] || m[2] != "0" || m[6] != c[1] || !ok || o.cmd != c[0] || o.exit != "0" {
				return fmt.Errorf("package check line %q: want %q exit 0 of output %q", sec[3*i+j], c[0], c[1])
			}
			names = append(names, c[1])
		}
	}
	cov, ok := r.outs[names[0]]
	args, isCov := strings.CutPrefix(cov.cmd, tpiCover+" ")
	got := strings.Fields(args)
	slices.Sort(got)
	want := make([]string, len(pkgs))
	for i, p := range pkgs {
		want[i] = "./internal/" + p
	}
	if !ok || !isCov || !slices.Equal(got, want) {
		return fmt.Errorf("the cover output's command %q does not name exactly %q", cov.cmd, want)
	}
	if r.merger != "" {
		names = append(names, "merge "+r.merger[:8]+" "+goos)
	}
	for name, o := range r.outs {
		if o.squash != r.s.squash || o.host != r.host || (!strings.HasPrefix(name, "changed-coverage ") && !slices.Contains(names, name)) {
			return fmt.Errorf("output %q is on squash %s and host %q, or is no package check, cover, merge or changed-coverage output", name, o.squash, o.host)
		}
	}
	sels, tests, err := r.derive(pkgs, files, goos+"/"+arch)
	if err != nil {
		return err
	}
	gotSels, err := tpiSection(r.summary, tpiSels)
	slices.Sort(gotSels)
	if err != nil || !slices.Equal(gotSels, sels) {
		return fmt.Errorf("the selection lines %q are not the outputs' %q (%v)", gotSels, sels, err)
	}
	gotTests, err := tpiSection(r.summary, tpiTests)
	if err != nil || !slices.Equal(gotTests, tests) {
		return fmt.Errorf("the test lines are not the outputs' (%v):\n%s\nwant:\n%s", err, strings.Join(gotTests, "\n"), strings.Join(tests, "\n"))
	}
	return nil
}

// derive is (e1)'s selection and (e4)'s verdict of each changed file, sorted,
// and the line of each test the JSON names or a listed test file defines.
func (r *tprState) derive(pkgs, files []string, host string) ([]string, []string, error) {
	var sels, tests []string
	goos, _, _ := strings.Cut(host, "/")
	for _, p := range pkgs {
		plain, err1 := tpiList(r.outs[p+" list "+goos], p)
		tagged, err2 := tpiList(r.outs[p+" list "+goos+" -tags scenario"], p)
		if err := errors.Join(err1, err2); err != nil {
			return nil, nil, err
		}
		final, last, pkgFinal, named := map[string]string{}, map[string]string{}, "", map[string]bool{}
		for _, l := range tlpLines(r.outs[p+" test "+goos].text) {
			var e tpiEvent
			if err := json.Unmarshal([]byte(l), &e); err != nil || e.Package != tprPkg+p {
				return nil, nil, fmt.Errorf("%s's go test -json line %q is not an event of the package", p, l)
			}
			if e.Test != "" {
				named[e.Test] = true
			}
			if t := strings.TrimSpace(e.Output); e.Action == "output" && e.Test != "" && t != "" {
				last[e.Test] = t
			} else if slices.Contains([]string{"pass", "fail", "skip"}, e.Action) && e.Test == "" {
				pkgFinal = e.Action
			} else if slices.Contains([]string{"pass", "fail", "skip"}, e.Action) {
				final[e.Test] = e.Action
			}
		}
		if pkgFinal != "pass" {
			return nil, nil, fmt.Errorf("%s's go test -json ends %q, not pass", p, pkgFinal)
		}
		// A named test with no final action reads not run (not built) (e4).
		defined, byFile := maps.Clone(named), map[string][]string{}
		for _, kinds := range []map[string]string{plain, tagged} {
			for f, k := range kinds {
				if (k == "TestGoFiles" || k == "XTestGoFiles") && byFile[f] == nil {
					src, code := r.g("show", r.s.squash+":"+tpiInternal+p+"/"+f)
					if code != 0 {
						return nil, nil, fmt.Errorf("git show %s: %s", f, src)
					}
					byFile[f] = []string{}
					for _, m := range tpiTestFn.FindAllStringSubmatch(src, -1) {
						if m[1] != "TestMain" {
							byFile[f], defined[m[1]] = append(byFile[f], m[1]), true
						}
					}
				}
			}
		}
		for t := range final {
			defined[t] = true
		}
		for _, t := range slices.Sorted(maps.Keys(defined)) {
			v := map[string]string{"pass": "passed", "skip": "not run (skip: " + last[t] + ")", "": "not run (not built)"}[final[t]]
			if final[t] == "fail" {
				return nil, nil, fmt.Errorf("%s %s failed: a plan gap of (e4)", p, t)
			}
			tests = append(tests, "- `internal/"+p+"` `"+t+"`: "+v)
		}
		for _, f := range files {
			if path.Dir(f) != p {
				continue
			}
			base, sel := path.Base(f), "built on "+host
			if k := plain[base]; k == "" || k == "IgnoredGoFiles" {
				if k := tagged[base]; k == "" || k == "IgnoredGoFiles" {
					return nil, nil, fmt.Errorf("%s is in neither list's built files: a plan gap of (e1)", f)
				}
				// The package checks hold no -tags scenario test run, so the
				// untagged run cannot prove this file (P-134 (5e) (e2)).
				return nil, nil, fmt.Errorf("%s is built only with -tags scenario and no tagged run proves it: a plan gap of (e2)", f)
			}
			v := "compiled and vetted; proved by its package's (e1) run"
			if strings.HasSuffix(base, "_test.go") {
				n := 0
				for _, t := range byFile[base] {
					n += map[bool]int{true: 1}[final[t] == "pass"]
				}
				v = fmt.Sprintf("compiled and vetted; %d of its %d tests passed", n, len(byFile[base]))
				if n == 0 {
					v = "compiled and vetted only"
				}
			}
			sels = append(sels, "- `internal/"+f+"`: selection `"+sel+"`; verdict `"+v+"`")
		}
	}
	slices.Sort(sels)
	return sels, tests, nil
}

type tpiFix struct {
	sum  string
	outs map[string]tprOut
	git  map[string]tpiRes
	cs   []tprComment
}

type tpiRes struct {
	out  string
	code int
}

const tpiA = "src/harness/internal/a/b/"

func tpiHash(c string) string { return strings.Repeat(c, 40) }

// tpiFixture is a crew-fix summary in miniature: a clean merge, a lanes-end
// fix, a merger-resolved merge and a crew fix of package a/b.
func tpiFixture() *tpiFix {
	h := tpiHash
	rec, clean, lanes, mrg, crew, sq, tree := h("0"), h("1"), h("2"), h("3"), h("4"), h("5"), h("c")
	ev := func(test, action string) string {
		b, _ := json.Marshal(tpiEvent{Action: action, Package: tprPkg + "a/b", Test: test})
		return string(b) + "\n"
	}
	o := func(cmd, text string) tprOut {
		return tprOut{cmd: cmd, exit: "0", text: text, squash: sq, host: "windows amd64"}
	}
	list, listT, test := "GOWORK=off go -C src/harness list -e -f '<T>' ./internal/a/b", "GOWORK=off go -C src/harness list -e -tags scenario -f '<T>' ./internal/a/b", "GOWORK=off go -C src/harness test -count=1 -json ./internal/a/b"
	ls := tprPkg + "a/b GoFiles:a.go TestGoFiles:a_test.go\n"
	sum := tpiSum([]string{"package b"})
	f := &tpiFix{outs: map[string]tprOut{
		"a/b list windows":                o(list, ls),
		"a/b list windows -tags scenario": o(listT, ls),
		"a/b test windows":                o(test, ev("TestOne", "run")+ev("TestOne", "pass")+ev("TestTwo", "run")+ev("TestTwo", "pass")+ev("", "pass")),
		"six packages cover windows":      o(tpiCover+" ./internal/a/b", ""),
		"merge 33333333 windows": o("P-150 (1b) checks of 33333333", "$ git log -1 --format=%ae%n%P "+mrg+"\nexit 0\nforge-merger@local\n"+lanes+" "+h("b")+"\n"+
			"$ git merge-base --is-ancestor "+h("b")+" origin/main\nexit 0\n"+
			"$ git merge-tree --write-tree --name-only "+mrg+"^1 "+mrg+"^2\nexit 1\n"+tree+"\n"+tpiA+"a.go\n\nCONFLICT (content): Merge conflict in "+tpiA+"a.go\n"+
			"$ git diff --name-only "+tree+" "+mrg+"\nexit 0\n"+tpiA+"a.go\n"+
			"$ git show "+sq+":"+tpiA+"a.go\nexit 0\n"+sum+"\n"+
			"$ git show "+tree+":"+tpiA+"a.go (lines starting \"<<<<<<< \", equal to \"=======\" or starting \">>>>>>> \" removed)\nexit 0\n"+sum+", 3 removed\nequal\n"),
	}}
	f.git = map[string]tpiRes{
		"rev-list --first-parent --reverse " + rec + ".." + crew:                                   {clean + "\n" + lanes + "\n" + mrg + "\n" + crew + "\n", 0},
		"log --first-parent --no-merges --diff-filter=A --format=%H -1 " + crew + " -- " + tpiRuns: {rec + "\n", 0},
		"log -1 --format=%P%n%T%n%ae%n%cI%n%s " + clean:                                            {rec + " " + h("a") + "\n" + h("d") + "\nforge-merger@local\n2026-12-20T06:00:00-08:00\nMerge main\n", 0},
		"merge-tree --write-tree " + rec + " " + h("a"):                                            {h("d") + "\n", 0},
		"merge-base --is-ancestor " + h("a") + " origin/main":                                      {"", 0},
		"log -1 --format=%P%n%T%n%ae%n%cI%n%s " + lanes:                                            {clean + "\n" + h("e") + "\nforge-engineer@local\n2026-12-20T06:30:00-08:00\nfix: lanes\n", 0},
		"log -1 --format=%P%n%T%n%ae%n%cI%n%s " + mrg:                                              {lanes + " " + h("b") + "\n" + h("f") + "\nforge-merger@local\n2026-12-20T07:00:00-08:00\nMerge main\n", 0},
		"log -1 --format=%P%n%T%n%ae%n%cI%n%s " + crew:                                             {mrg + "\n" + h("9") + "\nforge-architect@local\n2026-12-20T07:20:00-08:00\nfix(x): address review comment\n", 0},
		"diff --name-status " + mrg + " " + crew:                                                   {"M\t" + tpiA + "a.go\nM\t" + tpiA + "a_test.go\n", 0},
		"show " + sq + ":" + tpiA + "a_test.go":                                                    {"package b\n\nfunc TestOne(t *testing.T) {}\n\nfunc TestTwo(t *testing.T) {}\n\nfunc TestMain(m *testing.M) {}\n", 0},
		"log -1 --format=%ae%n%P " + mrg:                                                           {"forge-merger@local\n" + lanes + " " + h("b") + "\n", 0},
		"merge-base --is-ancestor " + h("b") + " origin/main":                                      {"", 0},
		"merge-tree --write-tree --name-only " + mrg + "^1 " + mrg + "^2":                          {tree + "\n" + tpiA + "a.go\n\nCONFLICT (content): Merge conflict in " + tpiA + "a.go\n", 1},
		"diff --name-only " + tree + " " + mrg:                                                     {tpiA + "a.go\n", 0},
		"show " + sq + ":" + tpiA + "a.go":                                                         {"package b\n", 0},
		"show " + tree + ":" + tpiA + "a.go":                                                       {"<<<<<<< ours\npackage b\n=======\n>>>>>>> theirs\n", 0},
	}
	f.cs = []tprComment{
		{ID: 11, Body: "`" + tpiA + "a.go:3` — Change drops the error.\nMore.", IssueURL: "https://api.github.com/repos/o/r/issues/764", CreatedAt: "2026-12-20T15:00:00Z"},
		{ID: 12, Body: "> Re: " + tpiA + "a.go:3 — Change drops…\n\nFixed.", IssueURL: "https://api.github.com/repos/o/r/issues/764", CreatedAt: "2026-12-20T15:30:00Z"},
	}
	cmd := func(c, name string) string {
		return "- `" + c + "` exit 0: sha256sum `" + strings.Repeat("0", 64) + "`, count 1, parts 1 to 1 of *Crew fix output (P-150): " + name + "*"
	}
	f.sum = strings.Join([]string{tprSummary, "",
		"Squash `" + sq + "`, head `" + crew + "`, records commit `" + rec + "`, H' `" + lanes + "`. Host (`go env GOOS GOARCH`): `windows amd64`.", "",
		"Commits of `git rev-list --first-parent 00000000.." + crew + "`, oldest first:",
		"1. `" + clean + "`: clean Forge merge of main (P-57); parents `" + rec + "`, `" + h("a") + "`; tree `" + h("d") + "`; `git merge-tree --write-tree` of its parents exits 0 with that tree",
		"2. `" + lanes + "`: lanes-end fix of P-141 (1a); fix 1 of #764's *Lanes-end fixes (P-141)* block; author `forge-engineer@local`; no (5e) check",
		"3. `" + mrg + "`: merger-resolved merge (P-150 (1b)); its six checks in *Crew fix output (P-150): merge 33333333 windows*",
		"4. `" + crew + "`: crew fix (P-150 (1)); author `forge-architect@local`; subject `fix(x): address review comment`",
		"   - name-status `M " + tpiA + "a.go`", "   - name-status `M " + tpiA + "a_test.go`",
		"   - finding (P-135 (3c)): comment `11` (`" + tpiA + "a.go:3`), reply `12`", "",
		"Package checks (P-134 (5e)) in a fresh worktree of `" + sq + "`, `<T>` being `" + tpiT + "`:",
		cmd(list, "a/b list windows"), cmd(listT, "a/b list windows -tags scenario"), cmd(test, "a/b test windows"), "",
		tpiSels,
		"- `internal/a/b/a.go`: selection `built on windows/amd64`; verdict `compiled and vetted; proved by its package's (e1) run`",
		"- `internal/a/b/a_test.go`: selection `built on windows/amd64`; verdict `compiled and vetted; 2 of its 2 tests passed`", "",
		tpiTests, "- `internal/a/b` `TestOne`: passed", "- `internal/a/b` `TestTwo`: passed", ""}, "\n")
	return f
}

func (f *tpiFix) check(fixes ...string) error {
	r := &tprState{s: &tlpState{pr: "764", squash: tpiHash("5"), head: tpiHash("4"), mergedAt: "2026-12-20T16:00:00Z"}, outs: f.outs, summary: f.sum, cs: f.cs, fixes: []string{tpiHash("2")}}
	if len(fixes) > 0 {
		r.fixes = fixes
	}
	r.git = func(args ...string) (string, int, error) {
		v, ok := f.git[strings.Join(args, " ")]
		if !ok {
			return "", 128, nil
		}
		return v.out, v.code, nil
	}
	return errors.Join(r.commits("0000000"), r.packages(), r.merge())
}

func (f *tpiFix) rep(old, new string) {
	if !strings.Contains(f.sum, old) {
		panic("the fixture's summary has no " + old)
	}
	f.sum = strings.Replace(f.sum, old, new, 1)
}

func (f *tpiFix) out(name string, mut func(*tprOut)) {
	o, ok := f.outs[name]
	if !ok {
		panic("the fixture has no output " + name)
	}
	mut(&o)
	f.outs[name] = o
}

func (f *tpiFix) skipTwo() {
	f.out("a/b test windows", func(o *tprOut) {
		o.text = strings.Replace(o.text, `"Action":"pass","Package":"`+tprPkg+`a/b","Test":"TestTwo"`, `"Action":"output","Package":"`+tprPkg+`a/b","Test":"TestTwo","Output":"    a_test.go:5: needs soffice\n"}`+"\n"+`{"Action":"skip","Package":"`+tprPkg+`a/b","Test":"TestTwo"`, 1)
	})
}

// runThree names TestThree in the JSON with no final action, as -run or a
// build constraint leaves it.
func (f *tpiFix) runThree() {
	f.out("a/b test windows", func(o *tprOut) {
		b, _ := json.Marshal(tpiEvent{Action: "run", Package: tprPkg + "a/b", Test: "TestThree"})
		o.text = string(b) + "\n" + o.text
	})
}

// zero moves the finding to `:0` and adds a second `:0` finding, made
// between it and the fix, whose reply is made at at.
func (f *tpiFix) zero(at string) {
	for i := range f.cs {
		f.cs[i].Body = strings.Replace(f.cs[i].Body, tpiA+"a.go:3", ":0", 1)
	}
	f.rep("`"+tpiA+"a.go:3`), reply", "`:0`), reply")
	f.cs = append(f.cs, tprComment{ID: 31, Body: "`:0` — Another point.", IssueURL: f.cs[1].IssueURL, CreatedAt: "2026-12-20T15:01:00Z"},
		tprComment{ID: 32, Body: "> Re: :0 — Another…", IssueURL: f.cs[1].IssueURL, CreatedAt: at})
}

func TestTpiRebuildsTheInventoryAndRejectsTampering(t *testing.T) {
	if err := tpiFixture().check(); err != nil {
		t.Fatalf("the fixture: %v", err)
	}
	f := tpiFixture()
	f.skipTwo()
	f.rep("`TestTwo`: passed", "`TestTwo`: not run (skip: a_test.go:5: needs soffice)")
	f.rep("2 of its 2 tests passed", "1 of its 2 tests passed")
	if err := f.check(); err != nil {
		t.Fatalf("a skipped test reported as not run: %v", err)
	}
	f = tpiFixture()
	f.runThree()
	f.rep("`TestOne`: passed", "`TestOne`: passed\n- `internal/a/b` `TestThree`: not run (not built)")
	if err := f.check(); err != nil {
		t.Fatalf("a test with no final action reported as not run (not built): %v", err)
	}
	f = tpiFixture()
	f.zero("2026-12-20T15:40:00Z")
	if err := f.check(); err != nil {
		t.Fatalf("two :0 findings, the fix paired with the first reply after it: %v", err)
	}
	f = tpiFixture()
	f.cs[1].CreatedAt = "2026-12-20T16:30:00Z"
	f.rep("comment `11` (`"+tpiA+"a.go:3`), reply `12`", "unpaired")
	if err := f.check(); err != nil {
		t.Fatalf("a fix whose only later reply follows the merge read as unpaired: %v", err)
	}
	for name, mut := range map[string]func(*tpiFix){
		"an output removed with its summary line": func(f *tpiFix) {
			delete(f.outs, "a/b list windows -tags scenario")
			ls := strings.Split(f.sum, "\n")
			f.sum = strings.Join(slices.DeleteFunc(ls, func(l string) bool { return strings.Contains(l, "list -e -tags scenario") }), "\n")
		},
		"an output on another host":   func(f *tpiFix) { f.out("a/b test windows", func(o *tprOut) { o.host = "linux amd64" }) },
		"an output on another squash": func(f *tpiFix) { f.out("a/b list windows", func(o *tprOut) { o.squash = tpiHash("6") }) },
		"another package listed": func(f *tpiFix) {
			f.out("a/b list windows", func(o *tprOut) { o.text = strings.Replace(o.text, "a/b ", "a/c ", 1) })
		},
		"a failing package check": func(f *tpiFix) {
			f.out("a/b test windows", func(o *tprOut) { o.exit = "1" })
			f.rep("-json ./internal/a/b` exit 0", "-json ./internal/a/b` exit 1")
		},
		"a test failed in its JSON": func(f *tpiFix) {
			f.out("a/b test windows", func(o *tprOut) {
				o.text = strings.Replace(o.text, `"pass","Package":"`+tprPkg+`a/b","Test":"TestTwo"`, `"fail","Package":"`+tprPkg+`a/b","Test":"TestTwo"`, 1)
			})
		},
		"a misreported skipped test": func(f *tpiFix) {
			f.skipTwo()
			f.rep("2 of its 2 tests passed", "1 of its 2 tests passed")
		},
		"an undefined test listed": func(f *tpiFix) { f.rep("`TestOne`: passed", "`TestOne`: passed\n- `internal/a/b` `TestThree`: passed") },
		"an InvalidGoFiles token": func(f *tpiFix) {
			f.out("a/b list windows", func(o *tprOut) { o.text = strings.TrimSuffix(o.text, "\n") + " InvalidGoFiles:x.go\n" })
		},
		"a test file only in the scenario list": func(f *tpiFix) {
			f.out("a/b list windows", func(o *tprOut) { o.text = strings.Replace(o.text, " TestGoFiles:a_test.go", "", 1) })
			f.rep("a_test.go`: selection `built on windows/amd64`", "a_test.go`: selection `built on windows/amd64 with -tags scenario`")
		},
		"a test without a final action left out": func(f *tpiFix) { f.runThree() },
		"a test without a final action claimed passed": func(f *tpiFix) {
			f.runThree()
			f.rep("`TestOne`: passed", "`TestOne`: passed\n- `internal/a/b` `TestThree`: passed")
		},
		"a selection of another kind": func(f *tpiFix) {
			f.rep("a.go`: selection `built on windows/amd64`", "a.go`: selection `built on windows/amd64 with -tags scenario`")
		},
		"a cover command of another set": func(f *tpiFix) { f.out("six packages cover windows", func(o *tprOut) { o.cmd += " ./internal/z/z" }) },
		"an unaccounted output":          func(f *tpiFix) { f.outs["stray windows"] = f.outs["a/b list windows"] },
		"a mismatched finding comment": func(f *tpiFix) {
			f.rep("comment `11` (`"+tpiA+"a.go:3`), reply `12`", "comment `12` (`"+tpiA+"a.go:3`), reply `11`")
		},
		"a finding on a file left alone": func(f *tpiFix) {
			f.rep("a.go:3`), reply", "z.go:3`), reply")
			for i := range f.cs {
				f.cs[i].Body = strings.Replace(f.cs[i].Body, "a.go:3", "z.go:3", 1)
			}
		},
		"a reply quoting another comment": func(f *tpiFix) { f.cs[1].Body = strings.Replace(f.cs[1].Body, "drops…", "keeps…", 1) },
		"a reply before the fix":          func(f *tpiFix) { f.cs[1].CreatedAt = "2026-12-20T15:10:00Z" },
		"a later reply quoting it named": func(f *tpiFix) {
			f.cs = append(f.cs, tprComment{ID: 13, Body: f.cs[1].Body, IssueURL: f.cs[1].IssueURL, CreatedAt: "2026-12-20T15:45:00Z"})
			f.rep("reply `12`", "reply `13`")
		},
		"an earlier reply quoting it unnamed": func(f *tpiFix) {
			f.cs = append(f.cs, tprComment{ID: 13, Body: "> Re: " + tpiA + "a.go:3 — Change…\n\nDone.", IssueURL: f.cs[1].IssueURL, CreatedAt: "2026-12-20T15:25:00Z"})
		},
		"the boundary moved with its entry": func(f *tpiFix) {
			clean := tpiHash("1")
			f.rep("records commit `"+tpiHash("0")+"`", "records commit `"+clean+"`")
			f.rep("--first-parent 00000000..", "--first-parent 11111111..")
			ls := strings.Split(f.sum, "\n")
			f.sum = strings.Join(slices.DeleteFunc(ls, func(l string) bool { return strings.HasPrefix(l, "1. `"+clean) }), "\n")
			for i, n := range []string{"2", "3", "4"} {
				f.rep("\n"+n+". `", "\n"+strconv.Itoa(i+1)+". `")
			}
			f.git["rev-list --first-parent --reverse "+clean+".."+tpiHash("4")] = tpiRes{tpiHash("2") + "\n" + tpiHash("3") + "\n" + tpiHash("4") + "\n", 0}
		},
		"a records commit git does not show": func(f *tpiFix) {
			f.git["log --first-parent --no-merges --diff-filter=A --format=%H -1 "+tpiHash("4")+" -- "+tpiRuns] = tpiRes{tpiHash("1") + "\n", 0}
		},
		"an intervening reply to another finding": func(f *tpiFix) {
			f.cs = append(f.cs, tprComment{ID: 21, Body: "`" + tpiA + "a.go:9` — Other point.", IssueURL: f.cs[1].IssueURL, CreatedAt: "2026-12-20T15:05:00Z"},
				tprComment{ID: 22, Body: "> Re: " + tpiA + "a.go:9 — Other…", IssueURL: f.cs[1].IssueURL, CreatedAt: "2026-12-20T15:25:00Z"})
		},
		"a :0 fix claiming the later of two replies": func(f *tpiFix) { f.zero("2026-12-20T15:25:00Z") },
		"a claimed reply after the merge":            func(f *tpiFix) { f.cs[1].CreatedAt = "2026-12-20T16:30:00Z" },
		"an unpaired claim with a reply after it":    func(f *tpiFix) { f.rep("comment `11` (`"+tpiA+"a.go:3`), reply `12`", "unpaired") },
		"a finding on another PR":                    func(f *tpiFix) { f.cs[0].IssueURL = "https://api.github.com/repos/o/r/issues/765" },
		"a crew fix of another name-status":          func(f *tpiFix) { f.rep("name-status `M "+tpiA+"a.go`", "name-status `A "+tpiA+"a.go`") },
		"a commit list missing an entry": func(f *tpiFix) {
			f.rep("\n2. `"+tpiHash("2")+"`", "\nx. `"+tpiHash("2")+"`")
		},
		"a clean merge of another tree": func(f *tpiFix) { f.rep("tree `"+tpiHash("d")+"`", "tree `"+tpiHash("e")+"`") },
		"a crew fix by another author":  func(f *tpiFix) { f.rep("author `forge-architect@local`", "author `forge-engineer@local`") },
		"a squash line on another head": func(f *tpiFix) { f.rep("head `"+tpiHash("4")+"`", "head `"+tpiHash("7")+"`") },
		"a merge resolved another way":  func(f *tpiFix) { f.git["show "+tpiHash("5")+":"+tpiA+"a.go"] = tpiRes{"package c\n", 0} },
		"a merge output edited": func(f *tpiFix) {
			f.out("merge 33333333 windows", func(o *tprOut) { o.text = strings.Replace(o.text, "3 removed", "2 removed", 1) })
		},
		"a merge-tree that merged clean": func(f *tpiFix) {
			f.git["merge-tree --write-tree --name-only "+tpiHash("3")+"^1 "+tpiHash("3")+"^2"] = tpiRes{tpiHash("c") + "\n", 0}
		},
	} {
		f := tpiFixture()
		mut(f)
		if f.check() == nil {
			t.Errorf("%s passed", name)
		}
	}
	if tpiFixture().check(tpiHash("8")) == nil {
		t.Error("a lanes-end fix the block does not list passed")
	}
}
