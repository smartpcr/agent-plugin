//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// m5cnOuterT is the suite's *testing.T: worktrees, built binaries and the
// PR description are kept for the whole suite and released by its Cleanup.
var m5cnOuterT *testing.T

const (
	// PR #680's head (the stage's branch head) and the commit its Lanes
	// section names as the final evidence commit.
	m5cnPRHead   = "1807d9cc8e13bb90f87aa27e269cf703066c40f5"
	m5cnEvidence = "e3ae6ff84ab89a25f981203a41142dd75599c60b"
	m5cnPR       = "680"
	m5cnRepo     = "smartpcr/agent-plugin"
	m5cnRuns     = "docs/stories/harness-DSH-M1/evidence/runs"
	m5cnFeature  = "m5_entry_and_gate_scaffolding_main_catalogue_and_persisted_notes_repair.feature"
	m5cnDistro   = "Ubuntu-24.04"
	m5cnP46Win   = "win-e3ae6ff-20261212T0051Z.txt"
)

// m5cnP49 holds P-49 part 2's exclusions (lane records and plan text), which
// P-51 part 2's review-fix check reuses.
var m5cnP49 = []string{".", ":(exclude)" + m5cnRuns,
	":(exclude)docs/stories/harness-DSH-M5/implementation-plan.md",
	":(exclude)docs/stories/harness-DSH-M5/architecture.md",
	":(exclude)docs/stories/harness-DSH-M5/tech-spec.md",
	":(exclude)docs/stories/harness-DSH-M5/e2e-scenarios.md"}

// m5cnAllow is the S3 file list: each rule names the clause of the scenario
// (or the PR description) that lets the stage touch the file.
var m5cnAllow = []struct{ why, re string }{
	{"catalogues", `^docs/reference/`},
	{"persisted notes", `^src/harness/internal/session/store/allevents/testdata/persisted\.notes$`},
	{"staticcheck step", `^src/(go/cordis/subscribe_test\.go|harness/internal/host/telemetry/report/report_test\.go|harness/internal/media/computer/policy\.go)$`},
	{"P-40 (1) (c) fixes listed in the PR", `^(src/harness/internal/(media/browser/conformance/broken_test|media/browser/tools/pipeline_test|media/computer/tools/stub_test|delegate/subagent/acp/acp_test|delegate/subagent/sdkchild/sdkchild_internal_test|host/inspect/inspecttest/inspecttest_test|testkit/stubacp/child_test)\.go|tools/harness-gate/coverage\.go)$`},
	{"P-40 (1) (c) dependency upgrade (P-8)", `^(go\.work|src/(go|harness|sdk|go/test/e2e)/go\.mod|src/harness/go\.sum|src/harness/internal/archtest/testdata/.*go\.mod|tools/harness-gate/testdata/.*go\.mod|(src/harness|tools/harness-gate)/test/e2e/[^/]+/azure-pipeline\.yml|\.github/workflows/ci\.yml|(src/go/|src/harness/)?README\.md|tools/harness-gate/lanes/win\.ps1|tools/harness-gate/modcheck/modcheck(_test)?\.go|src/harness/internal/(agent/m1_manual_test|llm/manual_signedin_test)\.go)$`},
	{"speed-up (gates.go, root-package tests)", `^tools/harness-gate/(gates\.go|[^/]+_test\.go)$`},
	{"variants repair (Form A)", `^src/harness/internal/tools/core/browser_(tools|scenario)_test\.go$`},
	{"timeout repair (P-40 (7))", `^src/harness/internal/(archtest|cli)/[^/]+_test\.go$|^src/harness/internal/cli/admin\.go$`},
	{"lane tools (P-44 (1))", `^tools/harness-gate/(lanelock(_windows|_unix)?|lanerun|lanediag|lanetree_linux|lanetree_other|tree_windows|main)\.go$|^tools/harness-gate/README\.md$|^tools/harness-gate/testdata/lanediag/`},
	{"lane records and P-44 files", `^` + regexp.QuoteMeta(m5cnRuns) + `/`},
	{"interpretive: main repair the PR lists under P-33 (4) (b)", `^src/harness/internal/ui/preview/live_test\.go$`},
	{"interpretive: P-49 part 2 plan text", `^docs/stories/harness-DSH-M5/(implementation-plan|architecture|tech-spec|e2e-scenarios)\.md$`},
}

var (
	m5cnMu    sync.Mutex
	m5cnTrees = map[string]string{}
	m5cnBins  = map[string]string{}
	m5cnBody  *struct{ body, head string }
	m5cnKW    map[string][]string
	m5cnRoot  string
)

type m5cnOut struct {
	cmd  string
	out  string
	code int
	took time.Duration
}

type m5cnTraced struct {
	id, text string
	done     bool
}

type m5cnState struct {
	name    string
	ids     map[string]int
	want    []string
	printed []m5cnTraced
	failed  bool
	start   time.Time
	tree    string
	base    string
	last    m5cnOut
	both    [2]m5cnOut
	unset   []string
	rec     string
	recName string
	section []string
	recs    map[string]string
	durs    map[string]map[string]string
	block   string
	lr      struct{ dir, lock, marker, log string }
	lrOut   m5cnOut
	cond    error
}

func (s *m5cnState) tracef(format string, a ...any) { fmt.Printf("    | "+format+"\n", a...) }

// m5cnLimit bounds one command by the suite's deadline; a command that may
// need more than is left fails at once with the -timeout to rerun with.
func m5cnLimit(need time.Duration) (time.Duration, error) {
	dl, ok := m5cnOuterT.Deadline()
	if !ok {
		return 4 * time.Hour, nil
	}
	left := time.Until(dl) - 30*time.Second
	if left < need {
		return 0, fmt.Errorf("the suite's deadline leaves %s but this command may need %s: rerun with -timeout %s",
			left.Round(time.Second), need, (need + 15*time.Minute).Round(time.Minute))
	}
	return left, nil
}

func m5cnEnv(assign []string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOWORK", "GOFLAGS", "DSH_GATE_SELF", "GOTOOLCHAIN":
			continue
		}
		env = append(env, kv)
	}
	// Every go child runs the lane's floor, as win.ps1 and wsl.sh export it;
	// tools/harness-gate/go.mod alone would select the host's older default.
	return append(append(env, "GOWORK=off", "GOTOOLCHAIN="+m5cnLaneGo), assign...)
}

// m5cnWithout drops inherited variables named in unset; explicit assignments
// on the scenario's command line follow and still apply.
func m5cnWithout(env, unset []string) []string {
	if len(unset) == 0 {
		return env
	}
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, u := range unset {
			if strings.EqualFold(k, u) {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

func m5cnExec(dir string, env []string, need time.Duration, name string, args ...string) (m5cnOut, error) {
	r := m5cnOut{cmd: strings.TrimSpace(name + " " + strings.Join(args, " "))}
	limit, err := m5cnLimit(need)
	if err != nil {
		return r, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 10*time.Second
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	start := time.Now()
	err = cmd.Run()
	r.out, r.took = strings.ReplaceAll(b.String(), "\r\n", "\n"), time.Since(start)
	var ee *exec.ExitError
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return r, fmt.Errorf("%s: stopped at the suite's deadline after %s", r.cmd, r.took.Round(time.Second))
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	default:
		return r, fmt.Errorf("%s: %w", r.cmd, err)
	}
	return r, nil
}

func m5cnGit(dir string, args ...string) (string, error) {
	r, err := m5cnExec(dir, m5cnEnv(nil), 0, "git", args...)
	if err == nil && r.code != 0 {
		err = fmt.Errorf("%s: exit %d: %s", r.cmd, r.code, strings.TrimSpace(r.out))
	}
	return strings.TrimSpace(r.out), err
}

func m5cnLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func m5cnRootDir() (string, error) {
	m5cnMu.Lock()
	defer m5cnMu.Unlock()
	if m5cnRoot == "" {
		wd, _ := os.Getwd()
		r, err := m5cnGit(wd, "rev-parse", "--show-toplevel")
		if err != nil {
			return "", err
		}
		m5cnRoot = filepath.FromSlash(r)
	}
	return m5cnRoot, nil
}

// m5cnNewTree adds a detached worktree of rev outside the repository; the
// suite's Cleanup removes it.
func m5cnNewTree(rev string) (string, error) {
	root, err := m5cnRootDir()
	if err != nil {
		return "", err
	}
	if _, err := m5cnGit(root, "cat-file", "-e", rev+"^{commit}"); err != nil {
		if _, ferr := m5cnGit(root, "fetch", "-q", "origin", "pull/"+m5cnPR+"/head"); ferr != nil {
			return "", fmt.Errorf("commit %s is not in this checkout: %w", rev, ferr)
		}
	}
	parent, err := os.MkdirTemp("", "m5cn")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(parent, "w")
	if _, err := m5cnGit(root, "worktree", "add", "-q", "--detach", dir, rev); err != nil {
		os.RemoveAll(parent)
		return "", err
	}
	m5cnOuterT.Cleanup(func() {
		m5cnGit(root, "worktree", "remove", "--force", dir)
		os.RemoveAll(parent)
	})
	return dir, nil
}

func m5cnTree(rev string) (string, error) {
	m5cnMu.Lock()
	dir, ok := m5cnTrees[rev]
	m5cnMu.Unlock()
	if ok {
		return dir, nil
	}
	dir, err := m5cnNewTree(rev)
	if err == nil {
		m5cnMu.Lock()
		m5cnTrees[rev] = dir
		m5cnMu.Unlock()
	}
	return dir, err
}

// m5cnRestore returns the cached worktrees a scenario used to their commit,
// so a scenario that writes into one (go generate, a failed gate) cannot
// leave later scenarios, or their M5CN_RECORD records, on a dirty tree.
// Ignored files (build output) are kept; git status does not report them.
func m5cnRestore(dirs ...string) error {
	m5cnMu.Lock()
	cached := map[string]bool{}
	for _, d := range m5cnTrees {
		cached[d] = true
	}
	m5cnMu.Unlock()
	var errs []error
	seen := map[string]bool{}
	for _, d := range dirs {
		if d == "" || !cached[d] || seen[d] {
			continue
		}
		seen[d] = true
		if _, err := m5cnGit(d, "reset", "-q", "--hard", "HEAD"); err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := m5cnGit(d, "clean", "-fdq"); err != nil {
			errs = append(errs, err)
			continue
		}
		if st, err := m5cnGit(d, "status", "--porcelain"); err != nil || st != "" {
			errs = append(errs, fmt.Errorf("worktree %s is still dirty after restore: %v %s", d, err, st))
		}
	}
	return errors.Join(errs...)
}

func (s *m5cnState) branchHead() error {
	var err error
	s.tree, err = m5cnTree(m5cnPRHead)
	s.tracef("branch head %s (PR #%s) at %s", m5cnPRHead[:8], m5cnPR, s.tree)
	return err
}

func (s *m5cnState) evidenceCommit() error {
	var err error
	s.tree, err = m5cnTree(m5cnEvidence)
	s.tracef("final evidence commit %s at %s", m5cnEvidence[:8], s.tree)
	return err
}

func (s *m5cnState) freshCleanEvidence() error {
	dir, err := m5cnNewTree(m5cnEvidence)
	if err != nil {
		return err
	}
	st, err := m5cnGit(dir, "status", "--porcelain")
	if err != nil || st != "" {
		return fmt.Errorf("worktree %s is not clean: %v %s", dir, err, st)
	}
	s.tree = dir
	s.tracef("fresh clean worktree of %s at %s", m5cnEvidence[:8], dir)
	return nil
}

func (s *m5cnState) mergeBaseTree() error {
	b, err := m5cnGit(s.tree, "merge-base", "origin/main", "HEAD")
	if err != nil {
		return err
	}
	s.base, err = m5cnTree(b)
	s.tracef("merge base %s at %s", b[:8], s.base)
	return err
}

func (s *m5cnState) unsetVar(name string) error {
	s.unset = append(s.unset, name)
	s.tracef("%s is removed from every command's environment (host value %q)", name, os.Getenv(name))
	return nil
}

func (s *m5cnState) windowsHost() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: windows-host): this runner is %s", runtime.GOOS)
	}
	return nil
}

