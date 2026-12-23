//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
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

// harness:DSH-M5 Stage 3.20 (P-131): the P-16 security review of the update-signing
// change. The stage's commits exist only on its PR head (#818); main holds their squash.
// Scenarios 1 and 3 read that head's history with git. Scenario 2 runs the stage's two
// review tests in a clean worktree of the head and in three worktrees that each breach
// one rule. No scenario reads GitHub state beyond fetching the PR's ref.

const (
	usrGateModule = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	usrFeature    = "senders_uploads_importer_and_updater_update_signing_security_review.feature"
	usrPullRef    = "refs/pull/818/head"
	// usrHead is the PR head of #818; usrSquash is the commit main received.
	usrHead       = "9923f27a9dcae4c71b8162496a800078587d67cb"
	usrSquash     = "8c1d65c4e53b299522e4f0a2dd74e47f17fc59fb"
	usrReviewFile = "docs/stories/harness-DSH-M5/reviews/P-16.md"
	usrReviewTest = "tools/harness-gate/publish/updatekey_review_test.go"
	usrWorkflow   = ".github/workflows/release.yml"
	usrOnHead     = "head"
	// usrCrewFix is git log --format='%ae %s' of a crew review-fix commit (P-131 (3)).
	usrCrewFix = "forge-architect@local fix(ws-harness-dsh-m5-phase-senders-uploads-importer-and-updater-stage-update-signing-security-review): address review comment"
)

// usrItemFiles is P-131 (2)'s item-file pathspec.
var usrItemFiles = []string{
	"tools/harness-gate/publish/updatemanifest.go",
	"tools/harness-gate/publish/testupdatekey_on.go",
	"tools/harness-gate/publish/testupdatekey_off.go",
	"tools/harness-gate/publish/testdata/updatekey",
	"tools/harness-gate/publishcmd.go",
	usrWorkflow,
	"tools/harness-gate/publish/updatemanifest_test.go",
	"tools/harness-gate/publishcmd_untagged_test.go",
	usrReviewTest,
	"src/harness/internal/testkit/updatefeed/testdata",
}

var (
	usrVerdict  = regexp.MustCompile(`^P-16 item \((\d+)\): (pass|fail) at ([0-9a-f]{40})$`)
	usrCitation = regexp.MustCompile("^(\\d+)\\. `([^`:]+):(\\d+)` \\S")
)

// ---------------------------------------------------------------------------
// Process helpers.

func usrRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && regexp.MustCompile(`(?m)^module `+regexp.QuoteMeta(usrGateModule)+`\r?$`).Match(b) {
			return filepath.Dir(filepath.Dir(dir)), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + usrGateModule + " above the working directory")
		}
		dir = parent
	}
}

// usrExec runs name in dir without the caller's GOWORK, GOFLAGS and update key, plus env.
func usrExec(timeout time.Duration, dir string, env []string, name string, args ...string) (stdout, stderr string, code int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc([]string{"GOWORK", "GOFLAGS", "DSH_UPDATE_KEY"}, func(d string) bool { return strings.EqualFold(k, d) })
	}), append([]string{"GIT_TERMINAL_PROMPT=0"}, env...)...)
	cmd.WaitDelay = 10 * time.Second
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	if ctx.Err() != nil {
		return out.String(), errOut.String(), -1, fmt.Errorf("%s %s did not end within %s", name, strings.Join(args, " "), timeout)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), errOut.String(), exit.ExitCode(), nil
	}
	return out.String(), errOut.String(), 0, err
}

func (w *usrWorld) git(args ...string) (string, error) {
	out, errOut, code, err := usrExec(5*time.Minute, w.repo, nil, "git", args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(errOut))
	}
	return out, nil
}

func (w *usrWorld) gitLines(args ...string) ([]string, error) {
	out, err := w.git(args...)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }), nil
}

// ---------------------------------------------------------------------------
// World.

type usrEvent struct{ Action, Package, Test, Output string }

type usrTree struct {
	name, dir string
	change    string // git status --porcelain of its one planted breach; "" on the head
	code      int
	stderr    string
	events    []usrEvent
}

type usrWorld struct {
	repo string

	// Scenario 1.
	base   string
	first  []string // name-status lines of the merge-base diff
	own    []string // paths the head's own commits change
	crew   []string // paths its crew review-fix commits change
	second []string

	// Scenario 2.
	tmp   string
	trees []*usrTree

	// Scenario 3.
	r, r0, t string
	review   string
}

