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
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// psPreflightSource replaces main.go of harness-gate through "go build -overlay"
// only to call the runner's own preflight from outside the package: the real
// acceptance.PreflightRows with the real host probes (hostServiceProbe) and the
// lane shell's environment (os.LookupEnv), exactly as the acceptance runner's
// preflight gate calls them. It prints each row's record line and exits 1 when
// any row is not ready.
//
//	s52-preflight <lane> <route> <comma-separated rows>
const psPreflightSource = `package main

import (
	"context"
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

func main() {
	lane, route, ids := os.Args[1], os.Args[2], os.Args[3]
	r, err := acceptance.ParseRoute(route)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	rows, err := acceptance.SelectS32(lane, acceptance.SplitRequired(ids))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	res, err := acceptance.PreflightRows(context.Background(), lane, r, rows, os.LookupEnv, hostServiceProbe)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := 0
	for _, p := range res {
		fmt.Printf("preflight: %s\n", p)
		if !p.Ready() {
			code = 1
		}
	}
	os.Exit(code)
}
`

// psForward are the tester's shell variables a lane run reads; on the wsl lane
// they are forwarded into the distribution through WSLENV, never on a command line.
// Every set DSH_SCENARIO_* variable is forwarded as well (see psForwardNames).
var psForward = []string{
	acceptance.OwnerKeyEnv, acceptance.OwnerAccountEnv, "DSH_TLS_PROXY_URL", "DSH_EXTRA_CA_CERTS/p", "DSH_BROWSER",
	"GIT_DIR", "GIT_WORK_TREE", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1",
}

// psScenarioPrefix names the scenario inputs every authored row reads
// (DSH_SCENARIO_LLM2_ROUTES, DSH_SCENARIO_CONTEXT1_LAYER, ...).
const psScenarioPrefix = "DSH_SCENARIO_"

var psWinAbsPath = regexp.MustCompile(`^[A-Za-z]:[\\/]|^\\\\`)

// psForwardNames is the WSLENV list for env: each set psForward variable and
// every set DSH_SCENARIO_* variable, so scenario inputs exported in the
// tester's Windows shell reach the lane run and its preflight. A scenario value
// that is an absolute Windows path is forwarded with /p so the distribution
// sees its /mnt form; relative values pass through unchanged.
func psForwardNames(env []string) []string {
	var fwd []string
	for _, n := range psForward {
		name, _, _ := strings.Cut(n, "/")
		if v, ok := psLookup(env, name); ok && v != "" {
			fwd = append(fwd, n)
		}
	}
	seen := map[string]bool{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || v == "" || !strings.HasPrefix(strings.ToUpper(k), psScenarioPrefix) || seen[strings.ToUpper(k)] {
			continue
		}
		seen[strings.ToUpper(k)] = true
		if v, _ := psLookup(env, k); psWinAbsPath.MatchString(v) {
			fwd = append(fwd, k+"/p")
		} else {
			fwd = append(fwd, k)
		}
	}
	return fwd
}

type psBinaries struct {
	gate, preflight string
}

var (
	psBuildMu  sync.Mutex
	psBuilt    = map[string]psBinaries{}
	psBuildDir string
)

// psModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func psModuleRoot() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(mod, "s32run.go")); err != nil {
		return "", fmt.Errorf("%s is not tools/harness-gate: %w", mod, err)
	}
	return mod, nil
}

func psRepoRoot() (string, error) {
	mod, err := psModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Clean(filepath.Join(mod, "..", "..")), nil
}

// psEvidenceDir is where DH-S-32 evidence records are written. The records are
// the acceptance evidence, so they are retained after the run, pass or fail:
// DSH_E2E_EVIDENCE_DIR when set, otherwise <repo>/artifacts/harness.
func psEvidenceDir() (string, error) {
	dir := strings.TrimSpace(os.Getenv("DSH_E2E_EVIDENCE_DIR"))
	if dir == "" {
		repo, err := psRepoRoot()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(repo, "artifacts", "harness")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("evidence directory %s: %w", dir, err)
	}
	return dir, nil
}