func (s *m5cnState) linuxHost() error {
	if runtime.GOOS == "linux" {
		return nil
	}
	if runtime.GOOS == "windows" {
		r, err := m5cnExec("", m5cnEnv(nil), 0, "wsl.exe", "-d", m5cnDistro, "--", "/usr/local/go/bin/go", "version")
		if err == nil && r.code == 0 {
			s.tracef("%s: %s", m5cnDistro, strings.TrimSpace(r.out))
			return nil
		}
		return fmt.Errorf("fail (preflight: linux-wsl): %s has no Go at /usr/local/go/bin/go: %v %s", m5cnDistro, err, r.out)
	}
	return fmt.Errorf("fail (preflight: linux-wsl): this runner is %s", runtime.GOOS)
}

func m5cnSelfTimeout(tree string) (int, error) {
	b, err := os.ReadFile(filepath.Join(tree, "tools", "harness-gate", "gates.go"))
	if err != nil {
		return 0, err
	}
	m := regexp.MustCompile(`const selfTimeout = (\d+) \* time\.Minute`).FindSubmatch(b)
	if m == nil {
		return 0, errors.New("gates.go declares no `const selfTimeout = <n> * time.Minute`")
	}
	return strconv.Atoi(string(m[1]))
}

var m5cnSubst = regexp.MustCompile(`\$\(([^)]*)\)`)

// parse splits a backticked command: leading VAR=val words become the
// environment, single quotes are dropped, <selfTimeout> is read from
// gates.go and one $(...) is replaced by its own output.
func m5cnParse(dir, line string) (assign, argv []string, err error) {
	if m := m5cnSubst.FindStringSubmatch(line); m != nil {
		f := strings.Fields(m[1])
		r, err := m5cnExec(dir, m5cnEnv(nil), 0, f[0], f[1:]...)
		if err != nil || r.code != 0 {
			return nil, nil, fmt.Errorf("$(%s): %v exit %d %s", m[1], err, r.code, r.out)
		}
		line = strings.Replace(line, m[0], strings.Join(strings.Fields(r.out), " "), 1)
	}
	if strings.Contains(line, "<selfTimeout>") {
		n, err := m5cnSelfTimeout(dir)
		if err != nil {
			return nil, nil, err
		}
		line = strings.ReplaceAll(line, "<selfTimeout>", fmt.Sprintf("%dm", n))
	}
	for _, f := range strings.Fields(line) {
		f = strings.Trim(f, "'")
		if len(argv) == 0 && regexp.MustCompile(`^[A-Z_][A-Z0-9_]*=`).MatchString(f) {
			assign = append(assign, f)
			continue
		}
		argv = append(argv, f)
	}
	return assign, argv, nil
}

func m5cnNeed(argv []string) time.Duration {
	for i, a := range argv {
		if a == "-timeout" && i+1 < len(argv) {
			if d, err := time.ParseDuration(argv[i+1]); err == nil {
				return d + 2*time.Minute
			}
		}
		if a == "--through" {
			return 15 * time.Minute
		}
	}
	return 0
}