// fullHistory makes the PR head and origin/main available and checks that the head is
// what main received.
func (w *usrWorld) fullHistory(ref string) error {
	repo, err := usrRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	shallow, err := w.git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("the checkout is shallow; the scenario needs its full history (fetch-depth: 0)")
	}
	if _, err := w.git("rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return fmt.Errorf("%s is not fetched: %w", ref, err)
	}
	if _, err := w.git("cat-file", "-e", usrHead+"^{commit}"); err != nil {
		if _, err := w.git("fetch", "--quiet", "--no-tags", "origin", usrPullRef); err != nil {
			return fmt.Errorf("the PR head %s is not in the repository and cannot be fetched: %w", usrHead, err)
		}
		if _, err := w.git("cat-file", "-e", usrHead+"^{commit}"); err != nil {
			return fmt.Errorf("%s no longer holds %s: %w", usrPullRef, usrHead, err)
		}
	}
	if _, err := w.git("merge-base", "--is-ancestor", usrSquash, ref); err != nil {
		return fmt.Errorf("#818's squash %s is not on %s: %w", usrSquash, ref, err)
	}
	if _, err := w.git("diff", "--quiet", usrHead, usrSquash); err != nil {
		return fmt.Errorf("the PR head's tree is not the one main received: %w", err)
	}
	return nil
}

// usrCommit is one commit of a git log.
type usrCommit struct {
	hash    string
	crewFix bool     // one parent, and the crew's author and subject
	paths   []string // the paths it changes; none for a merge
}

// commits are the commits of git log args, newest first.
func (w *usrWorld) commits(args ...string) ([]usrCommit, error) {
	out, err := w.git(append([]string{"log", "--name-only", "--format=%x00%H%n%P%n%ae %s"}, args...)...)
	if err != nil {
		return nil, err
	}
	var list []usrCommit
	for _, entry := range strings.Split(out, "\x00")[1:] {
		f := strings.SplitN(entry, "\n", 4)
		if len(f) < 3 {
			return nil, fmt.Errorf("git log prints a commit as %q", entry)
		}
		c := usrCommit{hash: f[0], crewFix: len(strings.Fields(f[1])) == 1 && f[2] == usrCrewFix}
		if len(f) == 4 {
			c.paths = strings.Fields(f[3])
		}
		list = append(list, c)
	}
	return list, nil
}

// usrNotCrew returns the hashes of the commits that are not crew review-fix commits.
func usrNotCrew(commits []usrCommit) []string {
	var other []string
	for _, c := range commits {
		if !c.crewFix {
			other = append(other, c.hash)
		}
	}
	return other
}

// cleanMerge checks that m is Forge's clean merge of main (P-131 (2) Intervening merges).
func (w *usrWorld) cleanMerge(m string) error {
	line, err := w.git("log", "-1", "--format=%ae %T %P", m)
	if err != nil {
		return err
	}
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != "forge-merger@local" {
		return fmt.Errorf("%s is not a two-parent merge by forge-merger@local: %q", m, strings.TrimSpace(line))
	}
	auto, err := w.git("merge-tree", "--write-tree", f[2], f[3])
	if err != nil {
		return fmt.Errorf("%s does not merge cleanly: %w", m, err)
	}
	if got := strings.TrimSpace(auto); got != f[1] {
		return fmt.Errorf("%s has tree %s, git merge-tree gives %s", m, f[1], got)
	}
	if _, err := w.git("merge-base", "--is-ancestor", f[3], "origin/main"); err != nil {
		return fmt.Errorf("%s merges %s, which is not on origin/main", m, f[3])
	}
	return nil
}

// --- Scenario 1.

func (w *usrWorld) listFirst(command string) error {
	if command != "git diff --name-status $(git merge-base origin/main HEAD) HEAD" {
		return fmt.Errorf("unexpected command %q", command)
	}
	base, err := w.git("merge-base", "origin/main", usrHead)
	if err != nil {
		return err
	}
	w.base = strings.TrimSpace(base)
	if w.first, err = w.gitLines("diff", "--name-status", w.base, usrHead); err != nil {
		return err
	}
	commits, err := w.commits("--no-merges", w.base+".."+usrHead)
	if err != nil {
		return err
	}
	for _, c := range commits {
		w.own = append(w.own, c.paths...)
		if c.crewFix {
			w.crew = append(w.crew, c.paths...)
		}
	}
	merges, err := w.gitLines("rev-list", "--merges", w.base+".."+usrHead)
	if err != nil {
		return err
	}
	for _, m := range merges {
		if err := w.cleanMerge(m); err != nil {
			return fmt.Errorf("a merge on the branch cannot be excluded: %w", err)
		}
	}
	return nil
}