// psT is the running test, so scenario hooks can log retained evidence paths.
var psT *testing.T

func psLogf(format string, a ...any) {
	if psT != nil {
		psT.Logf(format, a...)
		return
	}
	fmt.Fprintf(os.Stderr, format+"\n", a...)
}

// psGoos is the system a lane's binaries run on: the wsl lane runs Linux binaries
// in the distribution, the win lane runs on this host.
func psGoos(lane string) string {
	if lane == "wsl" {
		return "linux"
	}
	return runtime.GOOS
}

// psBuild builds, once per system, the unmodified harness-gate binary and the
// preflight binary (the same package with main.go replaced by psPreflightSource).
func psBuild(goos string) (psBinaries, error) {
	psBuildMu.Lock()
	defer psBuildMu.Unlock()
	if b, ok := psBuilt[goos]; ok {
		return b, nil
	}
	mod, err := psModuleRoot()
	if err != nil {
		return psBinaries{}, err
	}
	if psBuildDir == "" {
		if psBuildDir, err = os.MkdirTemp("", "harness-gate-e2e-s52-"); err != nil {
			return psBinaries{}, err
		}
	}
	src := filepath.Join(psBuildDir, "preflight.go")
	if err := os.WriteFile(src, []byte(psPreflightSource), 0o644); err != nil {
		return psBinaries{}, err
	}
	overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(mod, "main.go"): src}})
	ov := filepath.Join(psBuildDir, "overlay.json")
	if err := os.WriteFile(ov, overlay, 0o644); err != nil {
		return psBinaries{}, err
	}
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	b := psBinaries{
		gate:      filepath.Join(psBuildDir, "harness-gate-"+goos+ext),
		preflight: filepath.Join(psBuildDir, "s52-preflight-"+goos+ext),
	}
	env := append(psGoEnv(), "GOWORK=off", "GOOS="+goos, "CGO_ENABLED=0")
	for _, args := range [][]string{
		{"build", "-o", b.gate, "."},
		{"build", "-overlay", ov, "-o", b.preflight, "."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir, cmd.Env = mod, env
		if out, err := cmd.CombinedOutput(); err != nil {
			return psBinaries{}, fmt.Errorf("go %s (GOOS=%s): %v\n%s", strings.Join(args, " "), goos, err, out)
		}
	}
	psBuilt[goos] = b
	return b, nil
}

// psGoEnv is this process's environment without the Go settings a child build must not inherit.
func psGoEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOFLAGS", "GOWORK", "GOOS", "GOARCH", "CGO_ENABLED":
			return true
		}
		return false
	})
}

// psWSLPath is p as the WSL distribution mounts it (E:\a\b -> /mnt/e/a/b).
func psWSLPath(p string) string {
	p = filepath.ToSlash(p)
	if len(p) >= 2 && p[1] == ':' {
		return "/mnt/" + strings.ToLower(p[:1]) + p[2:]
	}
	return p
}

// psViaWSL reports whether the wsl lane runs through wsl.exe from this Windows host.
func psViaWSL(lane string) bool { return lane == "wsl" && runtime.GOOS == "windows" }

// Lane runs are bounded so the go test -timeout never fires mid-run: that
// timeout panics the test binary, leaves the wsl.exe / harness-gate / go test /
// dsh process tree running in the distribution, and records no result. Each lane
// run gets its own limit, and a step whose limit the -timeout left cannot cover
// fails before it starts. The whole feature needs three preflights and three
// acceptance runs, 3 x (psPreflightLimit + psRunLimit) = 405m, plus the builds:
//
//	go test -tags e2e ./test/e2e/harness-DSH-M4/ -run TestE2E_core_acceptance_on_linux_provider_session_and_context_scenarios -timeout 420m
const (
	// psPreflightLimit bounds one preflight: one tiny completion per route plus host probes.
	psPreflightLimit = 15 * time.Minute
	// psRunLimit bounds one harness-gate acceptance run: the runner's 100m
	// scenarioBudget for its go test runs (DH-E-CONTEXT-3 alone may take 48
	// turns of up to 10m each) plus its build, preflight and secret scan.
	psRunLimit = 120 * time.Minute
	// psCleanupMargin is kept back from the -timeout for killing a run's process
	// tree, the scenario's After hook and the test's Cleanup.
	psCleanupMargin = 2 * time.Minute
)