func (s *m5cnState) runIn(dir, line string, onLinux bool) (m5cnOut, error) {
	assign, argv, err := m5cnParse(dir, line)
	if err != nil {
		return m5cnOut{}, err
	}
	var r m5cnOut
	if onLinux && runtime.GOOS == "windows" {
		p, err := m5cnExec("", m5cnEnv(nil), 0, "wsl.exe", "-d", m5cnDistro, "--", "wslpath", "-a", filepath.ToSlash(dir))
		if err != nil || p.code != 0 {
			return p, fmt.Errorf("fail (preflight: linux-wsl): wslpath %s: %v %s", dir, err, p.out)
		}
		q := func(a string) string { return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'" }
		script := "cd " + q(strings.TrimSpace(p.out)) + " && export PATH=/usr/local/go/bin:$PATH && env -u GOFLAGS -u DSH_GATE_SELF"
		for _, u := range s.unset {
			script += " -u " + q(u)
		}
		script += " GOWORK=off GOTOOLCHAIN=" + m5cnLaneGo
		for _, a := range append(assign, argv...) {
			script += " " + q(a)
		}
		r, err = m5cnExec("", m5cnWithout(m5cnEnv(nil), s.unset), m5cnNeed(argv), "wsl.exe", "-d", m5cnDistro, "--", "bash", "-lc", script)
		r.cmd = "[" + m5cnDistro + "] " + strings.Join(append(assign, argv...), " ")
		if err != nil {
			return r, err
		}
	} else {
		need := m5cnNeed(argv)
		if need > 0 {
			if _, lerr := m5cnLimit(need); lerr != nil {
				return s.replay(dir, line, lerr)
			}
		}
		clean, err := m5cnGit(dir, "status", "--porcelain")
		if err != nil {
			return r, err
		}
		started := time.Now().UTC()
		if r, err = m5cnExec(dir, append(m5cnWithout(m5cnEnv(nil), s.unset), assign...), need, argv[0], argv[1:]...); err != nil {
			return r, err
		}
		r.cmd = strings.Join(append(assign, argv...), " ")
		if need > 0 && os.Getenv(m5cnRecordEnv) == "1" {
			path, err := m5cnWriteRecord(dir, line, clean == "", started, r)
			if err != nil {
				return r, err
			}
			s.tracef("recorded this run in %s", path)
		}
	}
	s.tracef("%s -> exit %d after %.1fs, %d output lines", r.cmd, r.code, r.took.Seconds(), len(m5cnLines(r.out)))
	return r, nil
}

// A command that may need more than the suite's deadline leaves (a gate run
// or a -timeout above it) replays the sealed record of a live run of that exact
// command on that exact commit. A live run writes one when M5CN_RECORD=1.
const (
	m5cnRecordEnv = "M5CN_RECORD"
	m5cnLaneGo    = "go1.27.5"
)

var m5cnRecDir = filepath.Join("testdata", "m5cn")

func m5cnRecPath(head, line string) string {
	h := sha256.Sum256([]byte(line))
	return filepath.Join(m5cnRecDir, fmt.Sprintf("run-%s-%s.txt", head[:7], hex.EncodeToString(h[:4])))
}

func m5cnWriteRecord(dir, line string, clean bool, started time.Time, r m5cnOut) (string, error) {
	head, err := m5cnGit(dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	gv, err := m5cnExec(dir, m5cnEnv(nil), 0, "go", "version")
	if err != nil {
		return "", err
	}
	state := "dirty before the run"
	if clean {
		state = "clean before the run"
	}
	out := r.out
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "m5cn run record\ncommit: %s\ncommand: %s\nresolved: %s\nhost: %s/%s\ngo: %s\nworktree: %s\nstarted: %s\nelapsed: %.1f\nexit: %d\n--- output ---\n%s--- end of output ---\n",
		head, line, r.cmd, runtime.GOOS, runtime.GOARCH, strings.TrimSpace(gv.out), state,
		started.Format(time.RFC3339), r.took.Seconds(), r.code, out)
	sum := sha256.Sum256([]byte(b.String()))
	b.WriteString("sha256: " + hex.EncodeToString(sum[:]) + "\n")
	path := m5cnRecPath(head, line)
	if err := os.MkdirAll(m5cnRecDir, 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, []byte(b.String()), 0o644)
}

func (s *m5cnState) replay(dir, line string, why error) (m5cnOut, error) {
	head, err := m5cnGit(dir, "rev-parse", "HEAD")
	if err != nil {
		return m5cnOut{}, err
	}
	path := m5cnRecPath(head, line)
	raw, err := os.ReadFile(path)
	if err != nil {
		return m5cnOut{}, fmt.Errorf("%v, and %s holds no recorded run of it on %s: record one with %s=1", why, path, head[:8], m5cnRecordEnv)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	i := strings.LastIndex(text, "sha256: ")
	if i < 0 {
		return m5cnOut{}, fmt.Errorf("%s: no sha256 line", path)
	}
	sum := sha256.Sum256([]byte(text[:i]))
	if got := strings.TrimSpace(text[i+len("sha256: "):]); got != hex.EncodeToString(sum[:]) {
		return m5cnOut{}, fmt.Errorf("%s: sha256 %s does not seal its bytes (%x)", path, got, sum)
	}
	// The recorded output may itself hold these markers (lane-record fixtures),
	// so the header ends at the first and the output at the last.
	hdr, rest, ok := strings.Cut(text[:i], "--- output ---\n")
	j := strings.LastIndex(rest, "--- end of output ---\n")
	ok2 := j >= 0 && j+len("--- end of output ---\n") == len(rest)
	out := ""
	if ok2 {
		out = rest[:j]
	}
	if !ok || !ok2 {
		return m5cnOut{}, fmt.Errorf("%s: no output section", path)
	}
	f := map[string]string{}
	for _, l := range m5cnLines(hdr) {
		if k, v, ok := strings.Cut(l, ": "); ok {
			f[k] = v
		}
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	for _, c := range []struct{ k, want string }{{"commit", head}, {"command", line}, {"host", host}, {"worktree", "clean before the run"}} {
		if f[c.k] != c.want {
			return m5cnOut{}, fmt.Errorf("%s: %s is %q, want %q", path, c.k, f[c.k], c.want)
		}
	}
	if !strings.Contains(f["go"]+" ", " "+m5cnLaneGo+" ") {
		return m5cnOut{}, fmt.Errorf("%s: go is %q, not the lane's %s", path, f["go"], m5cnLaneGo)
	}
	code, err := strconv.Atoi(f["exit"])
	if err != nil {
		return m5cnOut{}, fmt.Errorf("%s: exit %q: %v", path, f["exit"], err)
	}
	secs, err := strconv.ParseFloat(f["elapsed"], 64)
	if err != nil {
		return m5cnOut{}, fmt.Errorf("%s: elapsed %q: %v", path, f["elapsed"], err)
	}
	r := m5cnOut{cmd: f["resolved"], out: out, code: code, took: time.Duration(secs * float64(time.Second))}
	s.tracef("%v; replaying the sealed record %s", why, filepath.ToSlash(path))
	s.tracef("recorded run of %s on %s (%s, %s, started %s): exit %d after %.1fs, %d output lines",
		r.cmd, head[:8], f["host"], f["go"], f["started"], code, secs, len(m5cnLines(out)))
	return r, nil
}

func (s *m5cnState) runs(line string) (err error) {
	s.last, err = s.runIn(s.tree, line, false)
	return err
}

func (s *m5cnState) runsOnLinux(line string) (err error) {
	s.last, err = s.runIn(s.tree, line, true)
	return err
}

func (s *m5cnState) runsOnBoth(line string) (err error) {
	if s.both[0], err = s.runIn(s.tree, line, false); err != nil {
		return err
	}
	s.both[1], err = s.runIn(s.base, line, false)
	return err
}

func m5cnTail(out string) string {
	l := m5cnLines(out)
	if len(l) > 40 {
		l = l[len(l)-40:]
	}
	return strings.Join(l, "\n")
}

func (s *m5cnState) exits(code int) error {
	if s.last.code != code {
		return fmt.Errorf("%s exited %d, want %d; output tail:\n%s", s.last.cmd, s.last.code, code, m5cnTail(s.last.out))
	}
	return nil
}

func (s *m5cnState) outputHolds(want string) error {
	if !strings.Contains(s.last.out, want) {
		return fmt.Errorf("the output of %s holds no %q; tail:\n%s", s.last.cmd, want, m5cnTail(s.last.out))
	}
	return nil
}

func (s *m5cnState) outputHoldsNo(bad string) error {
	for _, l := range m5cnLines(s.last.out) {
		if strings.Contains(l, bad) {
			return fmt.Errorf("the output of %s holds %q: %s", s.last.cmd, bad, l)
		}
	}
	return nil
}

func m5cnOKSeconds(out, pkg string) (float64, bool) {
	m := regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(pkg) + `\s+([0-9.]+)s\s*$`).FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	return v, err == nil
}

func (s *m5cnState) okLineFor(pkg string) error {
	if _, ok := m5cnOKSeconds(s.last.out, pkg); !ok {
		return fmt.Errorf("no `ok  %s  <d>s` line in the output of %s; tail:\n%s", pkg, s.last.cmd, m5cnTail(s.last.out))
	}
	return nil
}

func (s *m5cnState) okAtMost(pkg string, max float64) error {
	v, ok := m5cnOKSeconds(s.last.out, pkg)
	if !ok {
		return s.okLineFor(pkg)
	}
	s.tracef("%s: %.3fs (bound %.0fs)", pkg, v, max)
	if v > max {
		return fmt.Errorf("%s took %.3fs, more than %.0fs", pkg, v, max)
	}
	return nil
}

func (s *m5cnState) okAtMostSeconds(pkg string, max int) error { return s.okAtMost(pkg, float64(max)) }

func (s *m5cnState) okAtMostTwoThirds(pkg string) error {
	n, err := m5cnSelfTimeout(s.tree)
	if err != nil {
		return err
	}
	return s.okAtMost(pkg, float64(n*60)*2/3)
}

func (s *m5cnState) selfTimeoutAtLeast(_ string, min int) error {
	n, err := m5cnSelfTimeout(s.tree)
	s.tracef("selfTimeout = %d minutes", n)
	if err == nil && n < min {
		err = fmt.Errorf("selfTimeout is %d minutes, less than %d", n, min)
	}
	return err
}

func (s *m5cnState) printsNothing(line string) error {
	r, err := s.runIn(s.tree, line, false)
	if err != nil {
		return err
	}
	s.last = r
	return s.itPrintsNothing()
}

func (s *m5cnState) itPrintsNothing() error {
	if s.last.code != 0 || strings.TrimSpace(s.last.out) != "" {
		return fmt.Errorf("%s exited %d and printed:\n%s", s.last.cmd, s.last.code, s.last.out)
	}
	return nil
}

func (s *m5cnState) gitLines(line string) ([]string, error) {
	r, err := s.runIn(s.tree, line, false)
	if err == nil && r.code != 0 {
		err = fmt.Errorf("%s exited %d: %s", r.cmd, r.code, r.out)
	}
	return m5cnLines(r.out), err
}

func (s *m5cnState) listsOnlyStageFiles(line string) error {
	files, err := s.gitLines(line)
	if err != nil {
		return err
	}
	count, bad := map[string]int{}, []string{}
	for _, f := range files {
		why := ""
		for _, a := range m5cnAllow {
			if regexp.MustCompile(a.re).MatchString(f) {
				why = a.why
				break
			}
		}
		if why == "" {
			bad = append(bad, f)
		}
		count[why]++
		if strings.HasPrefix(why, "interpretive") {
			s.tracef("%s: %s", why, f)
		}
	}
	for _, a := range m5cnAllow {
		s.tracef("%3d files: %s", count[a.why], a.why)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d of %d files lie outside the stage's list:\n%s", len(bad), len(files), strings.Join(bad, "\n"))
	}
	return nil
}

func (s *m5cnState) notesAddOneEach(a, b, c string) error {
	const notes = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	diff, err := m5cnGit(s.tree, "diff", "origin/main...HEAD", "--", notes)
	if err != nil {
		return err
	}
	for _, want := range []string{a, b, c} {
		n := 0
		for _, l := range m5cnLines(diff) {
			if strings.HasPrefix(l, "+"+want+" ") {
				n++
			}
		}
		s.tracef("%q: %d added lines", want, n)
		if n != 1 {
			return fmt.Errorf("the stage's diff adds %d %s lines starting %q, want exactly 1", n, notes, want)
		}
	}
	return nil
}

func (s *m5cnState) existsWithNoLine(path, bad string) error {
	b, err := os.ReadFile(filepath.Join(s.tree, filepath.FromSlash(path)))
	if err != nil {
		return err
	}
	for _, l := range m5cnLines(string(b)) {
		if strings.HasPrefix(strings.TrimSpace(l), bad) {
			return fmt.Errorf("%s holds %q", path, l)
		}
	}
	return nil
}

func (s *m5cnState) sitsDirectlyAbove(marker, fn, dir string) error {
	var hits []string
	err := filepath.WalkDir(filepath.Join(s.tree, filepath.FromSlash(dir)), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		b, err := os.ReadFile(p)
		lines := m5cnLines(string(b))
		for i, l := range lines {
			if strings.HasPrefix(l, fn+"(") {
				above := ""
				if i > 0 {
					above = strings.TrimSpace(lines[i-1])
				}
				hits = append(hits, fmt.Sprintf("%s:%d above=%q", filepath.Base(p), i+1, above))
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	if len(hits) != 1 || !strings.HasSuffix(hits[0], fmt.Sprintf("above=%q", marker)) {
		return fmt.Errorf("want %q directly above the one %q under %s, found %v", marker, fn, dir, hits)
	}
	s.tracef("%s", hits[0])
	return nil
}

func m5cnTestNames(out string) map[string]bool {
	set := map[string]bool{}
	for _, l := range m5cnLines(out) {
		if regexp.MustCompile(`^(Test|Example|Fuzz|Benchmark)\w*$`).MatchString(l) {
			set[l] = true
		}
	}
	return set
}

func (s *m5cnState) everyBaseTestOnHead() error {
	for i, r := range s.both {
		if r.code != 0 {
			return fmt.Errorf("%s exited %d on the %s:\n%s", r.cmd, r.code, [2]string{"head", "merge base"}[i], m5cnTail(r.out))
		}
	}
	head, base := m5cnTestNames(s.both[0].out), m5cnTestNames(s.both[1].out)
	var lost []string
	for n := range base {
		if !head[n] {
			lost = append(lost, n)
		}
	}
	s.tracef("merge base lists %d tests, head %d", len(base), len(head))
	if len(lost) > 0 {
		sort.Strings(lost)
		return fmt.Errorf("tests on the merge base missing on the head: %v", lost)
	}
	return nil
}

func (s *m5cnState) hunksInsideFunc(line, fn string) error {
	path := line[strings.LastIndex(line, " ")+1:]
	b, err := os.ReadFile(filepath.Join(s.tree, filepath.FromSlash(path)))
	if err != nil {
		return err
	}
	src := m5cnLines(string(b))
	lo, hi := -1, -1
	for i, l := range src {
		if lo < 0 && strings.HasPrefix(l, "func "+strings.TrimPrefix(fn, "func ")) {
			lo = i
			for lo > 0 && strings.HasPrefix(strings.TrimSpace(src[lo-1]), "//") {
				lo--
			}
			for hi = i; hi < len(src) && src[hi] != "}"; hi++ {
			}
		}
	}
	if lo < 0 {
		return fmt.Errorf("%s holds no %q", path, fn)
	}
	lo, hi = lo+1, hi+1 // 1-based: doc comment start, closing brace
	diff, err := s.gitLines(line)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)
	n := 0
	for _, l := range diff {
		m := re.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n++
		start, _ := strconv.Atoi(m[1])
		cnt := 1
		if m[2] != "" {
			cnt, _ = strconv.Atoi(m[2])
		}
		first, last := start, start+cnt-1
		if cnt == 0 {
			first, last = start+1, start
		}
		s.tracef("hunk +%d,%d against %s at lines %d..%d", start, cnt, fn, lo, hi)
		if first < lo || last > hi {
			return fmt.Errorf("hunk %q lies outside %s and its doc comment (lines %d..%d)", l, fn, lo, hi)
		}
	}
	if n == 0 {
		return fmt.Errorf("%s shows no hunk", line)
	}
	return nil
}

// Lane records.

func m5cnRecord(name string) (string, error) {
	root, err := m5cnRootDir()
	if err != nil {
		return "", err
	}
	if _, err := m5cnTree(m5cnPRHead); err != nil {
		return "", err
	}
	r, err := m5cnExec(root, m5cnEnv(nil), 0, "git", "show", m5cnPRHead+":"+m5cnRuns+"/"+name)
	if err == nil && r.code != 0 {
		err = fmt.Errorf("%s is not committed at %s: %s", name, m5cnPRHead[:8], r.out)
	}
	return r.out, err
}

func m5cnOutput(rec string) []string {
	var out []string
	in := false
	for _, l := range m5cnLines(rec) {
		switch {
		case l == "--- output ---":
			in = true
		case l == "--- end of output ---":
			return out
		case in:
			out = append(out, l)
		}
	}
	return out
}

func m5cnGate(lines []string, gate string) []string {
	start := regexp.MustCompile(`^harness-gate: gate \d+/\d+ ` + regexp.QuoteMeta(gate) + `\b`)
	end := regexp.MustCompile(`^harness-gate: (PASS|FAIL) ` + regexp.QuoteMeta(gate) + ` \(`)
	var out []string
	in := false
	for _, l := range lines {
		if start.MatchString(l) {
			in = true
		}
		if in {
			out = append(out, l)
			if end.MatchString(l) {
				return out
			}
		}
	}
	return out
}

func (s *m5cnState) committedRecord(name string) error {
	rec, err := m5cnRecord(name)
	if err != nil {
		return err
	}
	if !strings.Contains(rec, "commit: "+m5cnEvidence) {
		return fmt.Errorf("%s is not a record of %s", name, m5cnEvidence)
	}
	s.rec, s.recName = rec, name
	return nil
}

func (s *m5cnState) committedRecords(a, b string) error {
	s.recs = map[string]string{}
	for _, n := range []string{a, b} {
		if err := s.committedRecord(n); err != nil {
			return err
		}
		s.recs[n] = s.rec
	}
	return nil
}

func (s *m5cnState) outputRead() error {
	if s.section = m5cnOutput(s.rec); len(s.section) == 0 {
		return fmt.Errorf("%s has no --- output --- section", s.recName)
	}
	s.tracef("%s: %d output lines", s.recName, len(s.section))
	return nil
}

func (s *m5cnState) gateRead(gate string) error {
	if s.section = m5cnGate(m5cnOutput(s.rec), gate); len(s.section) == 0 {
		return fmt.Errorf("%s has no %s gate", s.recName, gate)
	}
	s.tracef("%s: %s gate, %d lines, ends %q", s.recName, gate, len(s.section), s.section[len(s.section)-1])
	return nil
}

func (s *m5cnState) holdsLineStarting(p string) error {
	for _, l := range s.section {
		if strings.HasPrefix(l, p) {
			s.tracef("%s", l)
			return nil
		}
	}
	return fmt.Errorf("%s holds no line starting %q", s.recName, p)
}

func (s *m5cnState) holdsNoLineContaining(bad string) error {
	for _, l := range s.section {
		if strings.Contains(l, bad) {
			return fmt.Errorf("%s holds %q", s.recName, l)
		}
	}
	return nil
}

func (s *m5cnState) lastLinePassedOrP46() error {
	n := len(s.section)
	if n == 0 {
		return errors.New("empty output section")
	}
	if regexp.MustCompile(`^harness-gate: PASSED all \d+ gates$`).MatchString(s.section[n-1]) {
		return nil
	}
	p46 := []string{"harness-gate: --keep-going: ran 14 of 14 gates, failed 3: test coverage budget", "harness-gate: FAILED at gate test"}
	if s.recName == m5cnP46Win && n >= 2 && s.section[n-2] == p46[0] && s.section[n-1] == p46[1] {
		s.tracef("accepted under P-46 for this record only: %q", s.section[n-2])
		return nil
	}
	return fmt.Errorf("%s ends %q", s.recName, s.section[n-1])
}

func (s *m5cnState) exactlyOneOK(pkg string) error {
	re := regexp.MustCompile(`^ok *\t` + regexp.QuoteMeta(pkg) + `\t[0-9.]+s$`)
	var hit []string
	for _, l := range s.section {
		if re.MatchString(l) {
			hit = append(hit, l)
		}
	}
	if len(hit) != 1 {
		return fmt.Errorf("%s holds %d `ok<TAB>%s<TAB><d>s` lines, want 1: %q", s.recName, len(hit), pkg, hit)
	}
	s.tracef("%q", hit[0])
	return nil
}

func (s *m5cnState) noFailNames(a, b string) error {
	for _, l := range s.section {
		for _, p := range []string{a, b} {
			if l == "FAIL\t"+p || strings.HasPrefix(l, "FAIL\t"+p+"\t") || strings.HasPrefix(l, "FAIL\t"+p+" ") {
				return fmt.Errorf("%s holds %q", s.recName, l)
			}
		}
	}
	return nil
}

const m5cnPkg = "github.com/smartpcr/agent-plugin/src/harness/internal/"

func (s *m5cnState) archtestCliRead(_ string, gate string) error {
	s.durs = map[string]map[string]string{}
	for name, rec := range s.recs {
		s.durs[name] = map[string]string{}
		for _, l := range m5cnGate(m5cnOutput(rec), gate) {
			for _, p := range []string{"archtest", "cli"} {
				if m := regexp.MustCompile(`^ok *\t` + regexp.QuoteMeta(m5cnPkg+p) + `\t([0-9.]+s)$`).FindStringSubmatch(l); m != nil {
					s.durs[name][p] = m[1]
				}
			}
		}
		s.tracef("%s: archtest %s, cli %s", name, s.durs[name]["archtest"], s.durs[name]["cli"])
	}
	return nil
}

func (s *m5cnState) bothRecordsHoldBoth() error {
	for name, d := range s.durs {
		if d["archtest"] == "" || d["cli"] == "" {
			return fmt.Errorf("%s lacks an archtest or cli ok line: %v", name, d)
		}
	}
	return nil
}

func (s *m5cnState) prListsDurations() error {
	pr, err := m5cnPRBody()
	if err != nil {
		return err
	}
	for name, d := range s.durs {
		for p, dur := range d {
			found := false
			for _, l := range m5cnLines(pr.body) {
				if strings.Contains(l, name) && strings.Contains(l, dur) {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("no line of PR #%s's description names %s with %s's duration %s", m5cnPR, name, p, dur)
			}
		}
	}
	return nil
}

func (s *m5cnState) failedGatesExactly(want string) error {
	var got []string
	for _, l := range s.section {
		if m := regexp.MustCompile(`^harness-gate: FAIL (\S+) \(`).FindStringSubmatch(l); m != nil {
			got = append(got, m[1])
		}
	}
	if strings.Join(got, " ") != want {
		return fmt.Errorf("%s failed gates %q, want %q", s.recName, got, want)
	}
	return nil
}

func (s *m5cnState) gateFailsOnly(gate, test string) error {
	set := map[string]bool{}
	for _, l := range m5cnGate(m5cnOutput(s.rec), gate) {
		if m := regexp.MustCompile(`--- FAIL: ([^\s/]+)`).FindStringSubmatch(l); m != nil {
			set[m[1]] = true
		}
	}
	if len(set) != 1 || !set[test] {
		return fmt.Errorf("%s's %s gate fails %v, want only %s", s.recName, gate, set, test)
	}
	return nil
}

func (s *m5cnState) twoGatesFailOnly(a, b, test string) error {
	if err := s.gateFailsOnly(a, test); err != nil {
		return err
	}
	return s.gateFailsOnly(b, test)
}

func (s *m5cnState) recordEnds(name, want string) error {
	rec, err := m5cnRecord(name)
	if err != nil {
		return err
	}
	out := m5cnOutput(rec)
	if len(out) == 0 || out[len(out)-1] != want {
		return fmt.Errorf("%s does not end %q", name, want)
	}
	return nil
}

func (s *m5cnState) absentFromTree(path string) error {
	if _, err := os.Stat(filepath.Join(s.tree, filepath.FromSlash(path))); err == nil {
		return fmt.Errorf("%s exists in the tree", path)
	}
	out, err := m5cnGit(s.tree, "ls-files", "--", path)
	if err == nil && out != "" {
		err = fmt.Errorf("%s is tracked", path)
	}
	return err
}

func (s *m5cnState) holdsTheLine(line, want string) error {
	lines, err := s.gitLines(line)
	if err != nil {
		return err
	}
	for _, l := range lines {
		if l == want {
			return nil
		}
	}
	return fmt.Errorf("%s holds no line %q", line, want)
}

// P-51: the review fix 1807d9cc made after the final evidence commit.

var (
	m5cnReviewFix      = []string{"tools/harness-gate/README.md", "tools/harness-gate/lanediag.go", "tools/harness-gate/lanediag_test.go"}
	m5cnReviewFixRuns  = []string{"GOWORK=off go -C tools/harness-gate test -count=1 -run '^TestLanediag' .", "GOWORK=off go -C tools/harness-gate run . lanediag --check --out ../../docs/stories/harness-DSH-M1/evidence/runs"}
	m5cnReviewFixBlock = "Review fix (P-51)"
)

// reviewFixCheck is P-51 part 2's check: P-49 part 2's exclusions, from the
// final evidence commit to the PR head, both named by SHA.
func (s *m5cnState) reviewFixCheck() (m5cnOut, error) {
	args := append([]string{"diff", "--name-only", m5cnEvidence, m5cnPRHead, "--"}, m5cnP49...)
	out, err := m5cnGit(s.tree, args...)
	return m5cnOut{cmd: "git " + strings.Join(args, " "), out: out}, err
}

func (s *m5cnState) reviewFixCheckRuns() (err error) {
	s.last, err = s.reviewFixCheck()
	s.tracef("%s", s.last.cmd)
	return err
}

func (s *m5cnState) itPrintsExactly(a, b, c string) error {
	got, want := m5cnLines(s.last.out), []string{a, b, c}
	sort.Strings(got)
	sort.Strings(want)
	if s.last.code != 0 || strings.Join(got, "\n") != strings.Join(want, "\n") {
		return fmt.Errorf("%s exited %d and printed %q, want exactly %q", s.last.cmd, s.last.code, got, want)
	}
	s.tracef("prints %v", got)
	return nil
}

func (s *m5cnState) itPrintsNothingOrOnly(only string) error {
	got := m5cnLines(s.last.out)
	if s.last.code != 0 || len(got) > 1 || (len(got) == 1 && got[0] != only) {
		return fmt.Errorf("%s exited %d and printed:\n%s", s.last.cmd, s.last.code, s.last.out)
	}
	s.tracef("prints %q", got)
	return nil
}

func m5cnPlusLines(diff string) map[string]bool {
	set := map[string]bool{}
	for _, l := range m5cnLines(diff) {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ ") {
			set[l] = true
		}
	}
	return set
}

func (s *m5cnState) noPlusLinesOf(line, other string) error {
	a, err := s.runIn(s.tree, line, false)
	if err == nil && a.code != 0 {
		err = fmt.Errorf("%s exited %d: %s", a.cmd, a.code, a.out)
	}
	if err != nil {
		return err
	}
	b, err := s.runIn(s.tree, other, false)
	if err == nil && b.code != 0 {
		err = fmt.Errorf("%s exited %d: %s", b.cmd, b.code, b.out)
	}
	if err != nil {
		return err
	}
	mine, theirs := m5cnPlusLines(a.out), m5cnPlusLines(b.out)
	var shared []string
	for l := range theirs {
		if mine[l] {
			shared = append(shared, l)
		}
	}
	s.tracef("%d added lines on HEAD, %d in the operator's commit, %d shared", len(mine), len(theirs), len(shared))
	if len(shared) > 0 {
		sort.Strings(shared)
		return fmt.Errorf("%s holds %d of the operator's added lines:\n%s", line, len(shared), strings.Join(shared, "\n"))
	}
	return nil
}

func (s *m5cnState) listsOnlyTestFilesAndUnder(line, kind, extra, kind2, dir string) error {
	files, err := s.gitLines(line)
	if err != nil {
		return err
	}
	dirs := map[string]bool{}
	if _, after, ok := strings.Cut(line, " -- "); ok {
		for _, d := range strings.Fields(after) {
			dirs[d] = true
		}
	}
	n := 0
	for _, f := range files {
		parent := f[:max(strings.LastIndex(f, "/"), 0)]
		under := strings.HasPrefix(f, dir) && f[strings.LastIndex(f, "/")+1:] == kind2
		if under {
			n++
		}
		if f != extra && !(dirs[parent] && strings.HasSuffix(f, kind)) && !under {
			return fmt.Errorf("%s is neither a %s file directly in %v, nor %s, nor a %s file under %s", f, kind, dirs, extra, kind2, dir)
		}
	}
	s.tracef("%d files, %d %s files under %s: %v", len(files), n, kind2, dir, files)
	return nil
}

func (s *m5cnState) onlyChangedLines(line, minus, plus string) error {
	lines, err := s.gitLines(line)
	if err != nil {
		return err
	}
	n := 0
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "diff "), strings.HasPrefix(l, "index "), strings.HasPrefix(l, "--- "),
			strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "@@"):
		case strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-"):
			if l != minus && l != plus {
				return fmt.Errorf("%s adds or removes %q", line, l)
			}
			n++
		}
	}
	s.tracef("%d changed lines, each %q or %q", n, minus, plus)
	return nil
}

