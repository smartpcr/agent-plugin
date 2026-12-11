package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The bounds of a diagnosis (P-44 (3), (5), (7)).
const (
	diagTimeout      = 30 * time.Minute
	diagPassWithin   = 900 * time.Second
	diagHold         = 45 * time.Minute
	diagLockWait     = 480 * time.Minute
	diagLock         = `C:\ProgramData\dsh-lanes\lanes.lock`
	diagBound        = 3
	repoImportPrefix = "github.com/smartpcr/agent-plugin/"
	testGateFailed   = "harness-gate: FAILED at gate test"
)

// The verdicts of P-44 (6) and the classes of (5).
const (
	verdictLoad   = "run load-interrupted"
	verdictUndiag = "run undiagnosed"
	verdictNot    = "run not-load-interrupted"
	classLoad     = "load"
	classOwn      = "own"
	classMain     = "main"
	classUndiag   = "undiagnosed"
)

var (
	gateRecordName = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)
	classFileName  = regexp.MustCompile(`^class-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)-a(\d+)\.txt$`)
	laneLogName    = regexp.MustCompile(`^lanerun-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)
	pkgResultLine  = regexp.MustCompile(`^(ok|FAIL|\?) *\t(\S+)(.*)$`)
	laneAttemptLog = regexp.MustCompile(`(?m)^lanerun: (killed at |killed on interrupt|not acquired within )`)
)

// pkgResult is one go test package result line (`ok`, `FAIL` or `?`) with the
// seed and the timeout panic that belong to it (P-33 (2) (iii), P-44 (4)).
type pkgResult struct {
	status, path, rest string
	seed               string // the -test.shuffle seed printed since the previous result, or "none"
	timeout            bool   // a FAIL result that a "panic: test timed out after <timeout>" belongs to
}

// parsePackageResults reads go test output: every line belongs to the first
// package result after it.
func parsePackageResults(lines []string, timeout time.Duration) []pkgResult {
	panicLine := "panic: test timed out after " + timeout.String()
	var out []pkgResult
	seed, timedOut := "none", false
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if s, ok := strings.CutPrefix(line, "-test.shuffle "); ok {
			seed = strings.TrimSpace(s)
		}
		if strings.TrimSpace(line) == panicLine {
			timedOut = true
		}
		if m := pkgResultLine.FindStringSubmatch(line); m != nil {
			out = append(out, pkgResult{status: m[1], path: m[2], rest: m[3], seed: seed, timeout: m[1] == "FAIL" && timedOut})
			seed, timedOut = "none", false
		}
	}
	return out
}

// gateRecord is a complete, sealed lane gate record (P-33 terms).
type gateRecord struct {
	name, lane, sha7, stamp, commit string
	lastLine                        string // the last line before "--- end of output ---"
	results                         []pkgResult
}

func (r gateRecord) timeouts() []pkgResult {
	return slices.DeleteFunc(slices.Clone(r.results), func(p pkgResult) bool { return !p.timeout })
}

// checkSeal fails unless b ends with the sha256: line of the bytes before it.
func checkSeal(b []byte) error {
	body := bytes.TrimSuffix(b, []byte("\n"))
	i := bytes.LastIndexByte(body, '\n')
	want, ok := strings.CutPrefix(string(body[i+1:]), "sha256: ")
	if !ok || i < 0 {
		return errors.New("no sha256: line at the end")
	}
	if sum := sha256.Sum256(b[:i+1]); hex.EncodeToString(sum[:]) != want {
		return errors.New("the sha256: line does not match the bytes before it")
	}
	return nil
}

func readGateRecord(file string, timeout time.Duration) (gateRecord, error) {
	name := filepath.Base(file)
	m := gateRecordName.FindStringSubmatch(name)
	if m == nil {
		return gateRecord{}, fmt.Errorf("%s: not a gate record name (<win|wsl>-<sha7>-<stamp>.txt)", name)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return gateRecord{}, err
	}
	if err := checkSeal(b); err != nil {
		return gateRecord{}, fmt.Errorf("%s: %w", name, err)
	}
	r := gateRecord{name: name, lane: m[1], sha7: m[2], stamp: m[3]}
	lines := strings.Split(string(b), "\n")
	start, end, exit := -1, -1, false
	for i, l := range lines {
		switch {
		case r.commit == "" && strings.HasPrefix(l, "commit: "):
			r.commit = strings.TrimPrefix(l, "commit: ")
		case start < 0 && l == "--- output ---":
			start = i
		case l == "--- end of output ---":
			end = i
		case end >= 0 && strings.HasPrefix(l, "exit: "):
			exit = true
		}
	}
	if !strings.HasPrefix(r.commit, r.sha7) || start < 0 || end <= start || !exit {
		return gateRecord{}, fmt.Errorf("%s: not a complete gate record of %s (commit:, output and exit: lines)", name, r.sha7)
	}
	r.lastLine = lines[end-1]
	r.results = parsePackageResults(lines[start+1:end], timeout)
	return r, nil
}

// writeSealed creates path, which must not exist, with body and its sha256: line.
func writeSealed(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	_, err = f.Write(append(body, "sha256: "+hex.EncodeToString(sum[:])+"\n"...))
	return errors.Join(err, f.Close())
}

// classVerdict reads a sealed class file's verdict line.
func classVerdict(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err == nil {
		err = checkSeal(b)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "run ") {
			return l, nil
		}
	}
	return "", fmt.Errorf("%s: no verdict line", filepath.Base(file))
}

// laneAttempts lists the files that are the attempts of P-44 (7) of lane on the
// commit sha7 in dir, and the highest class file of each gate record (by stamp).
func laneAttempts(dir, lane, sha7 string) (attempts []string, current map[string]int, err error) {
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	current = map[string]int{}
	verdicts := map[string]string{}
	for _, e := range ents {
		name := e.Name()
		if m := classFileName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			v, err := classVerdict(filepath.Join(dir, name))
			if err != nil {
				return nil, nil, err
			}
			if v == verdictUndiag {
				attempts = append(attempts, name)
			}
			if n, _ := strconv.Atoi(m[4]); n > current[m[3]] {
				current[m[3]], verdicts[m[3]] = n, v
			}
		} else if m := laneLogName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return nil, nil, err
			}
			if laneAttemptLog.Match(b) { // exit 122 or 121
				attempts = append(attempts, name)
			}
		}
	}
	for stamp, n := range current {
		if verdicts[stamp] == verdictLoad {
			attempts = append(attempts, fmt.Sprintf("class-%s-%s-%s-a%d.txt", lane, sha7, stamp, n))
		}
	}
	slices.Sort(attempts)
	return attempts, current, nil
}

// diagResult is one diagnosis command run under lanerun.
type diagResult struct {
	lanerun []string // lanerun's log lines, its sha256: line left out
	started time.Time
	output  []byte
	elapsed time.Duration
}

// outcome is the command's exit read from lanerun's log, or lanerun's own exit:
// 121, 122 (killed), 123, and 120 when the log names no outcome.
func (d diagResult) outcome() (code int, killed bool) {
	for _, l := range d.lanerun {
		switch {
		case strings.HasPrefix(l, "lanerun: exit "):
			code, err := strconv.Atoi(strings.TrimPrefix(l, "lanerun: exit "))
			if err == nil {
				return code, false
			}
		case strings.HasPrefix(l, "lanerun: killed at "), l == "lanerun: killed on interrupt":
			return laneExitKilled, true
		case strings.HasPrefix(l, "lanerun: not acquired within "):
			return laneExitNotAcquired, false
		case strings.HasPrefix(l, "lanerun: tree not emptied"):
			return laneExitNotEmptied, false
		}
	}
	return laneExitSetup, false
}

// lanediag is the environment of one attempt; the tests replace run and git.
type lanediag struct {
	timeout, passWithin, hold time.Duration
	lock                      string
	run                       func(ctx context.Context, moduleDir string, goArgs []string, hold time.Duration) (diagResult, error)
	git                       func(ctx context.Context, dir string, args ...string) (string, error)
}

// diagSelf and diagGo start harness-gate and go for a diagnosis; the tests
// replace them with helper processes.
var (
	diagSelf = func() ([]string, error) { exe, err := os.Executable(); return []string{exe}, err }
	diagGo   = []string{"go"}
)

// localDiagRun runs go with goArgs in moduleDir under `harness-gate lanerun`
// with the lane lock, as the Windows lane's diagnosis does (P-44 (3), (5)).
func (d *lanediag) localDiagRun(ctx context.Context, moduleDir string, goArgs []string, hold time.Duration) (diagResult, error) {
	self, err := diagSelf()
	if err != nil {
		return diagResult{}, err
	}
	tmp, err := os.MkdirTemp("", "lanediag-")
	if err != nil {
		return diagResult{}, err
	}
	defer os.RemoveAll(tmp)
	log := filepath.Join(tmp, "lanerun.log")
	args := append(slices.Clone(self[1:]), "lanerun", "--lock", d.lock, "--wait", diagLockWait.String(), "--hold", hold.String(), "--log", log, "--")
	args = append(append(append(args, diagGo...), "-C", moduleDir), goArgs...)
	cmd := exec.CommandContext(ctx, self[0], args...)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	res := diagResult{started: time.Now()}
	_ = cmd.Run() // the outcome is read from lanerun's log
	res.elapsed, res.output = time.Since(res.started), out.Bytes()
	b, err := os.ReadFile(log)
	if err != nil {
		return res, nil // no log: no outcome line, read as a set-up error (120)
	}
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if !strings.HasPrefix(l, "sha256: ") {
			res.lanerun = append(res.lanerun, l)
		}
	}
	return res, nil
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return "", fmt.Errorf("git -C %s %s: %w", dir, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// moduleOf splits an import path of this repository into its module directory and
// its package directory relative to that module, as found in worktree.
func moduleOf(worktree, importPath string) (module, pkg string, err error) {
	dir, ok := strings.CutPrefix(importPath, repoImportPrefix)
	if !ok {
		return "", "", fmt.Errorf("%s: not a package of this repository", importPath)
	}
	for m := dir; m != "." && m != "/"; m = path.Dir(m) {
		if _, err := os.Stat(filepath.Join(worktree, filepath.FromSlash(m), "go.mod")); err == nil {
			rel := strings.TrimPrefix(strings.TrimPrefix(dir, m), "/")
			if rel == "" {
				return m, ".", nil
			}
			return m, "./" + rel, nil
		}
	}
	return "", "", fmt.Errorf("%s: no go.mod above %s in %s", importPath, dir, worktree)
}

// outsideDiff reports whether every failed package result of r that is not a
// package timeout meets P-33 (2) (iii): a result that builds, of a package whose
// directory holds no path of diff (its files and its testdata/).
func outsideDiff(r gateRecord, diff []string) bool {
	for _, p := range r.results {
		if p.status != "FAIL" || p.timeout {
			continue
		}
		dir, ok := strings.CutPrefix(p.path, repoImportPrefix)
		if !ok || strings.Contains(p.rest, "[build failed]") || strings.Contains(p.rest, "[setup failed]") {
			return false
		}
		for _, f := range diff {
			if path.Dir(f) == dir || strings.HasPrefix(f, dir+"/testdata/") {
				return false
			}
		}
	}
	return true
}

// runVerdict is the one rule of P-44 (6) over every package timeout's class.
func runVerdict(r gateRecord, classes []string, diff []string) string {
	has := func(c string) bool { return slices.Contains(classes, c) }
	loadOrMain := !slices.ContainsFunc(classes, func(c string) bool { return c != classLoad && c != classMain })
	switch {
	case r.lastLine == testGateFailed && loadOrMain && has(classLoad) && outsideDiff(r, diff):
		return verdictLoad
	case !has(classOwn) && has(classUndiag):
		return verdictUndiag
	}
	return verdictNot
}

// runLanediag is `harness-gate lanediag`: one diagnosis attempt of a gate record's
// package timeouts (P-44 (4) to (7), (10)).
func runLanediag(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("harness-gate lanediag", flag.ContinueOnError)
	flags.SetOutput(stderr)
	record := flags.String("record", "", "the lane's gate record")
	lane := flags.String("lane", "", "win or wsl, the record's lane")
	head := flags.String("head", "", "a worktree of the record's commit")
	base := flags.String("base", "", "a worktree of git merge-base origin/main <commit>")
	out := flags.String("out", "", "the runs directory the attempt's files are written to")
	d := &lanediag{git: gitOut}
	d.run = d.localDiagRun
	flags.DurationVar(&d.timeout, "timeout", diagTimeout, "test only: the go test -timeout of a diagnosis")
	flags.DurationVar(&d.passWithin, "pass-within", diagPassWithin, "test only: the longest same-commit pass that is load")
	flags.DurationVar(&d.hold, "hold", diagHold, "test only: lanerun's --hold for a diagnosis")
	flags.StringVar(&d.lock, "lock", diagLock, "test only: the lane lock")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *record == "" || *head == "" || *base == "" || *out == "" || (*lane != "win" && *lane != "wsl") || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: harness-gate lanediag --record <gate record> --lane win|wsl --head <worktree> --base <worktree> --out <runs dir>")
		return 2
	}
	if *lane == "wsl" {
		fmt.Fprintln(stderr, "harness-gate lanediag: --lane wsl runs inside the distribution and is not supported by this build yet")
		return 2
	}
	return d.attempt(ctx, *record, *lane, *head, *base, *out, stdout, stderr)
}

func (d *lanediag) attempt(ctx context.Context, record, lane, head, base, out string, stdout, stderr io.Writer) int {
	fail := func(code int, format string, args ...any) int {
		fmt.Fprintf(stderr, "lanediag: "+format+"\n", args...)
		return code
	}
	r, err := readGateRecord(record, d.timeout)
	if err != nil {
		return fail(2, "record: %v", err)
	}
	if r.lane != lane {
		return fail(2, "record: %s is a %s record, not %s", r.name, r.lane, lane)
	}
	attempts, current, err := laneAttempts(out, r.lane, r.sha7)
	if err != nil {
		return fail(1, "%v", err)
	}
	if len(attempts) >= diagBound {
		return fail(3, "bound reached: %s", strings.Join(attempts, " "))
	}
	n := current[r.stamp] + 1
	if n > 1 {
		v, err := classVerdict(filepath.Join(out, fmt.Sprintf("class-%s-%s-%s-a%d.txt", r.lane, r.sha7, r.stamp, n-1)))
		if err != nil {
			return fail(1, "%v", err)
		}
		if v != verdictUndiag {
			return fail(2, "verdict final: %s", v)
		}
	}
	timeouts := r.timeouts()
	if r.lastLine != testGateFailed || len(timeouts) == 0 {
		return fail(2, "record: %s has no package timeout in a failed test gate", r.name)
	}
	prefix := fmt.Sprintf("%s-%s-%s-a%d", r.lane, r.sha7, r.stamp, n)
	if ms, _ := filepath.Glob(filepath.Join(out, "diag-"+prefix+"-*")); len(ms) > 0 {
		return fail(2, "exists: %s", ms[0])
	}
	headSHA, err := d.git(ctx, head, "rev-parse", "HEAD")
	if err != nil || headSHA != r.commit {
		return fail(2, "--head is at %q, not the record's commit %s (%v)", headSHA, r.commit, err)
	}
	baseSHA, err := d.git(ctx, base, "rev-parse", "HEAD")
	if err == nil {
		_, err = d.git(ctx, head, "merge-base", "--is-ancestor", baseSHA, headSHA)
	}
	if err != nil {
		return fail(2, "--base is not an ancestor of the record's commit: %v", err)
	}
	diffOut, err := d.git(ctx, head, "diff", "--name-only", baseSHA, headSHA)
	if err != nil {
		return fail(1, "%v", err)
	}
	var classes, lines []string
	stopped := false
	for k, t := range timeouts {
		class, files := classUndiag, []string(nil)
		if !stopped {
			class, files, err = d.diagnose(ctx, r, t, n, k+1, head, base, baseSHA, out)
			if err != nil {
				return fail(1, "%v", err)
			}
			stopped = class == classUndiag
		}
		if class == "" { // lanerun exit 120 or 123: no class, a plan gap
			return fail(1, "stopped: lanerun lock error or tree not emptied in %s", files[len(files)-1])
		}
		classes = append(classes, class)
		lines = append(lines, strings.TrimSpace(fmt.Sprintf("class %s %s %s", t.path, class, strings.Join(files, " "))))
	}
	verdict := runVerdict(r, classes, strings.Fields(diffOut))
	classFile := filepath.Join(out, "class-"+prefix+".txt")
	body := fmt.Sprintf("attempt: %d\n%s\n%s\n", n, strings.Join(lines, "\n"), verdict)
	if err := writeSealed(classFile, []byte(body)); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fail(2, "exists: %s", classFile)
		}
		return fail(1, "%v", err)
	}
	fmt.Fprintf(stdout, "lanediag: %s: %s\n", filepath.Base(classFile), verdict)
	return 0
}

// diagnose classes one package timeout (P-44 (5) (a), (b)) and returns its class
// ("" when lanerun's lock or tree failed) and the diagnosis files it wrote.
func (d *lanediag) diagnose(ctx context.Context, r gateRecord, t pkgResult, n, k int, head, base, baseSHA, out string) (string, []string, error) {
	module, pkg, err := moduleOf(head, t.path)
	if err != nil {
		return "", nil, err
	}
	var files []string
	runOne := func(worktree, shuffle, baseLine, suffix string) (diagResult, int, bool, error) {
		moduleDir := filepath.Join(worktree, filepath.FromSlash(module))
		goArgs := []string{"test", "-tags=", "-race", "-shuffle=" + shuffle, "-count=1", "-timeout", d.timeout.String(), pkg}
		res, err := d.run(ctx, moduleDir, goArgs, d.hold)
		if err != nil {
			return res, 0, false, err
		}
		code, killed := res.outcome()
		exit := strconv.Itoa(code)
		if killed {
			exit = "killed"
		}
		var b bytes.Buffer
		fmt.Fprintf(&b, "commit: %s\nlane record: %s\nattempt: %d\npackage: %s\nseed: %s\nbase: %s\n", r.commit, r.name, n, t.path, t.seed, baseLine)
		for _, l := range res.lanerun {
			b.WriteString(l + "\n")
		}
		fmt.Fprintf(&b, "command: GOWORK=off go -C %s %s\nstarted: %s\n--- output ---\n", moduleDir, strings.Join(goArgs, " "), res.started.UTC().Format(time.RFC3339))
		b.Write(res.output)
		if len(res.output) > 0 && !bytes.HasSuffix(res.output, []byte("\n")) {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "--- end of output ---\nexit: %s\nelapsed: %.3f\n", exit, res.elapsed.Seconds())
		name := fmt.Sprintf("diag-%s-%s-%s-a%d-%d%s.txt", r.lane, r.sha7, r.stamp, n, k, suffix)
		if err := writeSealed(filepath.Join(out, name), b.Bytes()); err != nil {
			if errors.Is(err, fs.ErrExist) {
				err = fmt.Errorf("exists: %s", name)
			}
			return res, 0, false, err
		}
		files = append(files, name)
		return res, code, killed, nil
	}
	results := func(res diagResult) []pkgResult {
		return parsePackageResults(strings.Split(string(res.output), "\n"), d.timeout)
	}
	shuffle := t.seed
	if shuffle == "none" {
		shuffle = "on"
	} else {
		res, code, killed, err := runOne(head, shuffle, "-", "")
		switch {
		case err != nil:
			return "", files, err
		case code == laneExitSetup || code == laneExitNotEmptied:
			return "", files, nil
		case code == laneExitNotAcquired:
			return classUndiag, files, nil
		case !killed && code == 0 && res.elapsed <= d.passWithin && slices.ContainsFunc(results(res), func(p pkgResult) bool { return p.status == "ok" && p.path == t.path }):
			return classLoad, files, nil
		}
	}
	res, code, _, err := runOne(base, shuffle, baseSHA, "-base")
	switch {
	case err != nil:
		return "", files, err
	case code == laneExitSetup || code == laneExitNotEmptied:
		return "", files, nil
	case code == laneExitNotAcquired:
		return classUndiag, files, nil
	case slices.ContainsFunc(results(res), func(p pkgResult) bool { return p.timeout && p.path == t.path }):
		return classMain, files, nil
	}
	return classOwn, files, nil
}
