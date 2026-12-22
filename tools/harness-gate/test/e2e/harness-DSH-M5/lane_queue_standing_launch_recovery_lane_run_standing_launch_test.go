//go:build e2e

package e2e

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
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

// harness:DSH-M5 Stage 19.1 (P-172 (1)): "harness-gate lanerun --stand <d>".
// Scenarios 1 and 2 run their go test commands on this Windows host (on a temp
// copy of HEAD's module, not the working tree) and in the lane machine's WSL
// distribution (on a copy of HEAD's module on its own file system, the flock
// path), both from one git archive of HEAD, map each clause to the test that
// proves it, and drive a harness-gate built from a fixture git repository of
// HEAD's module over lane locks under a temp directory. Scenario 3 reads this
// stage's squash commit S191 on origin/main, found by content as P-172 (2)
// finds it, and its PR description.

const (
	rslModule    = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	rslRepoSlug  = "smartpcr/agent-plugin"
	rslQ         = "975f3c46ab398502bab7bc90e3af33480b6ef680" // Stage 3.15's squash commit Q
	rslPR        = 867
	rslFeature   = "lane_queue_standing_launch_recovery_lane_run_standing_launch.feature"
	rslHelperEnv = "RSL_E2E_HELPER"
	rslBlockHead = "## Standing launch (P-172)"
	rslStamp     = "2006-01-02T15:04:05.000Z" // laneQueueStamp
	rslCmdPrefix = "GOWORK=off go -C tools/harness-gate test "
	rslOldTests  = "LaneQueue|Lanerun|Lanediag|LaneLock"
	// rslPreflightFail is how a missing GitHub service is recorded (P-87 (3) (e)).
	rslPreflightFail = "fail (preflight: service:github-test-repo)"
)

var (
	rslStepOne   = []string{"lanerun.go", "lanerun_test.go", "lanequeue.go", "lanequeue_test.go", "main.go", "README.md"}
	rslTestFiles = []string{"tools/harness-gate/lanerun_test.go", "tools/harness-gate/lanequeue_test.go"}
	rslSkipCall  = regexp.MustCompile(`\.Skip(?:f|Now)?\(`)
	rslPassLine  = regexp.MustCompile(`^\s*--- PASS: `)
	rslFailLine  = regexp.MustCompile(`^\s*--- FAIL: `)
)

// ---------------------------------------------------------------------------
// Processes and git.

func rslModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+rslModule+"\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + rslModule + " above the working directory")
		}
		dir = parent
	}
}

func rslRepoRoot() (string, error) {
	mod, err := rslModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(mod)), nil
}

// rslEnviron is the environment without GOWORK, GOFLAGS (no e2e tag reaches a
// child) and the helper switch, plus extra.
func rslEnviron(extra ...string) []string {
	drop := []string{"GOWORK", "GOFLAGS", rslHelperEnv}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(k, d) })
	})
	return append(env, extra...)
}

type rslExecResult struct {
	stdout, stderr string
	code           int
	took           time.Duration
}

func rslTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

func rslExec(ctx context.Context, timeout time.Duration, dir string, env []string, stdin io.Reader, name string, args ...string) (rslExecResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, stdin
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r := rslExecResult{
		stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"),
		stderr: strings.ReplaceAll(stderr.String(), "\r\n", "\n"),
		took:   time.Since(start),
	}
	if ctx.Err() != nil {
		return r, fmt.Errorf("%s %s did not end within %s\nstderr:\n%s", name, strings.Join(args, " "), timeout, rslTail(r.stderr, 2000))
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

func rslGit(dir string, args ...string) (string, error) {
	full := append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	r, err := rslExec(context.Background(), 5*time.Minute, dir, rslEnviron("GIT_TERMINAL_PROMPT=0"), nil, "git", full...)
	if err != nil {
		return "", err
	}
	if r.code != 0 {
		return "", fmt.Errorf("git %s: exit %d\n%s", strings.Join(args, " "), r.code, rslTail(r.stderr, 2000))
	}
	return r.stdout, nil
}

// rslFindStage is S191 on ref: the oldest commit that changes the count of the
// string "stand" (with its quotes) in lanerun.go, as P-172 (2) finds it. It must
// have one parent and hold Q.
func rslFindStage(repo, ref string) (string, error) {
	out, err := rslGit(repo, "log", ref, "--format=%H", "--reverse", "-S", `"stand"`, "--", "tools/harness-gate/lanerun.go")
	if err != nil {
		return "", err
	}
	hashes := strings.Fields(out)
	if len(hashes) == 0 {
		return "", fmt.Errorf(`no commit of %s brings "stand" into tools/harness-gate/lanerun.go`, ref)
	}
	s := hashes[0]
	parents, err := rslGit(repo, "log", "-1", "--format=%P", s)
	if err != nil {
		return "", err
	}
	if n := len(strings.Fields(parents)); n != 1 {
		return "", fmt.Errorf("S191 %s has %d parents, want one (a squash commit)", s, n)
	}
	if _, err := rslGit(repo, "merge-base", "--is-ancestor", rslQ, s); err != nil {
		return "", fmt.Errorf("Q %s is not an ancestor of S191 %s: %w", rslQ, s, err)
	}
	return s, nil
}

func rslShow(repo, rev, path string) (string, error) {
	return rslGit(repo, "show", rev+":"+path)
}

// rslShowMany reads each "rev:path" blob of specs through one git cat-file
// --batch, so a long list costs one process, not one per file.
func rslShowMany(repo string, specs []string) (map[string]string, error) {
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir, cmd.Env = repo, rslEnviron("GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader(strings.Join(specs, "\n") + "\n")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git cat-file --batch: %v\n%s", err, rslTail(stderr.String(), 2000))
	}
	rd := bufio.NewReader(&out)
	blobs := map[string]string{}
	for _, spec := range specs {
		head, err := rd.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch: no header for %s: %w", spec, err)
		}
		f := strings.Fields(head)
		if len(f) != 3 || f[1] != "blob" {
			return nil, fmt.Errorf("git cat-file --batch: %s: %q", spec, strings.TrimSpace(head))
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch: %s: size %q", spec, f[2])
		}
		b := make([]byte, size+1) // the blob and its trailing newline
		if _, err := io.ReadFull(rd, b); err != nil {
			return nil, fmt.Errorf("git cat-file --batch: %s: %w", spec, err)
		}
		blobs[spec] = strings.ReplaceAll(string(b[:size]), "\r\n", "\n")
	}
	return blobs, nil
}

// rslFuncs maps each function of src ("Name", or "Recv.Name" for a method) to
// its declaration and its body.
func rslFuncs(src string) (decl, body map[string]string, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "src.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	decl, body = map[string]string{}, map[string]string{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) > 0 {
			t := fd.Recv.List[0].Type
			if s, ok := t.(*ast.StarExpr); ok {
				t = s.X
			}
			if id, ok := t.(*ast.Ident); ok {
				name = id.Name + "." + name
			}
		}
		decl[name] = src[fset.Position(fd.Pos()).Offset:fset.Position(fd.End()).Offset]
		body[name] = src[fset.Position(fd.Body.Pos()).Offset:fset.Position(fd.Body.End()).Offset]
	}
	return decl, body, nil
}

