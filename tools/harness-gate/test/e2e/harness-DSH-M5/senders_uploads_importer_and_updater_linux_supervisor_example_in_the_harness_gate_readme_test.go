//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// harness:DSH-M5 Stage 3.18 (P-117 (5)): the Linux supervisor example of
// tools/harness-gate/README.md. Scenario 1 reads this stage's PR head (#796): the
// files it changes against main, a git grep for the old "go run" example and the
// "Linux supervisor" paragraph. Scenario 2 takes the paragraph's two commands from
// that head, fills in its placeholders and runs them: the build in a fresh
// "git clone --shared" of the head in the lane machine's WSL distribution, and
// the supervisor from Windows through wsl.exe around "wsl.sh --bogus".

const (
	lsreGateModule = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	lsreFeature    = "senders_uploads_importer_and_updater_linux_supervisor_example_in_the_harness_gate_readme.feature"
	lsrePR         = 796
	// lsreHead is the PR head of #796; lsreSquash is the commit main received.
	lsreHead   = "da2b284467635eac9094a64467ea7d3d50bef7f7"
	lsreSquash = "834e3ddf6d93c5e236a384568fb1e6fa665fa4e3"
	lsreReadme = "tools/harness-gate/README.md"
	lsreParaAt = "**Linux supervisor**"
	lsreWSLExe = `C:\Windows\System32\wsl.exe`
	lsreWSLPre = lsreWSLExe + " -e bash -lc '"
	// lsreBuildTpl and lsreSupTpl are the paragraph's commands as P-117 (3) writes them.
	lsreBuildTpl = "cd <wdir> && GOWORK=off go -C tools/harness-gate build -o <wdir>/../harness-gate-<sha7> ."
	lsreSupTpl   = "cd <wdir> && exec <wdir>/../harness-gate-<sha7> lanerun --hold 235m --end-on-stdin-eof [--tree-state <file>] --log <inner log> -- bash <wdir>/tools/harness-gate/lanes/wsl.sh"
	lsreCPU      = "export GOFLAGS=-p=16 GOMAXPROCS=16; "
)

var lsrePlaceholder = regexp.MustCompile(`<[a-z0-9 ]+>`)

// ---------------------------------------------------------------------------
// Process helpers.

func lsreRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+lsreGateModule+"\n") {
			return filepath.Dir(filepath.Dir(dir)), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + lsreGateModule + " above the working directory")
		}
		dir = parent
	}
}

// lsreEnviron is the environment without GOWORK and GOFLAGS, plus extra.
func lsreEnviron(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(k, "GOWORK") || strings.EqualFold(k, "GOFLAGS")
	})
	return append(env, extra...)
}

type lsreRun struct {
	stdout, stderr string
	code           int
	took           time.Duration
}

func (r lsreRun) String() string {
	return fmt.Sprintf("exit %d after %s\nstdout:\n%s\nstderr:\n%s", r.code, r.took.Round(time.Millisecond), lsreTail(r.stdout), lsreTail(r.stderr))
}

func lsreTail(s string) string {
	if len(s) <= 3000 {
		return s
	}
	return "..." + s[len(s)-3000:]
}

// lsreExec runs name with args in dir; stdin, when set, is handed to the child
// as the file itself, so the child sees it open until the caller closes it.
func lsreExec(timeout time.Duration, dir string, stdin *os.File, name string, args ...string) (lsreRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = lsreEnviron("GIT_TERMINAL_PROMPT=0")
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r := lsreRun{
		stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"),
		stderr: strings.ReplaceAll(stderr.String(), "\r\n", "\n"),
		took:   time.Since(start),
	}
	if ctx.Err() != nil {
		return r, fmt.Errorf("%s %s did not end within %s\n%s", name, strings.Join(args, " "), timeout, r)
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return r, fmt.Errorf("run %s %v: %w", name, args, err)
		}
		r.code = exit.ExitCode()
	}
	return r, nil
}