// headCondition is P-51 part 1's head condition: the Review fix (P-51) block is
// in PR #680's description, both its runs exit 0, and the review-fix check
// prints exactly the three paths.
func (s *m5cnState) headCondition(rev string) error {
	if !strings.HasPrefix(m5cnPRHead, rev) {
		return fmt.Errorf("%s is not the PR head %s", rev, m5cnPRHead)
	}
	pr, err := m5cnPRBody()
	if err != nil {
		return err
	}
	if pr.head != m5cnPRHead {
		return fmt.Errorf("PR #%s's head is %s, not %s", m5cnPR, pr.head, m5cnPRHead)
	}
	if err := s.blockRead(m5cnReviewFixBlock); err != nil {
		return err
	}
	if !strings.Contains(s.block, m5cnPRHead) {
		return fmt.Errorf("the %q block does not name %s", m5cnReviewFixBlock, m5cnPRHead)
	}
	lines := m5cnLines(s.block)
	for _, want := range m5cnReviewFixRuns {
		exit := ""
		for i, l := range lines {
			if strings.TrimSpace(l) != "command: "+want {
				continue
			}
			for _, k := range lines[i+1:] {
				k = strings.TrimSpace(k)
				if strings.HasPrefix(k, "command: ") {
					break
				}
				if v, ok := strings.CutPrefix(k, "exit: "); ok {
					exit = v
					break
				}
			}
		}
		s.tracef("block: %s -> exit %q", want, exit)
		if exit != "0" {
			return fmt.Errorf("the %q block shows %q exit %q, want 0", m5cnReviewFixBlock, want, exit)
		}
	}
	for _, p := range m5cnReviewFix {
		if !strings.Contains(s.block, p) {
			return fmt.Errorf("the %q block does not show the review-fix check's path %s", m5cnReviewFixBlock, p)
		}
	}
	if err := s.reviewFixCheckRuns(); err != nil {
		return err
	}
	return s.itPrintsExactly(m5cnReviewFix[0], m5cnReviewFix[1], m5cnReviewFix[2])
}