func rslTests(decl map[string]string) []string {
	var out []string
	for name := range decl {
		if strings.HasPrefix(name, "Test") {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// ---------------------------------------------------------------------------
// The scenarios' go test commands on both hosts, run once for the suite.

// rslRun is one go test command on one host, run with -json added.
type rslRun struct {
	host, cmd string
	code      int
	results   map[string]string // top-level test of the harness-gate package: pass, fail or skip
	pkgs      map[string]string
	output    []string // every output line, in order
	testOut   map[string]string
	pkgOut    map[string]string // package-level output (build errors, timeout panics)
	stderr    string
}

func (r *rslRun) count(re *regexp.Regexp) int {
	n := 0
	for _, l := range r.output {
		if re.MatchString(l) {
			n++
		}
	}
	return n
}

// ok is exit 0, no --- FAIL line and every package passing or without tests.
// On a failure it names each failing test with the tail of its output.
func (r *rslRun) ok() error {
	var errs []error
	if r.code != 0 {
		errs = append(errs, fmt.Errorf("%s: %q exited %d:\n%s", r.host, r.cmd, r.code, rslTail(r.stderr, 2000)))
	}
	if n := r.count(rslFailLine); n != 0 {
		var lines []string
		for _, l := range r.output {
			if rslFailLine.MatchString(l) {
				lines = append(lines, strings.TrimSpace(l))
			}
		}
		errs = append(errs, fmt.Errorf("%s: %q printed %d --- FAIL lines:\n  %s", r.host, r.cmd, n, strings.Join(lines, "\n  ")))
	}
	for _, name := range slices.Sorted(maps.Keys(r.results)) {
		if r.results[name] == "fail" {
			errs = append(errs, fmt.Errorf("%s: %s failed; its output:\n%s", r.host, name, rslTail(r.testOut[name], 4000)))
		}
	}
	for pkg, a := range r.pkgs {
		if a != "pass" && a != "skip" {
			errs = append(errs, fmt.Errorf("%s: %q: package %s: %s\n%s", r.host, r.cmd, pkg, a, rslTail(r.pkgOut[pkg], 2000)))
		}
	}
	if len(r.pkgs) == 0 {
		errs = append(errs, fmt.Errorf("%s: %q reported no package", r.host, r.cmd))
	}
	return errors.Join(errs...)
}

func rslParse(host, cmd string, res rslExecResult) *rslRun {
	r := &rslRun{host: host, cmd: cmd, code: res.code, stderr: res.stderr,
		results: map[string]string{}, pkgs: map[string]string{}, testOut: map[string]string{}, pkgOut: map[string]string{}}
	sc := bufio.NewScanner(strings.NewReader(res.stdout))
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev struct{ Action, Package, Test, Output string }
		if json.Unmarshal([]byte(strings.TrimSpace(sc.Text())), &ev) != nil {
			continue
		}
		top, _, sub := strings.Cut(ev.Test, "/")
		switch {
		case ev.Action == "output":
			r.output = append(r.output, strings.TrimRight(ev.Output, "\r\n"))
			if ev.Package == rslModule && ev.Test != "" {
				r.testOut[top] += ev.Output
			}
			if ev.Test == "" {
				r.pkgOut[ev.Package] += ev.Output
			}
		case ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip":
		case ev.Test == "":
			r.pkgs[ev.Package] = ev.Action
		case !sub && ev.Package == rslModule:
			r.results[top] = ev.Action
		}
	}
	return r
}

// rslJSONArgs is the command's go arguments with -json after "test".
func rslJSONArgs(cmd string) ([]string, error) {
	rest, ok := strings.CutPrefix(cmd, rslCmdPrefix)
	if !ok {
		return nil, fmt.Errorf("command %q does not start with %q", cmd, rslCmdPrefix)
	}
	args := []string{"-C", "tools/harness-gate", "test", "-json"}
	var cur strings.Builder
	quoted, have := false, false
	for _, c := range rest {
		switch {
		case c == '\'':
			quoted, have = !quoted, true
		case c == ' ' && !quoted:
			if have {
				args = append(args, cur.String())
			}
			cur.Reset()
			have = false
		default:
			cur.WriteRune(c)
			have = true
		}
	}
	if quoted {
		return nil, fmt.Errorf("command %q has an open quote", cmd)
	}
	if have {
		args = append(args, cur.String())
	}
	return args, nil
}

// rslJob is one command on one host. Each scenario waits only for its own
// commands, so its later steps run while another scenario's commands go on.
type rslJob struct {
	done chan struct{}
	run  *rslRun
	err  error
}

var rslUnit struct {
	once   sync.Once
	cancel context.CancelFunc
	wg     sync.WaitGroup
	jobs   map[string]*rslJob // host + " " + command
	// The Windows half's copy of HEAD's tools/harness-gate, made once.
	winOnce sync.Once
	winDir  string
	winErr  error
}

func rslJobKey(host, cmd string) string { return host + " " + cmd }

// rslWindowsCopy extracts the same git archive of HEAD's tools/harness-gate that
// the WSL half and the built harness-gate use into a temp directory here, so
// the Windows half tests HEAD and not the checkout's working tree (uncommitted
// or untracked changes would otherwise make the two hosts test different code).
func rslWindowsCopy() (string, error) {
	rslUnit.winOnce.Do(func() {
		repo, err := rslRepoRoot()
		if err != nil {
			rslUnit.winErr = err
			return
		}
		arch, err := rslArchive(repo)
		if err != nil {
			rslUnit.winErr = err
			return
		}
		dir, err := os.MkdirTemp("", "dsh-e2e-rsl-win-")
		if err != nil {
			rslUnit.winErr = err
			return
		}
		rslUnit.winDir = dir
		if err := rslExtract(arch, dir); err != nil {
			rslUnit.winErr = fmt.Errorf("extract HEAD's tools/harness-gate into %s: %w", dir, err)
		}
	})
	return rslUnit.winDir, rslUnit.winErr
}

// rslRunWindows runs one command here, in the Windows copy of HEAD's module.
func rslRunWindows(ctx context.Context, c string) (*rslRun, error) {
	dir, err := rslWindowsCopy()
	if err != nil {
		return nil, err
	}
	args, err := rslJSONArgs(c)
	if err != nil {
		return nil, err
	}
	res, err := rslExec(ctx, 25*time.Minute, dir, rslEnviron("GOWORK=off", "GOFLAGS=-p=16", "GOMAXPROCS=16"), nil, "go", args...)
	if err != nil {
		return nil, err
	}
	fmt.Printf("    (%s: %q exit %d in %s)\n", runtime.GOOS, c, res.code, res.took.Round(time.Millisecond))
	return rslParse(runtime.GOOS, c, res), nil
}

// rslWSLCopy copies HEAD's tools/harness-gate into its own /tmp directory of the
// default WSL distribution and returns wsl.exe and that directory.
func rslWSLCopy(ctx context.Context) (string, string, error) {
	if runtime.GOOS != "windows" {
		return "", "", fmt.Errorf("the WSL half runs from the Windows lane host; this host is %s", runtime.GOOS)
	}
	wsl, err := exec.LookPath("wsl.exe")
	if err != nil {
		return "", "", fmt.Errorf("no WSL on this host: %w", err)
	}
	repo, err := rslRepoRoot()
	if err != nil {
		return "", "", err
	}
	arch, err := rslArchive(repo)
	if err != nil {
		return "", "", err
	}
	mk, err := rslExec(ctx, 5*time.Minute, repo, rslEnviron(), bytes.NewReader(arch), wsl, "-e", "bash", "-c", "d=$(mktemp -d /tmp/dsh-e2e-rsl.XXXXXX) && tar -x -C $d && printf %s $d")
	if err != nil {
		return "", "", err
	}
	dir := strings.TrimSpace(mk.stdout)
	if mk.code != 0 || !strings.HasPrefix(dir, "/tmp/dsh-e2e-rsl.") {
		return "", "", fmt.Errorf("copy the module into WSL: exit %d %s", mk.code, mk.stderr)
	}
	return wsl, dir, nil
}

// rslRunWSL runs one command in the WSL copy dir.
func rslRunWSL(ctx context.Context, wsl, dir, c string) (*rslRun, error) {
	repo, err := rslRepoRoot()
	if err != nil {
		return nil, err
	}
	// The script goes through stdin, so no quoting crosses wsl.exe.
	script := "set -e\ncd " + dir + "\nexport GOFLAGS=-p=16 GOMAXPROCS=16\n" + strings.Replace(c, " test ", " test -json ", 1) + "\n"
	res, err := rslExec(ctx, 25*time.Minute, repo, rslEnviron(), strings.NewReader(script), wsl, "-e", "bash", "-l", "-s")
	if err != nil {
		return nil, err
	}
	fmt.Printf("    (WSL: %q exit %d in %s)\n", c, res.code, res.took.Round(time.Millisecond))
	return rslParse("WSL", c, res), nil
}

// rslArchive is the tar of HEAD's tools/harness-gate, byte for byte.
func rslArchive(repo string) ([]byte, error) {
	cmd := exec.Command("git", "archive", "--format=tar", "HEAD", "tools/harness-gate")
	cmd.Dir, cmd.Env = repo, rslEnviron()
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git archive HEAD tools/harness-gate: %v\n%s", err, stderr.String())
	}
	return out.Bytes(), nil
}

// rslStartUnit starts each chain on both hosts: the chains run side by side,
// the commands of one chain (one scenario's "and then") one after another.
func rslStartUnit(chains [][]string) {
	rslUnit.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		rslUnit.cancel, rslUnit.jobs = cancel, map[string]*rslJob{}
		for _, host := range []string{runtime.GOOS, "WSL"} {
			for _, chain := range chains {
				for _, c := range chain {
					rslUnit.jobs[rslJobKey(host, c)] = &rslJob{done: make(chan struct{})}
				}
			}
		}
		run := func(host string, chain []string, one func(string) (*rslRun, error)) {
			var err error
			for _, c := range chain {
				j := rslUnit.jobs[rslJobKey(host, c)]
				if j.err = err; err == nil {
					j.run, j.err = one(c)
					err = j.err
				}
				close(j.done)
			}
		}
		for _, chain := range chains {
			rslUnit.wg.Add(1)
			go func() {
				defer rslUnit.wg.Done()
				run(runtime.GOOS, chain, func(c string) (*rslRun, error) { return rslRunWindows(ctx, c) })
			}()
		}
		rslUnit.wg.Add(1)
		go func() {
			defer rslUnit.wg.Done()
			wsl, dir, err := rslWSLCopy(ctx)
			var wg sync.WaitGroup
			for _, chain := range chains {
				wg.Add(1)
				go func() {
					defer wg.Done()
					run("WSL", chain, func(c string) (*rslRun, error) {
						if err != nil {
							return nil, err
						}
						return rslRunWSL(ctx, wsl, dir, c)
					})
				}()
			}
			wg.Wait()
			if err == nil {
				repo, _ := rslRepoRoot()
				rslExec(context.Background(), 2*time.Minute, repo, rslEnviron(), nil, wsl, "-e", "rm", "-rf", dir)
			}
		}()
	})
}