func (w *usrWorld) listSecond(command string) error {
	args := strings.Fields(command)
	at, sep := slices.Index(args, "HEAD"), slices.Index(args, "--")
	if at < 0 || sep < at {
		return fmt.Errorf("%q does not diff HEAD over a pathspec", command)
	}
	args[at] = usrHead
	// A pathspec that names nothing would make an empty diff meaningless.
	files, err := w.gitLines(append([]string{"ls-tree", "-r", "--name-only", usrHead, "--"}, args[sep+1:]...)...)
	if err != nil {
		return err
	}
	for _, p := range args[sep+1:] {
		if !slices.ContainsFunc(files, func(f string) bool { return f == p || strings.HasPrefix(f, p+"/") }) {
			return fmt.Errorf("the PR head has no file at P-16 path %s", p)
		}
	}
	w.second, err = w.gitLines(args[1:]...)
	return err
}

func (w *usrWorld) firstHolds(table *godog.Table) error {
	rows, err := usrRows(table, "status", "path")
	if err != nil {
		return err
	}
	var errs []error
	var wanted []string
	for _, r := range rows {
		wanted = append(wanted, r[1])
		if line := r[0] + "\t" + r[1]; !slices.Contains(w.first, line) {
			errs = append(errs, fmt.Errorf("the list lacks %q: %q", line, w.first))
		}
	}
	paths := slices.Clone(w.own)
	for _, line := range w.first {
		paths = append(paths, strings.Split(line, "\t")[1:]...)
	}
	slices.Sort(paths)
	for _, p := range slices.Compact(paths) {
		if !slices.Contains(wanted, p) && !slices.Contains(w.crew, p) {
			errs = append(errs, fmt.Errorf("the branch changes %s, which is neither a stage file nor a crew fix", p))
		}
	}
	return errors.Join(errs...)
}

func (w *usrWorld) secondHolds() error {
	for _, p := range w.second {
		if !slices.Contains(w.crew, p) {
			return fmt.Errorf("P-16 path %s differs from 53ed7849 and no crew fix changed it", p)
		}
	}
	return nil
}

// --- Scenario 2.

func (w *usrWorld) addTree(name string) (*usrTree, error) {
	if w.tmp == "" {
		tmp, err := os.MkdirTemp("", "usr-e2e-")
		if err != nil {
			return nil, err
		}
		w.tmp = tmp
	}
	tree := &usrTree{name: name, dir: filepath.Join(w.tmp, strconv.Itoa(len(w.trees)))}
	w.trees = append(w.trees, tree)
	_, err := w.git("worktree", "add", "--quiet", "--detach", tree.dir, usrHead)
	return tree, err
}

func (w *usrWorld) headTree() error {
	if err := w.fullHistory("origin/main"); err != nil {
		return err
	}
	tree, err := w.addTree(usrOnHead)
	if err != nil {
		return err
	}
	return w.checkStatus(tree)
}

// checkStatus checks that tree differs from the PR head by its planted breach alone.
func (w *usrWorld) checkStatus(tree *usrTree) error {
	out, err := w.git("-C", tree.dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if got := strings.TrimRight(out, "\r\n"); got != tree.change {
		return fmt.Errorf("worktree %q has status %q, want %q", tree.name, got, tree.change)
	}
	return nil
}

// editLine replaces the one line of a new worktree's file whose trimmed text has prefix
// at with edit's result, given that line's indentation.
func (w *usrWorld) editLine(name, file, at string, edit func(indent, line string) string) error {
	tree, err := w.addTree(name)
	if err != nil {
		return err
	}
	tree.change = " M " + file
	path := filepath.Join(tree.dir, filepath.FromSlash(file))
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	found := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), at) {
			if found >= 0 {
				return fmt.Errorf("%s has more than one %q line", file, at)
			}
			found = i
		}
	}
	if found < 0 {
		return fmt.Errorf("%s has no %q line", file, at)
	}
	line := lines[found]
	lines[found] = edit(line[:len(line)-len(strings.TrimLeft(line, " "))], line)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return err
	}
	return w.checkStatus(tree)
}