// psDeadline is the go test -timeout deadline of the running test, if any.
var (
	psDeadline    time.Time
	psHasDeadline bool
)

// psBudget is the context of one lane run bounded by limit. It refuses, before
// anything starts, a run the -timeout left (less psCleanupMargin) cannot cover.
func psBudget(what string, limit time.Duration) (context.Context, context.CancelFunc, error) {
	if psHasDeadline {
		if left := time.Until(psDeadline) - psCleanupMargin; left < limit {
			return nil, nil, fmt.Errorf("%s may take up to %s but the go test -timeout leaves %s after a %s cleanup margin: rerun with a larger -timeout (the whole feature needs -timeout 420m)",
				what, limit, left.Round(time.Second), psCleanupMargin)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	return ctx, cancel, nil
}

// psLaneExec runs bin with args on lane's host, in the repository root, with the
// tester's shell, for at most limit. On the wsl lane from Windows it runs in the
// distribution DSH_WSL_DISTRO (the default distribution when unset) through a
// login shell, so the lane's own PATH, toolchain and signed-in routes are the
// ones used; git there reads this worktree through GIT_DIR and GIT_WORK_TREE.
// A run that outlives limit has its whole process tree killed on the lane host
// (the distribution's session of bin, or the Windows process tree) and fails.
func psLaneExec(lane, bin string, args []string, limit time.Duration) (string, int, error) {
	repo, err := psRepoRoot()
	if err != nil {
		return "", -1, err
	}
	ctx, cancel, err := psBudget(fmt.Sprintf("%s on the %s lane", filepath.Base(bin), lane), limit)
	if err != nil {
		return "", -1, err
	}
	defer cancel()
	var cmd *exec.Cmd
	env := psGoEnv()
	if psViaWSL(lane) {
		gitDir, err := psGitDir(repo)
		if err != nil {
			return "", -1, err
		}
		env = append(env,
			"GIT_DIR="+psWSLPath(gitDir), "GIT_WORK_TREE="+psWSLPath(repo), "GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=core.filemode", "GIT_CONFIG_VALUE_0=false",
			"GIT_CONFIG_KEY_1=safe.directory", "GIT_CONFIG_VALUE_1=*")
		fwd := psForwardNames(env)
		if w := os.Getenv("WSLENV"); w != "" {
			fwd = append([]string{w}, fwd...)
		}
		env = append(env, "WSLENV="+strings.Join(fwd, ":"))
		wargs := []string{}
		if d := strings.TrimSpace(os.Getenv("DSH_WSL_DISTRO")); d != "" {
			wargs = append(wargs, "-d", d)
		}
		// setsid -w makes bin a session leader (session id = its pid) and waits
		// for it, so a timed-out run can kill bin's whole session in the distribution.
		wslBin := psWSLPath(bin)
		cmd = exec.CommandContext(ctx, "wsl.exe", append(append(slices.Clone(wargs),
			"--cd", psWSLPath(repo), "--exec", "bash", "-lc", `exec setsid -w "$0" "$@"`, wslBin), args...)...)
		cmd.Cancel = func() error {
			kctx, kcancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer kcancel()
			kill := `for p in $(pgrep -f -- "^$0( |$)"); do pkill -KILL -s "$p"; done; true`
			_ = exec.CommandContext(kctx, "wsl.exe", append(slices.Clone(wargs), "--exec", "bash", "-c", kill, wslBin)...).Run()
			return cmd.Process.Kill()
		}
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
		cmd.Dir = repo
		if runtime.GOOS == "windows" {
			cmd.Cancel = func() error {
				_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprint(cmd.Process.Pid)).Run()
				return cmd.Process.Kill()
			}
		}
	}
	// A grandchild left holding the output pipe must not keep Run waiting.
	cmd.WaitDelay = 30 * time.Second
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return out.String(), -1, fmt.Errorf("%s on the %s lane did not finish within %s; its process tree was killed: %w\n%s",
			filepath.Base(bin), lane, limit, ctx.Err(), out.String())
	case err == nil:
		return out.String(), 0, nil
	case errors.As(err, &exit):
		return out.String(), exit.ExitCode(), nil
	default:
		return out.String(), -1, fmt.Errorf("run %s on the %s lane: %w\n%s", filepath.Base(bin), lane, err, out.String())
	}
}