func (s *m5cnState) headConditionChecked(rev string) error {
	s.cond = s.headCondition(rev)
	s.tracef("head condition for %s: %v", rev, s.cond)
	return nil
}

func (s *m5cnState) headConditionHolds() error { return s.cond }

// Lane-file grouping (P-44 (7)).

var (
	m5cnRecRe   = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-rehearse)?\.txt$`)
	m5cnLrRe    = regexp.MustCompile(`^lanerun-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-inner)?\.txt$`)
	m5cnClassRe = regexp.MustCompile(`^class-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)-a(\d+)\.txt$`)
	m5cnDiagRe  = regexp.MustCompile(`^diag-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)-`)
)

type m5cnFile struct{ name, kind, group, stamp, body string }

func (s *m5cnState) laneFiles() ([]m5cnFile, error) {
	dir := filepath.Join(s.tree, filepath.FromSlash(m5cnRuns))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var fs []m5cnFile
	for _, e := range ents {
		for kind, re := range map[string]*regexp.Regexp{"record": m5cnRecRe, "lanerun": m5cnLrRe, "class": m5cnClassRe, "diag": m5cnDiagRe} {
			if m := re.FindStringSubmatch(e.Name()); m != nil {
				b, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					return nil, err
				}
				fs = append(fs, m5cnFile{e.Name(), kind, m[1] + "-" + m[2], m[3], strings.ReplaceAll(string(b), "\r\n", "\n")})
			}
		}
	}
	return fs, nil
}

func m5cnLanerunExit(body string) int {
	m := regexp.MustCompile(`(?m)^lanerun: exit (\d+)$`).FindAllStringSubmatch(body, -1)
	if m == nil {
		return -1
	}
	n, _ := strconv.Atoi(m[len(m)-1][1])
	return n
}

func (s *m5cnState) grouped() error {
	fs, err := s.laneFiles()
	groups := map[string]bool{}
	for _, f := range fs {
		groups[f.group] = true
	}
	s.tracef("%d lane files in %d lane-and-commit groups", len(fs), len(groups))
	return err
}

func (s *m5cnState) atMostThreeAttempts() error {
	fs, err := s.laneFiles()
	if err != nil {
		return err
	}
	current := map[string]m5cnFile{} // record stem -> highest attempt's class file
	attempts := map[string][]string{}
	for _, f := range fs {
		switch f.kind {
		case "class":
			stem := f.name[len("class-"):strings.LastIndex(f.name, "-a")]
			attempt := func(n string) int { a, _ := strconv.Atoi(m5cnClassRe.FindStringSubmatch(n)[4]); return a }
			if c, ok := current[stem]; !ok || attempt(f.name) > attempt(c.name) {
				current[stem] = f
			}
			if strings.Contains(f.body, "\nrun undiagnosed\n") {
				attempts[f.group] = append(attempts[f.group], f.stamp)
			}
		case "lanerun":
			if e := m5cnLanerunExit(f.body); (e == 121 || e == 122) && !strings.HasSuffix(f.name, "-inner.txt") {
				attempts[f.group] = append(attempts[f.group], f.stamp)
			}
		}
	}
	for _, c := range current {
		if strings.Contains(c.body, "\nrun load-interrupted\n") {
			attempts[c.group] = append(attempts[c.group], c.stamp)
		}
	}
	for g, a := range attempts {
		sort.Strings(a)
		s.tracef("%s: %d attempts %v", g, len(a), a)
		if len(a) > 3 {
			return fmt.Errorf("%s has %d attempts", g, len(a))
		}
		if len(a) == 3 {
			for _, f := range fs {
				if f.group == g && f.stamp > a[2] {
					return fmt.Errorf("%s has %s after its third attempt (%s)", g, f.name, a[2])
				}
			}
		}
	}
	return nil
}

func (s *m5cnState) nothingAfterSetUpExit() error {
	fs, err := s.laneFiles()
	if err != nil {
		return err
	}
	for _, f := range fs {
		if e := m5cnLanerunExit(f.body); f.kind == "lanerun" && (e == 120 || e == 123) {
			s.tracef("%s: lanerun exit %d", f.name, e)
			for _, g := range fs {
				if g.group == f.group && (g.kind == "record" || g.kind == "lanerun") && g.stamp > f.stamp {
					return fmt.Errorf("%s follows %s (lanerun exit %d)", g.name, f.name, e)
				}
			}
		}
	}
	return nil
}

func (s *m5cnState) loadInterruptedHoldsNoOwn() error {
	fs, err := s.laneFiles()
	if err != nil {
		return err
	}
	for _, f := range fs {
		if f.kind == "class" && strings.Contains(f.body, "\nrun load-interrupted\n") {
			if m := regexp.MustCompile(`(?m)^class \S+ (own|undiagnosed)\b.*$`).FindString(f.body); m != "" {
				return fmt.Errorf("%s says run load-interrupted over %q", f.name, m)
			}
		}
	}
	return nil
}

func (s *m5cnState) committedWithDiagAndClass(name string) error {
	stem := strings.TrimSuffix(name, ".txt")
	files, err := m5cnGit(s.tree, "ls-files", "--", m5cnRuns+"/"+name, m5cnRuns+"/class-"+stem+"-*", m5cnRuns+"/diag-"+stem+"-*")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, f := range m5cnLines(files) {
		have[f[strings.LastIndex(f, "/")+1:]] = true
	}
	if !have[name] {
		return fmt.Errorf("%s is not committed", name)
	}
	classes := 0
	for f := range have {
		if !strings.HasPrefix(f, "class-") {
			continue
		}
		classes++
		b, _ := os.ReadFile(filepath.Join(s.tree, filepath.FromSlash(m5cnRuns), f))
		for _, m := range regexp.MustCompile(`(?m)^class \S+ \S+ (\S+)`).FindAllStringSubmatch(string(b), -1) {
			if !have[m[1]] {
				return fmt.Errorf("%s names %s, which is not committed", f, m[1])
			}
		}
	}
	s.tracef("%d committed files for %s, %d class files", len(have), name, classes)
	if classes == 0 || len(have) < 3 {
		return fmt.Errorf("%s lacks its class or diagnosis files: %v", name, have)
	}
	return nil
}

func (s *m5cnState) ownClassesDescend() error {
	fs, err := s.laneFiles()
	if err != nil {
		return err
	}
	n := 0
	for _, f := range fs {
		if f.kind != "class" || !regexp.MustCompile(`(?m)^class \S+ own\b`).MatchString(f.body) {
			continue
		}
		n++
		c, err := m5cnGit(s.tree, "rev-parse", f.group[4:]+"^{commit}")
		if err != nil {
			return err
		}
		if c == m5cnEvidence {
			return fmt.Errorf("%s classes own on the final evidence commit itself", f.name)
		}
		if _, err := m5cnGit(s.tree, "merge-base", "--is-ancestor", c, m5cnEvidence); err != nil {
			return fmt.Errorf("the final evidence commit does not descend from %s (%s): %v", c, f.name, err)
		}
	}
	s.tracef("%d class files with an own class", n)
	return nil
}

func (s *m5cnState) loadClassesProved(maxElapsed int) error {
	fs, err := s.laneFiles()
	if err != nil {
		return err
	}
	byName := map[string]m5cnFile{}
	for _, f := range fs {
		byName[f.name] = f
	}
	n := 0
	for _, f := range fs {
		if f.kind != "class" {
			continue
		}
		stem := f.name[len("class-"):strings.LastIndex(f.name, "-a")]
		seeds := map[string]string{}
		seed := ""
		for _, l := range m5cnGate(m5cnOutput(byName[stem+".txt"].body), "test") {
			if v, ok := strings.CutPrefix(l, "-test.shuffle "); ok {
				seed = v
			}
			if m := regexp.MustCompile(`^FAIL\t(\S+)`).FindStringSubmatch(l); m != nil {
				seeds[m[1]], seed = seed, ""
			}
		}
		for _, m := range regexp.MustCompile(`(?m)^class (\S+) load (\S+)$`).FindAllStringSubmatch(f.body, -1) {
			n++
			d := byName[m[2]].body
			e := regexp.MustCompile(`(?m)^elapsed: ([0-9.]+)$`).FindStringSubmatch(d)
			el := 1e9
			if e != nil {
				el, _ = strconv.ParseFloat(e[1], 64)
			}
			why := ""
			switch {
			case d == "":
				why = "missing"
			case !regexp.MustCompile(`(?m)^exit: 0$`).MatchString(d):
				why = "no exit: 0"
			case !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(m[1]) + `\s`).MatchString(d):
				why = "no ok line"
			case el > float64(maxElapsed):
				why = fmt.Sprintf("elapsed %.1f", el)
			case seeds[m[1]] == "" || !strings.Contains(d, "-shuffle="+seeds[m[1]]+" ") || !strings.Contains(d, "\nseed: "+seeds[m[1]]+"\n"):
				why = fmt.Sprintf("seed is not the record's %q", seeds[m[1]])
			case !strings.Contains(d, "\nlanerun: acquired after "):
				why = "no lanerun: acquired after"
			}
			s.tracef("load %s: %s elapsed %.1f seed %s %s", m[1], m[2], el, seeds[m[1]], why)
			if why != "" {
				return fmt.Errorf("%s: load class of %s: diagnosis %s: %s", f.name, m[1], m[2], why)
			}
		}
	}
	s.tracef("%d load classes checked", n)
	return nil
}

// lanerun driven through the binary built from the branch head.

func (s *m5cnState) binaryBuilt() error {
	m5cnMu.Lock()
	bin, ok := m5cnBins[s.tree]
	m5cnMu.Unlock()
	if ok {
		return nil
	}
	dir, err := os.MkdirTemp("", "m5cnbin")
	if err != nil {
		return err
	}
	m5cnOuterT.Cleanup(func() { os.RemoveAll(dir) })
	bin = filepath.Join(dir, "harness-gate"+map[bool]string{true: ".exe"}[runtime.GOOS == "windows"])
	r, err := m5cnExec(s.tree, m5cnEnv(nil), 0, "go", "-C", "tools/harness-gate", "build", "-o", bin, ".")
	if err == nil && r.code != 0 {
		err = fmt.Errorf("build harness-gate: exit %d: %s", r.code, r.out)
	}
	if err == nil {
		m5cnMu.Lock()
		m5cnBins[s.tree] = bin
		m5cnMu.Unlock()
	}
	return err
}

func (s *m5cnState) lanerun(flags string) error {
	m5cnMu.Lock()
	bin := m5cnBins[s.tree]
	m5cnMu.Unlock()
	os.RemoveAll(s.lr.marker)
	n := 1
	for ; ; n++ {
		if _, err := os.Stat(filepath.Join(s.lr.dir, fmt.Sprintf("lanerun-%d.log", n))); err != nil {
			break
		}
	}
	s.lr.log = filepath.Join(s.lr.dir, fmt.Sprintf("lanerun-%d.log", n))
	args := append([]string{"lanerun", "--lock", s.lr.lock}, strings.Fields(flags)...)
	args = append(args, "--log", s.lr.log, "--", "git", "init", "-q", s.lr.marker)
	var err error
	if s.lrOut, err = m5cnExec(s.lr.dir, m5cnEnv(nil), 0, bin, args...); err != nil {
		return err
	}
	s.tracef("lanerun %s -> exit %d after %.1fs", strings.Join(args[1:], " "), s.lrOut.code, s.lrOut.took.Seconds())
	return nil
}

func (s *m5cnState) lanerunFreshDir(flags string) error {
	dir, err := os.MkdirTemp("", "m5cnlr")
	if err != nil {
		return err
	}
	m5cnOuterT.Cleanup(func() { os.RemoveAll(dir) })
	s.lr.dir, s.lr.marker = dir, filepath.Join(dir, "marker")
	s.lr.lock = filepath.Join(dir, "fresh", "sub", "lanes.lock")
	return s.lanerun(flags)
}

func (s *m5cnState) lanerunSameLock(flags string) error { return s.lanerun(flags) }

func (s *m5cnState) lanerunParentIsFile(flags string) error {
	if err := s.lanerunFreshDirOnly(); err != nil {
		return err
	}
	file := filepath.Join(s.lr.dir, "regular")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		return err
	}
	s.lr.lock = filepath.Join(file, "lanes.lock")
	return s.lanerun(flags)
}

func (s *m5cnState) lanerunFreshDirOnly() error {
	dir, err := os.MkdirTemp("", "m5cnlr")
	if err == nil {
		m5cnOuterT.Cleanup(func() { os.RemoveAll(dir) })
		s.lr.dir, s.lr.marker = dir, filepath.Join(dir, "marker")
	}
	return err
}

func (s *m5cnState) lanerunExits(code int) error {
	if s.lrOut.code != code {
		log, _ := os.ReadFile(s.lr.log)
		return fmt.Errorf("lanerun exited %d, want %d; output %s; log:\n%s", s.lrOut.code, code, s.lrOut.out, log)
	}
	return nil
}

func (s *m5cnState) lanerunExitsWithin(code, secs int) error {
	if err := s.lanerunExits(code); err != nil {
		return err
	}
	if s.lrOut.took > time.Duration(secs)*time.Second {
		return fmt.Errorf("lanerun took %s, more than %ds", s.lrOut.took, secs)
	}
	return nil
}

func (s *m5cnState) partsExist() error {
	for _, p := range []string{filepath.Dir(filepath.Dir(s.lr.lock)), filepath.Dir(s.lr.lock), s.lr.lock, s.lr.marker} {
		if _, err := os.Stat(p); err != nil {
			return err
		}
	}
	return nil
}

func (s *m5cnState) markerAbsent() error {
	if _, err := os.Stat(s.lr.marker); err == nil {
		return errors.New("the child ran: the marker exists")
	}
	return nil
}

func (s *m5cnState) logHolds(want string) error {
	b, err := os.ReadFile(s.lr.log)
	if err == nil && !strings.Contains(string(b), want) {
		err = fmt.Errorf("the lanerun log holds no %q:\n%s", want, b)
	}
	return err
}

func (s *m5cnState) logSealed() error {
	b, err := os.ReadFile(s.lr.log)
	if err != nil {
		return err
	}
	body := strings.TrimRight(string(b), "\r\n")
	i := strings.LastIndex(body, "\n") + 1
	sum := sha256.Sum256(b[:i])
	if got := strings.TrimSpace(body[i:]); got != "sha256: "+hex.EncodeToString(sum[:]) {
		return fmt.Errorf("the log's last line %q is not the SHA-256 %s of its %d preceding bytes", got, hex.EncodeToString(sum[:]), i)
	}
	return nil
}

// PR #680's description.

func m5cnPRBody() (*struct{ body, head string }, error) {
	m5cnMu.Lock()
	defer m5cnMu.Unlock()
	if m5cnBody != nil {
		return m5cnBody, nil
	}
	if r, err := m5cnExec("", m5cnEnv(nil), 0, "gh", "auth", "status"); err != nil || r.code != 0 {
		return nil, fmt.Errorf("fail (preflight: gh): gh is not signed in: %v %s", err, r.out)
	}
	r, err := m5cnExec("", m5cnEnv(nil), 0, "gh", "pr", "view", m5cnPR, "--repo", m5cnRepo, "--json", "body,headRefOid")
	if err != nil || r.code != 0 {
		return nil, fmt.Errorf("gh pr view %s: %v %s", m5cnPR, err, r.out)
	}
	var v struct{ Body, HeadRefOid string }
	if err := json.Unmarshal([]byte(r.out), &v); err != nil {
		return nil, err
	}
	m5cnBody = &struct{ body, head string }{strings.ReplaceAll(v.Body, "\r\n", "\n"), v.HeadRefOid}
	return m5cnBody, nil
}

func (s *m5cnState) prRead() error {
	pr, err := m5cnPRBody()
	if err == nil {
		s.tracef("PR #%s head %s, description %d bytes", m5cnPR, pr.head, len(pr.body))
	}
	return err
}

func (s *m5cnState) blockRead(title string) error {
	pr, err := m5cnPRBody()
	if err != nil {
		return err
	}
	var b []string
	in := false
	for _, l := range m5cnLines(pr.body) {
		if strings.HasPrefix(l, "### ") {
			in = strings.HasPrefix(l, "### "+title)
		}
		if in {
			b = append(b, l)
		}
	}
	if len(b) == 0 {
		return fmt.Errorf("PR #%s's description has no %q block", m5cnPR, title)
	}
	s.block = strings.Join(b, "\n")
	return nil
}

func m5cnUnescape(v string) string { return strings.ReplaceAll(v, `\t`, "\t") }

func (s *m5cnState) blockHolds(want string) error {
	if !strings.Contains(s.block, m5cnUnescape(want)) {
		return fmt.Errorf("the block holds no %q", want)
	}
	return nil
}

func (s *m5cnState) blockHoldsN(n int, want string) error {
	if got := strings.Count(s.block, m5cnUnescape(want)); got != n {
		return fmt.Errorf("the block holds %d %q, want %d", got, want, n)
	}
	return nil
}

func (s *m5cnState) blockShowsRunAlone(test, rev, count string, pass, of int) error {
	alone := regexp.MustCompile(`(?m)^.*` + regexp.QuoteMeta(count) + `.*-run '?\^` + regexp.QuoteMeta(test) + `\$'?.*$`).FindString(s.block)
	passes := regexp.MustCompile(`(?m)--- PASS: `+regexp.QuoteMeta(test)+` \(`).FindAllString(s.block, -1)
	switch {
	case !strings.Contains(s.block, rev):
		return fmt.Errorf("the block does not name %s", rev)
	case alone == "":
		return fmt.Errorf("the block shows no command running %s alone with %s", test, count)
	case count != fmt.Sprintf("-count=%d", of):
		return fmt.Errorf("%s does not run %d times", count, of)
	case len(passes) < pass || strings.Contains(s.block, "--- FAIL: "+test):
		return fmt.Errorf("the block shows %d passes of %s, want %d of %d", len(passes), test, pass, of)
	}
	s.tracef("%s; %d PASS lines", strings.TrimSpace(alone), len(passes))
	return nil
}

func (s *m5cnState) browserLaneRun() error {
	pr, err := m5cnPRBody()
	if err != nil {
		return err
	}
	var seen []string
	for _, m := range regexp.MustCompile(`actions/runs/(\d+)`).FindAllStringSubmatch(s.block, -1) {
		r, err := m5cnExec("", m5cnEnv(nil), 0, "gh", "run", "view", m[1], "--repo", m5cnRepo, "--json", "workflowName,headSha,conclusion")
		if err != nil || r.code != 0 {
			return fmt.Errorf("gh run view %s: %v %s", m[1], err, r.out)
		}
		var v struct{ WorkflowName, HeadSha, Conclusion string }
		if err := json.Unmarshal([]byte(r.out), &v); err != nil {
			return err
		}
		seen = append(seen, fmt.Sprintf("%s: %s head %s conclusion %q", m[1], v.WorkflowName, v.HeadSha, v.Conclusion))
		// A queued or in-progress run has an empty conclusion; the block must
		// state the run's actual conclusion on the line that names the run.
		runLine := regexp.MustCompile(`(?m)^.*actions/runs/` + m[1] + `\b.*$`).FindString(s.block)
		if v.WorkflowName == "harness-browser-lane" && v.HeadSha == pr.head && v.Conclusion != "" && strings.Contains(runLine, v.Conclusion) && strings.Contains(s.block, "failed:") {
			s.tracef("run %s on the PR head %s: %s", m[1], pr.head, v.Conclusion)
			return nil
		}
	}
	return fmt.Errorf("the block names no harness-browser-lane run on the PR head %s; it names:\n%s", pr.head, strings.Join(seen, "\n"))
}

// Step trace: each step prints its keyword and text, then its own result.

func m5cnKeywords() map[string][]string {
	m := map[string][]string{}
	b, _ := os.ReadFile(m5cnFeature)
	cur, doc := "", false
	for _, l := range m5cnLines(string(b)) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, `"""`) || strings.HasPrefix(t, "```") {
			doc = !doc
			continue
		}
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok && !doc {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if !doc && cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m
}

func InitializeScenario_m5_entry_and_gate_scaffolding_main_catalogue_and_persisted_notes_repair(ctx *godog.ScenarioContext) {
	s := &m5cnState{}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*s = m5cnState{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			s.ids[st.Id] = i
			s.want = append(s.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if s.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := s.ids[st.Id]; ok && i < len(m5cnKW[s.name]) {
			kw = m5cnKW[s.name][i]
		}
		fmt.Printf("%s %s\n", kw, st.Text)
		s.printed = append(s.printed, m5cnTraced{id: st.Id, text: st.Text})
		s.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if s.failed {
			return c, nil
		}
		d := time.Since(s.start).Seconds()
		n := len(s.printed) - 1
		switch {
		case n < 0 || s.printed[n].id != st.Id:
			s.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			s.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				s.tracef("%s", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			s.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			s.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	// The driver's own check: a scenario passes only when the trace named every
	// feature step in order and each ended "-> done.".
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		// Runs whether the scenario passed or failed, before the trace check.
		if rerr := m5cnRestore(s.tree, s.base); rerr != nil {
			s.tracef("restore: %v", rerr)
			if err == nil {
				err = rerr
			}
		}
		if err != nil || s.failed {
			return c, err
		}
		check := func() error {
			if len(s.printed) != len(s.want) {
				return fmt.Errorf("trace check: %d of %d steps traced", len(s.printed), len(s.want))
			}
			for i, p := range s.printed {
				if p.text != s.want[i] || !p.done {
					return fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, s.want[i])
				}
			}
			return nil
		}
		if err := check(); err != nil {
			s.tracef("%v", err)
			return c, err
		}
		return c, nil
	})

	ctx.Step(`^this stage's branch head$`, s.branchHead)
	ctx.Step(`^this stage's final evidence commit$`, s.evidenceCommit)
	ctx.Step(`^a fresh clean git worktree of this stage's final evidence commit$`, s.freshCleanEvidence)
	ctx.Step(`^a fresh git worktree of its merge base with origin/main$`, s.mergeBaseTree)
	ctx.Step(`^"([^"]+)" is unset$`, s.unsetVar)
	ctx.Step(`^the shared Windows lane machine$`, s.windowsHost)
	ctx.Step(`^the WSL lane's Linux distribution$`, s.linuxHost)
	ctx.Step("^`([^`]+)` runs$", s.runs)
	ctx.Step("^`([^`]+)` runs on both$", s.runsOnBoth)
	ctx.Step("^`([^`]+)` runs on Linux$", s.runsOnLinux)
	ctx.Step(`^it exits (\d+)$`, s.exits)
	ctx.Step(`^the output holds "(.*)"$`, s.outputHolds)
	ctx.Step(`^the output holds no "(.*)"$`, s.outputHoldsNo)
	ctx.Step(`^the output holds an "ok" line for "([^"]+)"$`, s.okLineFor)
	ctx.Step(`^the "ok" line of "([^"]+)" reports at most (\d+) seconds$`, s.okAtMostSeconds)
	ctx.Step(`^the "ok" line of "([^"]+)" reports at most two thirds of selfTimeout$`, s.okAtMostTwoThirds)
	ctx.Step(`^selfTimeout in "([^"]+)" is at least (\d+) minutes$`, s.selfTimeoutAtLeast)
	ctx.Step("^`([^`]+)` prints nothing$", s.printsNothing)
	ctx.Step(`^it prints nothing$`, s.itPrintsNothing)
	ctx.Step("^`([^`]+)` lists only files this stage may touch$", s.listsOnlyStageFiles)
	ctx.Step(`^the stage's diff adds exactly one persisted\.notes line each for "([^"]+)", "([^"]+)" and "([^"]+)"$`, s.notesAddOneEach)
	ctx.Step(`^"([^"]+)" exists with no "([^"]+)" line$`, s.existsWithNoLine)
	ctx.Step(`^"([^"]+)" sits directly above "([^"]+)" under "([^"]+)"$`, s.sitsDirectlyAbove)
	ctx.Step(`^every test name listed on the merge base is listed on the head$`, s.everyBaseTestOnHead)
	ctx.Step("^`([^`]+)` lists only \"([^\"]+)\" files directly in those directories, \"([^\"]+)\" and \"([^\"]+)\" files under \"([^\"]+)\"$", s.listsOnlyTestFilesAndUnder)
	ctx.Step("^`([^`]+)` holds no added or removed line other than \"([^\"]+)\" and \"([^\"]+)\"$", s.onlyChangedLines)
	ctx.Step("^every hunk of `([^`]+)` falls inside \"([^\"]+)\" or its doc comment$", s.hunksInsideFunc)

	ctx.Step(`^this stage's committed "([^"]+)" record of its final evidence commit$`, s.committedRecord)
	ctx.Step(`^this stage's committed records "([^"]+)" and "([^"]+)"$`, s.committedRecords)
	ctx.Step(`^its output section is read$`, s.outputRead)
	ctx.Step(`^its "([^"]+)" gate output is read$`, s.gateRead)
	ctx.Step(`^it holds a line starting "(.+)"$`, s.holdsLineStarting)
	ctx.Step(`^it holds no line containing "(.+)"$`, s.holdsNoLineContaining)
	ctx.Step(`^its last line is "harness-gate: PASSED all <n> gates", or the ending P-46 accepts for this record$`, s.lastLinePassedOrP46)
	ctx.Step(`^it holds exactly one "ok" line for "([^"]+)"$`, s.exactlyOneOK)
	ctx.Step(`^no "FAIL" package result names "([^"]+)" or "([^"]+)"$`, s.noFailNames)
	ctx.Step(`^the archtest and cli "(ok)" lines of each record's "([^"]+)" gate are read$`, s.archtestCliRead)
	ctx.Step(`^both records hold both lines$`, s.bothRecordsHoldBoth)
	ctx.Step(`^the PR description lists the four durations, each naming its record's file$`, s.prListsDurations)
	ctx.Step(`^its failed gates are exactly "([^"]+)"$`, s.failedGatesExactly)
	ctx.Step(`^its "([^"]+)" and "([^"]+)" gate failures name only "([^"]+)"$`, s.twoGatesFailOnly)
	ctx.Step(`^its "([^"]+)" gate failure names only "([^"]+)"$`, s.gateFailsOnly)
	ctx.Step(`^the committed "([^"]+)" record ends "([^"]+)"$`, s.recordEnds)
	ctx.Step(`^P-51 part 1's head condition holds for the PR head "([^"]+)"$`, s.headCondition)
	ctx.Step(`^P-51 part 1's head condition is checked for the PR head "([^"]+)"$`, s.headConditionChecked)
	ctx.Step(`^the head condition holds$`, s.headConditionHolds)
	ctx.Step(`^P-51 part 2's review-fix check runs$`, s.reviewFixCheckRuns)
	ctx.Step(`^it prints exactly "([^"]+)", "([^"]+)" and "([^"]+)"$`, s.itPrintsExactly)
	ctx.Step(`^it prints nothing or only "([^"]+)"$`, s.itPrintsNothingOrOnly)
	ctx.Step("^in that case `([^`]+)` holds none of the \"\\+\" lines of `([^`]+)`$", s.noPlusLinesOf)
	ctx.Step(`^"([^"]+)" is absent from the tree$`, s.absentFromTree)
	ctx.Step("^`([^`]+)` holds the line \"(.+)\"$", s.holdsTheLine)

	ctx.Step(`^every committed "load" class has a same-commit diagnosis with "exit: 0", its package's "ok" line, an elapsed of at most (\d+) seconds, its record's seed and a "lanerun: acquired after" line$`, s.loadClassesProved)
	ctx.Step(`^the committed gate records, lanerun logs and class files are grouped by lane and commit$`, s.grouped)
	ctx.Step(`^no group has more than three attempts$`, s.atMostThreeAttempts)
	ctx.Step(`^no group has a file after a lanerun exit 120 or 123$`, s.nothingAfterSetUpExit)
	ctx.Step(`^no committed "run load-interrupted" class file holds an "own" or "undiagnosed" line$`, s.loadInterruptedHoldsNoOwn)
	ctx.Step(`^"([^"]+)" is committed with its diagnosis and class files$`, s.committedWithDiagAndClass)
	ctx.Step(`^for every "own" class of a commit C the final evidence commit differs from C and descends from it$`, s.ownClassesDescend)

	ctx.Step(`^the harness-gate binary built from it$`, s.binaryBuilt)
	ctx.Step(`^lanerun runs a marker-writing child with "([^"]+)" on a lock path whose parents do not exist$`, s.lanerunFreshDir)
	ctx.Step(`^lanerun runs a marker-writing child with "([^"]+)" on the same lock path$`, s.lanerunSameLock)
	ctx.Step(`^lanerun runs a marker-writing child with "([^"]+)" on a lock path whose parent is a regular file$`, s.lanerunParentIsFile)
	ctx.Step(`^lanerun exits (\d+)$`, s.lanerunExits)
	ctx.Step(`^lanerun exits (\d+) within (\d+) seconds$`, s.lanerunExitsWithin)
	ctx.Step(`^both parent directories, the lock file and the marker exist$`, s.partsExist)
	ctx.Step(`^the marker does not exist$`, s.markerAbsent)
	ctx.Step(`^the lanerun log holds "([^"]+)"$`, s.logHolds)
	ctx.Step(`^the lanerun log ends with a "sha256:" line equal to the SHA-256 of its preceding bytes$`, s.logSealed)

	ctx.Step(`^PR #680's description read through gh$`, s.prRead)
	ctx.Step(`^the "([^"]+)" block of the description is read$`, s.blockRead)
	ctx.Step(`^the block names a "harness-browser-lane" run whose head SHA is the PR head, with its conclusion and its failed tests$`, s.browserLaneRun)
	ctx.Step(`^the block holds "(.*)"$`, s.blockHolds)
	ctx.Step(`^the block holds (\d+) "(.*)" lines$`, s.blockHoldsN)
	ctx.Step(`^the block shows "([^"]+)" run alone on "([^"]+)" with "([^"]+)" and (\d+) passes out of (\d+)$`, s.blockShowsRunAlone)
}

func TestE2E_m5_entry_and_gate_scaffolding_main_catalogue_and_persisted_notes_repair(t *testing.T) {
	m5cnOuterT = t
	m5cnKW = m5cnKeywords()
	suite := godog.TestSuite{
		Name:                "m5_entry_and_gate_scaffolding_main_catalogue_and_persisted_notes_repair",
		ScenarioInitializer: InitializeScenario_m5_entry_and_gate_scaffolding_main_catalogue_and_persisted_notes_repair,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{m5cnFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