func (w *usrWorld) gainsStep(name, file, step string) error {
	return w.editLine(name, file, "- name: Publish dsh", func(indent, line string) string {
		return indent + "- " + step + "\n" + line
	})
}

func (w *usrWorld) replacesKeyLine(name, file, text string) error {
	return w.editLine(name, file, "DSH_UPDATE_KEY:", func(indent, _ string) string { return indent + text })
}

func (w *usrWorld) copiesKey(name, from, to string) error {
	tree, err := w.addTree(name)
	if err != nil {
		return err
	}
	tree.change = "?? " + to
	key, err := os.ReadFile(filepath.Join(tree.dir, filepath.FromSlash(from)))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tree.dir, filepath.FromSlash(to)), key, 0o644); err != nil {
		return err
	}
	return w.checkStatus(tree)
}

// usrWarm reads every file under dir, 16 at a time. The review test reads them one by
// one, and on Windows the first read of a new file is slow (it is virus-scanned), so four
// cold runs would come close to go test's default 10-minute limit.
func usrWarm(dir string) error {
	paths := make(chan string)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range paths {
				_, _ = os.ReadFile(p) // the test itself reports a file it cannot read
			}
		}()
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			paths <- p
		}
		return err
	})
	close(paths)
	wg.Wait()
	return err
}