func psLookup(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// psGitDir is the git directory of the checkout at repo: .git itself, or the
// worktree directory a .git file names.
func psGitDir(repo string) (string, error) {
	p := filepath.Join(repo, ".git")
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return p, nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", fmt.Errorf("%s names no gitdir", p)
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(repo, dir)
	}
	return dir, nil
}

// psRoute is the signed-in route the run uses: DSH_E2E_ROUTE, claude-code by default.
func psRoute() (acceptance.Route, error) {
	r := strings.TrimSpace(os.Getenv("DSH_E2E_ROUTE"))
	if r == "" {
		r = string(acceptance.RouteClaudeCode)
	}
	return acceptance.ParseRoute(r)
}

// psWorld is the state of one scenario of the Stage 5.2 suite.
type psWorld struct {
	route acceptance.Route
	lane  string
	ids   []string

	runID, evidence, out, record string
	code                         int
}

// --- Givens: the runner's preflight on the lane host ---

func (w *psWorld) preflight(lane, ids string) error {
	r, err := psRoute()
	if err != nil {
		return err
	}
	w.route, w.lane, w.ids = r, lane, acceptance.SplitRequired(ids)
	b, err := psBuild(psGoos(lane))
	if err != nil {
		return err
	}
	out, code, err := psLaneExec(lane, b.preflight, []string{lane, string(r), strings.Join(w.ids, ",")}, psPreflightLimit)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the %s-lane preflight of %s on route %s did not pass (exit %d); each row's first missing dependency:\n%s",
			lane, strings.Join(w.ids, ","), r, code, strings.TrimSpace(out))
	}
	return nil
}

func (w *psWorld) linuxLanePreflight(ids string) error { return w.preflight("wsl", ids) }

func (w *psWorld) windowsProxyPreflight(ids string) error { return w.preflight("win", ids) }

// --- Whens: the unmodified acceptance runner on the lane host ---

func (w *psWorld) runOnLane(lane string) error {
	if lane != w.lane {
		return fmt.Errorf("the preflight ran on the %s lane, the run asks for %s", w.lane, lane)
	}
	b, err := psBuild(psGoos(lane))
	if err != nil {
		return err
	}
	dir, err := psEvidenceDir()
	if err != nil {
		return err
	}
	w.runID = fmt.Sprintf("s52-e2e-%s-%s", lane, time.Now().UTC().Format("20060102T150405Z"))
	w.evidence = filepath.Join(dir, "DH-S-32-"+w.runID+".txt")
	ev, root := w.evidence, "."
	if psViaWSL(lane) {
		ev = psWSLPath(ev)
	}
	args := []string{"acceptance", "--root", root, "--story", "harness:DSH-M4", "--stage", "DH-S-32",
		"--lane", lane, "--route", string(w.route), "--scenario", strings.Join(w.ids, ","), "--run", w.runID, "--evidence", ev}
	psLogf("DH-S-32 evidence record for run %s: %s", w.runID, w.evidence)
	if w.out, w.code, err = psLaneExec(lane, b.gate, args, psRunLimit); err != nil {
		return err
	}
	if w.code == 2 {
		return fmt.Errorf("harness-gate acceptance could not start (exit 2):\n%s", strings.TrimSpace(w.out))
	}
	rec, err := os.ReadFile(w.evidence)
	if err != nil {
		return fmt.Errorf("harness-gate acceptance wrote no evidence record (exit %d): %w\n%s", w.code, err, w.out)
	}
	w.record = strings.ReplaceAll(string(rec), "\r\n", "\n")
	return nil
}