func lsreGit(dir string, args ...string) (string, error) {
	r, err := lsreExec(5*time.Minute, dir, nil, "git", args...)
	if err != nil {
		return "", err
	}
	if r.code != 0 {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), r)
	}
	return r.stdout, nil
}

func lsreLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// lsreWSL runs script with bash -lc in the default WSL distribution, args as $1...
func lsreWSL(timeout time.Duration, script string, args ...string) (lsreRun, error) {
	return lsreExec(timeout, "", nil, lsreWSLExe, append([]string{"-e", "bash", "-lc", script, "bash"}, args...)...)
}

// ---------------------------------------------------------------------------
// The README paragraph.

// lsreParagraph is the "Linux supervisor" paragraph of readme: its opening text,
// its fenced example and the text after the fence. commands are the example's
// lines with their backslash continuations joined.
func lsreParagraph(readme string) (para, prose, commands []string, err error) {
	lines := strings.Split(strings.ReplaceAll(readme, "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, lsreParaAt) })
	if start < 0 {
		return nil, nil, nil, fmt.Errorf("%s has no line starting %q", lsreReadme, lsreParaAt)
	}
	i := start
	block := func() []string { // a run of non-blank lines, then the blanks after it
		var b []string
		for ; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
			b = append(b, lines[i])
		}
		for ; i < len(lines) && strings.TrimSpace(lines[i]) == ""; i++ {
		}
		return b
	}
	intro := block()
	fence := block()
	after := block()
	if len(fence) < 3 || !strings.HasPrefix(fence[0], "```") || fence[len(fence)-1] != "```" {
		return nil, nil, nil, fmt.Errorf("the %s paragraph has no fenced example after its opening text; found %q", lsreParaAt, fence)
	}
	if len(after) == 0 || strings.HasPrefix(after[0], "```") {
		return nil, nil, nil, fmt.Errorf("the %s paragraph has no text after its example", lsreParaAt)
	}
	cur := ""
	for _, l := range fence[1 : len(fence)-1] {
		l = strings.TrimSpace(l)
		if c, ok := strings.CutSuffix(l, `\`); ok {
			cur += strings.TrimSpace(c) + " "
			continue
		}
		commands = append(commands, cur+l)
		cur = ""
	}
	if cur != "" {
		return nil, nil, nil, fmt.Errorf("the example ends inside a continued line %q", cur)
	}
	para = append(append(append([]string{}, intro...), fence...), after...)
	prose = append(append([]string{}, intro...), after...)
	return para, prose, commands, nil
}

// lsreSentences splits text into sentences at a ".", "!" or "?" that ends a word
// followed by a space and a capital letter or the end of the text.
func lsreSentences(lines []string) []string {
	text := strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	var out []string
	start := 0
	for i := 0; i < len(text); i++ {
		if !strings.ContainsRune(".!?", rune(text[i])) {
			continue
		}
		if i+1 == len(text) || (text[i+1] == ' ' && i+2 < len(text) && text[i+2] >= 'A' && text[i+2] <= 'Z') {
			out = append(out, strings.TrimSpace(text[start:i+1]))
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(text[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

// ---------------------------------------------------------------------------
// World.

type lsreWorld struct {
	repo, readme, base string

	// Scenario 1.
	diffList, commitList []string
	grep, grepBase       lsreRun
	para, prose          []string
	commands             []string

	// Scenario 2.
	dir, wdir, bin, treeState, log string
	buildCmd, supCmd               string
	build, vcs, sup                lsreRun
	vcsRev, vcsMod                 string
	cloned                         bool
}

// head checks out nothing: it makes sure the PR head of #796 and origin/main are
// in the repository and reads the README at that head.
func (w *lsreWorld) head(ref string) error {
	if ref != "origin/main" {
		return fmt.Errorf("unexpected ref %q", ref)
	}
	repo, err := lsreRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	shallow, err := lsreGit(repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("the checkout is shallow; the scenario needs its full history (fetch-depth: 0)")
	}
	if r, err := lsreExec(2*time.Minute, repo, nil, "git", "fetch", "--quiet", "origin", "main"); err != nil || r.code != 0 {
		fmt.Printf("    (git fetch origin main did not complete; using the checkout's origin/main: %v %s)\n", err, strings.TrimSpace(r.stderr))
	}
	if _, err := lsreGit(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return fmt.Errorf("%s is not fetched: %w", ref, err)
	}
	if _, err := lsreGit(repo, "rev-parse", "--verify", "--quiet", lsreHead+"^{commit}"); err != nil {
		pull := "refs/pull/" + strconv.Itoa(lsrePR) + "/head"
		if r, err := lsreExec(2*time.Minute, repo, nil, "git", "fetch", "--quiet", "origin", pull); err != nil || r.code != 0 {
			return fmt.Errorf("the PR head %s of #%d is not in the repository and git fetch origin %s failed: %v %s", lsreHead, lsrePR, pull, err, r.stderr)
		}
		if _, err := lsreGit(repo, "rev-parse", "--verify", "--quiet", lsreHead+"^{commit}"); err != nil {
			return fmt.Errorf("git fetch origin %s did not bring %s: %w", pull, lsreHead, err)
		}
	}
	// The head is the change main received: its squash is on origin/main and
	// carries the same README.
	if _, err := lsreGit(repo, "merge-base", "--is-ancestor", lsreSquash, ref); err != nil {
		return fmt.Errorf("#%d's squash %s is not on %s: %w", lsrePR, lsreSquash, ref, err)
	}
	if r, err := lsreExec(time.Minute, repo, nil, "git", "diff", "--quiet", lsreSquash, lsreHead, "--", lsreReadme); err != nil || r.code != 0 {
		return fmt.Errorf("%s differs between the PR head %s and its squash %s: %v %s", lsreReadme, lsreHead, lsreSquash, err, r.stderr)
	}
	if w.readme, err = lsreGit(repo, "show", lsreHead+":"+lsreReadme); err != nil {
		return err
	}
	return nil
}

// --- Scenario 1.

// list runs the scenario's diff with HEAD the PR head, and lists the files of
// the head's own commits with every clean merge of main left out: a merge whose
// tree is not git merge-tree's of its parents adds the files it resolved.
func (w *lsreWorld) list(command string) error {
	if command != "git diff --name-only $(git merge-base origin/main HEAD) HEAD" {
		return fmt.Errorf("unexpected command %q", command)
	}
	base, err := lsreGit(w.repo, "merge-base", "origin/main", lsreHead)
	if err != nil {
		return err
	}
	w.base = strings.TrimSpace(base)
	out, err := lsreGit(w.repo, "diff", "--name-only", w.base, lsreHead)
	if err != nil {
		return err
	}
	w.diffList = lsreLines(out)
	own, err := lsreGit(w.repo, "log", "--no-merges", "--format=", "--name-only", w.base+".."+lsreHead)
	if err != nil {
		return err
	}
	files := lsreLines(own)
	merges, err := lsreGit(w.repo, "rev-list", "--merges", "--parents", w.base+".."+lsreHead)
	if err != nil {
		return err
	}
	for _, m := range lsreLines(merges) {
		f := strings.Fields(m)
		if len(f) != 3 {
			return fmt.Errorf("merge %s has %d parents; want 2", f[0], len(f)-1)
		}
		auto, err := lsreGit(w.repo, "merge-tree", "--write-tree", f[1], f[2])
		if err != nil {
			return fmt.Errorf("merge %s does not merge cleanly: %w", f[0], err)
		}
		got, err := lsreGit(w.repo, "diff", "--name-only", strings.Fields(auto)[0], f[0])
		if err != nil {
			return err
		}
		if resolved := lsreLines(got); len(resolved) > 0 {
			fmt.Printf("    (merge %s is not clean; it changes %v)\n", f[0][:7], resolved)
			files = append(files, resolved...)
		}
	}
	slices.Sort(files)
	w.commitList = slices.Compact(files)
	return nil
}

func (w *lsreWorld) runGrep(command string) error {
	const want = "git grep -n -F 'go -C tools/harness-gate run . lanerun' HEAD -- tools/harness-gate/README.md"
	if command != want {
		return fmt.Errorf("unexpected command %q", command)
	}
	args := []string{"grep", "-n", "-F", "go -C tools/harness-gate run . lanerun"}
	var err error
	if w.grep, err = lsreExec(time.Minute, w.repo, nil, "git", append(args, lsreHead, "--", lsreReadme)...); err != nil {
		return err
	}
	// The same search before the stage, so a pattern that never matched cannot pass.
	w.grepBase, err = lsreExec(time.Minute, w.repo, nil, "git", append(args, w.base, "--", lsreReadme)...)
	return err
}

func (w *lsreWorld) readParagraph(name string) error {
	if "**"+name+"**" != lsreParaAt {
		return fmt.Errorf("unexpected paragraph %q", name)
	}
	var err error
	w.para, w.prose, w.commands, err = lsreParagraph(w.readme)
	if err == nil {
		fmt.Printf("    (example at %s: %q)\n", lsreHead[:7], w.commands)
	}
	return err
}

func (w *lsreWorld) listIs(want string) error {
	var errs []error
	if !slices.Equal(w.diffList, []string{want}) {
		errs = append(errs, fmt.Errorf("git diff --name-only %s %s lists %q, want exactly %q", w.base[:7], lsreHead[:7], w.diffList, want))
	}
	if !slices.Equal(w.commitList, []string{want}) {
		errs = append(errs, fmt.Errorf("the PR head's own commits since %s change %q, want exactly %q", w.base[:7], w.commitList, want))
	}
	return errors.Join(errs...)
}

func (w *lsreWorld) grepEmpty() error {
	if w.grep.code != 1 || w.grep.stdout != "" {
		return fmt.Errorf("git grep at the PR head printed %q (exit %d), want nothing (exit 1)\n%s", w.grep.stdout, w.grep.code, w.grep.stderr)
	}
	if w.grepBase.code != 0 || strings.TrimSpace(w.grepBase.stdout) == "" {
		return fmt.Errorf("the same git grep at the merge base %s found nothing (exit %d), so it proves nothing at the head", w.base[:7], w.grepBase.code)
	}
	return nil
}

func (w *lsreWorld) exampleHolds(want string) error {
	if !slices.ContainsFunc(w.commands, func(c string) bool { return strings.Contains(c, want) }) {
		return fmt.Errorf("no command of the example holds %q: %q", want, w.commands)
	}
	return nil
}

func (w *lsreWorld) exampleHoldsEnding(want, end string) error {
	if !slices.ContainsFunc(w.commands, func(c string) bool { return strings.Contains(c, want) && strings.HasSuffix(c, " "+end) }) {
		return fmt.Errorf("no command of the example holds %q and ends %q: %q", want, end, w.commands)
	}
	return nil
}

func (w *lsreWorld) cites(ref string) error {
	sentences := lsreSentences(w.prose)
	if !slices.ContainsFunc(sentences, func(s string) bool { return strings.Contains(s, ref) }) {
		return fmt.Errorf("no sentence of the paragraph cites %s: %q", ref, sentences)
	}
	return nil
}

// --- Scenario 2.

// derive takes the paragraph's two commands from the PR head and fills them in
// as the scenario's run does: --hold 2m, the tree-state file, the log, and
// "--bogus" after wsl.sh.
func (w *lsreWorld) derive() error {
	_, _, commands, err := lsreParagraph(w.readme)
	if err != nil {
		return err
	}
	if len(commands) != 2 || commands[0] != lsreBuildTpl || commands[1] != lsreSupTpl {
		return fmt.Errorf("the example at the PR head is %q, want the build and supervisor commands %q", commands, []string{lsreBuildTpl, lsreSupTpl})
	}
	w.buildCmd = commands[0]
	sup := strings.Replace(commands[1], "--hold 235m", "--hold 2m", 1)
	sup = strings.Replace(sup, "[--tree-state <file>]", "--tree-state <file>", 1)
	w.supCmd = strings.Replace(sup, "<inner log>", "<log>", 1) + " --bogus"
	return nil
}

func (w *lsreWorld) fill(tpl string) (string, error) {
	r := strings.NewReplacer("<wdir>", w.wdir, "<sha7>", lsreHead[:7], "<file>", w.treeState, "<log>", w.log)
	s := r.Replace(tpl)
	if p := lsrePlaceholder.FindString(s); p != "" {
		return "", fmt.Errorf("%q keeps the placeholder %s", s, p)
	}
	return s, nil
}

func (w *lsreWorld) clone(how string) error {
	if how != "git clone --shared" {
		return fmt.Errorf("unexpected clone %q", how)
	}
	if runtime.GOOS != "windows" {
		return fmt.Errorf("this scenario runs wsl.exe from the lane machine's Windows host; this host is %s", runtime.GOOS)
	}
	if _, err := os.Stat(lsreWSLExe); err != nil {
		return fmt.Errorf("no WSL on this host: %w", err)
	}
	if err := w.head("origin/main"); err != nil {
		return err
	}
	if err := w.derive(); err != nil {
		return err
	}
	common, err := lsreGit(w.repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	p, err := lsreExec(time.Minute, "", nil, lsreWSLExe, "-e", "wslpath", "-a", strings.TrimSpace(common))
	if err != nil || p.code != 0 {
		return fmt.Errorf("wslpath -a %s: %v %s", strings.TrimSpace(common), err, p)
	}
	src := strings.TrimSpace(p.stdout)
	mk, err := lsreWSL(time.Minute, "mktemp -d /tmp/dsh-e2e-lsre.XXXXXX")
	if err != nil {
		return err
	}
	w.dir = strings.TrimSpace(mk.stdout)
	if mk.code != 0 || !strings.HasPrefix(w.dir, "/tmp/dsh-e2e-lsre.") {
		return fmt.Errorf("mktemp in WSL: %s", mk)
	}
	w.wdir = w.dir + "/agent-plugin"
	w.bin = w.dir + "/harness-gate-" + lsreHead[:7]
	r, err := lsreWSL(10*time.Minute,
		`set -e; git clone --quiet --shared --no-checkout "$1" "$2"; git -C "$2" -c advice.detachedHead=false checkout --quiet --detach "$3"; git -C "$2" rev-parse HEAD; cat "$2/.git/objects/info/alternates"`,
		src, w.wdir, lsreHead)
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("git clone --shared %s %s: %s", src, w.wdir, r)
	}
	out := lsreLines(r.stdout)
	if len(out) < 2 || out[0] != lsreHead {
		return fmt.Errorf("the clone's HEAD and alternates are %q, want %s and the source's objects", out, lsreHead)
	}
	w.cloned = true
	return nil
}

func (w *lsreWorld) privateTreeState() error {
	if w.dir == "" {
		return errors.New("no clone")
	}
	w.treeState = w.dir + "/tree-state"
	w.log = w.dir + "/lanerun.log"
	r, err := lsreWSL(time.Minute, `set -e; : > "$1"; chmod 600 "$1"; chmod 700 "$2"; test ! -e "$3"; stat -c '%a %U' "$1" "$2"`, w.treeState, w.dir, w.log)
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("create the tree-state file: %s", r)
	}
	if strings.Contains(w.supCmd, "--lock") {
		return fmt.Errorf("the supervisor command %q passes --lock", w.supCmd)
	}
	return nil
}

func (w *lsreWorld) runBuild() error {
	cmd, err := w.fill(w.buildCmd)
	if err != nil {
		return err
	}
	fmt.Printf("    (WSL: %s)\n", cmd)
	w.build, err = lsreWSL(10*time.Minute, lsreCPU+cmd)
	return err
}

func (w *lsreWorld) goVersionM(cmd string) error {
	if cmd != "go version -m" {
		return fmt.Errorf("unexpected command %q", cmd)
	}
	var err error
	if w.vcs, err = lsreWSL(2*time.Minute, `go version -m "$1"`, w.bin); err != nil {
		return err
	}
	for _, line := range lsreLines(w.vcs.stdout) {
		f := strings.Fields(line)
		if len(f) != 2 || f[0] != "build" {
			continue
		}
		if v, ok := strings.CutPrefix(f[1], "vcs.revision="); ok {
			w.vcsRev = v
		}
		if v, ok := strings.CutPrefix(f[1], "vcs.modified="); ok {
			w.vcsMod = v
		}
	}
	return nil
}

// runSupervisor runs the scenario's wsl.exe command, checked against the
// README's, with a pipe for standard input whose write end stays open until
// wsl.exe has exited.
func (w *lsreWorld) runSupervisor(command string) error {
	inner, ok := strings.CutPrefix(command, lsreWSLPre)
	if !ok || !strings.HasSuffix(inner, "'") {
		return fmt.Errorf("the command %q does not start %q and end with a quote", command, lsreWSLPre)
	}
	inner = strings.TrimSuffix(inner, "'")
	if inner != w.supCmd {
		return fmt.Errorf("the scenario runs %q but the README's command filled in is %q", inner, w.supCmd)
	}
	cmd, err := w.fill(inner)
	if err != nil {
		return err
	}
	r, wr, err := os.Pipe()
	if err != nil {
		return err
	}
	defer wr.Close()
	defer r.Close()
	fmt.Printf("    (Windows: %s -e bash -lc '%s')\n", lsreWSLExe, cmd)
	w.sup, err = lsreExec(5*time.Minute, "", r, lsreWSLExe, "-e", "bash", "-lc", cmd)
	return err
}

func (w *lsreWorld) buildExits0() error {
	if w.build.code != 0 {
		return fmt.Errorf("the build: %s", w.build)
	}
	return nil
}

func (w *lsreWorld) vcsClean() error {
	if w.vcsRev != lsreHead || w.vcsMod != "false" {
		return fmt.Errorf("go version -m %s shows vcs.revision=%q vcs.modified=%q, want %s and false\n%s", w.bin, w.vcsRev, w.vcsMod, lsreHead, w.vcs)
	}
	return nil
}

func (w *lsreWorld) statusEmpty(command string) error {
	if command != "git -C <wdir> status --porcelain --untracked-files=all" {
		return fmt.Errorf("unexpected command %q", command)
	}
	r, err := lsreWSL(2*time.Minute, `git -C "$1" status --porcelain --untracked-files=all`, w.wdir)
	if err != nil {
		return err
	}
	if r.code != 0 || r.stdout != "" {
		return fmt.Errorf("git -C %s status: %s", w.wdir, r)
	}
	return nil
}

func (w *lsreWorld) wslExits(code int) error {
	if w.sup.code != code {
		return fmt.Errorf("wsl.exe: %s, want exit %d", w.sup, code)
	}
	// The exit is wsl.sh's own refusal, not one of lanerun's.
	if !strings.Contains(w.sup.stderr, "wsl lane: unknown argument --bogus") {
		return fmt.Errorf("wsl.exe exited %d without wsl.sh's refusal of --bogus on standard error:\n%s", code, w.sup.stderr)
	}
	return nil
}

func (w *lsreWorld) logHolds(command, exit, setup string) error {
	want, err := w.fill(command)
	if err != nil {
		return err
	}
	r, err := lsreWSL(time.Minute, `cat "$1"`, w.log)
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("read %s: %s", w.log, r)
	}
	lines := lsreLines(r.stdout)
	var errs []error
	if !slices.ContainsFunc(lines, func(l string) bool { return l == want || l == want+" --bogus" }) {
		errs = append(errs, fmt.Errorf("no line %q", want))
	}
	if !slices.Contains(lines, exit) {
		errs = append(errs, fmt.Errorf("no line %q", exit))
	}
	if slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, setup) }) {
		errs = append(errs, fmt.Errorf("a %q line", setup))
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s: %w\n%s", w.log, errors.Join(errs...), r.stdout)
	}
	return nil
}

// cleanup removes the clone, the binary, the tree-state file and the log.
func (w *lsreWorld) cleanup() {
	if w.dir == "" {
		return
	}
	r, err := lsreWSL(2*time.Minute, `rm -rf "$1" && test ! -e "$1"`, w.dir)
	if err != nil || r.code != 0 {
		fmt.Printf("    (could not remove %s in WSL: %v %s)\n", w.dir, err, r.stderr)
	}
}

// ---------------------------------------------------------------------------
// Step trace.

type lsreTraceStep struct{ line, status string }

type lsreTraceScenario struct {
	title string
	steps []lsreTraceStep
}

type lsreFeatureScenario struct {
	title string
	steps []string
}

var (
	lsreTraceMu  sync.Mutex
	lsreTraceLog []*lsreTraceScenario
)

func lsreReadFeature() ([]lsreFeatureScenario, map[string]string, error) {
	data, err := os.ReadFile(lsreFeature)
	if err != nil {
		return nil, nil, err
	}
	var out []lsreFeatureScenario
	keywords := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, lsreFeatureScenario{title: strings.TrimSpace(title)})
			continue
		}
		for _, kw := range []string{"Given", "When", "Then", "And", "But"} {
			if text, ok := strings.CutPrefix(line, kw+" "); ok && len(out) > 0 {
				out[len(out)-1].steps = append(out[len(out)-1].steps, kw+" "+text)
				if _, seen := keywords[text]; !seen {
					keywords[text] = kw
				}
			}
		}
	}
	return out, keywords, nil
}

type lsreTracer struct {
	keywords map[string]string
	current  *lsreTraceScenario
	start    time.Time
	failed   bool
}

func (tr *lsreTracer) beforeScenario(sc *godog.Scenario) {
	tr.current = &lsreTraceScenario{title: sc.Name}
	tr.failed = false
	lsreTraceMu.Lock()
	lsreTraceLog = append(lsreTraceLog, tr.current)
	lsreTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *lsreTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	kw := tr.keywords[st.Text]
	if kw == "" {
		kw = "Step"
	}
	tr.current.steps = append(tr.current.steps, lsreTraceStep{line: kw + " " + st.Text})
	fmt.Printf("  %s %s\n", kw, st.Text)
	tr.start = time.Now()
}

func (tr *lsreTracer) afterStep(status godog.StepResultStatus, err error) {
	if tr.failed || tr.current == nil || len(tr.current.steps) == 0 {
		return
	}
	last := &tr.current.steps[len(tr.current.steps)-1]
	secs := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
	switch {
	case err == nil && status == godog.StepPassed:
		last.status = "done"
		fmt.Printf("  -> done. (%s)\n", secs)
	case status == godog.StepSkipped:
		last.status = "skipped"
		fmt.Printf("  -> skipped: %v (%s)\n", err, secs)
		tr.failed = true
	default:
		msg := fmt.Sprintf("step %s", status)
		if err != nil {
			msg, _, _ = strings.Cut(err.Error(), "\n")
		}
		last.status = "error"
		fmt.Printf("  -> error: %s (%s)\n", msg, secs)
		tr.failed = true
	}
}

// lsreCheckTrace checks that every wanted scenario ran and traced every one of
// its steps, in order, each done.
func lsreCheckTrace(want []lsreFeatureScenario) error {
	lsreTraceMu.Lock()
	defer lsreTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(lsreTraceLog, func(t *lsreTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := lsreTraceLog[i].steps
		for j, line := range sc.steps {
			switch {
			case j >= len(got):
				errs = append(errs, fmt.Errorf("scenario %q: step %q printed nothing", sc.title, line))
			case got[j].line != line:
				errs = append(errs, fmt.Errorf("scenario %q: step %d traced as %q, want %q", sc.title, j+1, got[j].line, line))
			case got[j].status != "done":
				errs = append(errs, fmt.Errorf("scenario %q: step %q ended %q, want done", sc.title, line, got[j].status))
			}
		}
		if len(got) > len(sc.steps) {
			errs = append(errs, fmt.Errorf("scenario %q traced %d steps, the feature has %d", sc.title, len(got), len(sc.steps)))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Registration and entrypoint.

func lsreStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_senders_uploads_importer_and_updater_linux_supervisor_example_in_the_harness_gate_readme(ctx *godog.ScenarioContext) {
	w := &lsreWorld{}
	_, keywords, _ := lsreReadFeature()
	tr := &lsreTracer{keywords: keywords}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = lsreWorld{}
		tr.beforeScenario(sc)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.cleanup()
		return c, err
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		tr.beforeStep(st)
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, _ *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		tr.afterStep(status, err)
		return c, nil
	})

	ctx.Step(`^this stage's PR head with "([^"]*)" fetched$`, w.head)
	ctx.Step(`^"([^"]*)" is listed with Forge's clean merges of main excluded$`, w.list)
	ctx.Step(`^"(git grep [^"]*)" runs$`, w.runGrep)
	ctx.Step(`^the "([^"]*)" paragraph of tools/harness-gate/README\.md is read$`, w.readParagraph)
	ctx.Step(`^the list is exactly "([^"]*)"$`, w.listIs)
	ctx.Step(lsreStep("the grep prints nothing"), w.grepEmpty)
	ctx.Step(`^the paragraph's example holds "([^"]*)"$`, w.exampleHolds)
	ctx.Step(`^the paragraph's example holds "([^"]*)" ending "([^"]*)"$`, w.exampleHoldsEnding)
	ctx.Step(`^the paragraph has a sentence citing "([^"]*)"$`, w.cites)

	ctx.Step(`^a fresh "([^"]*)" of the PR head at an absolute path <wdir> in the lane machine's WSL distribution$`, w.clone)
	ctx.Step(lsreStep("a private --tree-state file under /tmp and no --lock"), w.privateTreeState)
	ctx.Step(lsreStep("the README's build command runs"), w.runBuild)
	ctx.Step(`^"([^"]*)" reads the binary$`, w.goVersionM)
	ctx.Step(`^"(.*)" runs from Windows with its standard input held open$`, w.runSupervisor)
	ctx.Step(lsreStep("the build exits 0"), w.buildExits0)
	ctx.Step(lsreStep("the binary shows the head's vcs.revision and vcs.modified=false"), w.vcsClean)
	ctx.Step(`^"([^"]*)" prints nothing$`, w.statusEmpty)
	ctx.Step(`^wsl\.exe exits (\d+)$`, w.wslExits)
	ctx.Step(`^the log holds "([^"]*)", "([^"]*)" and no "([^"]*)" line$`, w.logHolds)
}

// lsreSelectsScenario reports whether go test's -run filter can select the
// subtest of the scenario titled title.
func lsreSelectsScenario(title string) bool {
	f := flag.Lookup("test.run")
	if f == nil {
		return true
	}
	parts := strings.SplitN(f.Value.String(), "/", 2)
	if len(parts) < 2 {
		return true
	}
	re, err := regexp.Compile(parts[1])
	if err != nil {
		return true
	}
	return re.MatchString(strings.ReplaceAll(title, " ", "_"))
}

func TestE2E_senders_uploads_importer_and_updater_linux_supervisor_example_in_the_harness_gate_readme(t *testing.T) {
	want, _, err := lsreReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	want = slices.DeleteFunc(want, func(sc lsreFeatureScenario) bool { return !lsreSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	lsreTraceMu.Lock()
	lsreTraceLog = nil
	lsreTraceMu.Unlock()

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_linux_supervisor_example_in_the_harness_gate_readme,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{lsreFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	if err := lsreCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}