// runTests runs command in every worktree at once.
func (w *usrWorld) runTests(command string) error {
	words := strings.Fields(command)
	if len(words) < 3 || words[0] != "GOWORK=off" || words[1] != "go" {
		return fmt.Errorf("unexpected command %q", command)
	}
	for i := range words {
		words[i] = strings.Trim(words[i], "'")
	}
	errs := make([]error, len(w.trees))
	var wg sync.WaitGroup
	for i, tree := range w.trees {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			if errs[i] = usrWarm(tree.dir); errs[i] != nil {
				return
			}
			warm := time.Since(start)
			var out string
			out, tree.stderr, tree.code, errs[i] = usrExec(9*time.Minute, tree.dir, words[:1], words[1], words[2:]...)
			if errs[i] != nil {
				return
			}
			for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
				var e usrEvent
				if err := json.Unmarshal([]byte(line), &e); err != nil {
					errs[i] = fmt.Errorf("worktree %q: the stream holds %q: %w", tree.name, line, err)
					return
				}
				tree.events = append(tree.events, e)
			}
			fmt.Printf("    (%s: exit %d in %.0fs, %.0fs of it reading the worktree first)\n", tree.name, tree.code, time.Since(start).Seconds(), warm.Seconds())
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (w *usrWorld) tree(name string) (*usrTree, error) {
	for _, t := range w.trees {
		if t.name == name {
			return t, nil
		}
	}
	return nil, fmt.Errorf("no worktree %q", name)
}

// result returns test's terminal events (pass, fail or skip) and its output.
func (t *usrTree) result(test string) (ends []string, output string) {
	for _, e := range t.events {
		if e.Test != test {
			continue
		}
		switch e.Action {
		case "pass", "fail", "skip":
			ends = append(ends, e.Action)
		case "output":
			output += e.Output
		}
	}
	return ends, output
}

func (t *usrTree) log() string {
	var b strings.Builder
	for _, e := range t.events {
		if e.Action == "output" || e.Action == "build-output" {
			b.WriteString(e.Output)
		}
	}
	s := b.String() + t.stderr
	if len(s) > 4000 {
		s = "..." + s[len(s)-4000:]
	}
	return s
}

func (w *usrWorld) headPasses(table *godog.Table) error {
	tree, err := w.tree(usrOnHead)
	if err != nil {
		return err
	}
	rows, err := usrRows(table, "test")
	if err != nil {
		return err
	}
	var errs []error
	if tree.code != 0 {
		errs = append(errs, fmt.Errorf("the run on the head exits %d, want 0", tree.code))
	}
	for _, r := range rows {
		if ends, _ := tree.result(r[0]); !slices.Equal(ends, []string{"pass"}) {
			errs = append(errs, fmt.Errorf("%s has events %q, want one pass", r[0], ends))
		}
	}
	if len(errs) > 0 {
		errs = append(errs, errors.New(tree.log()))
	}
	return errors.Join(errs...)
}

func (w *usrWorld) breachFails(name, test, names string) error {
	tree, err := w.tree(name)
	if err != nil {
		return err
	}
	var errs []error
	if tree.code != 1 {
		errs = append(errs, fmt.Errorf("the run in %q exits %d, want 1", name, tree.code))
	}
	var failed []string
	for _, e := range tree.events {
		if e.Test != "" && e.Action == "fail" {
			failed = append(failed, e.Test)
		}
	}
	if !slices.Equal(failed, []string{test}) {
		errs = append(errs, fmt.Errorf("the failed tests in %q are %q, want only %s", name, failed, test))
	}
	if _, out := tree.result(test); !strings.Contains(out, names) {
		errs = append(errs, fmt.Errorf("%s's output in %q does not name %q", test, name, names))
	}
	if len(errs) > 0 {
		errs = append(errs, errors.New(tree.log()))
	}
	return errors.Join(errs...)
}

// cleanup removes the scenario's worktrees and their directory.
func (w *usrWorld) cleanup() error {
	var errs []error
	for _, t := range w.trees {
		if _, err := w.git("worktree", "remove", "--force", t.dir); err != nil {
			errs = append(errs, err)
		}
	}
	if w.tmp != "" {
		errs = append(errs, os.RemoveAll(w.tmp))
	}
	return errors.Join(errs...)
}

// --- Scenario 3.

func (w *usrWorld) readReview(r0 string) error {
	w.r0 = r0
	commits, err := w.gitLines("log", "--reverse", "--format=%H", r0+".."+usrHead, "--", usrReviewFile)
	if err != nil {
		return err
	}
	if len(commits) == 0 {
		return fmt.Errorf("no commit after %s changes %s", r0, usrReviewFile)
	}
	w.r = commits[0]
	if w.review, err = w.git("show", w.r+":"+usrReviewFile); err != nil {
		return err
	}
	verdicts := 0
	for _, line := range strings.Split(w.review, "\n") {
		m := usrVerdict.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		verdicts++
		if w.t == "" {
			w.t = m[3]
		}
		if m[3] != w.t {
			return fmt.Errorf("the verdict lines name both %s and %s", w.t, m[3])
		}
	}
	if verdicts != 4 {
		return fmt.Errorf("the review file at %s has %d verdict lines naming a full hash, want 4", w.r, verdicts)
	}
	fmt.Printf("    (<r> %s, <t> %s)\n", w.r, w.t)
	return nil
}

func (w *usrWorld) reviewIs(want string) error {
	if w.r != want {
		return fmt.Errorf("<r> is %s, want %s", w.r, want)
	}
	return nil
}

func (w *usrWorld) logIs(path string, want ...string) error {
	got, err := w.gitLines("log", "--format=%H", w.r, "--", path)
	if err != nil {
		return err
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("git log %s -- %s prints %q, want %q", w.r, path, got, want)
	}
	return nil
}

func (w *usrWorld) reviewFileLog(r0 string) error { return w.logIs(usrReviewFile, w.r, r0) }
func (w *usrWorld) reviewTestLog(t0 string) error { return w.logIs(usrReviewTest, w.t, t0) }

func (w *usrWorld) pairModifiesOne() error {
	for _, c := range [][2]string{{w.r, usrReviewFile}, {w.t, usrReviewTest}} {
		got, err := w.gitLines("diff", "--name-status", c[0]+"^", c[0])
		if err != nil {
			return err
		}
		if want := []string{"M\t" + c[1]}; !slices.Equal(got, want) {
			return fmt.Errorf("%s changes %q, want %q", c[0], got, want)
		}
	}
	return nil
}

func (w *usrWorld) onlyMergesBetween() error {
	line, err := w.gitLines("rev-list", "--first-parent", w.r)
	if err != nil {
		return err
	}
	t, r0 := slices.Index(line, w.t), slices.Index(line, w.r0)
	if t < 0 || r0 < t {
		return fmt.Errorf("the first-parent history of %s does not hold <t> %s and then <r0> %s", w.r, w.t, w.r0)
	}
	// line[0] is <r>, so these are the commits of <t>..<r>^ and of <r0>..<t>^.
	for _, m := range slices.Concat(line[1:t], line[t+1:r0]) {
		if err := w.cleanMerge(m); err != nil {
			return err
		}
		fmt.Printf("    (clean merge %s)\n", m)
	}
	return nil
}

// usrSections splits the review file at its "## " headings.
func usrSections(text string) (titles []string, bodies map[string][]string) {
	bodies = map[string][]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			titles = append(titles, title)
		} else if len(titles) > 0 {
			last := titles[len(titles)-1]
			bodies[last] = append(bodies[last], line)
		}
	}
	return titles, bodies
}