func rslStopUnit() {
	if rslUnit.cancel != nil {
		rslUnit.cancel()
		rslUnit.wg.Wait()
	}
	if rslUnit.winDir != "" {
		os.RemoveAll(rslUnit.winDir)
	}
}

// ---------------------------------------------------------------------------
// A harness-gate built from a fixture git repository of HEAD's module, so its
// build holds a clean vcs.revision (lanerun --lock refuses any other build).

var rslBuild struct {
	once sync.Once
	done chan struct{}
	bin  string
	root string
	err  error
}

func rslExtract(data []byte, dst string) error {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p := filepath.Join(dst, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(p, dst+string(filepath.Separator)) {
			return fmt.Errorf("archive entry %q leaves %s", h.Name, dst)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				var b []byte
				if b, err = io.ReadAll(tr); err == nil {
					err = os.WriteFile(p, b, h.FileInfo().Mode().Perm()|0o600)
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

func rslBuildGate() (string, string, error) {
	repo, err := rslRepoRoot()
	if err != nil {
		return "", "", err
	}
	root, err := os.MkdirTemp("", "dsh-e2e-rsl-build-")
	if err != nil {
		return "", "", err
	}
	arch, err := rslArchive(repo)
	if err != nil {
		return "", root, err
	}
	src := filepath.Join(root, "src")
	if err := rslExtract(arch, src); err != nil {
		return "", root, err
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "fixture of HEAD's tools/harness-gate"}} {
		if _, err := rslGit(src, args...); err != nil {
			return "", root, err
		}
	}
	bin := filepath.Join(root, "harness-gate")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	r, err := rslExec(context.Background(), 15*time.Minute, filepath.Join(src, "tools", "harness-gate"), rslEnviron("GOWORK=off"), nil, "go", "build", "-tags=", "-o", bin, ".")
	if err == nil && r.code != 0 {
		err = fmt.Errorf("go build: exit %d\n%s", r.code, rslTail(r.stderr, 3000))
	}
	return bin, root, err
}

func rslStartBuild() {
	rslBuild.once.Do(func() {
		rslBuild.done = make(chan struct{})
		go func() {
			defer close(rslBuild.done)
			rslBuild.bin, rslBuild.root, rslBuild.err = rslBuildGate()
		}()
	})
}

func rslBuilt() (string, error) {
	rslStartBuild()
	<-rslBuild.done
	if rslBuild.err != nil {
		return "", fmt.Errorf("build harness-gate from the fixture repository: %w", rslBuild.err)
	}
	return rslBuild.bin, nil
}

// TestRslHelperProcess is the command the built lanerun runs in this suite:
// "marker <file>" writes file; "wait <file>" waits for file to exist.
func TestRslHelperProcess(t *testing.T) {
	if os.Getenv(rslHelperEnv) != "1" {
		t.Skip("helper process of the lane run standing launch e2e")
	}
	i := slices.Index(os.Args, "--")
	if i < 0 || len(os.Args) != i+3 {
		os.Exit(2)
	}
	switch mode, path := os.Args[i+1], os.Args[i+2]; mode {
	case "marker":
		if os.WriteFile(path, []byte("started\n"), 0o644) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "wait":
		for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if _, err := os.Stat(path); err == nil {
				os.Exit(0)
			}
		}
		os.Exit(3)
	}
	os.Exit(2)
}

// rslLane is a lane lock with its default queue folder beside it.
type rslLane struct {
	bin, dir, lock, queue string
	n                     int
}

type rslProc struct {
	cmd   *exec.Cmd
	log   string
	done  chan struct{}
	out   bytes.Buffer
	start time.Time
	end   time.Time
}

// launch starts "lanerun --lock <lock> <flags> --hold 3m --log <log> -- <helper mode path>".
func (q *rslLane) launch(flags []string, mode, path string) (*rslProc, error) {
	q.n++
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	p := &rslProc{log: filepath.Join(q.dir, fmt.Sprintf("launch%d.log", q.n)), done: make(chan struct{})}
	args := append(append([]string{"lanerun", "--lock", q.lock}, flags...), "--hold", "3m", "--log", p.log, "--", exe, "-test.run=^TestRslHelperProcess$", "--", mode, path)
	p.cmd = exec.Command(q.bin, args...)
	p.cmd.Dir = q.dir
	p.cmd.Env = rslEnviron(rslHelperEnv + "=1")
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	p.start = time.Now()
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() { p.cmd.Wait(); p.end = time.Now(); close(p.done) }()
	return p, nil
}

func (p *rslProc) lines() []string {
	b, _ := os.ReadFile(p.log)
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
}

func (p *rslProc) String() string {
	return fmt.Sprintf("log %s:\n%s\noutput:\n%s", p.log, strings.Join(p.lines(), "\n"), rslTail(p.out.String(), 2000))
}

// logged waits until a log line starts with prefix.
func (p *rslProc) logged(prefix string, within time.Duration) error {
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		if slices.ContainsFunc(p.lines(), func(l string) bool { return strings.HasPrefix(l, prefix) }) {
			return nil
		}
		select {
		case <-p.done:
			return fmt.Errorf("the launch ended before it logged %q: exit %d\n%s", prefix, p.cmd.ProcessState.ExitCode(), p)
		default:
		}
		if time.Now().After(end) {
			return fmt.Errorf("no %q line within %s\n%s", prefix, within, p)
		}
	}
}

func (p *rslProc) wait(within time.Duration) (int, error) {
	select {
	case <-p.done:
		return p.cmd.ProcessState.ExitCode(), nil
	case <-time.After(within):
		p.cmd.Process.Kill()
		<-p.done
		return -1, fmt.Errorf("the launch did not end within %s\n%s", within, p)
	}
}

// stop kills the launch if it is still running and waits for it to end.
func (p *rslProc) stop() {
	select {
	case <-p.done:
	default:
		p.cmd.Process.Kill()
		<-p.done
	}
}

// rslHolder is a lanerun --wait 0s holding the lane lock until its release file is made.
type rslHolder struct {
	p       *rslProc
	release string
}

func (q *rslLane) hold(ticket string) (*rslHolder, error) {
	h := &rslHolder{release: filepath.Join(q.dir, ticket+".release")}
	p, err := q.launch([]string{"--ticket", ticket, "--wait", "0s"}, "wait", h.release)
	if err != nil {
		return nil, err
	}
	h.p = p
	if err := p.logged("lanerun: acquired after ", time.Minute); err != nil {
		h.end()
		return nil, err
	}
	return h, nil
}

func (h *rslHolder) end() error {
	if err := os.WriteFile(h.release, nil, 0o644); err != nil {
		return err
	}
	code, err := h.p.wait(time.Minute)
	if err == nil && code != 0 {
		err = fmt.Errorf("the holder exited %d\n%s", code, h.p)
	}
	return err
}

func (q *rslLane) ticketFile(name string) string { return filepath.Join(q.queue, name+".ticket") }

// queueLine is the "lanerun: queue ..." line of the live tickets, oldest first.
func (q *rslLane) queueLine() (string, error) {
	ents, err := os.ReadDir(q.queue)
	if err != nil {
		return "", err
	}
	type tk struct{ name, first string }
	var ts []tk
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".ticket")
		if !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(q.queue, e.Name()))
		if err != nil {
			return "", err
		}
		lines := strings.Split(string(b), "\n")
		if len(lines) < 3 || !strings.HasPrefix(lines[2], "first ") {
			return "", fmt.Errorf("ticket %s: %q", e.Name(), b)
		}
		ts = append(ts, tk{name, strings.TrimPrefix(lines[2], "first ")})
	}
	slices.SortFunc(ts, func(a, b tk) int { return strings.Compare(a.first, b.first) })
	parts := make([]string, len(ts))
	for i, t := range ts {
		parts[i] = t.name + " " + t.first
	}
	return "lanerun: queue " + strings.Join(parts, "; "), nil
}

