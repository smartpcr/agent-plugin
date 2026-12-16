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
	"runtime"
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
	diagLockWait     = 0 * time.Minute // one try, no wait: a busy lock is exit 121 (P-62 (B4))
	diagLock         = `C:\ProgramData\dsh-lanes\lanes.lock`
	diagBound        = 3
	repoImportPrefix = "github.com/smartpcr/agent-plugin/"
	testGateFailed   = "harness-gate: FAILED at gate test"
)

// The verdicts of P-44 (6) and the classes of (5).
const (
	verdictLoad      = "run load-interrupted"
	verdictUndiag    = "run undiagnosed"
	verdictNot       = "run not-load-interrupted"
	verdictQueueBusy = "run queue-busy" // no attempt and not final (P-90 (C3) (c))
	classLoad        = "load"
	classOwn         = "own"
	classMain        = "main"
	classUndiag      = "undiagnosed"
	classQueueBusy   = "queue-busy" // a run's lanerun found the queue lock busy, exit 125 (P-90 (C3) (a))
)

// retryable reports a class file verdict after which the gate record's next
// diagnosis may be made (P-44 (5) (c), P-90 (C3) (c)).
func retryable(verdict string) bool { return verdict == verdictUndiag || verdict == verdictQueueBusy }

var (
	gateRecordName = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)
	classFileName  = regexp.MustCompile(`^class-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)-a(\d+)\.txt$`)
	laneLogName    = regexp.MustCompile(`^lanerun-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-inner)?\.txt$`) // -inner: the WSL lane's Linux supervisor
	pkgResultLine  = regexp.MustCompile(`^(ok|FAIL|\?) *\t(\S+)(.*)$`)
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

// interruptedDir is the subdirectory of the runs directory that holds the
// interrupted runs moved there whole (P-62 (B6)).
const interruptedDir = "interrupted"

// runFileName is any file of one lane run, named by its <lane>-<sha7>-<stamp>:
// its gate record, WSL rehearsal record, lanerun logs, class and diagnosis files
// (P-62 (B6)). A lockbusy- log is a refusal, never a run's file (P-62 (B2)).
var runFileName = regexp.MustCompile(`^(?:class-|diag-|lanerun-)?(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(?:-[0-9a-z-]+)?\.txt$`)

// laneRun is one lane run: its lane, commit and stamp.
type laneRun struct{ lane, sha7, stamp string }

func (r laneRun) String() string { return r.lane + "-" + r.sha7 + "-" + r.stamp }

// laneRuns groups the run files in dir by their run; a missing dir has none.
func laneRuns(dir string) (map[laneRun][]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	runs := map[laneRun][]string{}
	for _, e := range ents {
		if m := runFileName.FindStringSubmatch(e.Name()); m != nil && !e.IsDir() {
			r := laneRun{m[1], m[2], m[3]}
			runs[r] = append(runs[r], e.Name())
		}
	}
	return runs, nil
}

// laneAttempts lists the files that are the attempts of P-44 (7) of lane on the
// commit sha7 in dir, and the highest class file of each gate record (by stamp)
// in dir. The attempts include those of the runs in dir's interrupted/
// (interruptedAttempts), so moving a run there never lowers the count.
func laneAttempts(dir, lane, sha7 string) (attempts []string, current map[string]int, err error) {
	attempts, current, err = dirAttempts(dir, lane, sha7, false)
	if err != nil {
		return nil, nil, err
	}
	moved, err := interruptedAttempts(filepath.Join(dir, interruptedDir), lane, sha7)
	if err != nil {
		return nil, nil, err
	}
	attempts = append(attempts, moved...)
	slices.Sort(attempts)
	return attempts, current, nil
}

// interruptedAttempts are the attempts of lane on sha7 among the runs in dir,
// the interrupted/ directory (P-62 (B6) (a)): what dirAttempts's per-file rules
// count there, and one more for each run there that none of them counts, as its
// interruption is an attempt (P-62 (B3)). Each is named interrupted/<file>, or
// interrupted/<lane>-<sha7>-<stamp> for a run counted as a whole. The read is
// lenient (P-77 (1) (b)): an unsealed or truncated class file there counts
// nothing by itself, so its run gets the whole-run attempt.
func interruptedAttempts(dir, lane, sha7 string) ([]string, error) {
	counted, _, err := dirAttempts(dir, lane, sha7, true)
	if err != nil {
		return nil, err
	}
	runs, err := laneRuns(dir)
	if err != nil {
		return nil, err
	}
	stamps := map[string]bool{}
	var attempts []string
	for _, name := range counted {
		if m := runFileName.FindStringSubmatch(name); m != nil {
			stamps[m[3]] = true
		}
		attempts = append(attempts, interruptedDir+"/"+name)
	}
	for r := range runs {
		if r.lane == lane && r.sha7 == sha7 && !stamps[r.stamp] {
			attempts = append(attempts, interruptedDir+"/"+r.String())
		}
	}
	return attempts, nil
}