func (w *usrWorld) sectionsHold(table *godog.Table) error {
	rows, err := usrRows(table, "item", "clauses", "tests", "files")
	if err != nil {
		return err
	}
	titles, bodies := usrSections(w.review)
	var want []string
	var errs []error
	for _, r := range rows {
		title := "Item (" + r[0] + ")"
		want = append(want, title)
		clauses, err := strconv.Atoi(r[1])
		if err != nil {
			return err
		}
		if err := w.sectionHolds(r[0], bodies[title], clauses, strings.Fields(r[2]), strings.Fields(r[3])); err != nil {
			errs = append(errs, fmt.Errorf("section %s: %w", title, err))
		}
	}
	if !slices.Equal(titles, want) {
		errs = append(errs, fmt.Errorf("the sections are %q, want %q", titles, want))
	}
	return errors.Join(errs...)
}

func (w *usrWorld) sectionHolds(item string, body []string, clauses int, tests, files []string) error {
	var errs []error
	var verdicts, cited, passed []string
	for _, line := range body {
		switch {
		case strings.HasPrefix(line, "P-16 item ("):
			verdicts = append(verdicts, line)
		case strings.HasPrefix(line, "{"):
			var e usrEvent
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				errs = append(errs, fmt.Errorf("event line %q: %w", line, err))
			} else if e.Action != "pass" {
				errs = append(errs, fmt.Errorf("event line %q is not a pass", line))
			} else {
				passed = append(passed, e.Test)
			}
		default:
			m := usrCitation.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			cited = append(cited, m[1])
			if err := w.citationHolds(m[2], m[3], files); err != nil {
				errs = append(errs, fmt.Errorf("clause %s: %w", m[1], err))
			}
		}
	}
	if verdict := "P-16 item (" + item + "): pass at " + w.t; !slices.Equal(verdicts, []string{verdict}) {
		errs = append(errs, fmt.Errorf("verdict lines %q, want exactly %q (a fail verdict is a plan gap under P-93 (3))", verdicts, verdict))
	}
	var numbers []string
	for i := range clauses {
		numbers = append(numbers, strconv.Itoa(i+1))
	}
	if !slices.Equal(cited, numbers) {
		errs = append(errs, fmt.Errorf("citation lines numbered %q, want %q", cited, numbers))
	}
	slices.Sort(passed)
	if want := slices.Sorted(slices.Values(tests)); !slices.Equal(passed, want) {
		errs = append(errs, fmt.Errorf("pass events for %q, want %q", passed, want))
	}
	return errors.Join(errs...)
}

// citationHolds checks that path is one of files (an entry ending in "/" stands for the
// files under it) and that line is a line of it at <t>.
func (w *usrWorld) citationHolds(path, line string, files []string) error {
	if !slices.ContainsFunc(files, func(f string) bool {
		return path == f || strings.HasSuffix(f, "/") && strings.HasPrefix(path, f)
	}) {
		return fmt.Errorf("%s is not one of the item's files", path)
	}
	n, err := strconv.Atoi(line)
	if err != nil {
		return err
	}
	text, err := w.git("show", w.t+":"+path)
	if err != nil {
		return err
	}
	if count := len(strings.Split(strings.TrimSuffix(text, "\n"), "\n")); n < 1 || n > count {
		return fmt.Errorf("%s:%d is outside its %d lines at %s", path, n, count, w.t)
	}
	return nil
}

func (w *usrWorld) itemFilesChanged(to string) ([]string, error) {
	return w.gitLines(append([]string{"diff", "--name-only", w.t, to, "--"}, usrItemFiles...)...)
}

func (w *usrWorld) itemFilesUnchanged() error {
	changed, err := w.itemFilesChanged(w.r)
	if err == nil && len(changed) > 0 {
		err = fmt.Errorf("item files changed between %s and %s: %q", w.t, w.r, changed)
	}
	return err
}

func (w *usrWorld) laterCommitsAreCrewFixes() error {
	commits, err := w.commits(w.r+".."+usrHead, "--", usrReviewFile, usrReviewTest)
	if err != nil {
		return err
	}
	if other := usrNotCrew(commits); len(other) > 0 {
		return fmt.Errorf("commits after <r> that are not crew review-fix commits (a plan gap under P-93 (3)): %q", other)
	}
	for _, c := range commits {
		fmt.Printf("    (crew review-fix commit %s)\n", c.hash)
	}
	return nil
}