func rslExists(p string) bool { _, err := os.Stat(p); return err == nil }

// ---------------------------------------------------------------------------
// The world and its steps.

type rslWorld struct {
	tmp, repo, s string
	runs         []*rslRun // this scenario's commands, both hosts
	ended        []*rslProc
	prBody       string
	block        string
	files        []string
	diff         map[string][]string // file -> its -U0 diff lines
}

func (w *rslWorld) lane(name string) (*rslLane, error) {
	bin, err := rslBuilt()
	if err != nil {
		return nil, err
	}
	if w.tmp == "" {
		if w.tmp, err = os.MkdirTemp("", "dsh-e2e-rsl-"); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(w.tmp, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &rslLane{bin: bin, dir: dir, lock: filepath.Join(dir, "lanes.lock"), queue: filepath.Join(dir, "queue")}, nil
}

func (w *rslWorld) branchHead() error {
	repo, err := rslRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	if w.s, err = rslFindStage(repo, "HEAD"); err != nil {
		return err
	}
	src, err := rslShow(repo, "HEAD", "tools/harness-gate/lanerun.go")
	if err != nil {
		return err
	}
	for _, want := range []string{`flags.Duration("stand", `, "var laneLockPoll = 30 * time.Second", `"lanerun: stood %s without the lock"`, `"lanerun: last try at %s"`} {
		if !strings.Contains(src, want) {
			return fmt.Errorf("HEAD's lanerun.go lacks %q", want)
		}
	}
	return nil
}

func (w *rslWorld) unitRuns(cmds ...string) error {
	var errs []error
	for _, c := range cmds {
		for _, host := range []string{runtime.GOOS, "WSL"} {
			j := rslUnit.jobs[rslJobKey(host, c)]
			if j == nil {
				return fmt.Errorf("the suite started no run of %q on %s", c, host)
			}
			<-j.done
			if j.err != nil {
				errs = append(errs, fmt.Errorf("%s: %q: %w", host, c, j.err))
				continue
			}
			w.runs = append(w.runs, j.run)
		}
	}
	return errors.Join(errs...)
}

func (w *rslWorld) fourPasses() error {
	var errs []error
	for _, r := range w.runs {
		errs = append(errs, r.ok())
		if n := r.count(rslPassLine); n != 4 {
			errs = append(errs, fmt.Errorf("%s: %d --- PASS lines, want 4", r.host, n))
		}
	}
	return errors.Join(errs...)
}

func (w *rslWorld) bothOK() error {
	var errs []error
	for _, r := range w.runs {
		errs = append(errs, r.ok())
	}
	return errors.Join(errs...)
}

func (w *rslWorld) behaviours(table *godog.Table) error {
	if len(table.Rows) < 2 {
		return errors.New("the table names no behaviour")
	}
	var errs []error
	for _, row := range table.Rows[1:] {
		if len(row.Cells) != 2 {
			return fmt.Errorf("row of %d cells, want behaviour and test", len(row.Cells))
		}
		test := row.Cells[1].Value
		for _, host := range []string{runtime.GOOS, "WSL"} {
			got := ""
			for _, r := range w.runs {
				if r.host == host && r.results[test] != "" {
					got = r.results[test]
					if got == "pass" {
						break
					}
				}
			}
			if got != "pass" {
				var out string
				for _, r := range w.runs {
					if r.host == host {
						out += r.testOut[test]
					}
				}
				errs = append(errs, fmt.Errorf("%s: %s on %s: %q, want pass\n%s", row.Cells[0].Value, test, host, got, rslTail(out, 3000)))
			}
		}
	}
	return errors.Join(errs...)
}

// oldTestsKept: every test of the harness-gate package's test files before S191
// that the regression command selects passed on both hosts (or skipped where its
// source already skipped), the stage changes no other test file, and in the two
// test files it changes every test existing before it is byte-identical but for
// lines that read laneLockPoll (the one change step "Tests" allows).
func (w *rslWorld) oldTestsKept() error {
	re := regexp.MustCompile(rslOldTests)
	changed, err := rslGit(w.repo, "diff", "--name-only", w.s+"~1", w.s, "--", "*_test.go")
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range strings.Fields(changed) {
		if !slices.Contains(rslTestFiles, f) {
			errs = append(errs, fmt.Errorf("the stage changes the test file %s", f))
		}
	}
	files, err := rslGit(w.repo, "ls-tree", "--name-only", w.s+"~1", "tools/harness-gate/")
	if err != nil {
		return err
	}
	var regression []*rslRun
	for _, r := range w.runs {
		if strings.Contains(r.cmd, "'"+rslOldTests+"'") {
			regression = append(regression, r)
		}
	}
	if len(regression) != 2 {
		return fmt.Errorf("%d runs of the regression command, want 2", len(regression))
	}
	var tests, specs []string
	for _, f := range strings.Fields(files) {
		if strings.HasSuffix(f, "_test.go") {
			tests = append(tests, f)
			specs = append(specs, w.s+"~1:"+f, w.s+":"+f)
		}
	}
	blobs, err := rslShowMany(w.repo, specs)
	if err != nil {
		return err
	}
	checked := 0
	for _, f := range tests {
		before, after := blobs[w.s+"~1:"+f], blobs[w.s+":"+f]
		bdecl, _, err := rslFuncs(before)
		if err != nil {
			return fmt.Errorf("%s before the stage: %w", f, err)
		}
		adecl, _, err := rslFuncs(after)
		if err != nil {
			return fmt.Errorf("%s at the stage: %w", f, err)
		}
		for _, name := range rslTests(bdecl) {
			now, ok := adecl[name]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: %s no longer exists", f, name))
				continue
			}
			if now != bdecl[name] && !rslOnlyPollLines(bdecl[name], now) {
				errs = append(errs, fmt.Errorf("%s: %s changed beyond reading laneLockPoll", f, name))
			}
			if !re.MatchString(name) {
				continue
			}
			checked++
			for _, r := range regression {
				switch got := r.results[name]; {
				case got == "pass":
				case got == "skip" && rslSkipCall.MatchString(bdecl[name]):
				default:
					errs = append(errs, fmt.Errorf("%s: %s: %q, want pass\n%s", r.host, name, got, rslTail(r.testOut[name], 2000)))
				}
			}
		}
	}
	if checked == 0 {
		return errors.New("no test existing before this stage is selected by the regression command")
	}
	fmt.Printf("    (%d tests existing before this stage checked on both hosts)\n", checked)
	return errors.Join(errs...)
}

// rslOnlyPollLines reports whether a and b differ only in lines naming laneLockPoll.
func rslOnlyPollLines(a, b string) bool {
	drop := func(s string) []string {
		return slices.DeleteFunc(strings.Split(s, "\n"), func(l string) bool { return strings.Contains(l, "laneLockPoll") })
	}
	return slices.Equal(drop(a), drop(b))
}

// --- Built-lanerun steps.

func (w *rslWorld) standsThroughBusyLock() error {
	q, err := w.lane("busy-then-free")
	if err != nil {
		return err
	}
	h, err := q.hold("aaaaaaa-win")
	if err != nil {
		return err
	}
	marker := filepath.Join(q.dir, "marker")
	s, err := q.launch([]string{"--ticket", "bbbbbbb-win", "--stand", "2m0s"}, "marker", marker)
	if err != nil {
		h.end()
		return err
	}
	defer s.stop()
	if err := s.logged("lanerun: standing: ticket bbbbbbb-win first ", time.Minute); err != nil {
		h.end()
		return err
	}
	if rslExists(marker) {
		h.end()
		return errors.New("the standing launch ran its command while the lock was held")
	}
	if err := h.end(); err != nil {
		return err
	}
	// laneLockPoll is 30 s in a built harness-gate: the next try comes at most 30 s on.
	code, err := s.wait(2 * time.Minute)
	if err != nil {
		return err
	}
	lines := s.lines()
	var errs []error
	if code != 0 {
		errs = append(errs, fmt.Errorf("exit %d, want 0", code))
	}
	if i := slices.Index(lines, "lanerun: lock "+q.lock); i < 0 || i+1 >= len(lines) || lines[i+1] != "lanerun: stand 2m0s" {
		errs = append(errs, errors.New(`"lanerun: stand 2m0s" does not follow the lock line`))
	}
	count := func(prefix string) int {
		n := 0
		for _, l := range lines {
			if strings.HasPrefix(l, prefix) {
				n++
			}
		}
		return n
	}
	if n := count("lanerun: standing: ticket "); n != 1 {
		errs = append(errs, fmt.Errorf("%d standing: ticket lines, want 1", n))
	}
	if count("lanerun: acquired after ") != 1 || count("lanerun: last try at ") != 0 || count("lanerun: stood ") != 0 {
		errs = append(errs, errors.New("want one acquired after line and no last try at or stood line"))
	}
	if !rslExists(marker) {
		errs = append(errs, errors.New("the standing launch did not run its command"))
	}
	if rslExists(q.ticketFile("bbbbbbb-win")) {
		errs = append(errs, errors.New("the standing launch kept its ticket after it acquired"))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w\n%s", err, s)
	}
	return nil
}

// standEnds launches a 2s stand of bbbbbbb-win on q and checks that its log ends
// the stand with stood, last try at and then want's lines, in that order.
func (w *rslWorld) standEnds(q *rslLane, wantCode int, want func() ([]string, error)) error {
	marker := filepath.Join(q.dir, "stand.marker")
	s, err := q.launch([]string{"--ticket", "bbbbbbb-win", "--stand", "2s"}, "marker", marker)
	if err != nil {
		return err
	}
	code, err := s.wait(time.Minute)
	if err != nil {
		return err
	}
	w.ended = append(w.ended, s)
	tail, err := want()
	if err != nil {
		return err
	}
	lines := s.lines()
	var errs []error
	if code != wantCode {
		errs = append(errs, fmt.Errorf("exit %d, want %d", code, wantCode))
	}
	if took := s.end.Sub(s.start); took < 2*time.Second {
		errs = append(errs, fmt.Errorf("the stand ended after %s, before its 2s", took))
	}
	i := slices.Index(lines, "lanerun: stood 2s without the lock")
	switch {
	case i < 0 || i+2+len(tail) > len(lines):
		errs = append(errs, errors.New(`no "lanerun: stood 2s without the lock" line followed by the last try and exit lines`))
	case !strings.HasPrefix(lines[i+1], "lanerun: last try at "):
		errs = append(errs, fmt.Errorf("%q follows the stood line, want the last try at line", lines[i+1]))
	default:
		for k, l := range tail {
			if got := lines[i+2+k]; got != l && !(strings.HasSuffix(l, " ") && strings.HasPrefix(got, l)) {
				errs = append(errs, fmt.Errorf("line %d after the stood line is %q, want %q", k+2, got, l))
			}
		}
	}
	if rslExists(marker) {
		errs = append(errs, errors.New("the stand ran its command"))
	}
	if !rslExists(q.ticketFile("bbbbbbb-win")) {
		errs = append(errs, errors.New("the stand did not keep its ticket"))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w\n%s", err, s)
	}
	return nil
}

func (w *rslWorld) endsBusy() error {
	q, err := w.lane("held-throughout")
	if err != nil {
		return err
	}
	h, err := q.hold("aaaaaaa-win")
	if err != nil {
		return err
	}
	serr := w.standEnds(q, 121, func() ([]string, error) { return []string{"lanerun: not acquired within 2s"}, nil })
	return errors.Join(serr, h.end())
}

func (w *rslWorld) endsTurn() error {
	q, err := w.lane("turn-throughout")
	if err != nil {
		return err
	}
	h, err := q.hold("0000000-wsl")
	if err != nil {
		return err
	}
	c, err := q.launch([]string{"--ticket", "ccccccc-wsl", "--wait", "0s"}, "marker", filepath.Join(q.dir, "c.marker"))
	if err != nil {
		h.end()
		return err
	}
	code, err := c.wait(time.Minute)
	if err := errors.Join(err, h.end()); err != nil {
		return err
	}
	if code != 121 {
		return fmt.Errorf("C's try while the lock was held: exit %d, want 121\n%s", code, c)
	}
	// C's window is laneQueueWindow (5 minutes) from the release: it holds the
	// turn for the whole 2s stand.
	return w.standEnds(q, 124, func() ([]string, error) {
		ql, err := q.queueLine()
		return []string{"lanerun: turn of ccccccc wsl until ", ql}, err
	})
}

func (w *rslWorld) lastTryStamps() error {
	if len(w.ended) != 2 {
		return fmt.Errorf("%d stands ended without the lock, want 2", len(w.ended))
	}
	var errs []error
	for _, s := range w.ended {
		var stamps []string
		for _, l := range s.lines() {
			if v, ok := strings.CutPrefix(l, "lanerun: last try at "); ok {
				stamps = append(stamps, v)
			}
		}
		if len(stamps) != 1 {
			errs = append(errs, fmt.Errorf("%s: %d last try at lines, want 1", s.log, len(stamps)))
			continue
		}
		at, err := time.Parse(rslStamp, stamps[0])
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: the last try stamp %q does not parse with %q: %v", s.log, stamps[0], rslStamp, err))
			continue
		}
		// The stamp is cut to the millisecond, so the start is too.
		if lo := s.start.Truncate(time.Millisecond); at.Before(lo) || at.After(s.end) {
			errs = append(errs, fmt.Errorf("%s: the last try at %s is not between the launch at %s and the exit at %s", s.log, stamps[0], lo.UTC().Format(rslStamp), s.end.UTC().Format(rslStamp)))
		}
	}
	return errors.Join(errs...)
}