func (w *psWorld) runRowOnLane(id, lane string) error {
	if !slices.Equal(w.ids, []string{id}) {
		return fmt.Errorf("the preflight checked %v, the run asks for %s", w.ids, id)
	}
	return w.runOnLane(lane)
}

// --- Thens: the evidence record of that run ---

var psIDPattern = regexp.MustCompile(`DH-E-[A-Z0-9]+-\d+`)

// psSummary is the record without its header: the gate lines a failure is read from.
func psSummary(record string) string {
	if _, body, ok := strings.Cut(record, "--- output ---\n"); ok {
		return body
	}
	return record
}

// psAuthored is the authored //dsh:scenario test of each id in the repository's
// modules. Only a scenario file carrying one of the ids' directives is parsed (and
// must parse): a malformed file authoring some other row does not hide these.
func psAuthored(ids []string) (map[string]string, error) {
	repo, err := psRepoRoot()
	if err != nil {
		return nil, err
	}
	directive := regexp.MustCompile(`(?m)^//dsh:scenario\s+(\S+)\s*$`)
	out := map[string]string{}
	err = filepath.WalkDir(filepath.Join(repo, "src"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, acceptance.FileSuffix) {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mine := false
		for _, m := range directive.FindAllStringSubmatch(string(src), -1) {
			mine = mine || slices.Contains(ids, m[1])
		}
		if !mine {
			return nil
		}
		rel, _ := filepath.Rel(repo, path)
		found, err := acceptance.ParseScenarioFile(filepath.ToSlash(rel), src)
		if err != nil {
			return err
		}
		for _, s := range found {
			if slices.Contains(ids, s.ID) {
				out[s.ID] = s.Test
			}
		}
		return nil
	})
	return out, err
}

// authored checks that every id has a //dsh:scenario test under src, so the
// runner has something real to run for its row.
func (w *psWorld) authored(list string) error {
	ids := strings.Split(list, ",")
	tests, err := psAuthored(ids)
	if err != nil {
		return err
	}
	var missing []string
	for _, id := range ids {
		if tests[id] == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("no //dsh:scenario test under src authors %s, so the runner has nothing to run for those rows", strings.Join(missing, ", "))
	}
	return nil
}

// recordsPass checks the run's record: its command line names the run id, the build identity of
// this checkout, a valid sha256, exit 0, a clean secret scan, and per row a ready
// preflight line with its credential kind and account class and its authored
// scenario test's "--- PASS" line.
func (w *psWorld) recordsPass(ids []string) error {
	if !slices.Equal(ids, w.ids) {
		return fmt.Errorf("the run selected %v, the check names %v", w.ids, ids)
	}
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	// The runner writes its own argv into the header's command line, so this proves
	// the record it wrote is the one of this run id, not just our chosen filename.
	if !slices.ContainsFunc(strings.Split(w.record, "\n"), func(l string) bool {
		return strings.HasPrefix(l, "command: harness-gate acceptance ") && strings.Contains(l+" ", " --run "+w.runID+" ")
	}) {
		fail("record's command line does not name run id %s", w.runID)
	}
	repo, err := psRepoRoot()
	if err != nil {
		return err
	}
	head, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	if c := strings.TrimSpace(string(head)); !strings.Contains(w.record, "\ncommit: "+c+"\n") {
		fail("record does not name the build identity commit: %s", c)
	}
	if body, sum, ok := strings.Cut(w.record, "sha256: "); !ok {
		fail("record has no sha256 line")
	} else if h := sha256.Sum256([]byte(body)); strings.TrimSpace(sum) != hex.EncodeToString(h[:]) {
		fail("record sha256 does not match its content")
	}
	if w.code != 0 || !strings.Contains(w.record, "\nexit: 0\n") {
		fail("harness-gate acceptance exit %d, want 0", w.code)
	}
	if !strings.Contains(w.record, "\nsecrets: passed: ") {
		fail("record lacks a passed secret scan")
	}
	tests, err := psAuthored(ids)
	if err != nil {
		return err
	}
	rows, err := acceptance.SelectS32(w.lane, ids)
	if err != nil {
		return err
	}
	lines := strings.Split(w.record, "\n")
	for _, row := range rows {
		cred := row.CredentialOn(w.route)
		head := fmt.Sprintf("preflight: %s (step %s, lane %s, credential %s): preflight ", row.ID, row.Step, w.lane, cred)
		tail := ": ready; account class: " + acceptance.AccountClass(cred, os.LookupEnv)
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, head) && strings.HasSuffix(l, tail) }) {
			fail("%s: no ready preflight line %q...%q", row.ID, head, tail)
		}
		test, ok := tests[row.ID]
		if !ok {
			fail("%s: no //dsh:scenario %s test is authored in src/*", row.ID, row.ID)
			continue
		}
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "--- PASS: "+test+" ") }) {
			fail("%s: its scenario test %s did not record --- PASS", row.ID, test)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("run %s (%s lane, route %s) does not record pass for %v:\n%w\n--- record %s ---\n%s",
			w.runID, w.lane, w.route, ids, errors.Join(errs...), w.evidence, psSummary(w.record))
	}
	return nil
}