func (w *usrWorld) laterItemFilesAreCrewFixes() error {
	changed, err := w.itemFilesChanged(usrHead)
	if err != nil {
		return err
	}
	for _, p := range changed {
		commits, err := w.commits(w.r+".."+usrHead, "--", p)
		if err != nil {
			return err
		}
		if other := usrNotCrew(commits); len(commits) == 0 || len(other) > 0 {
			return fmt.Errorf("%s changed after <t>, but not by crew review-fix commits after <r> alone: %d commits, others %q", p, len(commits), other)
		}
		fmt.Printf("    (%s changed by crew fixes: the review file is stale supporting evidence, P-131 (4))\n", p)
	}
	return nil
}

// usrRows are the table's cells under a header of exactly these columns.
func usrRows(table *godog.Table, columns ...string) ([][]string, error) {
	var rows [][]string
	for _, r := range table.Rows {
		var cells []string
		for _, c := range r.Cells {
			cells = append(cells, c.Value)
		}
		rows = append(rows, cells)
	}
	if len(rows) < 2 || !slices.Equal(rows[0], columns) {
		return nil, fmt.Errorf("the step needs a table with columns %q and at least one row", columns)
	}
	return rows[1:], nil
}

// ---------------------------------------------------------------------------
// Step trace.

type usrTraceStep struct{ line, status string }

type usrTraceScenario struct {
	title string
	steps []usrTraceStep
}

var (
	usrTraceMu  sync.Mutex
	usrTraceLog []*usrTraceScenario
)

// usrReadFeature lists the feature's scenarios with their steps, in order.
func usrReadFeature() ([]*usrTraceScenario, error) {
	data, err := os.ReadFile(usrFeature)
	if err != nil {
		return nil, err
	}
	var out []*usrTraceScenario
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, &usrTraceScenario{title: strings.TrimSpace(title)})
			continue
		}
		kw, _, _ := strings.Cut(line, " ")
		if len(out) > 0 && slices.Contains([]string{"Given", "When", "Then", "And", "But"}, kw) {
			last := out[len(out)-1]
			last.steps = append(last.steps, usrTraceStep{line: line, status: "done"})
		}
	}
	return out, nil
}

// usrTracer prints each step and its outcome; the steps after a failure print nothing.
type usrTracer struct {
	feature []*usrTraceScenario
	current *usrTraceScenario
	start   time.Time
	failed  bool
}

func (tr *usrTracer) beforeScenario(sc *godog.Scenario) {
	tr.current, tr.failed = &usrTraceScenario{title: sc.Name}, false
	usrTraceMu.Lock()
	usrTraceLog = append(usrTraceLog, tr.current)
	usrTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *usrTracer) beforeStep(st *godog.Step) {
	if tr.failed {
		return
	}
	line := "Step " + st.Text
	for _, sc := range tr.feature {
		if i := len(tr.current.steps); sc.title == tr.current.title && i < len(sc.steps) && strings.HasSuffix(sc.steps[i].line, " "+st.Text) {
			line = sc.steps[i].line
		}
	}
	tr.current.steps = append(tr.current.steps, usrTraceStep{line: line})
	fmt.Printf("  %s\n", line)
	tr.start = time.Now()
}

func (tr *usrTracer) afterStep(status godog.StepResultStatus, err error) {
	if tr.failed || len(tr.current.steps) == 0 {
		return
	}
	last := &tr.current.steps[len(tr.current.steps)-1]
	secs := time.Since(tr.start).Seconds()
	switch {
	case err == nil && status == godog.StepPassed:
		last.status = "done"
		fmt.Printf("  -> done. (%.3fs)\n", secs)
		return
	case status == godog.StepSkipped:
		last.status = "skipped"
		fmt.Printf("  -> skipped: %v\n", err)
	default:
		msg := "step " + status.String()
		if err != nil {
			msg, _, _ = strings.Cut(err.Error(), "\n")
		}
		last.status = "error"
		fmt.Printf("  -> error: %s (%.3fs)\n", msg, secs)
	}
	tr.failed = true
}