func (w *rslWorld) usage() error {
	q, err := w.lane("usage")
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var errs []error
	for i, c := range [][]string{
		{"--lock", q.lock, "--ticket", "aaaaaaa-win", "--stand", "0s"},
		{"--lock", q.lock, "--ticket", "aaaaaaa-win", "--stand", "24h1m0s"},
		{"--lock", q.lock, "--ticket", "aaaaaaa-win", "--stand", "1m", "--wait", "1s"},
		{"--stand", "1m"},
	} {
		log, marker := filepath.Join(q.dir, fmt.Sprintf("usage%d.log", i)), filepath.Join(q.dir, fmt.Sprintf("usage%d.marker", i))
		args := append(append([]string{"lanerun", "--log", log, "--hold", "60s"}, c...), "--", exe, "-test.run=^TestRslHelperProcess$", "--", "marker", marker)
		r, err := rslExec(context.Background(), time.Minute, q.dir, rslEnviron(rslHelperEnv+"=1"), nil, q.bin, args...)
		if err != nil {
			return err
		}
		if r.code != 2 || !strings.HasPrefix(r.stderr, "usage: harness-gate lanerun ") {
			errs = append(errs, fmt.Errorf("%q: exit %d, want 2 with the usage line; stderr:\n%s", c, r.code, r.stderr))
		}
		for _, p := range []string{log, marker, q.lock, q.queue} {
			if rslExists(p) {
				errs = append(errs, fmt.Errorf("%q: %s exists after a usage error", c, p))
			}
		}
	}
	return errors.Join(errs...)
}