// dirAttempts applies laneAttempts's per-file rules to the entries of dir only.
// A class file whose verdict cannot be read is an error, or, when lenient, is
// skipped.
func dirAttempts(dir, lane, sha7 string, lenient bool) (attempts []string, current map[string]int, err error) {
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
			if err != nil && lenient {
				continue
			} else if err != nil {
				return nil, nil, err
			}
			if v == verdictUndiag {
				attempts = append(attempts, name)
			}
			if n, _ := strconv.Atoi(m[4]); n > current[m[3]] {
				current[m[3]], verdicts[m[3]] = n, v
			}
		} else if m := laneLogName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 && m[4] == "" {
			// The lane's own (lock-holding) lanerun log, counted once for the run
			// with its -inner log (the same run seen from inside the
			// distribution): an attempt when either layer was killed or not
			// acquired, so a supervisor's 122 counts even if a wrapper hid it.
			counted := false
			for _, n := range []string{name, strings.TrimSuffix(name, ".txt") + "-inner.txt"} {
				b, err := os.ReadFile(filepath.Join(dir, n))
				if errors.Is(err, fs.ErrNotExist) && n != name {
					continue
				} else if err != nil {
					return nil, nil, err
				}
				lines, _ := laneLogLines(b)
				if code, _ := laneLogOutcome(lines); !counted && (code == laneExitKilled || code == laneExitNotAcquired) {
					attempts, counted = append(attempts, name), true
				}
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
	exit    int      // lanerun's own exit
	sealed  bool     // lanerun's log ended in its valid sha256: line
	started time.Time
	output  []byte
	elapsed time.Duration
}

// outcome is the command's exit read from lanerun's log, or lanerun's own exit:
// 121, 122 (killed), 123, and 120 when the log names no outcome. broken reports a
// run whose log is not sealed or whose outcome is not lanerun's own exit (a log
// failure, P-44 (2)): such a run is no evidence of any class.
func (d diagResult) outcome() (code int, killed, broken bool) {
	code, killed = laneLogOutcome(d.lanerun)
	return code, killed, !d.sealed || d.exit != code
}

// acquired reports whether lanerun's log shows the lane lock taken.
func (d diagResult) acquired() bool {
	return slices.ContainsFunc(d.lanerun, func(l string) bool { return strings.HasPrefix(l, "lanerun: acquired after ") })
}

// laneLogOutcome is the outcome lanerun's log lines name.
func laneLogOutcome(lines []string) (code int, killed bool) {
	for _, l := range lines {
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
		case strings.HasPrefix(l, "lanerun: turn of "):
			return laneExitTurn, false
		case strings.HasPrefix(l, "lanerun: queue busy after "):
			return laneExitQueueBusy, false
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
	lane, distro, wslGate     string // the WSL lane's distribution and the Linux harness-gate inside it
	run                       func(ctx context.Context, moduleDir string, goArgs []string, hold time.Duration) (diagResult, error)
	git                       func(ctx context.Context, dir string, args ...string) (string, error)
	// toolchain selects the go floor before the first diagnosis (selectToolchain);
	// nil leaves floor, environ and goVersion as they are.
	toolchain func(ctx context.Context, head string) error
	floor     string   // the go floor every diagnosis runs on, e.g. "1.27.5"
	environ   []string // the Windows lane's environment before pins: the floor's (Toolchain.Environ); nil is os.Environ()
	goVersion string   // the "go version" line of the toolchain the diagnoses run
	ticket    string   // the gate record's <sha7>-<lane>, every run's --ticket (P-90 (C7))
	ran       bool     // a diagnosis run was started, so its turn is yielded at the end
}

// pins are the variables every diagnosis command sets, as the test gate's
// children have them (Config.env("CGO_ENABLED=1") over Toolchain.Environ): the
// floor through GOTOOLCHAIN, cgo on for -race, no go flags from the shell
// lanediag runs in, and the workspace off.
func (d *lanediag) pins() []string {
	var p []string
	if d.floor != "" {
		p = append(p, "GOTOOLCHAIN=go"+d.floor)
	}
	return append(p, "CGO_ENABLED=1", "GOFLAGS=", "GOWORK=off")
}

// diagEnviron is environ without any DSH_* variable (no lane gives the test gate
// one) and with pins set.
func diagEnviron(environ []string, pins ...string) []string {
	env := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool { return strings.HasPrefix(envKey(kv), "DSH_") })
	return setEnv(env, pins...)
}

// wslGoScript is the bash script that runs the distribution's go with args in
// the WSL lane's environment, the pins set and no DSH_* variable but the lane's
// DSH_PYTHON; prefix comes before the env command (e.g. the Linux supervisor).
func (d *lanediag) wslGoScript(prefix []string, args ...string) string {
	script := append([]string{diagWSLUnset, "&&", diagWSLEnv, "&&", "exec"}, prefix...)
	script = append(script, "env")
	for _, p := range d.pins() {
		script = append(script, shq(p))
	}
	script = append(script, "go")
	for _, a := range args {
		script = append(script, shq(a))
	}
	return strings.Join(script, " ")
}

// selectToolchain reads the go floor of the record's commit (FloorModule in
// --head) and checks that "go version" reports it where the diagnoses run, as
// the gate's setup does: on Windows through ResolveToolchain, whose floor GOROOT
// and PATH (Toolchain.Environ) every diagnosis then runs with; in the
// distribution with the pins of wslGoScript. Any other version is a
// *FloorError, and no diagnosis runs.
func (d *lanediag) selectToolchain(ctx context.Context, head string) error {
	floor, err := ReadFloor(filepath.Join(d.local(head), filepath.FromSlash(FloorModule)))
	if err != nil {
		return err
	}
	d.floor = floor
	if d.lane == "wsl" {
		cmd := append(slices.Clone(diagWSL), "-d", d.distro, "-e", "bash", "-lc", d.wslGoScript(nil, "version"))
		out, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).Output()
		if err != nil {
			return fmt.Errorf("go version in %s: %w", d.distro, err)
		}
		line := strings.TrimSpace(string(out))
		if i := strings.LastIndex(line, "\n"); i >= 0 {
			line = strings.TrimSpace(line[i+1:])
		}
		if v := VersionOf(line); v != "go"+floor {
			return &FloorError{Floor: "go" + floor, Got: v, Source: FloorModule, Go: "go in " + d.distro}
		}
		d.goVersion = line
		return nil
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go command is required: %w", err)
	}
	environ := diagEnviron(os.Environ(), "GOFLAGS=")
	tc, err := ResolveToolchain(ctx, gobin, d.local(head), environ, floor, FloorModule)
	if err != nil {
		return err
	}
	d.environ, d.goVersion = tc.Environ(environ), tc.Line
	return nil
}

// diagSelf and diagGo start harness-gate and go for a diagnosis; the tests
// replace them with helper processes.
var (
	diagSelf = func() ([]string, error) { exe, err := os.Executable(); return []string{exe}, err }
	diagGo   = []string{"go"}
	diagWSL  = []string{"wsl.exe"}
)

// diagWSLEnv is the environment the WSL lane's runner gives wsl.sh;
// diagWSLUnset drops every other DSH_* variable a login shell exported first.
const (
	diagWSLEnv   = `export PATH=/usr/local/go/bin:$PATH DSH_PYTHON=$HOME/opt/cpython-3.12.16/bin/python3`
	diagWSLUnset = `unset $(compgen -e DSH_)`
)