// usrCheckTrace checks that each wanted scenario ran and traced exactly its steps, in
// order, each done.
func usrCheckTrace(want []*usrTraceScenario) error {
	usrTraceMu.Lock()
	defer usrTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(usrTraceLog, func(t *usrTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
		} else if got := usrTraceLog[i].steps; !slices.Equal(got, sc.steps) {
			errs = append(errs, fmt.Errorf("scenario %q traced %q, want %q", sc.title, got, sc.steps))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Registration and entrypoint.

func InitializeScenario_senders_uploads_importer_and_updater_update_signing_security_review(ctx *godog.ScenarioContext) {
	w := &usrWorld{}
	tr := &usrTracer{}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = usrWorld{}
		var err error
		tr.feature, err = usrReadFeature()
		tr.beforeScenario(sc)
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, w.cleanup())
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		tr.beforeStep(st)
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, _ *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		tr.afterStep(status, err)
		return c, nil
	})

	ctx.Step(`^this stage's PR head in a full-history checkout with "([^"]*)" fetched$`, w.fullHistory)
	ctx.Step(`^"([^"]*)" is listed with Forge's clean merges of main excluded$`, w.listFirst)
	ctx.Step(`^"(git diff --name-only [^"]*)" runs$`, w.listSecond)
	ctx.Step(`^the first list holds these lines plus only paths changed by Forge's review-crew fix commits:$`, w.firstHolds)
	ctx.Step(`^the second prints nothing or only P-16 paths those review-fix commits changed$`, w.secondHolds)

	ctx.Step(`^a fresh clean worktree of this stage's PR head$`, w.headTree)
	ctx.Step("^a scratch worktree \"([^\"]*)\" of it where \"([^\"]*)\" gains a step line `([^`]*)`$", w.gainsStep)
	ctx.Step(`^a scratch worktree "([^"]*)" of it where "([^"]*)" is copied to "([^"]*)"$`, w.copiesKey)
	ctx.Step("^a scratch worktree \"([^\"]*)\" of it where the DSH_UPDATE_KEY: line of \"([^\"]*)\" is replaced by `([^`]*)`$", w.replacesKeyLine)
	ctx.Step("^`([^`]*)` runs in each$", w.runTests)
	ctx.Step(`^on the head it exits 0 with a pass event and no skip or fail event for each of:$`, w.headPasses)
	ctx.Step("^in \"([^\"]*)\" it exits 1 with a fail event for \"([^\"]*)\" only, whose output names `([^`]*)`$", w.breachFails)

	ctx.Step(`^<r> is the first commit after "([0-9a-f]{40})" to change the review file, and <t> is the commit its four verdict lines name$`, w.readReview)
	ctx.Step(`^<r> is "([0-9a-f]{40})"$`, w.reviewIs)
	ctx.Step(`^at <r> the review file's log is exactly <r> then "([0-9a-f]{40})"$`, w.reviewFileLog)
	ctx.Step(`^at <r> the review test's log is exactly <t> then "([0-9a-f]{40})"$`, w.reviewTestLog)
	ctx.Step(`^<r> modifies only the review file and <t> modifies only the review test$`, w.pairModifiesOne)
	ctx.Step(`^<t> and <r0> are on the first-parent history of <r>, with only verified clean merges of main between <r0>, <t> and <r>$`, w.onlyMergesBetween)
	ctx.Step(`^the review file at <r> holds one section per item with a pass verdict at <t>, a citation per clause in the item's files and a pass event per test:$`, w.sectionsHold)
	ctx.Step(`^no item file changed between <t> and <r>$`, w.itemFilesUnchanged)
	ctx.Step(`^each commit after <r> on the review file or the review test is a crew review-fix commit$`, w.laterCommitsAreCrewFixes)
	ctx.Step(`^each item file changed between <t> and HEAD was changed after <r> by crew review-fix commits only$`, w.laterItemFilesAreCrewFixes)
}

// usrSelected reports whether go test's -run filter selects the scenario's subtest.
func usrSelected(title string) bool {
	f := flag.Lookup("test.run")
	if f == nil {
		return true
	}
	_, row, ok := strings.Cut(f.Value.String(), "/")
	if !ok {
		return true
	}
	re, err := regexp.Compile(row)
	return err != nil || re.MatchString(strings.ReplaceAll(title, " ", "_"))
}

func TestE2E_senders_uploads_importer_and_updater_update_signing_security_review(t *testing.T) {
	want, err := usrReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	want = slices.DeleteFunc(want, func(sc *usrTraceScenario) bool { return !usrSelected(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	usrTraceMu.Lock()
	usrTraceLog = nil
	usrTraceMu.Unlock()

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_update_signing_security_review,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{usrFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	if err := usrCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}