// --- Scenario 3.

func (w *rslWorld) prAndHead(ref, tool string) error {
	if ref != "origin/main" || tool != "gh pr view" {
		return fmt.Errorf("unexpected %q, %q", ref, tool)
	}
	repo, err := rslRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	if shallow, err := rslGit(repo, "rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(shallow) != "false" {
		return fmt.Errorf("the checkout is shallow or unreadable (%v); the scenario needs its full history", err)
	}
	if r, err := rslExec(context.Background(), 2*time.Minute, repo, rslEnviron("GIT_TERMINAL_PROMPT=0"), nil, "git", "fetch", "--quiet", "origin", "main"); err != nil || r.code != 0 {
		fmt.Printf("    (git fetch origin main did not complete; using the checkout's origin/main: %v %s)\n", err, strings.TrimSpace(r.stderr))
	}
	if w.s, err = rslFindStage(repo, ref); err != nil {
		return err
	}
	// The live part (P-87 (3) (e)): the gh reads run under TEC-3's
	// service:github-test-repo. A failed preflight or read fails the scenario as
	// "fail (preflight: ...)", never a skip, and no cached copy stands in.
	if r, err := rslExec(context.Background(), 2*time.Minute, repo, rslEnviron("GH_PROMPT_DISABLED=1"), nil, "gh", "auth", "status"); err != nil {
		return fmt.Errorf("%s: gh auth status: %w", rslPreflightFail, err)
	} else if r.code != 0 {
		return fmt.Errorf("%s: gh auth status exited %d\n%s", rslPreflightFail, r.code, rslTail(r.stderr+r.stdout, 2000))
	}
	fmt.Println("    (preflight service:github-test-repo: gh auth status exit 0)")
	r, err := rslExec(context.Background(), 2*time.Minute, repo, rslEnviron("GH_PROMPT_DISABLED=1"), nil, "gh", "pr", "view", strconv.Itoa(rslPR),
		"--repo", rslRepoSlug, "--json", "number,title,body,state,mergeCommit")
	if err != nil {
		return fmt.Errorf("%s: gh pr view %d: %w", rslPreflightFail, rslPR, err)
	}
	if r.code != 0 {
		return fmt.Errorf("%s: gh pr view %d: exit %d\n%s", rslPreflightFail, rslPR, r.code, r.stderr)
	}
	var pr struct {
		Number      int
		Title       string
		Body        string
		State       string
		MergeCommit *struct{ Oid string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &pr); err != nil {
		return fmt.Errorf("gh pr view %d: %w", rslPR, err)
	}
	if !strings.Contains(strings.ToLower(pr.Title), "lane run standing launch") {
		return fmt.Errorf("gh pr view %d returned %q", rslPR, pr.Title)
	}
	if pr.MergeCommit == nil || pr.MergeCommit.Oid != w.s {
		return fmt.Errorf("#%d (%s) was not merged as S191 %s", rslPR, pr.State, w.s)
	}
	lines := strings.Split(strings.ReplaceAll(pr.Body, "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, rslBlockHead) })
	if start < 0 {
		return fmt.Errorf("the PR description of #%d has no %q block", rslPR, rslBlockHead)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "# ") || strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	w.block = strings.Join(lines[start:end], "\n")
	return nil
}

// listAndDiff lists S191's files (its PR's change, Forge's clean merges of main
// excluded, since S191 is the squash commit) and reads the -U0 diff of each.
func (w *rslWorld) listAndDiff(paths string) error {
	if paths != "tools/harness-gate/lanerun_test.go tools/harness-gate/lanequeue_test.go tools/harness-gate/lanequeue.go" {
		return fmt.Errorf("unexpected paths %q", paths)
	}
	out, err := rslGit(w.repo, "diff", "--name-only", w.s+"~1", w.s)
	if err != nil {
		return err
	}
	w.files = strings.Fields(out)
	diff, err := rslGit(w.repo, "diff", "-U0", w.s+"~1", w.s)
	if err != nil {
		return err
	}
	w.diff = map[string][]string{}
	file := ""
	for _, l := range strings.Split(diff, "\n") {
		if v, ok := strings.CutPrefix(l, "diff --git a/"); ok {
			_, file, _ = strings.Cut(v, " b/")
			continue
		}
		w.diff[file] = append(w.diff[file], l)
	}
	return nil
}

func (w *rslWorld) onlyStepOne(lanes, diag, gates string) error {
	if len(w.files) == 0 {
		return errors.New("S191 changes no file")
	}
	var errs []error
	for _, f := range w.files {
		dir, base := filepath.ToSlash(filepath.Dir(f)), filepath.Base(f)
		if dir != "tools/harness-gate" || !slices.Contains(rslStepOne, base) {
			errs = append(errs, fmt.Errorf("%s is not in the first step's list", f))
		}
		if strings.HasPrefix(f, lanes) || base == diag || base == gates || strings.Contains(f, "/lanes/") {
			errs = append(errs, fmt.Errorf("%s is a lanes file, lanediag.go, gates.go or a lane record", f))
		}
	}
	// main.go changes only in its doc comment.
	for _, l := range w.diff["tools/harness-gate/main.go"] {
		if t, ok := rslChange(l); ok && t != "" && !strings.HasPrefix(t, "//") {
			errs = append(errs, fmt.Errorf("main.go changes code: %q", l))
		}
	}
	return errors.Join(errs...)
}

// rslChange is the text of an added or removed diff line, trimmed.
func rslChange(l string) (string, bool) {
	if strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---") || (!strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "-")) {
		return "", false
	}
	return strings.TrimSpace(l[1:]), true
}

func (w *rslWorld) noSkipNoRemovedTest(skip, fn string) error {
	if skip != "t.Skip" || fn != "func Test" {
		return fmt.Errorf("unexpected %q, %q", skip, fn)
	}
	var errs []error
	for _, path := range rslTestFiles {
		if len(w.diff[path]) == 0 {
			errs = append(errs, fmt.Errorf("S191 does not change %s, where step Tests puts its tests", path))
		}
		for _, l := range w.diff[path] {
			switch {
			case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") && rslSkipCall.MatchString(l):
				errs = append(errs, fmt.Errorf("%s adds %q", path, l))
			case strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") && strings.HasPrefix(l[1:], fn):
				errs = append(errs, fmt.Errorf("%s removes %q", path, l))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *rslWorld) keptBodies(a, b, c, d, e, f string) error {
	path := "tools/harness-gate/lanequeue.go"
	before, err := rslShow(w.repo, w.s+"~1", path)
	if err != nil {
		return err
	}
	after, err := rslShow(w.repo, w.s, path)
	if err != nil {
		return err
	}
	_, bb, err := rslFuncs(before)
	if err != nil {
		return err
	}
	_, ab, err := rslFuncs(after)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range []string{a, b, c, d, e, f} {
		var key string
		for k := range bb {
			if k == name || strings.HasSuffix(k, "."+name) {
				key = k
			}
		}
		switch {
		case key == "":
			errs = append(errs, fmt.Errorf("lanequeue.go before S191 has no function %s", name))
		case ab[key] != bb[key]:
			errs = append(errs, fmt.Errorf("S191 changes the body of %s", key))
		}
	}
	return errors.Join(errs...)
}

func (w *rslWorld) blockNames(block string) error {
	if "## "+block != rslBlockHead {
		return fmt.Errorf("unexpected block %q", block)
	}
	var errs []error
	if !strings.Contains(w.block, rslQ) {
		errs = append(errs, fmt.Errorf("the block does not name Q = %s", rslQ))
	}
	for _, f := range w.files {
		if !strings.Contains(w.block, "`"+f+"`") {
			errs = append(errs, fmt.Errorf("the block does not name the changed file %s", f))
		}
	}
	var fresh []string
	for _, path := range rslTestFiles {
		before, err := rslShow(w.repo, w.s+"~1", path)
		if err != nil {
			return err
		}
		after, err := rslShow(w.repo, w.s, path)
		if err != nil {
			return err
		}
		bd, _, err := rslFuncs(before)
		if err != nil {
			return err
		}
		ad, _, err := rslFuncs(after)
		if err != nil {
			return err
		}
		for _, name := range rslTests(ad) {
			if _, ok := bd[name]; !ok {
				fresh = append(fresh, name)
			}
		}
	}
	if len(fresh) == 0 {
		errs = append(errs, errors.New("S191 adds no test"))
	}
	// A row is "| `TestName`[...] | <Windows> | <WSL> |".
	rows := map[string][2]string{}
	for _, line := range strings.Split(w.block, "\n") {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 3 {
			continue
		}
		if m := regexp.MustCompile("^`(Test\\w+)`").FindStringSubmatch(strings.TrimSpace(cells[0])); m != nil {
			rows[m[1]] = [2]string{strings.TrimSpace(cells[1]), strings.TrimSpace(cells[2])}
		}
	}
	for _, name := range fresh {
		r, ok := rows[name]
		if !ok {
			errs = append(errs, fmt.Errorf("the block's table has no row for the new test %s", name))
			continue
		}
		for i, host := range []string{"Windows", "WSL"} {
			if !strings.HasPrefix(r[i], "PASS") {
				errs = append(errs, fmt.Errorf("the block gives %s on %s as %q, want PASS", name, host, r[i]))
			}
		}
	}
	fmt.Printf("    (S191 %s; %d changed files; %d new tests)\n", w.s[:12], len(w.files), len(fresh))
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Step trace (Forge's QA / E2E tab) and its check in the driver.

type rslTraceStep struct{ line, status string }

type rslTraceScenario struct {
	title string
	steps []rslTraceStep
}

var (
	rslTraceMu  sync.Mutex
	rslTraceLog []*rslTraceScenario
)

type rslFeatureScenario struct {
	title string
	steps []string // "<Keyword> <text>"
}

func rslReadFeature() ([]rslFeatureScenario, map[string]string, error) {
	data, err := os.ReadFile(rslFeature)
	if err != nil {
		return nil, nil, err
	}
	var out []rslFeatureScenario
	keywords := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, rslFeatureScenario{title: strings.TrimSpace(title)})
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

type rslTracer struct {
	keywords map[string]string
	current  *rslTraceScenario
	start    time.Time
	failed   bool
}

func (tr *rslTracer) beforeScenario(sc *godog.Scenario) {
	tr.current, tr.failed = &rslTraceScenario{title: sc.Name}, false
	rslTraceMu.Lock()
	rslTraceLog = append(rslTraceLog, tr.current)
	rslTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *rslTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	kw := tr.keywords[st.Text]
	if kw == "" {
		kw = "Step"
	}
	tr.current.steps = append(tr.current.steps, rslTraceStep{line: kw + " " + st.Text})
	fmt.Printf("  %s %s\n", kw, st.Text)
	tr.start = time.Now()
}

func (tr *rslTracer) afterStep(status godog.StepResultStatus, err error) {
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
		last.status, tr.failed = "skipped", true
		fmt.Printf("  -> skipped: %v (%s)\n", err, secs)
	default:
		msg := fmt.Sprintf("step %s", status)
		if err != nil {
			msg, _, _ = strings.Cut(err.Error(), "\n")
		}
		last.status, tr.failed = "error", true
		fmt.Printf("  -> error: %s (%s)\n", msg, secs)
	}
}

func rslCheckTrace(want []rslFeatureScenario) error {
	rslTraceMu.Lock()
	defer rslTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(rslTraceLog, func(t *rslTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := rslTraceLog[i].steps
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

func rslStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_lane_queue_standing_launch_recovery_lane_run_standing_launch(ctx *godog.ScenarioContext) {
	w := &rslWorld{}
	_, keywords, _ := rslReadFeature()
	tr := &rslTracer{keywords: keywords}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = rslWorld{}
		tr.beforeScenario(sc)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.tmp != "" {
			os.RemoveAll(w.tmp)
		}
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

	ctx.Step(rslStep("this stage's branch head"), w.branchHead)
	ctx.Step(`^"([^"]*)" runs on the Windows lane host and in the lane machine's WSL distribution$`, func(c string) error { return w.unitRuns(c) })
	ctx.Step(`^"([^"]*)" and then "([^"]*)" run on the Windows lane host and in WSL$`, func(a, b string) error { return w.unitRuns(a, b) })
	ctx.Step(rslStep(`it exits 0 on both with four "--- PASS" lines and no "--- FAIL" line`), w.fourPasses)
	ctx.Step(rslStep(`both exit 0 on both hosts with no "--- FAIL" line`), w.bothOK)
	ctx.Step(rslStep("each behaviour passes in its named test on both hosts:"), w.behaviours)
	ctx.Step(rslStep(`a built harness-gate lanerun standing for 2m0s behind another lanerun's lane lock under a temp directory acquires after the release and runs its command, logging "lanerun: stand 2m0s" right after its lock line, exactly one "lanerun: standing: ticket" line, an "lanerun: acquired after" line and no "lanerun: last try at" line, and its ticket is removed`), w.standsThroughBusyLock)

	ctx.Step(rslStep("every test existing before this stage passes on both hosts with every assertion and case it had"), w.oldTestsKept)
	ctx.Step(rslStep(`a built harness-gate lanerun standing for 2s against a lane lock held throughout exits 121 with "lanerun: stood 2s without the lock", "lanerun: last try at <stamp>" and "lanerun: not acquired within 2s" in that order, keeping its ticket and running nothing`), w.endsBusy)
	ctx.Step(rslStep(`a built harness-gate lanerun standing for 2s against another ticket's turn throughout exits 124 with "lanerun: stood 2s without the lock", "lanerun: last try at <stamp>", "lanerun: turn of <sha7> <lane> until <window end>" and "lanerun: queue <tickets>" in that order`), w.endsTurn)
	ctx.Step(rslStep(`in both, the "last try at" stamp parses with laneQueueStamp and lies between the start of the launch and the launcher's exit`), w.lastTryStamps)
	ctx.Step(rslStep(`the built harness-gate lanerun with "--stand 0s", "--stand 24h1m0s", "--stand 1m --wait 1s" and "--stand 1m" without "--lock" each exits 2 with the usage line and no log file`), w.usage)

	ctx.Step(`^this stage's PR head with "([^"]*)" fetched and its PR description read through "([^"]*)"$`, w.prAndHead)
	ctx.Step(`^the stage's changed files are listed with Forge's clean merges of main excluded and the diff of "([^"]*)" is read$`, w.listAndDiff)
	ctx.Step(`^the list names only files of the first step's list, none under "([^"]*)", no "([^"]*)", no "([^"]*)" and no lane record$`, w.onlyStepOne)
	ctx.Step(`^the test diffs add no "([^"]*)" and remove no "([^"]*)" line$`, w.noSkipNoRemovedTest)
	ctx.Step(`^the lanequeue\.go diff leaves the bodies of "([^"]*)", "([^"]*)", "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" unchanged$`, w.keptBodies)
	ctx.Step(`^the "([^"]*)" block names Q, each changed file and each new test with its result on Windows and WSL$`, w.blockNames)
}

// rslSelectsScenario reports whether go test's -run filter can select the
// subtest of the scenario titled title.
func rslSelectsScenario(title string) bool {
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

var rslWhenRe = regexp.MustCompile(`"(GOWORK=off go -C tools/harness-gate test [^"]*)"`)

func TestE2E_lane_queue_standing_launch_recovery_lane_run_standing_launch(t *testing.T) {
	want, _, err := rslReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	want = slices.DeleteFunc(want, func(sc rslFeatureScenario) bool { return !rslSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	rslTraceMu.Lock()
	rslTraceLog = nil
	rslTraceMu.Unlock()

	// Start the selected scenarios' go test commands and the harness-gate build
	// now, so they run while the scenarios before them do.
	var chains [][]string
	var seen []string
	build := false
	for _, sc := range want {
		var chain []string
		for _, step := range sc.steps {
			if strings.HasPrefix(step, "When ") {
				for _, m := range rslWhenRe.FindAllStringSubmatch(step, -1) {
					if !slices.Contains(seen, m[1]) {
						seen, chain = append(seen, m[1]), append(chain, m[1])
					}
				}
			}
			build = build || strings.Contains(step, "built harness-gate lanerun")
		}
		if len(chain) > 0 {
			chains = append(chains, chain)
		}
	}
	if len(chains) > 0 {
		rslStartUnit(chains)
		t.Cleanup(rslStopUnit)
	}
	if build {
		rslStartBuild()
		t.Cleanup(func() {
			<-rslBuild.done
			if rslBuild.root != "" {
				os.RemoveAll(rslBuild.root)
			}
		})
	}

	suite := godog.TestSuite{
		Name:                "lane_queue_standing_launch_recovery_lane_run_standing_launch",
		ScenarioInitializer: InitializeScenario_lane_queue_standing_launch_recovery_lane_run_standing_launch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{rslFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Error("the godog suite failed")
	}
	if err := rslCheckTrace(want); err != nil {
		t.Error(err)
	}
}