// shq quotes s for bash.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// mntPath is a Windows path as the WSL distribution sees it (C:\a\b is /mnt/c/a/b).
func mntPath(p string) string {
	if len(p) < 3 || p[1] != ':' {
		return filepath.ToSlash(p)
	}
	return "/mnt/" + strings.ToLower(p[:1]) + strings.ReplaceAll(p[2:], `\`, "/")
}

// diagCommand is the command the lane-locked lanerun starts for one diagnosis.
// On the WSL lane it is wsl.exe running the Linux supervisor (`lanerun` without
// a lock, ending on standard input's end of file), whose log is innerLog, around
// go test in the distribution (P-44 (2) (e), (3), (5)).
func (d *lanediag) diagCommand(moduleDir string, goArgs []string, hold time.Duration, tmp string) (cmd []string, innerLog string) {
	if d.lane != "wsl" {
		return append(append(slices.Clone(diagGo), "-C", moduleDir), goArgs...), ""
	}
	innerLog = filepath.Join(tmp, "inner.log")
	inner := hold - min(time.Minute, hold/10) // 44m for the lane hold of 45m (P-44 (3))
	supervisor := []string{shq(d.wslGate), "lanerun", "--hold", inner.String(), "--end-on-stdin-eof", "--log", shq(mntPath(innerLog)), "--"}
	script := d.wslGoScript(supervisor, append([]string{"-C", moduleDir}, goArgs...)...)
	return append(slices.Clone(diagWSL), "-d", d.distro, "-e", "bash", "-lc", script), innerLog
}

// laneLogLines is a lanerun log's lines without its sha256: line, and whether
// the seal holds.
func laneLogLines(b []byte) (lines []string, sealed bool) {
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if l != "" && !strings.HasPrefix(l, "sha256: ") {
			lines = append(lines, l)
		}
	}
	return lines, checkSeal(b) == nil
}

// mergeLaneLogs joins the Linux supervisor's log (first, so its kill or exit is
// the command's outcome) and the lane-locked lanerun's log. A missing inner log
// is evidence only when the outer lanerun never started the command.
func mergeLaneLogs(outer, inner []byte, innerErr error) ([]string, bool) {
	o, sealed := laneLogLines(outer)
	if innerErr != nil {
		started := diagResult{lanerun: o}.acquired()
		return o, sealed && !started
	}
	i, innerSealed := laneLogLines(inner)
	return append(i, o...), sealed && innerSealed
}

// moduleDir is a module directory of worktree, in the lane's own path form.
func (d *lanediag) moduleDir(worktree, module string) string {
	if d.lane == "wsl" {
		return path.Join(worktree, module)
	}
	return filepath.Join(worktree, filepath.FromSlash(module))
}

// local is a worktree path this process can read: a WSL path through \\wsl.localhost.
func (d *lanediag) local(worktree string) string {
	if d.lane == "wsl" && runtime.GOOS == "windows" {
		return `\\wsl.localhost\` + d.distro + strings.ReplaceAll(worktree, "/", `\`)
	}
	return worktree
}

// wslGit runs git inside the WSL distribution.
func (d *lanediag) wslGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := append(slices.Clone(diagWSL), "-d", d.distro, "-e", "git", "-C", dir)
	out, err := exec.CommandContext(ctx, cmd[0], append(cmd[1:], args...)...).Output()
	if err != nil {
		return "", fmt.Errorf("wsl git -C %s %s: %w", dir, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// localDiagRun runs go with goArgs in moduleDir under `harness-gate lanerun`
// with the lane lock, as the Windows lane's diagnosis does (P-44 (3), (5)), in
// the test gate's environment: the floor's (environ), no DSH_* and the pins.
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
	command, innerLog := d.diagCommand(moduleDir, goArgs, hold, tmp)
	args := append(slices.Clone(self[1:]), "lanerun")
	args = append(args, diagLanerunArgs(d.lock, d.ticket, hold, log, command)...)
	cmd := exec.CommandContext(ctx, self[0], args...)
	environ := d.environ
	if environ == nil {
		environ = os.Environ()
	}
	cmd.Env = diagEnviron(environ, d.pins()...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	res := diagResult{started: time.Now()}
	err = cmd.Run()
	res.elapsed, res.output = time.Since(res.started), out.Bytes()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		res.exit = exitErr.ExitCode()
	case err != nil:
		return res, fmt.Errorf("lanerun did not run: %w", err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		return res, nil // no log: not sealed, so broken
	}
	if innerLog == "" {
		res.lanerun, res.sealed = laneLogLines(b)
		return res, nil
	}
	inner, innerErr := os.ReadFile(innerLog)
	res.lanerun, res.sealed = mergeLaneLogs(b, inner, innerErr)
	return res, nil
}

// diagLanerunArgs is the argument list of a diagnosis's `harness-gate lanerun`:
// the lane lock tried once with no wait (diagLockWait, P-62 (B4)) under the
// gate record's ticket, keeping the turn for the diagnosis's next run (P-90
// (C7), (C8)), the hold, the log and the command.
func diagLanerunArgs(lock, ticket string, hold time.Duration, log string, command []string) []string {
	args := []string{"--lock", lock, "--ticket", ticket, "--turn-follows", "--wait", diagLockWait.String(), "--hold", hold.String(), "--log", log, "--"}
	return append(args, command...)
}

// yieldTurn gives back the turn the diagnosis's runs kept (P-90 (C8)) once any
// of them was started: state's "next <ticket>" of this diagnosis ends at once,
// and any other state is left as it is.
func (d *lanediag) yieldTurn(stderr io.Writer) {
	if !d.ran || d.lock == "" || d.ticket == "" {
		return
	}
	if err := yieldLaneTurn(laneQueueDir(d.lock, ""), d.ticket); err != nil {
		fmt.Fprintf(stderr, "lanediag: yield %s: %v (its turn lapses at its window end)\n", d.ticket, err)
	}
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

// runVerdict is the one rule of P-44 (6) over every package timeout's class, in
// P-90 (C3) (b)'s order: any own, then any undiagnosed, then any queue-busy.
func runVerdict(r gateRecord, classes []string, diff []string) string {
	has := func(c string) bool { return slices.Contains(classes, c) }
	loadOrMain := !slices.ContainsFunc(classes, func(c string) bool { return c != classLoad && c != classMain })
	switch {
	case has(classOwn):
		return verdictNot
	case has(classUndiag):
		return verdictUndiag
	case has(classQueueBusy):
		return verdictQueueBusy
	case r.lastLine == testGateFailed && loadOrMain && has(classLoad) && outsideDiff(r, diff):
		return verdictLoad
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
	check := flags.Bool("check", false, "check every diagnosis and class file in --out instead of running an attempt")
	d := &lanediag{git: gitOut}
	d.run, d.toolchain = d.localDiagRun, d.selectToolchain
	flags.DurationVar(&d.timeout, "timeout", diagTimeout, "test only: the go test -timeout of a diagnosis")
	flags.DurationVar(&d.passWithin, "pass-within", diagPassWithin, "test only: the longest same-commit pass that is load")
	flags.DurationVar(&d.hold, "hold", diagHold, "test only: lanerun's --hold for a diagnosis")
	flags.StringVar(&d.lock, "lock", diagLock, "test only: the lane lock")
	flags.StringVar(&d.distro, "distro", "Ubuntu-24.04", "--lane wsl: the WSL distribution of the lane")
	flags.StringVar(&d.wslGate, "wsl-gate", "", "--lane wsl: the Linux harness-gate binary inside the distribution")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *check {
		if *out == "" || *record != "" || *head != "" || *base != "" || *lane != "" || flags.NArg() > 0 {
			fmt.Fprintln(stderr, "usage: harness-gate lanediag --check --out <runs dir>")
			return 2
		}
		return d.check(ctx, *out, stdout, stderr)
	}
	if *record == "" || *head == "" || *base == "" || *out == "" || (*lane != "win" && *lane != "wsl") || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: harness-gate lanediag --record <gate record> --lane win|wsl --head <worktree> --base <worktree> --out <runs dir>")
		return 2
	}
	d.lane = *lane
	if *lane == "wsl" {
		// --head and --base are worktrees inside the distribution; each diagnosis
		// still takes the Windows lane lock (P-44 (3)).
		if d.wslGate == "" {
			fmt.Fprintln(stderr, "harness-gate lanediag: --lane wsl needs --wsl-gate <Linux harness-gate binary>")
			return 2
		}
		d.git = d.wslGit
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
	d.ticket = r.sha7 + "-" + r.lane
	defer d.yieldTurn(stderr)
	attempts, current, err := laneAttempts(out, r.lane, r.sha7)
	if err != nil {
		return fail(1, "%v", err)
	}
	if len(attempts) >= diagBound {
		return fail(3, "bound reached: %s", strings.Join(attempts, " "))
	}
	if term, err := laneTerminal(out, r.lane, r.sha7); err != nil {
		return fail(1, "%v", err)
	} else if len(term) > 0 { // a lock error or a tree not emptied ends the lane on the commit (P-44 (7))
		return fail(3, "stopped for good: %s", strings.Join(term, " "))
	}
	n := current[r.stamp] + 1
	if n > 1 {
		v, err := classVerdict(filepath.Join(out, fmt.Sprintf("class-%s-%s-%s-a%d.txt", r.lane, r.sha7, r.stamp, n-1)))
		if err != nil {
			return fail(1, "%v", err)
		}
		if !retryable(v) {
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
	if err != nil {
		return fail(2, "--base: %v", err)
	}
	// The base is the merge base itself, never the commit or another ancestor,
	// and both worktrees hold exactly their commits (P-33 (4), P-44 (5) (b)).
	wantBase, err := d.git(ctx, head, "merge-base", "origin/main", headSHA)
	if err != nil || baseSHA != wantBase || baseSHA == headSHA {
		return fail(2, "--base is at %s, not git merge-base origin/main %s = %q (%v)", baseSHA, headSHA, wantBase, err)
	}
	for _, wt := range []string{head, base} {
		dirty, err := d.git(ctx, wt, "status", "--porcelain", "--untracked-files=all")
		if err != nil || dirty != "" {
			return fail(2, "%s is not a clean worktree of its commit: %q (%v)", wt, dirty, err)
		}
	}
	diffOut, err := d.git(ctx, head, "diff", "--name-only", baseSHA, headSHA)
	if err != nil {
		return fail(1, "%v", err)
	}
	// Every diagnosis, the merge-base one too, runs on the floor of the record's
	// commit, the toolchain its test gate ran on.
	if d.toolchain != nil {
		if err := d.toolchain(ctx, head); err != nil {
			return fail(2, "toolchain: %v", err)
		}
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
		if class == "" { // lanerun exit 120 or 123, or a broken lanerun log: no class, a plan gap
			return fail(1, "stopped: lanerun lock error, tree not emptied or broken log in %s", files[len(files)-1])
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
	module, pkg, err := moduleOf(d.local(head), t.path)
	if err != nil {
		return "", nil, err
	}
	var files []string
	runOne := func(worktree, shuffle, baseLine, suffix string) (diagResult, int, bool, bool, error) {
		moduleDir := d.moduleDir(worktree, module)
		goArgs := []string{"test", "-tags=", "-race", "-shuffle=" + shuffle, "-count=1", "-timeout", d.timeout.String(), pkg}
		d.ran = true
		res, err := d.run(ctx, moduleDir, goArgs, d.hold)
		if err != nil {
			return res, 0, false, false, err
		}
		code, killed, broken := res.outcome()
		exit := strconv.Itoa(code)
		switch {
		case broken: // lanerun's own exit, since its log is no evidence
			exit = strconv.Itoa(res.exit)
		case killed:
			exit = "killed"
		}
		var b bytes.Buffer
		commit := r.commit // the SHA this command ran: the merge base for a -base run
		if baseLine != "-" {
			commit = baseLine
		}
		fmt.Fprintf(&b, "commit: %s\nlane record: %s\nattempt: %d\npackage: %s\nseed: %s\nbase: %s\n", commit, r.name, n, t.path, t.seed, baseLine)
		for _, l := range res.lanerun {
			b.WriteString(l + "\n")
		}
		fmt.Fprintf(&b, "go version: %s\ncommand: %s go -C %s %s\nstarted: %s\n--- output ---\n", d.goVersion, strings.Join(d.pins(), " "), moduleDir, strings.Join(goArgs, " "), res.started.UTC().Format(time.RFC3339))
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
			return res, 0, false, false, err
		}
		files = append(files, name)
		return res, code, killed, broken, nil
	}
	results := func(res diagResult) []pkgResult {
		return parsePackageResults(strings.Split(string(res.output), "\n"), d.timeout)
	}
	// Every timeout gets its same-commit diagnosis; with no seed in the record it
	// runs with -shuffle=on and can never be load (P-44 (4), (5) (a)).
	shuffle := t.seed
	if shuffle == "none" {
		shuffle = "on"
	}
	res, code, killed, broken, err := runOne(head, shuffle, "-", "")
	switch {
	case err != nil:
		return "", files, err
	case broken || code == laneExitSetup || code == laneExitNotEmptied:
		return "", files, nil
	case code == laneExitNotAcquired || code == laneExitTurn: // a turn refusal is busy too (P-90 (C3))
		return classUndiag, files, nil
	case code == laneExitQueueBusy: // no merge-base run after it (P-90 (C3) (a))
		return classQueueBusy, files, nil
	case t.seed != "none" && !killed && code == 0 && res.acquired() && res.elapsed <= d.passWithin &&
		slices.ContainsFunc(results(res), func(p pkgResult) bool { return p.status == "ok" && p.path == t.path }):
		return classLoad, files, nil
	}
	res, code, killed, broken, err = runOne(base, shuffle, baseSHA, "-base")
	switch {
	case err != nil:
		return "", files, err
	case broken || code == laneExitSetup || code == laneExitNotEmptied:
		return "", files, nil
	case code == laneExitNotAcquired || code == laneExitTurn:
		return classUndiag, files, nil
	case code == laneExitQueueBusy:
		return classQueueBusy, files, nil
	case !killed && res.acquired() && slices.ContainsFunc(results(res), func(p pkgResult) bool { return p.timeout && p.path == t.path }):
		return classMain, files, nil
	}
	return classOwn, files, nil // a kill at the hold deadline is own, whatever its output
}

var diagFileName = regexp.MustCompile(`^diag-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)-a(\d+)-(\d+)(-base)?\.txt$`)

// diagFile is a committed diagnosis file: its header fields (commit, lane record,
// attempt, package, seed, base, go version, command, exit, elapsed), lanerun's log lines and
// the command's output.
type diagFile struct {
	field   map[string]string
	lanerun []string
	output  []string
}

func readDiagFile(file string) (diagFile, error) {
	b, err := os.ReadFile(file)
	if err == nil {
		err = checkSeal(b)
	}
	if err != nil {
		return diagFile{}, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	f, in := diagFile{field: map[string]string{}}, false
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		switch {
		case l == "--- output ---":
			in = true
		case l == "--- end of output ---":
			in = false
		case in:
			f.output = append(f.output, l)
		case strings.HasPrefix(l, "lanerun: "):
			f.lanerun = append(f.lanerun, l)
		default:
			if k, v, ok := strings.Cut(l, ": "); ok {
				if _, seen := f.field[k]; !seen {
					f.field[k] = v
				}
			}
		}
	}
	return f, nil
}

// checkClass recomputes one class line's class from its diagnosis files (P-44
// (5)) and returns it, or an error naming what does not hold.
func (d *lanediag) checkClass(out string, r gateRecord, t pkgResult, n int, baseSHA string, files []string, undiagBefore bool) (string, error) {
	if len(files) == 0 {
		if !undiagBefore {
			return "", fmt.Errorf("%s: no diagnosis file", t.path)
		}
		return classUndiag, nil
	}
	if undiagBefore { // P-44 (5) (c): no run after the first wait expiry
		return "", fmt.Errorf("%s: diagnosed after an earlier wait expiry: %v", t.path, files)
	}
	if len(files) > 2 {
		return "", fmt.Errorf("%s: %d diagnosis files", t.path, len(files))
	}
	shuffle := t.seed
	if shuffle == "none" {
		shuffle = "on"
	}
	var dfs []diagFile
	for i, name := range files {
		suffix, baseLine, commit := "", "-", r.commit
		if i == 1 {
			suffix, baseLine, commit = "-base", baseSHA, baseSHA
		}
		m := diagFileName.FindStringSubmatch(name)
		if m == nil || m[1] != r.lane || m[2] != r.sha7 || m[3] != r.stamp || m[4] != strconv.Itoa(n) || m[6] != suffix {
			return "", fmt.Errorf("%s: not the %s diagnosis of attempt %d", name, map[bool]string{true: "merge-base", false: "same-commit"}[i == 1], n)
		}
		f, err := readDiagFile(filepath.Join(out, name))
		if err != nil {
			return "", err
		}
		for k, want := range map[string]string{"commit": commit, "lane record": r.name, "attempt": strconv.Itoa(n), "package": t.path, "seed": t.seed, "base": baseLine} {
			if f.field[k] != want {
				return "", fmt.Errorf("%s: %s: %q, want %q", name, k, f.field[k], want)
			}
		}
		if !strings.Contains(f.field["command"]+" ", " -shuffle="+shuffle+" ") {
			return "", fmt.Errorf("%s: command %q does not hold -shuffle=%s", name, f.field["command"], shuffle)
		}
		if err := checkDiagOutcome(r.lane, f); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		dfs = append(dfs, f)
	}
	acquired := func(f diagFile) bool { return diagResult{lanerun: f.lanerun}.acquired() }
	waited := func(f diagFile) bool {
		c, _ := laneLogOutcome(f.lanerun)
		return c == laneExitNotAcquired || c == laneExitTurn
	}
	queueBusy := func(f diagFile) bool { c, _ := laneLogOutcome(f.lanerun); return c == laneExitQueueBusy }
	results := func(f diagFile) []pkgResult { return parsePackageResults(f.output, d.timeout) }
	same := dfs[0]
	elapsed, err := strconv.ParseFloat(same.field["elapsed"], 64)
	switch {
	case waited(same):
		if len(dfs) > 1 {
			return "", fmt.Errorf("%s: a merge-base run after a wait expiry", files[1])
		}
		return classUndiag, nil
	case queueBusy(same):
		if len(dfs) > 1 {
			return "", fmt.Errorf("%s: a merge-base run after a queue busy", files[1])
		}
		return classQueueBusy, nil
	case t.seed != "none" && same.field["exit"] == "0" && acquired(same) && err == nil && elapsed <= d.passWithin.Seconds() &&
		slices.ContainsFunc(results(same), func(p pkgResult) bool { return p.status == "ok" && p.path == t.path }):
		if len(dfs) > 1 {
			return "", fmt.Errorf("%s: a merge-base run after a load pass", files[1])
		}
		return classLoad, nil
	case len(dfs) == 1:
		return "", fmt.Errorf("%s: no merge-base diagnosis", t.path)
	}
	base := dfs[1]
	switch {
	case waited(base):
		return classUndiag, nil
	case queueBusy(base):
		return classQueueBusy, nil
	case base.field["exit"] != "killed" && acquired(base) && slices.ContainsFunc(results(base), func(p pkgResult) bool { return p.timeout && p.path == t.path }):
		return classMain, nil
	}
	return classOwn, nil
}

// checkRecordAttempts checks every attempt of one gate record in out.
func (d *lanediag) checkRecordAttempts(ctx context.Context, out string, r gateRecord, attempts []int, diags map[int][]string) []string {
	var bad []string
	// The base a merge-base diagnosis names; with none, the merge base now (P-33 (4)).
	baseSHA := ""
	for _, files := range diags {
		for _, name := range files {
			if strings.HasSuffix(name, "-base.txt") && baseSHA == "" {
				if f, err := readDiagFile(filepath.Join(out, name)); err == nil {
					baseSHA = f.field["base"]
				}
			}
		}
	}
	if baseSHA == "" {
		var err error
		if baseSHA, err = d.git(ctx, out, "merge-base", "origin/main", r.commit); err != nil {
			return []string{fmt.Sprintf("%s: %v", r.name, err)}
		}
	}
	diffOut, err := d.git(ctx, out, "diff", "--name-only", baseSHA, r.commit)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", r.name, err)}
	}
	timeouts := r.timeouts()
	prevQueueBusy := false
	for i, n := range attempts {
		name := fmt.Sprintf("class-%s-%s-%s-a%d.txt", r.lane, r.sha7, r.stamp, n)
		if n != i+1 {
			return append(bad, fmt.Sprintf("%s: attempt %d is missing", name, i+1))
		}
		b, _ := os.ReadFile(filepath.Join(out, name)) // sealed: checked by the caller
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		lines = lines[:len(lines)-1]
		if len(lines) != len(timeouts)+2 || lines[0] != fmt.Sprintf("attempt: %d", n) {
			bad = append(bad, fmt.Sprintf("%s: not one class line for each of the record's %d timeouts", name, len(timeouts)))
			continue
		}
		var classes, used []string
		for k, t := range timeouts {
			f := strings.Fields(lines[k+1])
			if len(f) < 3 || f[0] != "class" || f[1] != t.path {
				bad = append(bad, fmt.Sprintf("%s: line %d is not the class of %s", name, k+2, t.path))
				continue
			}
			class, err := d.checkClass(out, r, t, n, baseSHA, f[3:], slices.Contains(classes, classUndiag))
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", name, err))
			} else if class != f[2] {
				bad = append(bad, fmt.Sprintf("%s: %s is classed %s, its diagnosis files say %s", name, t.path, f[2], class))
			}
			classes, used = append(classes, f[2]), append(used, f[3:]...)
		}
		if v := runVerdict(r, classes, strings.Fields(diffOut)); lines[len(lines)-1] != v {
			bad = append(bad, fmt.Sprintf("%s: verdict %q, its classes give %q", name, lines[len(lines)-1], v))
		}
		if i < len(attempts)-1 && !retryable(lines[len(lines)-1]) {
			bad = append(bad, fmt.Sprintf("%s: an attempt after %s", name, lines[len(lines)-1]))
		}
		if lines[len(lines)-1] == verdictQueueBusy && prevQueueBusy { // a fault of the queue (P-90 (C3) (d))
			bad = append(bad, fmt.Sprintf("%s: a second consecutive %s", name, verdictQueueBusy))
		}
		prevQueueBusy = lines[len(lines)-1] == verdictQueueBusy
		slices.Sort(used)
		if got := slices.Sorted(slices.Values(diags[n])); !slices.Equal(got, used) {
			bad = append(bad, fmt.Sprintf("%s: names %v, the attempt's diagnosis files are %v", name, used, got))
		}
		delete(diags, n)
	}
	for n, files := range diags {
		bad = append(bad, fmt.Sprintf("%s: attempt %d has no class file", strings.Join(files, " "), n))
	}
	return bad
}

// check is `lanediag --check`: every committed diagnosis and class file in out is
// sealed and recomputes from the files (P-44 (5), (6), (7), (10)), and every run
// in out/interrupted/ is whole and incomplete (P-62 (B6)).
func (d *lanediag) check(ctx context.Context, out string, stdout, stderr io.Writer) int {
	ents, err := os.ReadDir(out)
	if err != nil {
		fmt.Fprintf(stderr, "lanediag: %v\n", err)
		return 1
	}
	var bad []string
	type key struct{ lane, sha7, stamp string }
	attempts, diags := map[key][]int{}, map[key]map[int][]string{}
	commits := map[[2]string]bool{}
	var names []string
	var records []string // the gate records P-44 (5) applies to
	for _, e := range ents {
		name := e.Name()
		names = append(names, name)
		if m := gateRecordName.FindStringSubmatch(name); m != nil && m[3] >= diagFrom {
			records = append(records, name)
			commits[[2]string{m[1], m[2]}] = true
			continue
		}
		cm, dm, lm := classFileName.FindStringSubmatch(name), diagFileName.FindStringSubmatch(name), laneLogName.FindStringSubmatch(name)
		if cm == nil && dm == nil && lm == nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(out, name))
		if err == nil {
			err = checkSeal(b)
		}
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if lm != nil {
			commits[[2]string{lm[1], lm[2]}] = true
			bad = append(bad, checkLaneLogPair(out, name, lm, b)...)
		} else if cm != nil {
			n, _ := strconv.Atoi(cm[4])
			k := key{cm[1], cm[2], cm[3]}
			attempts[k] = append(attempts[k], n)
			commits[[2]string{cm[1], cm[2]}] = true
		} else {
			n, _ := strconv.Atoi(dm[4])
			k := key{dm[1], dm[2], dm[3]}
			if diags[k] == nil {
				diags[k] = map[int][]string{}
			}
			diags[k][n] = append(diags[k][n], name)
			commits[[2]string{dm[1], dm[2]}] = true
		}
	}
	// P-62 (B6) (b): a run in interrupted/ is moved whole and is incomplete; its
	// commit is bounded with the others.
	moved, err := laneRuns(filepath.Join(out, interruptedDir))
	if err != nil {
		bad = append(bad, err.Error())
	}
	for r, files := range moved {
		commits[[2]string{r.lane, r.sha7}] = true
		for _, name := range names {
			if m := runFileName.FindStringSubmatch(name); m != nil && (laneRun{m[1], m[2], m[3]}) == r {
				bad = append(bad, fmt.Sprintf("%s: interrupted run %s is split", name, r))
			}
		}
		if runComplete(filepath.Join(out, interruptedDir), files) {
			bad = append(bad, fmt.Sprintf("%s/%s: every file is sealed and paired", interruptedDir, r))
		}
	}
	for _, name := range records { // P-44 (5): every test-gate timeout is classed
		r, err := readGateRecord(filepath.Join(out, name), d.timeout)
		if err != nil {
			bad = append(bad, err.Error())
			continue
		}
		if _, ok := attempts[key{r.lane, r.sha7, r.stamp}]; !ok && r.lastLine == testGateFailed && len(r.timeouts()) > 0 {
			bad = append(bad, fmt.Sprintf("%s: %d package timeouts and no class file", name, len(r.timeouts())))
		}
	}
	for k := range diags {
		if _, ok := attempts[k]; !ok {
			attempts[k] = nil
		}
	}
	for k, ns := range attempts {
		slices.Sort(ns)
		r, err := readGateRecord(filepath.Join(out, fmt.Sprintf("%s-%s-%s.txt", k.lane, k.sha7, k.stamp)), d.timeout)
		if err != nil {
			bad = append(bad, err.Error())
			continue
		}
		bad = append(bad, d.checkRecordAttempts(ctx, out, r, ns, diags[k])...)
	}
	for c := range commits {
		if a, _, err := laneAttempts(out, c[0], c[1]); err != nil || len(a) > diagBound {
			bad = append(bad, fmt.Sprintf("%s lane on %s: %d attempts, more than %d: %v (%v)", c[0], c[1], len(a), diagBound, a, err))
		}
		bad = append(bad, checkChronology(out, c[0], c[1], names)...)
	}
	slices.Sort(bad)
	for _, b := range bad {
		fmt.Fprintf(stderr, "lanediag: check: %s\n", b)
	}
	if len(bad) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "lanediag: check: %d records, every class recomputes\n", len(attempts))
	return 0
}

// runComplete reports a run whose files in dir are each sealed, with every
// lanerun log paired as checkLaneLogPair requires: such a run is not
// interrupted, so it never belongs in interrupted/ (P-62 (B6)).
func runComplete(dir string, files []string) bool {
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || checkSeal(b) != nil {
			return false
		}
		if m := laneLogName.FindStringSubmatch(name); m != nil && len(checkLaneLogPair(dir, name, m, b)) > 0 {
			return false
		}
	}
	return true
}

// laneOutcomes is the outcome of every line of lanerun's log lines that names
// one: one for a Windows diagnosis, the supervisor's and the Windows lanerun's
// for a WSL diagnosis.
func laneOutcomes(lines []string) []int {
	var codes []int
	for _, l := range lines {
		if code, _ := laneLogOutcome([]string{l}); code != laneExitSetup || strings.HasPrefix(l, "lanerun: exit ") {
			codes = append(codes, code)
		}
	}
	return codes
}

// checkDiagOutcome checks that a classed diagnosis file is evidence of a class:
// its lanerun logs name one outcome, agreeing between both lanerun of a WSL
// diagnosis, that is not a lock error or a tree not emptied, and its exit: line
// is that outcome (P-44 (2), (5) (c)).
//
// A WSL diagnosis whose Windows lanerun acquired the lock started the command
// under the Linux supervisor, so it must hold both logs: the supervisor's lines
// before the Windows lanerun's `lanerun: lock` line, each with one outcome.
func checkDiagOutcome(lane string, f diagFile) error {
	if lane == "wsl" && (diagResult{lanerun: f.lanerun}).acquired() {
		i := slices.IndexFunc(f.lanerun, func(l string) bool { return strings.HasPrefix(l, "lanerun: lock ") })
		if i <= 0 || len(laneOutcomes(f.lanerun[:i])) != 1 || len(laneOutcomes(f.lanerun[i:])) != 1 {
			return fmt.Errorf("a started WSL diagnosis needs the Linux supervisor's log and the Windows lanerun's, each with one outcome")
		}
	}
	codes := laneOutcomes(f.lanerun)
	code, killed := laneLogOutcome(f.lanerun)
	switch {
	case len(codes) == 0 || code == laneExitSetup:
		return fmt.Errorf("lanerun's log names a lock error or no outcome, which classes nothing")
	case code == laneExitNotEmptied || slices.Contains(codes, laneExitNotEmptied):
		return fmt.Errorf("lanerun's log names a tree not emptied, which classes nothing")
	case slices.ContainsFunc(codes, func(c int) bool { return c != code }):
		return fmt.Errorf("lanerun's logs name different outcomes %v", codes)
	}
	want := strconv.Itoa(code)
	if killed {
		want = "killed"
	}
	if f.field["exit"] != want {
		return fmt.Errorf("exit: %q, lanerun's log says %q", f.field["exit"], want)
	}
	return nil
}

// laneTerminal lists the lanerun logs and diagnosis files of lane on the commit
// sha7 in dir whose lanerun ended in a lock error (120) or a tree not emptied
// (123): after one, no run or diagnosis of that lane on that commit is made.
func laneTerminal(dir, lane, sha7 string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var term []string
	for _, e := range ents {
		name := e.Name()
		var lines []string
		if m := laneLogName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			lines, _ = laneLogLines(b)
		} else if m := diagFileName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			f, err := readDiagFile(filepath.Join(dir, name))
			if err != nil {
				continue // no evidence of anything; --check reports it
			}
			lines = f.lanerun
		} else {
			continue
		}
		if terminalOutcome(lines) {
			term = append(term, name)
		}
	}
	return term, nil
}

// terminalOutcome reports a lock error or a tree not emptied in any lanerun
// layer of lines (a WSL diagnosis holds the supervisor's and the Windows
// lanerun's), or lines that name no outcome at all.
func terminalOutcome(lines []string) bool {
	code, _ := laneLogOutcome(lines)
	return code == laneExitSetup || code == laneExitNotEmptied ||
		slices.ContainsFunc(laneOutcomes(lines), func(c int) bool { return c == laneExitSetup || c == laneExitNotEmptied }) ||
		slices.ContainsFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "lanerun: lock error") || strings.HasPrefix(l, "lanerun: tree not emptied")
		})
}

// diagFrom is the stamp of the first lane run whose package timeouts P-44 (5)
// classifies (win-cdea0ec-20261211T0811Z.txt); earlier records predate lanediag.
const diagFrom = "20261211T0811Z"

const stampLayout = "20060102T1504Z"

// laneEvent is one file of a lane on a commit, at the time its run started.
type laneEvent struct {
	name     string
	at       time.Time
	counts   bool // an attempt of P-44 (7)
	terminal bool // a lanerun exit 120 or 123
}

// checkChronology orders every gate record, lanerun log, diagnosis file and
// class file of lane on sha7 by start and reports any after the third attempt
// or after a lock error or tree not emptied (P-44 (7), (10)).
func checkChronology(dir, lane, sha7 string, names []string) []string {
	attempts, _, err := laneAttempts(dir, lane, sha7)
	if err != nil {
		return []string{err.Error()}
	}
	term, err := laneTerminal(dir, lane, sha7)
	if err != nil {
		return []string{err.Error()}
	}
	var bad []string
	var events []laneEvent
	started := map[string]time.Time{} // the latest diagnosis start of each attempt
	for _, name := range names {
		if m := diagFileName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			f, err := readDiagFile(filepath.Join(dir, name))
			if err != nil {
				bad = append(bad, err.Error())
				continue
			}
			at, err := time.Parse(time.RFC3339, f.field["started"])
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: started: %v", name, err))
				continue
			}
			events = append(events, laneEvent{name: name, at: at, terminal: slices.Contains(term, name)})
			if k := m[3] + "-a" + m[4]; at.After(started[k]) {
				started[k] = at
			}
		}
	}
	for _, name := range names {
		var at time.Time
		if m := classFileName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			at, _ = time.Parse(stampLayout, m[3]) // an undiagnosed attempt: its record's start
			if d := started[m[3]+"-a"+m[4]]; d.After(at) {
				at = d.Add(time.Nanosecond) // written after its last diagnosis
			}
		} else if m := gateRecordName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			at, _ = time.Parse(stampLayout, m[3])
		} else if m := laneLogName.FindStringSubmatch(name); m != nil && m[1] == lane && m[2] == sha7 {
			at, _ = time.Parse(stampLayout, m[3])
		} else {
			continue
		}
		events = append(events, laneEvent{name: name, at: at, counts: slices.Contains(attempts, name), terminal: slices.Contains(term, name)})
	}
	slices.SortStableFunc(events, func(a, b laneEvent) int { return a.at.Compare(b.at) })
	counted, stop := 0, ""
	var stopAt time.Time
	for _, e := range events {
		if stop != "" && e.at.After(stopAt) {
			bad = append(bad, fmt.Sprintf("%s: after %s", e.name, stop))
			continue
		}
		if e.counts {
			counted++
		}
		if stop == "" && (e.terminal || counted == diagBound) {
			stop, stopAt = e.name, e.at
		}
	}
	return bad
}

// checkLaneLogPair checks that a WSL lane run's two lanerun logs belong
// together (P-44 (2) (e), (10)): an -inner log (the Linux supervisor's) has the
// lane-locked Windows lanerun log of the same stamp beside it, and a Windows
// lanerun log of the WSL lane that started its command has its -inner log. When
// the Windows lanerun reports its command's own exit (not one of its 120-123),
// that exit is the supervisor's: a wrapper between them must not hide it.
func checkLaneLogPair(dir, name string, m []string, b []byte) []string {
	outer := fmt.Sprintf("lanerun-%s-%s-%s.txt", m[1], m[2], m[3])
	inner := fmt.Sprintf("lanerun-%s-%s-%s-inner.txt", m[1], m[2], m[3])
	exists := func(n string) bool { _, err := os.Stat(filepath.Join(dir, n)); return err == nil }
	switch {
	case m[4] != "" && m[1] != "wsl":
		return []string{fmt.Sprintf("%s: an -inner log belongs to the WSL lane only", name)}
	case m[4] != "" && !exists(outer):
		return []string{fmt.Sprintf("%s: no outer lanerun log %s", name, outer)}
	case m[4] == "" && m[1] == "wsl":
		lines, _ := laneLogLines(b)
		if !(diagResult{lanerun: lines}).acquired() {
			return nil
		}
		ib, err := os.ReadFile(filepath.Join(dir, inner))
		if err != nil {
			return []string{fmt.Sprintf("%s: the WSL lane started its command and there is no inner log %s", name, inner)}
		}
		il, _ := laneLogLines(ib)
		code, _ := laneLogOutcome(lines)
		if ic, _ := laneLogOutcome(il); (code < laneExitSetup || code > laneExitNotEmptied) && ic != code {
			return []string{fmt.Sprintf("%s: exit %d hides the Linux supervisor's exit %d in %s", name, code, ic, inner)}
		}
	}
	return nil
}