func (w *psWorld) eachRecordsPass(list, result string) error {
	if result != "pass" {
		return fmt.Errorf("unsupported result %q", result)
	}
	return w.recordsPass(psIDPattern.FindAllString(list, -1))
}

func (w *psWorld) oneRecordsPassOnWindows(id, result string) error {
	if w.lane != "win" {
		return fmt.Errorf("the run was on the %s lane, not Windows", w.lane)
	}
	return w.eachRecordsPass(`"`+id+`"`, result)
}

func (w *psWorld) macOSRow(result string) error {
	want := "row: " + w.ids[0] + " [macOS]: " + result + " "
	if result != closure.ResultMacOSReturnStage {
		return fmt.Errorf("macOS result %q, the stage records %q", result, closure.ResultMacOSReturnStage)
	}
	if !strings.Contains(w.record, want) {
		return fmt.Errorf("record lacks %q:\n%s", strings.TrimSpace(want), psSummary(w.record))
	}
	return nil
}

func InitializeScenario_core_acceptance_on_linux_provider_session_and_context_scenarios(ctx *godog.ScenarioContext) {
	w := &psWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = psWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.evidence != "" {
			psLogf("DH-S-32 evidence record for run %s retained at %s (scenario error: %v)", w.runID, w.evidence, err)
		}
		return c, nil
	})

	ctx.Step(`^each of "([^"]*)" has an authored //dsh:scenario test$`, w.authored)
	ctx.Step(`^the Linux lane and a passing model-route preflight for "([^"]*)"$`, w.linuxLanePreflight)
	ctx.Step(`^a Windows machine whose proxy is set only in system settings, preflight for "([^"]*)"$`, w.windowsProxyPreflight)

	ctx.Step(`^steps 32\.\d and 32\.\d run on the "([^"]*)" lane$`, w.runOnLane)
	ctx.Step(`^"([^"]*)" runs on the "([^"]*)" lane$`, w.runRowOnLane)

	ctx.Step(`^((?:"DH-E-[A-Z0-9-]+"(?:, | and )?)+) each record "([^"]*)" with run id, build identity and credential kind$`, w.eachRecordsPass)
	ctx.Step(`^"([^"]*)" records "([^"]*)" on Windows with run id, build identity and credential kind$`, w.oneRecordsPassOnWindows)
	ctx.Step(`^the macOS row reads "([^"]*)"$`, w.macOSRow)
}

func TestE2E_core_acceptance_on_linux_provider_session_and_context_scenarios(t *testing.T) {
	psDeadline, psHasDeadline = t.Deadline()
	psT = t
	t.Cleanup(func() {
		psT = nil
		if psBuildDir != "" {
			os.RemoveAll(psBuildDir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_acceptance_on_linux_provider_session_and_context_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_acceptance_on_linux_provider_session_and_context_scenarios.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
