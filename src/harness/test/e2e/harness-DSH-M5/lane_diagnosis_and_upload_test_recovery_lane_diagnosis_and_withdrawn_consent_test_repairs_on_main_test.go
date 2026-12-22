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
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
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

// Stage 20.1 (P-178 (2), P-183): the lanediag and withdrawn consent test
// repairs on main. The suite finds the stage PR by its branch, reads each of the
// scenarios' go commands' runs on its head from their sealed records (P-187),
// never running them live, reads the PR's Repairs (P-178) block and checks the
// block's proof self runs against git as P-183 says.

const (
	ldrFeature = "lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main.feature"
	ldrBranch  = "ws/harness-DSH-M5/phase-lane-diagnosis-and-upload-test-recovery-stage-lane-diagnosis-and-withdrawn-consent-test-repairs-on-main"
	ldrMod     = "github.com/smartpcr/agent-plugin/"
	ldrGatePkg = ldrMod + "tools/harness-gate"
	ldrLogPkg  = ldrMod + "src/harness/internal/session/logupload"
	ldrSkip    = `^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)`
	ldrGap     = 90 * time.Second
	// The batch P-183 (4) names for the original runs.
	ldrBatchStamp  = "2026-12-22T10:21:16Z"
	ldrBatchScript = "s201-proof-7d936d6-win.ps1"
	ldrP1831       = "Reproduction self run overlapped by ed7e2ae-win from 09:22Z; stands (P-183 (1))."
	ldrP1831Lookup = "lookup: no holder at 2026-12-22T09:11:52Z"
)

// P-178 (2) Proof's four commands, (i) to (iv).
var ldrCmds = map[string]string{
	"(i)":   `GOWORK=off go -C tools/harness-gate test -count=100 -run '^TestLanediagCheckBoundsQueueBusy$' .`,
	"(ii)":  `DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -tags= -count=1 -timeout=1h50m0s -skip '^TestRepositoryPassesEveryGate$' ./...`,
	"(iii)": `GOWORK=off go -C src/harness test -tags= -race -count=200 -run '^TestWithdrawnConsentDropsTheField$' ./internal/session/logupload`,
	"(iv)":  `GOWORK=off go -C src/harness test -tags= -count=200 -run '^TestWithdrawnConsentDropsTheField$' ./internal/session/logupload`,
}

// The "ok" line each command's last lines must hold.
var ldrCmdOK = map[string]*regexp.Regexp{
	"(i)":   regexp.MustCompile(`\bok\s+` + regexp.QuoteMeta(ldrGatePkg) + `\s`),
	"(ii)":  regexp.MustCompile(`\bok\s+` + regexp.QuoteMeta(ldrGatePkg)),
	"(iii)": regexp.MustCompile(`\bok\s+` + regexp.QuoteMeta(ldrLogPkg) + `\s`),
	"(iv)":  regexp.MustCompile(`\bok\s+` + regexp.QuoteMeta(ldrLogPkg) + `\s`),
}

var ldrPaths = []string{"tools/harness-gate", "src/harness/internal/session/logupload", "src/harness/internal/testkit/vendorlog"}

var ldrHosts = []string{"Windows", "WSL"}

func ldrCtx(limit time.Duration) (context.Context, context.CancelFunc) {
	if limit <= 0 {
		return context.WithCancel(context.Background())
	}
	return context.WithTimeout(context.Background(), limit)
}

func ldrGitEnv() []string { return fsdEnv(os.Environ(), "GOWORK=off", "GH_PROMPT_DISABLED=1") }

// ldrLane is a lane's limits (16 of 32 cores) with no self gate switch.
var ldrLane = []string{"GOWORK=off", "GOFLAGS=-p=16", "GOMAXPROCS=16", "DSH_GATE_SELF="}

// ldrGoEnv is the lane's environment with extra.
func ldrGoEnv(extra ...string) []string {
	return fsdEnv(os.Environ(), append(slices.Clone(ldrLane), extra...)...)
}

// ldrExec runs name in dir; err is set only when it could not run or ran out
// of time.
func ldrExec(limit time.Duration, dir string, env []string, name string, args ...string) (int, string, string, error) {
	ctx, cancel := ldrCtx(limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 10*time.Second
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	out, eout := strings.ReplaceAll(so.String(), "\r\n", "\n"), strings.ReplaceAll(se.String(), "\r\n", "\n")
	var ee *exec.ExitError
	switch {
	case err != nil && ctx.Err() != nil:
		return -1, out, eout, fmt.Errorf("%s %s: no result within %s", name, strings.Join(args, " "), limit)
	case err == nil:
		return 0, out, eout, nil
	case errors.As(err, &ee):
		return ee.ExitCode(), out, eout, nil
	default:
		return -1, out, eout, fmt.Errorf("%s %s: %v", name, strings.Join(args, " "), err)
	}
}

type ldrSuite struct {
	once sync.Once
	err  error
	root string
	slug string
	pr   int
	head string
	body string
}

var ldr = &ldrSuite{}

func (s *ldrSuite) git(args ...string) (string, error) {
	code, out, se, err := ldrExec(0, s.root, ldrGitEnv(), "git", args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s: exit %d\n%s", strings.Join(args, " "), code, fsdTail(se, 15))
	}
	return out, err
}

func (s *ldrSuite) gitCode(args ...string) (int, string, error) {
	code, out, se, err := ldrExec(0, s.root, ldrGitEnv(), "git", args...)
	if err == nil && (code < 0 || code > 1) {
		err = fmt.Errorf("git %s: exit %d\n%s", strings.Join(args, " "), code, fsdTail(se, 15))
	}
	return code, out, err
}

func (s *ldrSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *ldrSuite) setup() error {
	for _, tool := range []string{"git", "gh"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := s.git("rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	url, err := s.git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`).FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return fmt.Errorf("fail (preflight: origin): %q is no GitHub remote", strings.TrimSpace(url))
	}
	s.slug = m[1]
	fmt.Printf("    $ gh auth status\n")
	if code, _, se, err := ldrExec(0, s.root, ldrGitEnv(), "gh", "auth", "status"); err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh auth status exit %d %v\n%s", code, err, fsdTail(se, 10))
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, ldrBranch)
	code, out, se, err := ldrExec(0, s.root, ldrGitEnv(), "gh", "pr", "list", "-R", s.slug, "--head", ldrBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh pr list exit %d %v\n%s", code, err, fsdTail(se, 10))
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", ldrBranch, err)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref)); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	h, err := s.git("rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return err
	}
	if s.head = strings.TrimSpace(h); s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr view %d -R %s --json body\n", s.pr, s.slug)
	code, out, se, err = ldrExec(0, s.root, ldrGitEnv(), "gh", "pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body")
	if err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh pr view exit %d %v\n%s", code, err, fsdTail(se, 10))
	}
	var pv struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(out), &pv); err != nil {
		return fmt.Errorf("gh pr view: %v", err)
	}
	s.body = strings.ReplaceAll(pv.Body, "\r\n", "\n")
	fmt.Printf("    | PR #%d, head %s, %d bytes of description\n", s.pr, s.head, len(s.body))
	return nil
}

// ---- the scenarios' go commands, replayed from sealed records (P-187) ----
//
// Forge runs the suite under go test's default 10m deadline, and the
// scenarios' eight go commands take well over that on the loaded lane host.
// So, as P-187 says, the suite never runs them live: each scenario reads, for
// each command and host it names, the sealed record of that command's run on
// PR #875's head 25c3db6a on that host, testdata/m5ld/run-25c3db6-<win|wsl>-
// <first 4 bytes, hex, of the SHA-256 of the command text>.txt, and judges its
// Then on the record's output and exit. Only the git reads and the gh reads run
// live. With M5LD_RECORD=1 (the e2e agent's recorder, run once per host outside
// Forge's run, with a -timeout of its own) a scenario's When step first makes
// each of this host's runs it names that has no record yet, in its own fresh
// clean worktree of the head, and writes its record; a record is never remade.

const (
	ldrRecordEnv = "M5LD_RECORD"
	ldrLockFile  = `C:\ProgramData\dsh-lanes\lanes.lock`
)

var ldrRecDir = filepath.Join("testdata", "m5ld")

// ldrRecHosts is each host's tag in a record's name and its host: line.
var ldrRecHosts = map[string]string{"win": "windows/amd64", "wsl": "linux/amd64"}

// ldrRecHostNames is each host's name in a step's trace.
var ldrRecHostNames = map[string]string{"win": "Windows lane host", "wsl": "WSL"}

// ldrGoCmd is a scenario's go command: its text as the scenario writes it and
// the go arguments and extra environment it runs with.
type ldrGoCmd struct {
	text string
	env  []string
	args []string
}

var (
	// P-188 (1): the scenario's lanediag command sets its own limit; the
	// block's P-178 (2) Proof (i) keeps the text Stage 20.1 ran, so its
	// default-limit records are superseded and unread (P-188 (3)).
	ldrLanediag = ldrGoCmd{"GOWORK=off go -C tools/harness-gate test -count=100 -timeout 60m -run '^TestLanediagCheckBoundsQueueBusy$' .", nil, []string{"-C", "tools/harness-gate", "test", "-count=100", "-timeout", "60m", "-run", "^TestLanediagCheckBoundsQueueBusy$", "."}}
	// The race detector needs cgo, which go turns off when it finds no C
	// compiler; the record's resolved: line names it.
	ldrConsentRace  = ldrGoCmd{ldrCmds["(iii)"], []string{"CGO_ENABLED=1"}, []string{"-C", "src/harness", "test", "-tags=", "-race", "-count=200", "-run", "^TestWithdrawnConsentDropsTheField$", "./internal/session/logupload"}}
	ldrConsent      = ldrGoCmd{ldrCmds["(iv)"], nil, []string{"-C", "src/harness", "test", "-tags=", "-count=200", "-run", "^TestWithdrawnConsentDropsTheField$", "./internal/session/logupload"}}
	ldrForgeGate    = ldrGoCmd{"GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '" + ldrSkip + "' ./...", nil, []string{"-C", "tools/harness-gate", "test", "-count=1", "-timeout", "30m", "-p=8", "-skip", ldrSkip, "./..."}}
	ldrForgeHarness = ldrGoCmd{"GOWORK=off go -C src/harness test -count=1 -timeout 30m -p=8 -skip '" + ldrSkip + "' ./internal/session/logupload ./internal/testkit/vendorlog", nil, []string{"-C", "src/harness", "test", "-count=1", "-timeout", "30m", "-p=8", "-skip", ldrSkip, "./internal/session/logupload", "./internal/testkit/vendorlog"}}
)

// ldrRec is a sealed record's run.
type ldrRec struct {
	path, cmd, host string
	started         string
	elapsed         float64
	code            int
	out             string
}

func ldrRecPath(head, host, text string) string {
	h := sha256.Sum256([]byte(text))
	return filepath.Join(ldrRecDir, fmt.Sprintf("run-%s-%s-%s.txt", head[:7], host, hex.EncodeToString(h[:4])))
}

// ldrSeal returns body followed by its sha256: line.
func ldrSeal(body string) string {
	sum := sha256.Sum256([]byte(body))
	return body + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
}

// ldrReadRecord reads and checks host's record of c on head: its seal, its
// commit:, command:, host: and worktree: lines and its output section.
func ldrReadRecord(head, host string, c ldrGoCmd) (ldrRec, error) {
	r := ldrRec{path: ldrRecPath(head, host, c.text), cmd: c.text, host: host}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		return r, fmt.Errorf("%s: no sealed record of %q on %s on the %s (P-187): %v", r.path, c.text, ldrShort(head), ldrRecHostNames[host], err)
	}
	return ldrParseRecord(r, string(raw), head, c.text, ldrRecHosts[host])
}

func ldrParseRecord(r ldrRec, raw, head, text, host string) (ldrRec, error) {
	text0 := strings.ReplaceAll(raw, "\r\n", "\n")
	i := strings.LastIndex(text0, "sha256: ")
	if i < 0 || (i > 0 && text0[i-1] != '\n') {
		return r, fmt.Errorf("%s: no sha256 line", r.path)
	}
	if ldrSeal(text0[:i]) != text0 {
		return r, fmt.Errorf("%s: its sha256 line does not seal the bytes before it", r.path)
	}
	// The output may itself hold the markers, so the header ends at the first
	// and the output at the last.
	hdr, rest, ok := strings.Cut(text0[:i], "--- output ---\n")
	j := strings.LastIndex(rest, "--- end of output ---\n")
	if !ok || j < 0 || j+len("--- end of output ---\n") != len(rest) {
		return r, fmt.Errorf("%s: no output section", r.path)
	}
	r.out = rest[:j]
	f := map[string]string{}
	for _, l := range fsdLines(hdr) {
		if k, v, ok := strings.Cut(l, ": "); ok {
			f[k] = v
		}
	}
	for _, c := range []struct{ k, want string }{{"commit", head}, {"command", text}, {"host", host}, {"worktree", "clean before the run"}} {
		if f[c.k] != c.want {
			return r, fmt.Errorf("%s: %s is %q, want %q", r.path, c.k, f[c.k], c.want)
		}
	}
	for _, k := range []string{"resolved", "go", "started"} {
		if f[k] == "" {
			return r, fmt.Errorf("%s: no %s line", r.path, k)
		}
	}
	if !strings.HasSuffix(f["go"], " "+host) {
		return r, fmt.Errorf("%s: go is %q, not a %s toolchain", r.path, f["go"], host)
	}
	r.started = f["started"]
	var err error
	if r.code, err = strconv.Atoi(f["exit"]); err != nil {
		return r, fmt.Errorf("%s: exit %q: %v", r.path, f["exit"], err)
	}
	if r.elapsed, err = strconv.ParseFloat(f["elapsed"], 64); err != nil {
		return r, fmt.Errorf("%s: elapsed %q: %v", r.path, f["elapsed"], err)
	}
	return r, nil
}

// ldrRecordHost is this host's tag in a record's name.
func ldrRecordHost() string {
	if runtime.GOOS == "windows" {
		return "win"
	}
	return "wsl"
}

// ldrLookup is P-64 (1)'s lookup of the lane lock, quoted as a disclosure only:
// the recorder takes no lane lock and waits for none.
func ldrLookup() string {
	p := ldrLockFile
	if runtime.GOOS != "windows" {
		p = "/mnt/c/ProgramData/dsh-lanes/lanes.lock"
	}
	stamp := time.Now().UTC().Format(time.RFC3339)
	b, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("lookup: no holder at %s (%s absent)", stamp, p)
	case err != nil:
		return fmt.Sprintf("lookup: holder unknown at %s (%s unread: %v)", stamp, p, errors.Unwrap(err))
	}
	return fmt.Sprintf("lookup: %s at %s holds %q", p, stamp, fsdTail(strings.TrimSpace(string(b)), 3))
}

// record makes this host's run of c on the head in its own fresh clean
// worktree and writes its sealed record, unless a record of it is there.
func (s *ldrSuite) record(c ldrGoCmd) error {
	host := ldrRecordHost()
	path := ldrRecPath(s.head, host, c.text)
	if _, err := os.Stat(path); err == nil {
		fmt.Printf("    | %s: recorded already; a record is never remade (P-187 (3))\n", path)
		return nil
	}
	var wt string
	for try := 1; ; try++ {
		dir, err := os.MkdirTemp("", "ldr-rec-")
		if err != nil {
			return err
		}
		wt = filepath.Join(dir, "wt")
		fmt.Printf("    $ git worktree add --detach %s %s\n", wt, s.head)
		if _, err := s.git("worktree", "add", "-q", "--detach", wt, s.head); err != nil {
			return err
		}
		defer s.removeWorktree(dir)
		err = ldrCleanWorktree(wt, s.head)
		if err == nil {
			break
		}
		fmt.Printf("    | %v\n", err)
		if try == 2 {
			return fmt.Errorf("%s is not a clean worktree of %s twice; no record taken", wt, s.head)
		}
	}
	gcode, gv, gse, err := ldrExec(time.Minute, wt, ldrGoEnv(), "go", "version")
	if err == nil && gcode != 0 {
		err = fmt.Errorf("go version exits %d: %s; no record taken", gcode, strings.TrimSpace(gse))
	}
	if err != nil {
		return err
	}
	env := append(slices.Clone(ldrLane), c.env...)
	resolved := strings.Join(env, " ") + " go " + strings.Join(c.args, " ")
	fmt.Printf("    | %s\n    $ %s\n", ldrLookup(), resolved)
	start := time.Now()
	cmd := exec.Command("go", c.args...)
	cmd.Dir, cmd.Env = wt, ldrGoEnv(c.env...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err = cmd.Run()
	took := time.Since(start)
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		return fmt.Errorf("%s: %v; no record taken", c.text, err)
	}
	out := strings.ReplaceAll(buf.String(), "\r\n", "\n")
	fmt.Printf("    | %s\n    | exit %d after %s\n", ldrLookup(), code, took.Round(time.Second))
	body := ldrRecordText(s.head, c.text, resolved, runtime.GOOS+"/"+runtime.GOARCH, strings.TrimSpace(gv), start.UTC().Format(time.RFC3339), took.Seconds(), code, out)
	if err := os.MkdirAll(ldrRecDir, 0o755); err != nil {
		return err
	}
	fmt.Printf("    | wrote %s\n", path)
	return os.WriteFile(path, []byte(body), 0o644)
}

// ldrCleanWorktree holds only when git rev-parse HEAD and git status
// --porcelain both exit 0 in wt, the first printing head and the second
// nothing: a git that fails prints nothing too, which is not a clean tree.
func ldrCleanWorktree(wt, head string) error {
	hc, h, hse, err := ldrExec(time.Minute, wt, ldrGitEnv(), "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	sc, st, sse, err := ldrExec(time.Minute, wt, ldrGitEnv(), "git", "status", "--porcelain")
	if err != nil {
		return err
	}
	fmt.Printf("    $ git -C %s rev-parse HEAD\n    | exit %d: %s\n    $ git -C %s status --porcelain\n    | exit %d: %d lines\n", wt, hc, strings.TrimSpace(h), wt, sc, len(fsdLines(st)))
	switch {
	case hc != 0:
		return fmt.Errorf("git rev-parse HEAD exits %d in %s: %s", hc, wt, strings.TrimSpace(hse))
	case sc != 0:
		return fmt.Errorf("git status --porcelain exits %d in %s: %s", sc, wt, strings.TrimSpace(sse))
	case strings.TrimSpace(h) != head:
		return fmt.Errorf("%s is at %q, not %s", wt, strings.TrimSpace(h), head)
	case strings.TrimSpace(st) != "":
		return fmt.Errorf("%s is not clean:\n%s", wt, fsdTail(st, 10))
	}
	return nil
}

// ldrRecordText is a sealed record with the m5cn record's fields (P-187 (2)).
func ldrRecordText(head, text, resolved, host, gover, started string, elapsed float64, code int, out string) string {
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return ldrSeal(fmt.Sprintf("m5ld run record\ncommit: %s\ncommand: %s\nresolved: %s\nhost: %s\ngo: %s\nworktree: clean before the run\nstarted: %s\nelapsed: %.1f\nexit: %d\n--- output ---\n%s--- end of output ---\n",
		head, text, resolved, host, gover, started, elapsed, code, out))
}

func (s *ldrSuite) removeWorktree(dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "worktree", "remove", "--force", filepath.Join(dir, "wt"))
	cmd.Dir = s.root
	_ = cmd.Run()
	_ = os.RemoveAll(dir)
	_ = exec.Command("git", "-C", s.root, "worktree", "prune").Run()
}

// replay reads the named hosts' records of c.
func (s *ldrSuite) replay(c ldrGoCmd, hosts ...string) ([]ldrRec, error) {
	var runs []ldrRec
	for _, h := range hosts {
		r, err := ldrReadRecord(s.head, h, c)
		if err != nil {
			return runs, err
		}
		fmt.Printf("    $ %s   (%s; P-187 sealed record %s, never run live)\n    | started %s, elapsed %.1fs, exit %d\n    | %s\n",
			c.text, ldrRecHostNames[h], filepath.ToSlash(r.path), r.started, r.elapsed, r.code, strings.ReplaceAll(ldrSum(r.out), "\n", "\n    | "))
		runs = append(runs, r)
	}
	return runs, nil
}

var ldrSumRe = regexp.MustCompile(`^(ok\s|FAIL|--- |panic:|\?\s)`)

// ldrSum is the lines of a go test run Forge reads: ok, FAIL, ---, panic and
// no test files lines.
func ldrSum(out string) string {
	var keep []string
	for _, l := range fsdLines(out) {
		if ldrSumRe.MatchString(l) {
			keep = append(keep, l)
		}
	}
	if len(keep) > 40 {
		keep = append(keep[:40], fmt.Sprintf("... %d more", len(keep)-40))
	}
	return strings.Join(keep, "\n")
}

// ldrOK wants exit 0, an ok line for pkg, no --- FAIL line and no test timeout.
func ldrOK(r ldrRec, pkg string) error {
	who := fmt.Sprintf("%s (%s)", r.cmd, filepath.ToSlash(r.path))
	switch {
	case r.code != 0:
		return fmt.Errorf("%s: exit %d\n%s", who, r.code, fsdTail(r.out, 30))
	case strings.Contains(r.out, "--- FAIL"):
		return fmt.Errorf("%s: a --- FAIL line\n%s", who, fsdTail(r.out, 30))
	case strings.Contains(r.out, "panic: test timed out"):
		return fmt.Errorf("%s: a test timed out\n%s", who, fsdTail(r.out, 30))
	case !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(pkg) + `\s`).MatchString(r.out):
		return fmt.Errorf("%s: no ok line for %s\n%s", who, pkg, fsdTail(r.out, 30))
	}
	return nil
}

// ---- source and diff checks ----

func ldrIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func ldrSel(e ast.Expr, x, sel string) bool {
	s, ok := e.(*ast.SelectorExpr)
	return ok && ldrIdent(s.X, x) && s.Sel.Name == sel
}

// ldrOrTerms flattens a || chain.
func ldrOrTerms(e ast.Expr) []ast.Expr {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return ldrOrTerms(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.LOR {
			return append(ldrOrTerms(x.X), ldrOrTerms(x.Y)...)
		}
	}
	return []ast.Expr{e}
}

func ldrFunc(src []byte, file, name string) (*ast.FuncDecl, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		return nil, err
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name {
			return fd, nil
		}
	}
	return nil, fmt.Errorf("%s has no func %s", file, name)
}

// ldrSubtests returns each t.Run's name and body in fn.
func ldrSubtests(fn *ast.FuncDecl) (names []string, bodies []*ast.BlockStmt) {
	ast.Inspect(fn.Body, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok || !ldrSel(c.Fun, "t", "Run") || len(c.Args) != 2 {
			return true
		}
		lit, ok := c.Args[1].(*ast.FuncLit)
		if !ok {
			return true
		}
		name := types.ExprString(c.Args[0])
		if bl, ok := c.Args[0].(*ast.BasicLit); ok {
			name, _ = strconv.Unquote(bl.Value)
		}
		names, bodies = append(names, name), append(bodies, lit.Body)
		return false
	})
	return names, bodies
}

// ldrAttemptCheck: every subtest of TestLanediagCheckBoundsQueueBusy that
// reads a diag file (os.ReadFile, readClass, diagCheck) calls diagAttempt
// only as `if code, msg := diagAttempt(...); code != 0 ... { t.Fatalf(..., code, msg) }`,
// each such call before its first read.
func ldrAttemptCheck(src []byte) error {
	fn, err := ldrFunc(src, "lanediag_test.go", "TestLanediagCheckBoundsQueueBusy")
	if err != nil {
		return err
	}
	names, bodies := ldrSubtests(fn)
	if len(names) == 0 {
		return fmt.Errorf("TestLanediagCheckBoundsQueueBusy has no subtest")
	}
	var errs []string
	reading := 0
	for i, body := range bodies {
		checked := map[*ast.CallExpr]bool{}
		ast.Inspect(body, func(x ast.Node) bool {
			ifs, ok := x.(*ast.IfStmt)
			if !ok {
				return true
			}
			as, ok := ifs.Init.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 2 || len(as.Rhs) != 1 || len(ifs.Body.List) == 0 {
				return true
			}
			c, ok := as.Rhs[0].(*ast.CallExpr)
			code, ok1 := as.Lhs[0].(*ast.Ident)
			msg, ok2 := as.Lhs[1].(*ast.Ident)
			if !ok || !ok1 || !ok2 || !ldrIdent(c.Fun, "diagAttempt") {
				return true
			}
			guard := false
			for _, t := range ldrOrTerms(ifs.Cond) {
				if b, ok := t.(*ast.BinaryExpr); ok && b.Op == token.NEQ && ldrIdent(b.X, code.Name) && types.ExprString(b.Y) == "0" {
					guard = true
				}
			}
			es, ok := ifs.Body.List[0].(*ast.ExprStmt)
			if !guard || !ok {
				return true
			}
			fc, ok := es.X.(*ast.CallExpr)
			if !ok || !ldrSel(fc.Fun, "t", "Fatalf") {
				return true
			}
			has := func(n string) bool {
				return slices.ContainsFunc(fc.Args[1:], func(a ast.Expr) bool { return ldrIdent(a, n) })
			}
			checked[c] = has(code.Name) && has(msg.Name)
			return true
		})
		var attempts []*ast.CallExpr
		read := token.NoPos
		ast.Inspect(body, func(x ast.Node) bool {
			c, ok := x.(*ast.CallExpr)
			switch {
			case !ok:
			case ldrIdent(c.Fun, "diagAttempt"):
				attempts = append(attempts, c)
			case ldrSel(c.Fun, "os", "ReadFile") || ldrIdent(c.Fun, "readClass") || ldrIdent(c.Fun, "diagCheck"):
				if read == token.NoPos || c.Pos() < read {
					read = c.Pos()
				}
			}
			return true
		})
		if read == token.NoPos {
			continue
		}
		reading++
		if len(attempts) == 0 {
			errs = append(errs, fmt.Sprintf("subtest %q reads a diag file with no diagAttempt before it", names[i]))
		}
		for _, a := range attempts {
			switch {
			case !checked[a]:
				errs = append(errs, fmt.Sprintf("subtest %q calls diagAttempt without `if code, msg := diagAttempt(...); code != 0 { t.Fatalf(..., code, msg) }`", names[i]))
			case a.Pos() > read:
				errs = append(errs, fmt.Sprintf("subtest %q reads a diag file before it checks diagAttempt's exit code", names[i]))
			}
		}
	}
	if reading == 0 {
		errs = append(errs, "no subtest of TestLanediagCheckBoundsQueueBusy reads a diag file")
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "\n"))
	}
	fmt.Printf("    | %d subtests, %d reading a diag file, each checks diagAttempt's exit code first\n", len(names), reading)
	return nil
}

// ldrInFlightCheck: TestWithdrawnConsentDropsTheField's "in flight" subtest
// fails with its line unless it sees the cut request with the field and its
// replacement without.
func ldrInFlightCheck(src []byte) error {
	fn, err := ldrFunc(src, "logupload_test.go", "TestWithdrawnConsentDropsTheField")
	if err != nil {
		return err
	}
	const msg = `"%d requests, want the cut one with the field and its replacement without"`
	want := []string{"len(reqs) != 2", "!reqs[0].Contributed()", "reqs[1].Contributed()"}
	names, bodies := ldrSubtests(fn)
	for i, body := range bodies {
		if names[i] != "in flight" {
			continue
		}
		found := false
		ast.Inspect(body, func(x ast.Node) bool {
			ifs, ok := x.(*ast.IfStmt)
			if !ok || len(ifs.Body.List) == 0 {
				return true
			}
			es, ok := ifs.Body.List[0].(*ast.ExprStmt)
			if !ok {
				return true
			}
			fc, ok := es.X.(*ast.CallExpr)
			if !ok || !ldrSel(fc.Fun, "t", "Fatalf") || len(fc.Args) != 2 || types.ExprString(fc.Args[0]) != msg || types.ExprString(fc.Args[1]) != "len(reqs)" {
				return true
			}
			var got []string
			for _, t := range ldrOrTerms(ifs.Cond) {
				got = append(got, types.ExprString(t))
			}
			if slices.Equal(got, want) {
				found = true
			}
			return !found
		})
		if !found {
			return fmt.Errorf("the in flight subtest has no `if %s { t.Fatalf(%s, len(reqs)) }`", strings.Join(want, " || "), msg)
		}
		fmt.Printf("    | in flight: if %s { t.Fatalf(%s, len(reqs)) }\n", strings.Join(want, " || "), msg)
		return nil
	}
	return fmt.Errorf("TestWithdrawnConsentDropsTheField has no \"in flight\" subtest")
}

// ldrDiffGuard: a unified diff adds no t.Skip and removes no func Test line
// and no line holding t.Fatal or t.Error.
func ldrDiffGuard(diff string) []string {
	var errs []string
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ "):
		case strings.HasPrefix(l, "+") && strings.Contains(l, "t.Skip"):
			errs = append(errs, "adds a t.Skip: "+l)
		case strings.HasPrefix(l, "-") && regexp.MustCompile(`^-\s*func Test`).MatchString(l):
			errs = append(errs, "removes a func Test line: "+l)
		case strings.HasPrefix(l, "-") && (strings.Contains(l, "t.Fatal") || strings.Contains(l, "t.Error")):
			errs = append(errs, "removes a t.Fatal or t.Error line: "+l)
		}
	}
	return errs
}

var ldrLaneRecordRe = regexp.MustCompile(`(^|/)evidence/runs/|(^|/)(win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z|(^|/)(lanerun|lockbusy|lockturn|lanebase)-`)

// ldrLaneFiles: no lane record, no lockbusy- or lockturn- log and nothing
// under tools/harness-gate/lanes/.
func ldrLaneFiles(names []string) []string {
	var errs []string
	for _, n := range names {
		switch {
		case strings.HasPrefix(n, "tools/harness-gate/lanes/"):
			errs = append(errs, n+": under tools/harness-gate/lanes/")
		case ldrLaneRecordRe.MatchString(n):
			errs = append(errs, n+": a lane record or lane log")
		}
	}
	return errs
}

// ldrLimits checks the three-dot name list against P-178 (2) Limits.
func ldrLimits(names []string, block string) []string {
	errs := ldrLaneFiles(names)
	named := regexp.MustCompile(`(?i)\bcause\b`).MatchString(block) && regexp.MustCompile(`(?i)\bregression test\b`).MatchString(block)
	for _, n := range names {
		dir, base := path.Dir(n), path.Base(n)
		switch {
		case strings.HasPrefix(n, "tools/harness-gate/lanes/") || ldrLaneRecordRe.MatchString(n):
		case strings.HasPrefix(n, "tools/harness-gate/") && (base == "gates.go" || base == "coverage.go"):
			errs = append(errs, n+": a gate file")
		case strings.HasSuffix(n, ".golden"):
			errs = append(errs, n+": a golden file")
		case strings.HasPrefix(n, "src/harness/internal/testkit/vendorlog/"):
		case strings.HasSuffix(n, "_test.go") && (strings.HasPrefix(n, "tools/harness-gate/") || dir == ldrPaths[1]):
		case (dir == ldrPaths[0] || dir == ldrPaths[1]) && strings.HasSuffix(n, ".go"):
			if !named || !strings.Contains(block, base) {
				errs = append(errs, n+": a production file the Repairs (P-178) block does not name with a cause and a regression test")
			}
		default:
			errs = append(errs, n+": outside P-178 (2) Limits")
		}
	}
	return errs
}

// ---- the Repairs (P-178) block ----

const ldrStamp = `\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z`

var (
	ldrLookRe    = regexp.MustCompile(`^lookup: (.+) at (` + ldrStamp + `)$`)
	ldrPidRe     = regexp.MustCompile(`^holder lanerun pid (\d+) --log (\S+)$`)
	ldrRunHdrRe  = regexp.MustCompile("^\\*(Windows|WSL)\\b.*\\(ii\\)")
	ldrTableRe   = regexp.MustCompile("^\\*\\*(Windows|WSL)\\b.*\\bhead `([0-9a-f]{40})`")
	ldrBatchRe   = regexp.MustCompile("^\\*\\*Batch on `([0-9a-f]{7,40})`, launched (" + ldrStamp + ") by `([^`]+)`")
	ldrOrigRe    = regexp.MustCompile("^\\*\\*The two original runs of `([0-9a-f]{7,40})`")
	ldrOrigItem  = regexp.MustCompile(`^- (Windows|WSL):\s*$`)
	ldrHeadRe    = regexp.MustCompile("(?m)^\\s*- head: `([0-9a-f]{40})`")
	ldrStartRe   = regexp.MustCompile("\\bStart `([^`]+)`")
	ldrEndRe     = regexp.MustCompile("\\bStart `[^`]+`, end `([^`]+)`")
	ldrExitRe    = regexp.MustCompile("\\bStart `[^`]+`, end `[^`]+`, exit (-?\\d+)")
	ldrNRe       = regexp.MustCompile(`\bn = (\d+)\b`)
	ldrGatedCRe  = regexp.MustCompile("(?i)\\bgated commit(?: is)?:? `([0-9a-f]{7,40})`")
	ldrGatedLRe  = regexp.MustCompile(`^gated: ([0-9a-f]+) \(iter (\d+)\); proof head: ([0-9a-f]+); ordering only \(P-183 \(2\)\)$`)
	ldrKeptRe    = regexp.MustCompile("`([\\w.-]+\\.log)`(?:,|:) (?:`LastWriteTimeUtc` )?(" + ldrStamp + "), (\\d+) bytes, (?:SHA-256 )?`([0-9a-f]{64})`")
	ldrKeptRefRe = regexp.MustCompile(`same (?:\w+ )?logs as (Windows|WSL) \(ii\), with stamps ((?:\d\d:\d\d:\d\d(?:\.\d+)?Z(?:,? and |, )?)+)`)
	ldrOutRe     = regexp.MustCompile(`P-183 \(3\) \(([a-e][12]?)\)`)
	ldrClockRe   = regexp.MustCompile(`\d\d:\d\d:\d\d(?:\.\d+)?Z`)
	// What P-183 (4) says no superseded run is followed by.
	ldrFollowRe = regexp.MustCompile(`(?i)\b(remake|replacement|plan gap|follow-up moved)\b`)
)

type ldrLook struct {
	stamp  time.Time
	holder string // "pid log", "" when no holder
}

type ldrKept struct {
	name  string
	n     int
	stamp time.Time
}

type ldrRun struct {
	host, label, head, om, base string
	startText                   string
	start, end                  time.Time
	exit                        int
	hasExit                     bool
	n                           int
	kept                        []ldrKept
	keptRef                     string
	keptRefClocks               []string
	gated, gatedLine            string
	startLook, endLook          *ldrLook
	holders                     []ldrLook
	absent, assessed, sup       []string
	sampled, boundary           []string
	noHolder                    bool
	outcomes                    []string
	fence                       []string
	diff                        []string
	original, superseded        bool
	text                        string
	errs                        []string
}

type ldrRow struct {
	step, cmd, last string
	exit            int
}

type ldrTable struct {
	host, head string
	rows       []ldrRow
}

type ldrProof struct {
	block, aPart                       string
	batchHead, batchStamp, batchScript string
	batchText, origHead                string
	runs                               []*ldrRun
	tables                             []ldrTable
	carried                            [][3]string
	moved                              []ldrMoved
	planGap                            bool
}

// ldrSection returns the part of text from the heading line starting with
// prefix to the next heading of its level or above, outside fences.
func ldrSection(text, prefix string) (string, bool) {
	level := len(prefix) - len(strings.TrimLeft(prefix, "#"))
	var out []string
	in, fenced := false, false
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		}
		if !fenced && !in && strings.HasPrefix(l, prefix) {
			in = true
		} else if !fenced && in {
			if k := len(l) - len(strings.TrimLeft(l, "#")); k > 0 && k <= level && strings.HasPrefix(l[k:], " ") {
				break
			}
		}
		if in {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n"), in
}

// ldrBlocks splits a section at column-0 lines starting with "*".
func ldrBlocks(text string) []string {
	var bs []string
	cur, fenced := []string(nil), false
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(l, "*") && cur != nil {
			bs, cur = append(bs, strings.Join(cur, "\n")), nil
		}
		if strings.HasPrefix(l, "*") || cur != nil {
			cur = append(cur, l)
		}
	}
	if cur != nil {
		bs = append(bs, strings.Join(cur, "\n"))
	}
	return bs
}

// ldrFence returns the fence on the first non-empty line after a line holding marker.
func ldrFence(lines []string, marker string) []string {
	for i, l := range lines {
		if !strings.Contains(l, marker) {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" {
				continue
			}
			if !strings.HasPrefix(t, "```") {
				break
			}
			var body []string
			for k := j + 1; k < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[k]), "```"); k++ {
				body = append(body, strings.TrimSpace(lines[k]))
			}
			return body
		}
	}
	return nil
}

func ldrFences(lines []string) []string {
	var out []string
	fenced := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fenced = !fenced
		} else if fenced {
			out = append(out, t)
		}
	}
	return out
}

func ldrQuoted(text, prefix string) []string {
	var out []string
	for _, m := range regexp.MustCompile("`("+regexp.QuoteMeta(prefix)+"[^`]*)`").FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

func ldrParseLook(l string) (ldrLook, bool) {
	m := ldrLookRe.FindStringSubmatch(strings.TrimSpace(l))
	if m == nil {
		return ldrLook{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, m[2])
	if err != nil {
		return ldrLook{}, false
	}
	h := m[1]
	if h == "no holder" {
		h = ""
	} else if p := ldrPidRe.FindStringSubmatch(h); p != nil {
		h = p[1] + " " + p[2]
	}
	return ldrLook{ts, h}, true
}

func ldrHolderName(s string) string { return strings.Join(strings.Fields(s), " ") }

func ldrParseRun(host, label, text string) *ldrRun {
	r := &ldrRun{host: host, label: label, text: text, exit: -1, n: -1}
	lines := strings.Split(text, "\n")
	bad := func(f string, a ...any) { r.errs = append(r.errs, fmt.Sprintf(f, a...)) }
	if m := ldrHeadRe.FindStringSubmatch(text); m != nil {
		r.head = m[1]
	}
	if q := ldrQuoted(text, "origin/main: "); len(q) > 0 {
		r.om = strings.TrimPrefix(q[0], "origin/main: ")
	}
	if q := ldrQuoted(text, "base: "); len(q) > 0 {
		r.base = strings.TrimPrefix(q[0], "base: ")
	}
	stamp := func(s string) time.Time {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			bad("stamp %q: %v", s, err)
		}
		return t
	}
	if m := ldrStartRe.FindStringSubmatch(text); m != nil {
		r.startText, r.start = m[1], stamp(m[1])
	}
	if m := ldrEndRe.FindStringSubmatch(text); m != nil {
		r.end = stamp(m[1])
	}
	if m := ldrExitRe.FindStringSubmatch(text); m != nil {
		r.exit, _ = strconv.Atoi(m[1])
		r.hasExit = true
	}
	for _, g := range ldrQuoted(text, "gated: ") {
		r.gatedLine = g
		if m := ldrGatedLRe.FindStringSubmatch(g); m != nil {
			r.n, _ = strconv.Atoi(m[2])
		}
	}
	if m := ldrNRe.FindStringSubmatch(text); m != nil {
		r.n, _ = strconv.Atoi(m[1])
	}
	if m := ldrGatedCRe.FindStringSubmatch(text); m != nil {
		r.gated = m[1]
	}
	for _, m := range ldrKeptRe.FindAllStringSubmatch(text, -1) {
		k := ldrKept{name: m[1], n: -1, stamp: stamp(m[2])}
		if p := regexp.MustCompile(`^(?:build|test)-(\d+)-`).FindStringSubmatch(k.name); p != nil {
			k.n, _ = strconv.Atoi(p[1])
		}
		r.kept = append(r.kept, k)
	}
	if m := ldrKeptRefRe.FindStringSubmatch(text); m != nil && len(r.kept) == 0 {
		r.keptRef, r.keptRefClocks = m[1], ldrClockRe.FindAllString(m[2], -1)
	}
	seenStart, seenEnd := false, false
	for _, l := range ldrFence(lines, "Own lookups") {
		switch {
		case strings.HasPrefix(l, "start: "):
			seenStart = true
			if s := stamp(strings.TrimPrefix(l, "start: ")); !s.Equal(r.start) {
				bad("its log's start %s is not its Start stamp", l)
			}
		case strings.HasPrefix(l, "end: "):
			seenEnd = true
			if s := stamp(strings.TrimPrefix(l, "end: ")); !s.Equal(r.end) {
				bad("its log's end %s is not its end stamp", l)
			}
		case strings.HasPrefix(l, "exit: ") && r.hasExit && strings.TrimPrefix(l, "exit: ") != strconv.Itoa(r.exit):
			bad("its log's %s is not its exit %d", l, r.exit)
		default:
			if lk, ok := ldrParseLook(l); ok && !seenStart {
				r.startLook = &lk
			} else if ok && seenEnd && r.endLook == nil {
				r.endLook = &lk
			}
		}
	}
	for _, l := range ldrFence(lines, "Holder log") {
		if lk, ok := ldrParseLook(l); ok {
			r.holders = append(r.holders, lk)
		} else {
			bad("holder-log line %q is no lookup line", l)
		}
	}
	for _, a := range ldrQuoted(text, "absent: ") {
		r.absent = append(r.absent, strings.TrimPrefix(a, "absent: "))
	}
	r.assessed = ldrQuoted(text, "assessed: ")
	r.sup = ldrQuoted(text, "superseded: ")
	for _, h := range ldrQuoted(text, "holder sampled during the run: ") {
		r.sampled = append(r.sampled, ldrHolderName(strings.TrimPrefix(h, "holder sampled during the run: ")))
	}
	for _, h := range ldrQuoted(text, "holder at a boundary only: ") {
		r.boundary = append(r.boundary, ldrHolderName(strings.TrimPrefix(h, "holder at a boundary only: ")))
	}
	r.noHolder = strings.Contains(text, "`no holder sampled during the run`")
	for _, m := range ldrOutRe.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(r.outcomes, m[1]) {
			r.outcomes = append(r.outcomes, m[1])
		}
	}
	r.fence = ldrFences(lines)
	return r
}

func ldrParseOriginals(head, text string) []*ldrRun {
	var shared []string
	var hosts []string
	items := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(text, "\n")[1:] {
		if m := ldrOrigItem.FindStringSubmatch(l); m != nil {
			cur = m[1]
			hosts = append(hosts, cur)
			continue
		}
		if strings.HasPrefix(l, "- ") {
			cur = ""
		}
		if cur != "" {
			items[cur] = append(items[cur], l)
		} else {
			shared = append(shared, l)
		}
	}
	var runs []*ldrRun
	for _, h := range hosts {
		r := ldrParseRun(h, "", strings.Join(append(append([]string{}, shared...), items[h]...), "\n"))
		r.text = strings.Join(items[h], "\n")
		r.head, r.original = head, true
		runs = append(runs, r)
	}
	return runs
}

func ldrParseTable(host, head, text string) ldrTable {
	t := ldrTable{host: host, head: head}
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(l, "| (") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
		if len(cells) != 5 {
			continue
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		row := ldrRow{step: cells[0], cmd: strings.Trim(cells[1], "`"), last: cells[3], exit: -1}
		if n, err := strconv.Atoi(cells[4]); err == nil {
			row.exit = n
		}
		t.rows = append(t.rows, row)
	}
	return t
}

// ldrParse reads the PR description's Repairs (P-178) block.
func ldrParse(body string) (*ldrProof, error) {
	block, ok := ldrSection(body, "## Repairs (P-178)")
	if !ok {
		return nil, fmt.Errorf("the PR description has no Repairs (P-178) block")
	}
	p := &ldrProof{block: block}
	p.aPart, _ = ldrSection(block, "### (a)")
	proof, ok := ldrSection(block, "### Proof")
	if !ok {
		return nil, fmt.Errorf("the Repairs (P-178) block has no Proof part")
	}
	for _, b := range ldrBlocks(proof) {
		first, _, _ := strings.Cut(b, "\n")
		if m := ldrBatchRe.FindStringSubmatch(first); m != nil {
			p.batchHead, p.batchStamp, p.batchScript, p.batchText = m[1], m[2], m[3], b
		} else if m := ldrOrigRe.FindStringSubmatch(first); m != nil {
			p.origHead = m[1]
			p.runs = append(p.runs, ldrParseOriginals(m[1], b)...)
		} else if m := ldrRunHdrRe.FindStringSubmatch(first); m != nil && !strings.HasPrefix(first, "**") {
			label := ""
			for _, l := range []string{"replacement", "remake"} {
				if strings.Contains(strings.ToLower(first), l) {
					label = l
				}
			}
			p.runs = append(p.runs, ldrParseRun(m[1], label, b))
		} else if m := ldrTableRe.FindStringSubmatch(first); m != nil {
			p.tables = append(p.tables, ldrParseTable(m[1], m[2], b))
		}
	}
	for _, c := range ldrQuoted(block, "carried: ") {
		if m := regexp.MustCompile(`^carried: (\w+) runs of ([0-9a-f]{7,40}) to ([0-9a-f]{7,40}); one proof tree \(P-183 \(5\)\)$`).FindStringSubmatch(c); m != nil {
			p.carried = append(p.carried, [3]string{m[1], m[2], m[3]})
		} else {
			p.carried = append(p.carried, [3]string{c, "", ""})
		}
	}
	for _, c := range ldrQuoted(block, "follow-up moved: ") {
		p.moved = append(p.moved, ldrParseMoved(c))
	}
	p.planGap = regexp.MustCompile(`(?i)\bplan gap\b`).MatchString(block)
	// A run quoting another run's kept logs takes them when its stamps agree.
	for _, r := range p.runs {
		if r.keptRef == "" {
			continue
		}
		for _, o := range p.runs {
			if o != r && !o.original && o.host == r.keptRef && o.head == r.head && len(o.kept) > 0 {
				var clocks []string
				for _, k := range o.kept {
					clocks = append(clocks, k.stamp.UTC().Format("15:04:05.999999999Z"))
				}
				if slices.Equal(clocks, r.keptRefClocks) {
					r.kept = o.kept
				} else {
					r.errs = append(r.errs, fmt.Sprintf("its kept logs' stamps %v are not %s (ii)'s %v", r.keptRefClocks, o.host, clocks))
				}
			}
		}
		if len(r.kept) == 0 && len(r.errs) == 0 {
			r.errs = append(r.errs, fmt.Sprintf("it quotes %s (ii)'s kept logs, which the block does not list on its head", r.keptRef))
		}
	}
	if len(p.runs) == 0 {
		return nil, fmt.Errorf("the Proof part quotes no self run")
	}
	return p, nil
}

// ---- P-183's checks ----

// ldrRepo is the git the checks read; ldrGit runs it, the unit tests fake it.
type ldrRepo interface {
	full(rev string) (string, error)
	ancestor(a, b string) (bool, error) // a is b or an ancestor of it
	firstChild(c string) (string, error)
	sameTree(a, b string) (bool, string, error)
	mergeBase(a, b string) (string, error)
	names(base, head string) ([]string, error)
	funcIn(head, name string, files []string) (bool, error)
}

type ldrGit struct{ s *ldrSuite }

func (g ldrGit) full(rev string) (string, error) {
	out, err := g.s.git("rev-parse", "--verify", "-q", rev+"^{commit}")
	return strings.TrimSpace(out), err
}

func (g ldrGit) ancestor(a, b string) (bool, error) {
	code, _, err := g.s.gitCode("merge-base", "--is-ancestor", a, b)
	return code == 0, err
}

func (g ldrGit) firstChild(c string) (string, error) {
	out, err := g.s.git("rev-list", "--first-parent", "--reverse", c+".."+g.s.head)
	ls := fsdLines(out)
	if err != nil || len(ls) == 0 {
		return "", err
	}
	return strings.TrimSpace(ls[0]), nil
}

func (g ldrGit) sameTree(a, b string) (bool, string, error) {
	out, err := g.s.git("rev-parse", a+"^{tree}", b+"^{tree}")
	ls := fsdLines(out)
	if err != nil || len(ls) != 2 {
		return false, out, fmt.Errorf("git rev-parse %s^{tree} %s^{tree}: %v %q", a, b, err, out)
	}
	return ls[0] == ls[1], strings.Join(ls, " "), nil
}

func (g ldrGit) mergeBase(a, b string) (string, error) {
	out, err := g.s.git("merge-base", a, b)
	return strings.TrimSpace(out), err
}

func (g ldrGit) names(base, head string) ([]string, error) {
	out, err := g.s.git("diff", "--name-only", base, head)
	return fsdLines(out), err
}

func (g ldrGit) funcIn(head, name string, files []string) (bool, error) {
	var gofiles []string
	for _, f := range files {
		if strings.HasSuffix(f, ".go") {
			gofiles = append(gofiles, f)
		}
	}
	if len(gofiles) == 0 {
		return false, nil
	}
	code, _, err := g.s.gitCode(append([]string{"grep", "-q", "-E", `^func ` + regexp.QuoteMeta(name) + `\(`, head, "--"}, gofiles...)...)
	return code == 0, err
}

func ldrShort(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

func ldrName(r *ldrRun) string {
	n := r.host + " run of " + ldrShort(r.head)
	if r.original {
		n = "original " + n
	}
	if r.label != "" {
		n += " (" + r.label + ")"
	}
	return n
}

func ldrHasAbsent(r *ldrRun, item string) bool {
	return slices.ContainsFunc(r.absent, func(a string) bool { return strings.HasPrefix(a, item) })
}

// ldrEvidence lists the P-183 evidence checks a run fails; none means judged.
func ldrEvidence(r *ldrRun) []string {
	var f []string
	if r.start.IsZero() || r.end.IsZero() {
		f = append(f, "no start or end stamp")
	}
	if len(r.kept) == 0 {
		f = append(f, "no kept log of n")
	}
	for _, k := range r.kept {
		if r.start.IsZero() || !k.stamp.Before(r.start) {
			f = append(f, fmt.Sprintf("kept log %s written %s, not before the start", k.name, k.stamp.Format(time.RFC3339Nano)))
		}
	}
	if r.startLook == nil || r.start.IsZero() || r.startLook.stamp.After(r.start) {
		f = append(f, "no own start lookup at or before the start")
	}
	if r.endLook == nil || r.end.IsZero() || r.endLook.stamp.Before(r.end) {
		f = append(f, "no own end lookup at or after the end")
	}
	if !ldrHoldersComplete(r) {
		f = append(f, "holder-log lines do not bracket the run with no gap over 90 s")
	}
	for _, a := range r.absent {
		f = append(f, "absent: "+a)
	}
	return f
}

func ldrHoldersComplete(r *ldrRun) bool {
	hs := r.holders
	if len(hs) == 0 || r.start.IsZero() || r.end.IsZero() || hs[0].stamp.After(r.start) || hs[len(hs)-1].stamp.Before(r.end) {
		return false
	}
	for i := 1; i < len(hs); i++ {
		if d := hs[i].stamp.Sub(hs[i-1].stamp); d < 0 || d > ldrGap {
			return false
		}
	}
	return true
}

// ldrHolderCheck: each holder named by the holder-log lines or the run's own
// lookups is quoted in its class, by stamps alone.
func ldrHolderCheck(r *ldrRun) []string {
	var errs []string
	if r.start.IsZero() || r.end.IsZero() {
		if len(r.sampled)+len(r.boundary) > 0 || r.noHolder {
			errs = append(errs, ldrName(r)+": holder classes with no start or end stamp")
		}
		return errs
	}
	in, all := map[string]bool{}, map[string]bool{}
	for _, h := range r.holders {
		if h.holder != "" {
			all[h.holder] = true
			if h.stamp.After(r.start) && h.stamp.Before(r.end) {
				in[h.holder] = true
			}
		}
	}
	for _, l := range []*ldrLook{r.startLook, r.endLook} {
		if l != nil && l.holder != "" {
			all[l.holder] = true
		}
	}
	var wantIn, wantEdge []string
	for h := range all {
		if in[h] {
			wantIn = append(wantIn, h)
		} else {
			wantEdge = append(wantEdge, h)
		}
	}
	gotIn, gotEdge := slices.Clone(r.sampled), slices.Clone(r.boundary)
	for _, s := range [][]string{wantIn, wantEdge, gotIn, gotEdge} {
		slices.Sort(s)
	}
	if !slices.Equal(gotIn, wantIn) {
		errs = append(errs, fmt.Sprintf("%s: holder sampled during the run lines %q, its stamps give %q", ldrName(r), gotIn, wantIn))
	}
	if !slices.Equal(gotEdge, wantEdge) {
		errs = append(errs, fmt.Sprintf("%s: holder at a boundary only lines %q, its stamps give %q", ldrName(r), gotEdge, wantEdge))
	}
	if want := ldrHoldersComplete(r) && len(wantIn) == 0; r.noHolder != want {
		errs = append(errs, fmt.Sprintf("%s: a no holder sampled during the run line is %v, its holder-log lines give %v", ldrName(r), r.noHolder, want))
	}
	return errs
}

var (
	ldrRunningRe = regexp.MustCompile(`^([A-Za-z_]\w*)(?:/\S*)? \([^)]*\)$`)
	ldrCompileRe = regexp.MustCompile(`^(?:vet: )?\S+\.go:\d+:\d+: `)
)

// ldrNamed returns the top-level tests a failed run names, and whether it
// failed outside any test.
func ldrNamed(fence []string) (named []string, outside bool) {
	timedOut, running, panicked := false, false, false
	add := func(n string) {
		n, _, _ = strings.Cut(n, "/")
		if !slices.Contains(named, n) {
			named = append(named, n)
		}
	}
	for _, t := range fence {
		switch {
		case strings.HasPrefix(t, "--- FAIL: "):
			if f := strings.Fields(t); len(f) > 2 {
				add(f[2])
			}
		case strings.HasPrefix(t, "panic: test timed out"):
			timedOut = true
		case timedOut && t == "running tests:":
			running = true
		case running && ldrRunningRe.MatchString(t):
			add(ldrRunningRe.FindStringSubmatch(t)[1])
		default:
			running = false
			if strings.Contains(t, "[build failed]") || strings.Contains(t, "[setup failed]") || ldrCompileRe.MatchString(t) {
				outside = true
			}
			if strings.HasPrefix(t, "panic: ") {
				panicked = true
			}
		}
	}
	return named, outside || (panicked && len(named) == 0)
}

// ldrOutcome gives a judged run's one P-183 (3) outcome; first says it is the
// first judged run on its host and head settled (c) or (d).
func ldrOutcome(r *ldrRun, inDiff func(string) (bool, error), first bool) (string, error) {
	if r.exit == 0 {
		return "a", nil
	}
	named, outside := ldrNamed(r.fence)
	for _, n := range named {
		ok, err := inDiff(n)
		if err != nil {
			return "", err
		}
		if ok {
			return "b", nil
		}
	}
	if outside || len(named) == 0 {
		for _, l := range r.fence {
			for _, f := range r.diff {
				if strings.Contains(l, path.Base(f)) {
					return "e1", nil
				}
			}
		}
		return "e2", nil
	}
	if first {
		return "c", nil
	}
	return "d", nil
}

// ldrResolve makes heads and gated commits full hashes, reads each run's own
// diff and settles which original runs P-183 (4) supersedes.
func ldrResolve(p *ldrProof, g ldrRepo) error {
	for _, r := range p.runs {
		if r.head == "" {
			continue
		}
		h, err := g.full(r.head)
		if err != nil {
			return fmt.Errorf("%s: %v", ldrName(r), err)
		}
		r.head = h
		if r.gated != "" {
			if r.gated, err = g.full(r.gated); err != nil {
				return err
			}
		}
		if r.base != "" {
			if r.diff, err = g.names(r.base, r.head); err != nil {
				return err
			}
		}
	}
	for _, r := range p.runs {
		if !r.original || len(ldrEvidence(r)) == 0 {
			continue
		}
		// Only a run its header labels a remake remakes it; ldrOutcomeCheck
		// rejects an unlabelled later run on the same host and head.
		remade := slices.ContainsFunc(p.runs, func(o *ldrRun) bool {
			return o != r && !o.original && o.label == "remake" && o.host == r.host && o.head == r.head
		})
		child, err := g.firstChild(r.head)
		if err != nil {
			return err
		}
		r.superseded = !remade && child != ""
	}
	return nil
}

// ldrAPart: (a) holds the P-183 (1) line and its one start lookup, and no
// second reproduction self run, holder log or ordering evidence.
func ldrAPart(a string) []string {
	var errs []string
	if a == "" {
		return []string{"the Repairs (P-178) block has no (a) part"}
	}
	if !slices.ContainsFunc(strings.Split(a, "\n"), func(l string) bool {
		return strings.TrimPrefix(strings.TrimSpace(l), "- ") == ldrP1831
	}) {
		errs = append(errs, "(a) has no line "+ldrP1831)
	}
	if looks := regexp.MustCompile(`lookup: [^`+"`"+`\n]*`).FindAllString(a, -1); len(looks) != 1 || looks[0] != ldrP1831Lookup {
		errs = append(errs, fmt.Sprintf("(a)'s lookups are %q, want the one start lookup %q", looks, ldrP1831Lookup))
	}
	if n := strings.Count(a, "DSH_GATE_SELF=1"); n != 1 {
		errs = append(errs, fmt.Sprintf("(a) quotes %d self gate commands, want its one reproduction run", n))
	}
	for _, w := range []string{"Holder log", "holder sampled", "holder at a boundary", "gated:", "gated commit", "LastWriteTimeUtc", "Kept logs", "ordering only"} {
		if strings.Contains(a, w) {
			errs = append(errs, fmt.Sprintf("(a) quotes holder log or ordering evidence (%q)", w))
		}
	}
	return errs
}

// ldrStatements: no held line, no waiting.json declaration, no "no holder
// during the run" line and no claim that a head passed Forge's gates.
func ldrStatements(block string) []string {
	var errs []string
	for re, what := range map[string]string{
		`(?i)\bheld:`:              "a held: line",
		`waiting\.json`:            "a .forge/waiting.json declaration",
		`no holder during the run`: `a "no holder during the run" line`,
		`(?i)\bpass(?:ed|es)? (?:all of )?Forge's (?:test )?gates|Forge's (?:test )?gates? pass(?:ed)?`: "a claim that a head passed Forge's gates",
	} {
		if regexp.MustCompile(re).MatchString(block) {
			errs = append(errs, "the Repairs (P-178) block holds "+what)
		}
	}
	return errs
}

// ldrHeadsCheck: each run quotes every item or its absent line, its head is a
// branch commit on the first-parent chain, its origin/main an ancestor of
// origin/main and its base their merge base.
func ldrHeadsCheck(p *ldrProof, g ldrRepo, log map[string]string, fp map[string]bool) []string {
	var errs []string
	for _, r := range p.runs {
		n := ldrName(r)
		for _, e := range r.errs {
			errs = append(errs, n+": "+e)
		}
		for item, ok := range map[string]bool{
			"origin/main": r.om != "", "base": r.base != "", "start stamp": !r.start.IsZero(), "end stamp": !r.end.IsZero(),
			"exit code": r.hasExit, "kept logs": len(r.kept) > 0, "gated commit": r.gated != "",
			"own start lookup": r.startLook != nil, "own end lookup": r.endLook != nil, "holder-log lines": len(r.holders) > 0,
		} {
			if !ok && !ldrHasAbsent(r, item) {
				errs = append(errs, fmt.Sprintf("%s: no %s and no absent: %s line", n, item, item))
			}
		}
		if r.head == "" {
			errs = append(errs, n+": names no head")
			continue
		}
		if _, ok := log[r.head]; !ok || !fp[r.head] {
			errs = append(errs, fmt.Sprintf("%s: head %s is not a branch commit on the first-parent chain", n, r.head))
		}
		if r.om == "" {
			continue
		}
		if ok, err := g.ancestor(r.om, "origin/main"); err != nil || !ok {
			errs = append(errs, fmt.Sprintf("%s: origin/main %s is no ancestor of origin/main (%v)", n, r.om, err))
		}
		if mb, err := g.mergeBase(r.om, r.head); err != nil || mb != r.base {
			errs = append(errs, fmt.Sprintf("%s: git merge-base %s %s prints %s, its base is %s (%v)", n, ldrShort(r.om), ldrShort(r.head), mb, r.base, err))
		}
	}
	return errs
}

// ldrGatedCheck: n's gated commit is a forge iteration commit at or before
// the head, with the gated line exactly when it is not the head.
func ldrGatedCheck(p *ldrProof, g ldrRepo, log map[string]string) []string {
	var errs []string
	for _, r := range p.runs {
		n := ldrName(r)
		for _, k := range r.kept {
			if k.n != r.n {
				errs = append(errs, fmt.Sprintf("%s: kept log %s is not of n = %d", n, k.name, r.n))
			}
		}
		if r.gated == "" || r.head == "" {
			continue
		}
		subj, ok := log[r.gated]
		if !ok || !strings.HasPrefix(subj, "forge[") || !strings.Contains(subj, fmt.Sprintf("iter %d:", r.n)) {
			errs = append(errs, fmt.Sprintf("%s: gated commit %s (%q) is no forge iteration %d commit of the branch", n, ldrShort(r.gated), subj, r.n))
		}
		if ok, err := g.ancestor(r.gated, r.head); err != nil || !ok {
			errs = append(errs, fmt.Sprintf("%s: gated commit %s is not its head or an ancestor of it", n, ldrShort(r.gated)))
		}
		want := ""
		if r.gated != r.head {
			want = fmt.Sprintf("gated: %s (iter %d); proof head: %s; ordering only (P-183 (2))", ldrShort(r.gated), r.n, ldrShort(r.head))
		}
		if r.gatedLine != want {
			errs = append(errs, fmt.Sprintf("%s: gated line %q, want %q", n, r.gatedLine, want))
		}
	}
	return errs
}

// ldrOriginalsCheck: P-183 (4)'s two original runs of the batch.
func ldrOriginalsCheck(p *ldrProof, g ldrRepo) []string {
	var errs []string
	if p.origHead == "" || p.batchStamp != ldrBatchStamp || path.Base(strings.ReplaceAll(p.batchScript, `\`, "/")) != ldrBatchScript {
		errs = append(errs, fmt.Sprintf("the block records no batch launched %s by %s with its original runs (got %q, %q, %q)", ldrBatchStamp, ldrBatchScript, p.batchStamp, p.batchScript, p.origHead))
	}
	if bh, err := g.full(p.batchHead); p.batchHead == "" || err != nil || !strings.HasPrefix(bh, p.origHead) {
		errs = append(errs, fmt.Sprintf("the batch's head %s is not the original runs' %s", p.batchHead, p.origHead))
	}
	if !strings.Contains(p.batchText, "Disclosure") || !strings.Contains(p.batchText, "two lookups") || !strings.Contains(p.batchText, "ed7e2ae-win") {
		errs = append(errs, "the launch's two-lookup wait and holder ed7e2ae-win are not quoted as a disclosure")
	}
	var hosts []string
	nAssessed, nSup := 0, 0
	for _, r := range p.runs {
		if !r.original {
			if len(r.assessed)+len(r.sup) > 0 {
				errs = append(errs, ldrName(r)+": carries an assessed or superseded line")
			}
			continue
		}
		n := ldrName(r)
		hosts = append(hosts, r.host)
		nAssessed, nSup = nAssessed+len(r.assessed), nSup+len(r.sup)
		if r.startText == ldrBatchStamp {
			errs = append(errs, n+": quoted with the batch launch stamp as its start")
		}
		if r.start.IsZero() && !ldrHasAbsent(r, "start stamp") || r.end.IsZero() && !ldrHasAbsent(r, "end stamp") {
			errs = append(errs, n+": no start or end stamp from its log and no absent line for it")
		}
		started, verdict := "unknown", "judged"
		if !r.start.IsZero() {
			started = r.startText
		}
		if len(ldrEvidence(r)) > 0 {
			verdict = "not judged"
		}
		want := fmt.Sprintf("assessed: %s run of %s, batch launched %s, started %s: %s (P-183 (4))", r.host, p.origHead, ldrBatchStamp, started, verdict)
		if !slices.Equal(r.assessed, []string{want}) {
			errs = append(errs, fmt.Sprintf("%s: assessed lines %q, want %q", n, r.assessed, want))
		}
		var wantSup []string
		if r.superseded {
			child, err := g.firstChild(r.head)
			if err != nil {
				errs = append(errs, err.Error())
			}
			wantSup = []string{fmt.Sprintf("superseded: %s run of %s, batch launched %s, by %s (P-183 (4))", r.host, p.origHead, ldrBatchStamp, child)}
		}
		if !slices.Equal(r.sup, wantSup) {
			errs = append(errs, fmt.Sprintf("%s: superseded lines %q, want %q", n, r.sup, wantSup))
		}
	}
	slices.Sort(hosts)
	if !slices.Equal(hosts, []string{"WSL", "Windows"}) {
		errs = append(errs, fmt.Sprintf("the original runs are on %v, want one Windows and one WSL run", hosts))
	}
	if strings.Count(p.block, "`assessed: ") != nAssessed || strings.Count(p.block, "`superseded: ") != nSup {
		errs = append(errs, "an assessed or superseded line outside the two original runs")
	}
	return errs
}

// ldrJudgeCheck: every other run is listed judged exactly when its evidence
// checks hold, with its holders in their classes; each table's (ii) row has
// its run.
func ldrJudgeCheck(p *ldrProof) []string {
	var errs []string
	for _, t := range p.tables {
		for _, row := range t.rows {
			if row.step == "(ii)" && !slices.ContainsFunc(p.runs, func(r *ldrRun) bool { return !r.original && r.host == t.host && r.head == t.head }) {
				errs = append(errs, fmt.Sprintf("the %s (ii) run on %s has no self run quotation", t.host, ldrShort(t.head)))
			}
		}
	}
	for _, r := range p.runs {
		if r.superseded {
			continue
		}
		errs = append(errs, ldrHolderCheck(r)...)
		if r.original {
			continue
		}
		ev := ldrEvidence(r)
		lower := strings.ToLower(r.text)
		switch {
		case len(ev) > 0 && !strings.Contains(lower, "not judged"):
			errs = append(errs, fmt.Sprintf("%s: not listed as not judged though it fails: %s", ldrName(r), strings.Join(ev, "; ")))
		case len(ev) == 0 && (strings.Contains(lower, "not judged") || !strings.Contains(lower, "judged")):
			errs = append(errs, ldrName(r)+": its evidence checks hold but it is not listed as judged")
		case len(ev) == 0 && !r.hasExit:
			errs = append(errs, ldrName(r)+": judged with no exit code")
		}
	}
	return errs
}

// ldrOutcomeCheck: one P-183 (3) outcome per judged run, followed as P-183 (3)
// says, within one (c) replacement and one remake per host and head.
func ldrOutcomeCheck(p *ldrProof, g ldrRepo) []string {
	var errs []string
	groups, order := map[string][]*ldrRun{}, []string(nil)
	for _, r := range p.runs {
		if r.superseded {
			// P-183 (4): listed with no outcome; nothing follows from it.
			if len(r.outcomes) > 0 {
				errs = append(errs, fmt.Sprintf("%s: superseded but lists P-183 (3) outcomes %q", ldrName(r), r.outcomes))
			}
			if m := ldrFollowRe.FindString(r.text); m != "" {
				errs = append(errs, fmt.Sprintf("%s: superseded but names a %s following from it", ldrName(r), strings.ToLower(m)))
			}
			continue
		}
		if r.head == "" {
			continue
		}
		k := r.host + " " + r.head
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	errs = append(errs, ldrMovedCheck(p, g)...)
	// later: a run of host on a head after head; with outcome set, only on
	// the new head of a follow-up moved line of host and outcome from head.
	later := func(host, head, outcome string) bool {
		for _, o := range p.runs {
			if o.host != host || o.head == head || o.head == "" {
				continue
			}
			if outcome != "" && !slices.ContainsFunc(p.moved, func(m ldrMoved) bool {
				return m.ok && m.host == host && m.outcome == outcome && ldrSameHead(m.from, head) && ldrSameHead(m.to, o.head)
			}) {
				continue
			}
			if ok, err := g.ancestor(head, o.head); err == nil && ok {
				return true
			}
		}
		return false
	}
	for _, k := range order {
		rs := groups[k]
		host, head := rs[0].host, rs[0].head
		count := func(l string) int {
			return len(slices.DeleteFunc(slices.Clone(rs), func(r *ldrRun) bool { return r.label != l }))
		}
		if count("replacement") > 1 || count("remake") > 1 {
			errs = append(errs, fmt.Sprintf("%s on %s: more than one replacement or remake", host, ldrShort(head)))
		}
		settled, cSeen, notJudged := false, false, 0
		for i, r := range rs {
			n, after := ldrName(r), rs[i+1:]
			switch {
			case i > 0 && r.label == "":
				errs = append(errs, n+": a later run on its host and head that its header labels neither a replacement nor a remake")
			case r.label == "remake" && notJudged == 0:
				errs = append(errs, n+": labelled a remake with no earlier run not judged on its host and head")
			case r.label == "replacement" && !cSeen:
				errs = append(errs, n+": labelled a replacement with no earlier (c) run on its host and head")
			}
			if len(ldrEvidence(r)) > 0 {
				if notJudged++; notJudged == 1 {
					if !slices.ContainsFunc(after, func(a *ldrRun) bool { return a.label == "remake" }) && !later(host, head, "not judged") {
						errs = append(errs, n+": not judged, with neither its remake on that head nor a follow-up moved line")
					}
				} else if len(after) > 0 || later(host, head, "not judged") || !p.planGap {
					errs = append(errs, n+": a second run not judged on its host and head must end its runs there with the plan gap raised")
				}
				continue
			}
			out, err := ldrOutcome(r, func(t string) (bool, error) { return g.funcIn(r.head, t, r.diff) }, !settled)
			if err != nil {
				errs = append(errs, n+": "+err.Error())
				continue
			}
			settled = settled || out == "c" || out == "d"
			cSeen = cSeen || out == "c"
			if !slices.Equal(r.outcomes, []string{out}) {
				errs = append(errs, fmt.Sprintf("%s: lists P-183 (3) outcomes %q, its lines give (%s)", n, r.outcomes, out))
			}
			switch out {
			case "b", "e1":
				if !later(host, head, "") {
					errs = append(errs, fmt.Sprintf("%s: outcome (%s) with no later head on which its runs were made again", n, out))
				}
			case "c":
				child, _ := g.firstChild(head)
				if c := count("replacement"); c != 1 && !(c == 0 && child != "" && later(host, head, "(c)")) {
					errs = append(errs, n+": outcome (c) with neither one replacement nor a follow-up moved line")
				}
			case "d", "e2":
				if len(after) > 0 || !p.planGap {
					errs = append(errs, fmt.Sprintf("%s: outcome (%s) must end its runs on that host and head with the plan gap raised", n, out))
				}
			}
		}
	}
	return errs
}

// ldrMoved is a `follow-up moved: <host> <outcome> of <old head> to <new head>
// (P-183 (3))` line.
type ldrMoved struct {
	raw, host, outcome, from, to string
	ok                           bool
}

var ldrMovedRe = regexp.MustCompile(`^follow-up moved: (Windows|WSL) (\(c\)|not judged) of ([0-9a-f]{7,40}) to ([0-9a-f]{7,40}) \(P-183 \(3\)\)$`)

func ldrParseMoved(c string) ldrMoved {
	m := ldrMovedRe.FindStringSubmatch(c)
	if m == nil {
		return ldrMoved{raw: c}
	}
	return ldrMoved{raw: c, host: m[1], outcome: m[2], from: m[3], to: m[4], ok: true}
}

func ldrSameHead(a, b string) bool {
	return a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

// ldrMovedCheck: each follow-up moved line names a run of its host on its old
// head with its outcome, a commit after that head, and that host's runs on its
// new head, a later head than the old.
func ldrMovedCheck(p *ldrProof, g ldrRepo) []string {
	var errs []string
	for _, m := range p.moved {
		if !m.ok {
			errs = append(errs, fmt.Sprintf("%q: not a follow-up moved: <host> (c)|not judged of <old head> to <new head> (P-183 (3)) line", m.raw))
			continue
		}
		from := slices.IndexFunc(p.runs, func(r *ldrRun) bool {
			if r.superseded || r.host != m.host || !ldrSameHead(r.head, m.from) {
				return false
			}
			if m.outcome == "not judged" {
				return len(ldrEvidence(r)) > 0
			}
			return len(ldrEvidence(r)) == 0 && slices.Contains(r.outcomes, "c")
		})
		if from < 0 {
			errs = append(errs, fmt.Sprintf("%q: no %s run on %s is %s", m.raw, m.host, m.from, map[string]string{"(c)": "judged with outcome (c)", "not judged": "not judged"}[m.outcome]))
			continue
		}
		old := p.runs[from].head
		if child, err := g.firstChild(old); err != nil || child == "" {
			errs = append(errs, fmt.Sprintf("%q: no commit follows %s on the branch (%v)", m.raw, ldrShort(old), err))
		}
		if !slices.ContainsFunc(p.runs, func(o *ldrRun) bool {
			if o.host != m.host || o.head == old || !ldrSameHead(o.head, m.to) {
				return false
			}
			ok, err := g.ancestor(old, o.head)
			return err == nil && ok
		}) {
			errs = append(errs, fmt.Sprintf("%q: no %s run on %s, a head after %s", m.raw, m.host, m.to, ldrShort(old)))
		}
	}
	return errs
}

// ldrFinalCheck: each host has a judged exit 0 run at or after last, both on
// one proof tree, and every carried line names one tree.
func ldrFinalCheck(p *ldrProof, g ldrRepo, last string) []string {
	var errs []string
	qual := map[string]*ldrRun{}
	for _, r := range p.runs {
		if r.superseded || !r.hasExit || r.exit != 0 || r.head == "" || len(ldrEvidence(r)) > 0 {
			continue
		}
		if ok, err := g.ancestor(last, r.head); err == nil && ok {
			qual[r.host] = r
		}
	}
	for _, h := range ldrHosts {
		r := qual[h]
		if r == nil {
			errs = append(errs, fmt.Sprintf("%s has no judged exit 0 self run on a head at or after %s", h, ldrShort(last)))
			continue
		}
		if r.label != "" && !slices.ContainsFunc(p.runs, func(o *ldrRun) bool { return o != r && o.host == h && o.head == r.head && o.label == "" }) {
			errs = append(errs, ldrName(r)+": a new set of runs on a new tree carries a replacement or remake label")
		}
		fmt.Printf("    | %s: judged exit 0 self run on %s\n", h, ldrShort(r.head))
	}
	if a, b := qual["Windows"], qual["WSL"]; a != nil && b != nil {
		if same, out, err := g.sameTree(a.head, b.head); err != nil || !same {
			errs = append(errs, fmt.Sprintf("the hosts' qualifying runs are on two trees: %s (%v)", out, err))
		}
	}
	for _, c := range p.carried {
		if c[1] == "" {
			errs = append(errs, fmt.Sprintf("malformed carried line %q", c[0]))
			continue
		}
		if same, out, err := g.sameTree(c[1], c[2]); err != nil || !same {
			errs = append(errs, fmt.Sprintf("carried %s runs of %s to %s: trees %s (%v)", c[0], c[1], c[2], out, err))
		}
	}
	return errs
}

// ldrFourCheck: the last table of each host quotes steps with exit 0 and an
// ok line; it returns the tables' heads.
func ldrFourCheck(p *ldrProof, steps []string) ([]string, []string) {
	var errs, heads []string
	for _, h := range ldrHosts {
		var t *ldrTable
		for i := range p.tables {
			if p.tables[i].host == h {
				t = &p.tables[i]
			}
		}
		if t == nil {
			errs = append(errs, "the Repairs (P-178) block has no "+h+" proof table naming its head")
			continue
		}
		heads = append(heads, t.head)
		for _, st := range steps {
			i := slices.IndexFunc(t.rows, func(r ldrRow) bool { return r.step == st })
			switch {
			case i < 0:
				errs = append(errs, fmt.Sprintf("%s on %s: no %s run", h, ldrShort(t.head), st))
			case t.rows[i].cmd != ldrCmds[st]:
				errs = append(errs, fmt.Sprintf("%s %s: command %q, want %q", h, st, t.rows[i].cmd, ldrCmds[st]))
			case t.rows[i].exit != 0 || strings.Contains(t.rows[i].last, "FAIL") || !ldrCmdOK[st].MatchString(t.rows[i].last):
				errs = append(errs, fmt.Sprintf("%s %s: exit %d, last lines %q", h, st, t.rows[i].exit, t.rows[i].last))
			default:
				fmt.Printf("    | %s %s on %s: exit 0, %s\n", h, st, ldrShort(t.head), t.rows[i].last)
			}
		}
	}
	return errs, heads
}

func ldrJoin(errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "\n"))
}

// ---- the steps ----

type ldrPkg struct {
	path  string
	tests bool
}

type ldrState struct {
	p         *ldrProof
	g         ldrRepo
	runs      []ldrRec
	pkgs      [][]ldrPkg
	tableErrs []string
	heads     []string
	src, diff string
	names     []string
	log       map[string]string
	fp        map[string]bool
	last      string
}

func (st *ldrState) given() error {
	if err := ldr.ready(); err != nil {
		return err
	}
	p, err := ldrParse(ldr.body)
	if err != nil {
		return err
	}
	st.g = ldrGit{ldr}

	if err := ldrResolve(p, st.g); err != nil {
		return err
	}
	st.p = p
	fmt.Printf("    | Repairs (P-178) block: %d proof self runs, %d proof tables\n", len(p.runs), len(p.tables))
	return nil
}

// read replays the named hosts' records of each of cmds. The recorder makes
// all of this host's records first, so another host's missing record stops no
// recording.
func (st *ldrState) read(hosts []string, cmds ...ldrGoCmd) error {
	if os.Getenv(ldrRecordEnv) == "1" && slices.Contains(hosts, ldrRecordHost()) {
		for _, c := range cmds {
			if err := ldr.record(c); err != nil {
				return err
			}
		}
	}
	for _, c := range cmds {
		rs, err := ldr.replay(c, hosts...)
		st.runs = append(st.runs, rs...)
		if err != nil {
			return err
		}
	}
	return nil
}

var ldrBothHosts = []string{"win", "wsl"}

func (st *ldrState) tables(steps ...string) error {
	st.tableErrs, st.heads = ldrFourCheck(st.p, steps)
	return nil
}

// tablesOK: the quoted runs hold, on the head's proof tree when onHead.
func (st *ldrState) tablesOK(onHead bool) error {
	errs := slices.Clone(st.tableErrs)
	if onHead {
		for _, h := range st.heads {
			same, out, err := st.g.sameTree(h, ldr.head)
			fmt.Printf("    $ git rev-parse %s^{tree} %s^{tree}\n    | %s\n", ldrShort(h), ldrShort(ldr.head), out)
			if err != nil || !same {
				errs = append(errs, fmt.Sprintf("the quoted runs' head %s is not on the PR head's proof tree (%v)", ldrShort(h), err))
			}
		}
	}
	return ldrJoin(errs)
}

func (st *ldrState) show(file string) error {
	out, err := ldr.git("show", ldr.head+":"+file)
	st.src = out
	return err
}

func (st *ldrState) threeDot(paths ...string) error {
	args := append([]string{"diff", "origin/main..." + ldr.head, "--"}, paths...)
	out, err := ldr.git(args...)
	st.diff = out
	fmt.Printf("    $ git %s\n    | %d diff lines\n", strings.Join(args, " "), len(fsdLines(out)))
	return err
}

func (st *ldrState) readNames() error {
	out, err := ldr.git("diff", "--name-only", "origin/main..."+ldr.head)
	st.names = fsdLines(out)
	fmt.Printf("    $ git diff --name-only origin/main...%s\n    | %s\n", ldrShort(ldr.head), strings.Join(st.names, "\n    | "))
	return err
}

func (st *ldrState) s1Run() error { return st.read(ldrBothHosts, ldrLanediag) }

func (st *ldrState) s1Read() error {
	if err := st.show("tools/harness-gate/lanediag_test.go"); err != nil {
		return err
	}
	return st.threeDot("tools/harness-gate/lanediag_test.go")
}

func (st *ldrState) s2Run() error { return st.read(ldrBothHosts, ldrConsentRace, ldrConsent) }

func (st *ldrState) runsOK(pkg string) error {
	var errs []string
	for _, r := range st.runs {
		if err := ldrOK(r, pkg); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(st.runs) == 0 {
		errs = append(errs, "no recorded run was read")
	}
	return ldrJoin(errs)
}

func (st *ldrState) s3Diffs() error {
	if err := st.readNames(); err != nil {
		return err
	}
	return st.threeDot()
}

// ldrOSArch is a file name's GOOS or GOARCH suffix, which constrains its build.
var ldrOSArch = regexp.MustCompile(`_(windows|linux|darwin|freebsd|netbsd|openbsd|dragonfly|solaris|illumos|aix|plan9|android|ios|js|wasip1|hurd|zos|amd64|arm64|386|arm|wasm|riscv64|ppc64|ppc64le|s390x|mips|mipsle|mips64|mips64le|loong64)(_test)?\.go$`)

// ldrPkgs reads mod's packages at head from git, as go test's ./... finds
// them: directories holding a .go file, outside testdata, vendor, _ and .
// directories and nested modules; only dirs (relative to mod) when given. A
// package has tests when it holds a _test.go file with no build constraint, and
// no test files when it holds none and a .go file with no build constraint; a
// package whose files are all constrained names no line either way.
func ldrPkgs(git func(...string) (string, error), gitCode func(...string) (int, string, error), head, mod string, dirs ...string) ([]ldrPkg, error) {
	ls, err := git("ls-tree", "-r", "--name-only", head, "--", mod+"/")
	if err != nil {
		return nil, err
	}
	_, gr, err := gitCode("grep", "-l", "-E", "^//go:build ", head, "--", mod+"/")
	if err != nil {
		return nil, err
	}
	built := map[string]bool{}
	for _, l := range fsdLines(gr) {
		built[strings.TrimPrefix(l, head+":")] = true
	}
	files := fsdLines(ls)
	var nested []string
	for _, f := range files {
		if path.Base(f) == "go.mod" && path.Dir(f) != mod {
			nested = append(nested, path.Dir(f)+"/")
		}
	}
	type pk struct{ tests, any, plain bool }
	pkgs := map[string]*pk{}
	for _, f := range files {
		if !strings.HasSuffix(f, ".go") || slices.ContainsFunc(nested, func(n string) bool { return strings.HasPrefix(f, n) }) {
			continue
		}
		dir := path.Dir(f)
		rel := strings.TrimPrefix(strings.TrimPrefix(dir, mod), "/")
		if len(dirs) > 0 && !slices.Contains(dirs, rel) {
			continue
		}
		hidden := false
		for _, e := range strings.Split(rel, "/") {
			hidden = hidden || e == "testdata" || e == "vendor" || strings.HasPrefix(e, "_") || strings.HasPrefix(e, ".")
		}
		if hidden || strings.HasPrefix(path.Base(f), "_") || strings.HasPrefix(path.Base(f), ".") {
			continue
		}
		p := pkgs[dir]
		if p == nil {
			p = &pk{}
			pkgs[dir] = p
		}
		free := !built[f] && !ldrOSArch.MatchString(path.Base(f))
		if strings.HasSuffix(f, "_test.go") {
			p.any = true
			p.tests = p.tests || free
		} else {
			p.plain = p.plain || free
		}
	}
	var out []ldrPkg
	for _, dir := range slices.Sorted(maps.Keys(pkgs)) {
		p := pkgs[dir]
		switch {
		case p.tests:
			out = append(out, ldrPkg{ldrMod + dir, true})
		case !p.any && p.plain:
			out = append(out, ldrPkg{ldrMod + dir, false})
		}
	}
	for _, d := range dirs {
		if !slices.ContainsFunc(out, func(p ldrPkg) bool { return p.path == ldrMod+mod+"/"+d }) {
			return nil, fmt.Errorf("%s holds no package %s at %s", mod, d, ldrShort(head))
		}
	}
	return out, nil
}

func (st *ldrState) s3Run() error {
	for _, l := range []struct {
		mod  string
		dirs []string
	}{{"tools/harness-gate", nil}, {"src/harness", []string{"internal/session/logupload", "internal/testkit/vendorlog"}}} {
		ps, err := ldrPkgs(ldr.git, ldr.gitCode, ldr.head, l.mod, l.dirs...)
		if err != nil {
			return err
		}
		n := 0
		for _, p := range ps {
			if p.tests {
				n++
			}
		}
		fmt.Printf("    $ git ls-tree -r --name-only %s -- %s/; git grep -l -E '^//go:build ' %s -- %s/\n    | %d packages, %d with tests\n", ldrShort(ldr.head), l.mod, ldrShort(ldr.head), l.mod, len(ps), n)
		st.pkgs = append(st.pkgs, ps)
	}
	return st.read([]string{"win"}, ldrForgeGate, ldrForgeHarness)
}

func (st *ldrState) s3RunsOK() error {
	var errs []string
	if len(st.runs) != 2 || len(st.pkgs) != 2 {
		return fmt.Errorf("%d recorded runs and %d package lists, want 2 of each", len(st.runs), len(st.pkgs))
	}
	for i, r := range st.runs {
		if r.code != 0 || strings.Contains(r.out, "--- FAIL") || strings.Contains(r.out, "panic: test timed out") || regexp.MustCompile(`(?m)^FAIL\b`).MatchString(r.out) {
			errs = append(errs, fmt.Sprintf("%s (%s): exit %d, a FAIL line or a test timeout\n%s", r.cmd, filepath.ToSlash(r.path), r.code, fsdTail(r.out, 30)))
			continue
		}
		for _, p := range st.pkgs[i] {
			re := `(?m)^ok\s+` + regexp.QuoteMeta(p.path) + `\s`
			if !p.tests {
				re = `(?m)^\?\s+` + regexp.QuoteMeta(p.path) + `\s+\[no test files\]`
			}
			if !regexp.MustCompile(re).MatchString(r.out) {
				errs = append(errs, fmt.Sprintf("%s (%s): no %s line for %s", r.cmd, filepath.ToSlash(r.path), map[bool]string{true: "ok", false: "[no test files]"}[p.tests], p.path))
			}
		}
	}
	return ldrJoin(errs)
}
func (st *ldrState) s3Gates() error {
	errs := ldrLaneFiles(st.names)
	for _, n := range st.names {
		if b := path.Base(n); strings.HasPrefix(n, "tools/harness-gate/") && (b == "gates.go" || b == "coverage.go") || strings.HasSuffix(n, ".golden") {
			errs = append(errs, n+": a gate or golden file")
		}
	}
	return ldrJoin(errs)
}

func (st *ldrState) s3Four() error {
	errs := slices.Clone(st.tableErrs)
	if len(st.heads) != len(ldrHosts) {
		errs = append(errs, "a host's proof runs name no head")
	}
	return ldrJoin(errs)
}

func (st *ldrState) s3Trees() error {
	var errs []string
	if len(st.heads) < 2 {
		errs = append(errs, "fewer than two hosts' runs to compare")
	}
	for i := range st.heads {
		for j := i + 1; j < len(st.heads); j++ {
			same, out, err := st.g.sameTree(st.heads[i], st.heads[j])
			fmt.Printf("    $ git rev-parse %s^{tree} %s^{tree}\n    | %s\n", ldrShort(st.heads[i]), ldrShort(st.heads[j]), out)
			if err != nil || !same {
				errs = append(errs, fmt.Sprintf("%s and %s are two proof trees (%v)", ldrShort(st.heads[i]), ldrShort(st.heads[j]), err))
			}
		}
	}
	return ldrJoin(errs)
}

func (st *ldrState) s4Runs() error {
	for _, r := range st.p.runs {
		fmt.Printf("    | %s: start %q, exit %d, %d holder lines, %d absent lines\n", ldrName(r), r.startText, r.exit, len(r.holders), len(r.absent))
	}
	return nil
}

func (st *ldrState) s4Log() error {
	out, err := ldr.git("log", "--format=%H %s", "origin/main.."+ldr.head)
	if err != nil {
		return err
	}
	st.log = map[string]string{}
	for _, l := range fsdLines(out) {
		h, s, _ := strings.Cut(l, " ")
		st.log[h] = s
	}
	if out, err = ldr.git("rev-list", "--first-parent", "origin/main.."+ldr.head); err != nil {
		return err
	}
	st.fp = map[string]bool{}
	for _, l := range fsdLines(out) {
		st.fp[strings.TrimSpace(l)] = true
	}
	if out, err = ldr.git(append([]string{"log", "-1", "--format=%H", "origin/main.." + ldr.head, "--"}, ldrPaths...)...); err != nil {
		return err
	}
	if st.last = strings.TrimSpace(out); st.last == "" {
		return fmt.Errorf("no branch commit changes %v", ldrPaths)
	}
	fmt.Printf("    | %d branch commits, %d on the first-parent chain; last under the three paths %s\n", len(st.log), len(st.fp), ldrShort(st.last))
	for _, r := range st.p.runs {
		fmt.Printf("    | %s: base %s, own diff %v\n", ldrName(r), ldrShort(r.base), r.diff)
	}
	return st.readNames()
}

var ldrKW map[string][]string

func InitializeScenario_lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main(ctx *godog.ScenarioContext) {
	st := &ldrState{}
	(&fsdTrace{kw: ldrKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	errs := func(f func() []string) func() error { return func() error { return ldrJoin(f()) } }

	step("this stage's branch head with origin/main fetched and its PR description read with gh pr view", st.given)

	step("the sealed run records (P-187) of the lanediag command with its own 60m limit (P-188 (1)) on the head on the Windows lane host and in WSL are read", st.s1Run)
	step("the Repairs (P-178) block's (i) runs on the Windows lane host and in WSL are read", func() error { return st.tables("(i)") })
	step("the three-dot diff of tools/harness-gate/lanediag_test.go against origin/main and the head's TestLanediagCheckBoundsQueueBusy are read", st.s1Read)
	step(`each host's recorded lanediag run exits 0 with an "ok" line and no "--- FAIL" line`, func() error {
		if len(st.runs) != 2 {
			return fmt.Errorf("%d recorded runs, want 2", len(st.runs))
		}
		return st.runsOK(ldrGatePkg)
	})
	step(`the block's (i) run on each host exits 0 with an "ok" line and no "--- FAIL" line on the head's proof tree`, func() error { return st.tablesOK(true) })
	step("every subtest of TestLanediagCheckBoundsQueueBusy that reads a diag file checks diagAttempt's exit code first and fails with that code and message", func() error { return ldrAttemptCheck([]byte(st.src)) })
	step("the lanediag diff removes no line holding t.Fatal or t.Error and adds no t.Skip", errs(func() []string { return ldrDiffGuard(st.diff) }))

	step("the sealed run records (P-187) of the withdrawn consent commands with and without -race on the head on the Windows lane host and in WSL are read", st.s2Run)
	step("the Repairs (P-178) block's (iii) and (iv) runs on the Windows lane host and in WSL are read", func() error { return st.tables("(iii)", "(iv)") })
	step("the head's TestWithdrawnConsentDropsTheField is read", func() error { return st.show("src/harness/internal/session/logupload/logupload_test.go") })
	step(`each host's two recorded runs exit 0 with an "ok" line for internal/session/logupload and no "--- FAIL" line`, func() error {
		if len(st.runs) != 4 {
			return fmt.Errorf("%d recorded runs, want 4", len(st.runs))
		}
		return st.runsOK(ldrLogPkg)
	})
	step(`the block's (iii) and (iv) runs on each host exit 0 with an "ok" line for internal/session/logupload and no "--- FAIL" line on the head's proof tree`, func() error { return st.tablesOK(true) })
	step(`the in flight subtest still fails with its "want the cut one with the field and its replacement without" line unless it sees exactly two requests, the cut one with the field and its replacement without`, func() error { return ldrInFlightCheck([]byte(st.src)) })

	step("the name-only and full three-dot diffs of the head against origin/main are read", st.s3Diffs)
	step("the sealed run records (P-187) of Forge's per-iteration test commands on the head on the Windows lane host are read, with the packages each command tests read from git", st.s3Run)
	step("the diff lists only _test.go files of tools/harness-gate and logupload, vendorlog files, and production files of those packages the Repairs (P-178) block names with a cause and a regression test", errs(func() []string { return ldrLimits(st.names, st.p.block) }))
	step("the diff lists no file under tools/harness-gate/lanes/, no gates.go or coverage.go, no lane record and no golden file", st.s3Gates)
	step("the diff adds no t.Skip and removes no func Test line and no line holding t.Fatal or t.Error", errs(func() []string { return ldrDiffGuard(st.diff) }))
	step(`both test commands exit 0 with an "ok" line for each package with tests, "[no test files]" for each without, and no "--- FAIL" line`, st.s3RunsOK)
	step("the Repairs (P-178) block quotes the four Proof commands, the self gate's among them, each with exit 0 on the Windows lane host and in WSL, every run naming its head", func() error {
		_ = st.tables("(i)", "(ii)", "(iii)", "(iv)")
		return st.s3Four()
	})
	step("the eight runs' heads are one proof tree, git rev-parse printing one hash twice for each pair", st.s3Trees)

	step("the Repairs (P-178) block's (a) part and every proof self run it quotes on each host are read", st.s4Runs)
	step("the branch's log from origin/main, its first-parent chain and each run's own diff from its quoted base are read", st.s4Log)
	step("the (a) part holds the P-183 (1) line with its one start lookup and quotes no second reproduction self run and no holder log or ordering evidence for it", errs(func() []string { return ldrAPart(st.p.aPart) }))
	step("every run's head is a branch commit on the first-parent chain, its origin/main an ancestor of origin/main and its base exactly their merge base", errs(func() []string { return ldrHeadsCheck(st.p, st.g, st.log, st.fp) }))
	step("every run's gated commit is a forge iteration commit at or before its head, with the gated line exactly when it is not the head", errs(func() []string { return ldrGatedCheck(st.p, st.g, st.log) }))
	step(`the block holds no held line, no waiting.json declaration, no "no holder during the run" line, and no run states that its head passed Forge's gates`, errs(func() []string { return ldrStatements(st.p.block) }))
	step("the two original runs of 7d936d6b are the batch's Windows and WSL runs, each with one assessed line that its evidence bears out, no 10:21:16Z start stamp, and a superseded line exactly when P-183 (4) gives one, and no other run carries either line", errs(func() []string { return ldrOriginalsCheck(st.p, st.g) }))
	step(`every other run is judged exactly when its evidence checks hold, with "no holder sampled during the run" and each holder's class as its stamps give them`, errs(func() []string { return ldrJudgeCheck(st.p) }))
	step("every judged run is listed with its exit code and the one P-183 (3) outcome its lines give, followed as P-183 (3) says within the per-host limits", errs(func() []string { return ldrOutcomeCheck(st.p, st.g) }))
	step("each host has a judged exit 0 run on a head at or after the last commit under the three paths, both hosts' runs on one proof tree, and every carried line names one tree", errs(func() []string { return ldrFinalCheck(st.p, st.g, st.last) }))
	step("the branch's diff adds no lane record, no lockbusy- or lockturn- log and no change under tools/harness-gate/lanes/", errs(func() []string { return ldrLaneFiles(st.names) }))
}

func TestE2E_lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main(t *testing.T) {
	var err error
	if ldrKW, err = fsdKeywords(ldrFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main",
		ScenarioInitializer: InitializeScenario_lane_diagnosis_and_upload_test_recovery_lane_diagnosis_and_withdrawn_consent_test_repairs_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ldrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the lane diagnosis and withdrawn consent test repairs on main scenarios failed")
	}
}

// ---- the checks on synthetic input ----

type ldrFake struct {
	commits []string
	parent  map[string]string
	chain   []string
	tree    map[string]string
	mb      map[string]string
	diff    []string
	funcs   map[string]bool
}

const ldrFakeMain = "1111111111111111111111111111111111111111"

var (
	ldrFB0 = strings.Repeat("2", 40)
	ldrFG3 = "924c33ea" + strings.Repeat("b", 32)
	ldrFO7 = "7d936d6b" + strings.Repeat("a", 32)
	ldrFC1 = strings.Repeat("c", 40)
	ldrFH  = strings.Repeat("d", 40)
)

func ldrNewFake() *ldrFake {
	return &ldrFake{
		commits: []string{ldrFB0, ldrFakeMain, ldrFG3, ldrFO7, ldrFC1, ldrFH},
		parent:  map[string]string{ldrFakeMain: ldrFB0, ldrFG3: ldrFB0, ldrFO7: ldrFG3, ldrFC1: ldrFO7, ldrFH: ldrFC1},
		chain:   []string{ldrFG3, ldrFO7, ldrFC1, ldrFH},
		tree:    map[string]string{ldrFO7: "t1", ldrFC1: "t2", ldrFH: "t3"},
		mb:      map[string]string{ldrFakeMain + " " + ldrFO7: ldrFB0, ldrFakeMain + " " + ldrFH: ldrFakeMain},
		diff:    []string{"tools/harness-gate/lanediag_test.go"},
		funcs:   map[string]bool{},
	}
}

func (f *ldrFake) full(rev string) (string, error) {
	if rev == "origin/main" {
		return ldrFakeMain, nil
	}
	for _, c := range f.commits {
		if rev != "" && strings.HasPrefix(c, rev) {
			return c, nil
		}
	}
	return "", fmt.Errorf("unknown revision %s", rev)
}

func (f *ldrFake) ancestor(a, b string) (bool, error) {
	a, _ = f.full(a)
	b, _ = f.full(b)
	for c := b; c != ""; c = f.parent[c] {
		if c == a {
			return a != "", nil
		}
	}
	return false, nil
}

func (f *ldrFake) firstChild(c string) (string, error) {
	if i := slices.Index(f.chain, c); i >= 0 && i+1 < len(f.chain) {
		return f.chain[i+1], nil
	}
	return "", nil
}

func (f *ldrFake) sameTree(a, b string) (bool, string, error) {
	a, _ = f.full(a)
	b, _ = f.full(b)
	return f.tree[a] != "" && f.tree[a] == f.tree[b], f.tree[a] + " " + f.tree[b], nil
}

func (f *ldrFake) mergeBase(a, b string) (string, error) { return f.mb[a+" "+b], nil }

func (f *ldrFake) names(string, string) ([]string, error) { return f.diff, nil }

func (f *ldrFake) funcIn(_, name string, _ []string) (bool, error) { return f.funcs[name], nil }

func ldrFakeLog() (map[string]string, map[string]bool) {
	log := map[string]string{ldrFG3: "forge[XH] iter 3: g", ldrFO7: "forge[XH] iter 4: o", ldrFC1: "forge[XH] iter 5: c", ldrFH: "forge[XH] iter 6: h"}
	fp := map[string]bool{}
	for c := range log {
		fp[c] = true
	}
	return log, fp
}

func ldrFixRun(host, start, end string, ref bool) string {
	s, _ := time.Parse(time.RFC3339, start)
	e, _ := time.Parse(time.RFC3339, end)
	const holder = "lookup: holder lanerun pid 7 --log E:\\l\\lanerun.txt at "
	var hl []string
	for ts := s.Add(-20 * time.Second); ; ts = ts.Add(30 * time.Second) {
		hl = append(hl, "  "+holder+ts.Format(time.RFC3339))
		if !ts.Before(e) {
			break
		}
	}
	kept := "  - `build-6-1.log`, 2026-12-22T15:26:49.918Z, 10 bytes, `" + strings.Repeat("e", 64) + "`\n" +
		"  - `test-6-2.log`, 2026-12-22T15:34:01.549Z, 20 bytes, `" + strings.Repeat("f", 64) + "`"
	if ref {
		kept = "  - They are the same two logs as Windows (ii), with stamps 15:26:49.918Z and 15:34:01.549Z, both earlier."
	}
	return fmt.Sprintf("*%[1]s (ii), the `self` run (P-183 (2))*\n- head: `%[2]s`\n- `origin/main: %[3]s`\n- `base: %[3]s`\n"+
		"- Start `%[4]s`, end `%[5]s`, exit 0.\n- Kept logs of n = 6, gated commit `%[2]s`:\n%[6]s\n"+
		"- Own lookups:\n  ```\n  %[7]s%[4]s\n  start: %[4]s\n  exit: 0\n  end: %[5]s\n  %[7]s%[5]s\n  ```\n"+
		"- Holder log `x`:\n  ```\n%[8]s\n  ```\n  - `holder sampled during the run: 7 E:\\l\\lanerun.txt`\n- Judged. **P-183 (3) (a): counts**\n",
		host, ldrFH, ldrFakeMain, start, end, kept, holder, strings.Join(hl, "\n"))
}

func ldrFixTable(host string) string {
	t := fmt.Sprintf("**%s, head `%s`, worktree x**\n\n| Step | Command | Start / end (UTC) | Last lines | Exit |\n|---|---|---|---|---|\n", host, ldrFH)
	for _, st := range []string{"(i)", "(iii)", "(iv)", "(ii)"} {
		pkg := ldrGatePkg
		if st == "(iii)" || st == "(iv)" {
			pkg = ldrLogPkg
		}
		t += fmt.Sprintf("| %s | `%s` | a / b | `ok  \t%s\t1.0s` | 0 |\n", st, ldrCmds[st], pkg)
	}
	return t
}

func ldrFixOrig(host string) string {
	return fmt.Sprintf("- %[1]s:\n  - `assessed: %[1]s run of 7d936d6b, batch launched 2026-12-22T10:21:16Z, started unknown: not judged (P-183 (4))`\n"+
		"  - `absent: start stamp (never started)`\n  - `absent: end stamp (never ran)`\n  - `absent: own start lookup (never started)`\n"+
		"  - `absent: own end lookup (never ran)`\n  - `absent: exit code (never started)`\n  - `absent: holder-log lines for the run (none)`\n"+
		"  - `superseded: %[1]s run of 7d936d6b, batch launched 2026-12-22T10:21:16Z, by %[2]s (P-183 (4))`\n", host, ldrFC1)
}

func ldrFixture() string {
	return "# Title\n\n## Repairs (P-178)\n\nCause found: x. Regression test: y.\n\n### (a) Lanediag subtest\n\n" +
		"- Command: `" + ldrCmds["(ii)"] + "` (`" + ldrP1831Lookup + "`)\n  - " + ldrP1831 + "\n\n### Proof\n\n" +
		"**Batch on `" + ldrFO7 + "`, launched 2026-12-22T10:21:16Z by `E:\\l\\s201-proof-7d936d6-win.ps1`**\n\n" +
		"- Disclosure only (P-183 (4)): two lookups in a row; lane `ed7e2ae-win` held the lock.\n\n" +
		"**The two original runs of `7d936d6b` (P-183 (4))**\n- `origin/main: " + ldrFakeMain + "`. `base: " + ldrFB0 + "`.\n" +
		"- `gated: 924c33ea (iter 3); proof head: 7d936d6b; ordering only (P-183 (2))`. The gated commit is `" + ldrFG3 + "`.\n" +
		"- `absent: kept logs of iteration 3 (none)`\n" + ldrFixOrig("Windows") + ldrFixOrig("WSL") + "- No failure lines exist.\n\n" +
		ldrFixTable("Windows") + "\n" + ldrFixRun("Windows", "2026-12-22T15:41:39Z", "2026-12-22T15:51:39Z", false) + "\n" +
		ldrFixTable("WSL") + "\n" + ldrFixRun("WSL", "2026-12-22T16:24:33Z", "2026-12-22T16:30:33Z", true) + "\n" +
		"**One proof tree (P-183 (5)).** No run is carried.\n\n## Next section\n\n`held: outside the block`\n"
}

// ldrFixCheck parses body and runs every block check against the fake.
func ldrFixCheck(t *testing.T, body string, f *ldrFake, last string) []string {
	t.Helper()
	p, err := ldrParse(body)
	if err != nil {
		return []string{err.Error()}
	}
	if err := ldrResolve(p, f); err != nil {
		return []string{err.Error()}
	}
	log, fp := ldrFakeLog()
	var errs []string
	four, _ := ldrFourCheck(p, []string{"(i)", "(ii)", "(iii)", "(iv)"})
	for _, e := range [][]string{ldrAPart(p.aPart), ldrHeadsCheck(p, f, log, fp), ldrGatedCheck(p, f, log), ldrStatements(p.block),
		ldrOriginalsCheck(p, f), ldrJudgeCheck(p), ldrOutcomeCheck(p, f), ldrFinalCheck(p, f, last), four} {
		errs = append(errs, e...)
	}
	return errs
}

func TestLdrFixtureHoldsEveryCheck(t *testing.T) {
	if errs := ldrFixCheck(t, ldrFixture(), ldrNewFake(), ldrFH); len(errs) > 0 {
		t.Fatalf("the well-formed block fails:\n%s", strings.Join(errs, "\n"))
	}
}

func TestLdrBlockDefectsAreCaught(t *testing.T) {
	good := ldrFixture()
	h := "  lookup: holder lanerun pid 7 --log E:\\l\\lanerun.txt at 2026-12-22T15:4"
	gap := h + "6:49Z\n" + h + "7:19Z\n" + h + "7:49Z\n"
	cases := []struct{ name, old, new, want string }{
		{"a second lookup in (a)", ldrP1831 + "\n", ldrP1831 + " (`lookup: no holder at 2026-12-22T09:30:00Z`)\n", "(a)'s lookups"},
		{"holder log evidence in (a)", ldrP1831 + "\n", ldrP1831 + " Holder log: x\n", "(a) quotes holder log"},
		{"superseded by the wrong commit", "by " + ldrFC1 + " (P-183 (4))`\n- WSL", "by " + ldrFH + " (P-183 (4))`\n- WSL", "Windows run of 7d936d6b: superseded lines"},
		{"an assessed line on a later run", "- Judged. **P-183 (3) (a): counts**\n\n**WSL", "- Judged. **P-183 (3) (a): counts**\n- `assessed: x`\n\n**WSL", "carries an assessed or superseded line"},
		{"original quoted with the launch stamp", "  - `absent: start stamp (never started)`\n  - `absent: end stamp (never ran)`\n  - `absent: own start lookup (never started)`\n  - `absent: own end lookup (never ran)`\n  - `absent: exit code (never started)`\n  - `absent: holder-log lines for the run (none)`\n  - `superseded: WSL", "  - Start `2026-12-22T10:21:16Z`, end `2026-12-22T10:30:00Z`, exit 0.\n  - `absent: own start lookup (never started)`\n  - `absent: own end lookup (never ran)`\n  - `absent: holder-log lines for the run (none)`\n  - `superseded: WSL", "quoted with the batch launch stamp"},
		{"a held line", "### Proof\n", "### Proof\n\n`held: lock`\n", "held: line"},
		{"a waiting.json declaration", "### Proof\n", "### Proof\n\nDeclared in .forge/waiting.json.\n", "waiting.json"},
		{"a gate pass claim", "### Proof\n", "### Proof\n\nThe head passed Forge's gates.\n", "passed Forge's gates"},
		{"no holder during the run", "### Proof\n", "### Proof\n\n`no holder during the run`\n", `"no holder during the run"`},
		{"kept log written after the start", "`build-6-1.log`, 2026-12-22T15:26:49.918Z", "`build-6-1.log`, 2026-12-22T15:45:00Z", "not listed as not judged"},
		{"end lookup before the end", "  lookup: holder lanerun pid 7 --log E:\\l\\lanerun.txt at 2026-12-22T15:51:39Z\n  ```", "  lookup: holder lanerun pid 7 --log E:\\l\\lanerun.txt at 2026-12-22T15:51:30Z\n  ```", "not listed as not judged"},
		{"a holder-log gap over 90 s", gap, "", "not listed as not judged"},
		{"an absent line on a judged run", "- Judged. **P-183 (3) (a): counts**\n\n**WSL", "- `absent: x (y)`\n- Judged. **P-183 (3) (a): counts**\n\n**WSL", "not listed as not judged"},
		{"a holder in the wrong class", "- `holder sampled during the run: 7 E:\\l\\lanerun.txt`\n- Judged. **P-183 (3) (a): counts**\n\n**WSL", "- `holder at a boundary only: 7 E:\\l\\lanerun.txt`\n- Judged. **P-183 (3) (a): counts**\n\n**WSL", "holder sampled during the run lines"},
		{"no holder sampled beside a sampled holder", "- Judged. **P-183 (3) (a): counts**\n\n**WSL", "- `no holder sampled during the run`\n- Judged. **P-183 (3) (a): counts**\n\n**WSL", "no holder sampled during the run line is true"},
		{"a wrong outcome", "- Judged. **P-183 (3) (a): counts**\n\n**WSL", "- Judged. **P-183 (3) (b): repair**\n\n**WSL", "lists P-183 (3) outcomes"},
		{"a gated commit with no gated line", "- Kept logs of n = 6, gated commit `" + ldrFH + "`:\n  - They", "- Kept logs of n = 6, gated commit `" + ldrFC1 + "`:\n  - They", "gated line"},
		{"a base that is not the merge base", "- `base: " + ldrFakeMain + "`\n- Start `2026-12-22T16:24:33Z`", "- `base: " + ldrFB0 + "`\n- Start `2026-12-22T16:24:33Z`", "git merge-base"},
		{"a carried line across two trees", "No run is carried.", "`carried: Windows runs of 7d936d6b to dddddddd; one proof tree (P-183 (5))`", "carried Windows runs of 7d936d6b"},
		{"a changed proof command", "| (iv) | `GOWORK=off go -C src/harness test -tags= -count=200", "| (iv) | `GOWORK=off go -C src/harness test -tags= -count=20", "(iv): command"},
		{"a failed proof command", "logupload\t1.0s` | 0 |\n| (ii)", "logupload\t1.0s` | 1 |\n| (ii)", "(iv): exit 1"},
		{"a superseded run listing an outcome", "  - `superseded: Windows run", "  - **P-183 (3) (c)**: rerun.\n  - `superseded: Windows run", "superseded but lists P-183 (3) outcomes"},
		{"a superseded run followed by a remake", "  - `superseded: WSL run", "  - A remake follows on this head.\n  - `superseded: WSL run", "superseded but names a remake"},
		{"a superseded run followed by a plan gap", "  - `superseded: WSL run", "  - Raised as a plan gap.\n  - `superseded: WSL run", "superseded but names a plan gap"},
		{"an unlabelled later run on one host and head", "**One proof tree", ldrFixRun("WSL", "2026-12-22T16:40:00Z", "2026-12-22T16:46:00Z", true) + "\n**One proof tree", "labels neither a replacement nor a remake"},
		{"a remake with no run not judged before it", "**One proof tree", strings.Replace(ldrFixRun("WSL", "2026-12-22T16:40:00Z", "2026-12-22T16:46:00Z", true), "*WSL (ii), the", "*WSL (ii), remake of the", 1) + "\n**One proof tree", "labelled a remake with no earlier run not judged"},
		{"a replacement with no (c) run before it", "**One proof tree", strings.Replace(ldrFixRun("WSL", "2026-12-22T16:40:00Z", "2026-12-22T16:46:00Z", true), "*WSL (ii), the", "*WSL (ii), replacement of the", 1) + "\n**One proof tree", "labelled a replacement with no earlier (c) run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(good, c.old) {
				t.Fatalf("the fixture has no %q", c.old)
			}
			errs := ldrFixCheck(t, strings.Replace(good, c.old, c.new, 1), ldrNewFake(), ldrFH)
			if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, c.want) }) {
				t.Fatalf("no error naming %q; got:\n%s", c.want, strings.Join(errs, "\n"))
			}
		})
	}
}

func TestLdrOnlyALabelledRemakeKeepsAnOriginalFromSupersession(t *testing.T) {
	for _, c := range []struct {
		label      string
		superseded bool
	}{{"", true}, {"replacement", true}, {"remake", false}} {
		t.Run("later run labelled "+strconv.Quote(c.label), func(t *testing.T) {
			orig := &ldrRun{host: "Windows", head: ldrFO7, original: true, absent: []string{"start stamp (never started)"}}
			later := &ldrRun{host: "Windows", head: ldrFO7, label: c.label}
			if err := ldrResolve(&ldrProof{runs: []*ldrRun{orig, later}}, ldrNewFake()); err != nil {
				t.Fatal(err)
			}
			if orig.superseded != c.superseded {
				t.Fatalf("superseded = %v, want %v", orig.superseded, c.superseded)
			}
		})
	}
}

// A follow-up moved line is read as its host, outcome, old head and new head,
// each checked against the runs: the not judged Windows run of ldrFC1 is
// followed only by a line moving it to ldrFH, where Windows runs.
func TestLdrFollowUpMovedLineIsReadPartByPart(t *testing.T) {
	const tail = " (P-183 (3))"
	good := "follow-up moved: Windows not judged of cccccccc to dddddddd" + tail
	cases := []struct{ name, line string }{
		{"the moved line", good},
		{"old and new heads swapped", "follow-up moved: Windows not judged of dddddddd to cccccccc" + tail},
		{"another host", "follow-up moved: WSL not judged of cccccccc to dddddddd" + tail},
		{"another outcome", "follow-up moved: Windows (c) of cccccccc to dddddddd" + tail},
		{"a new head with no run of the host", "follow-up moved: Windows not judged of cccccccc to eeeeeeee" + tail},
		{"a new head before the old", "follow-up moved: Windows not judged of cccccccc to 7d936d6b" + tail},
		{"no new head", "follow-up moved: Windows not judged of cccccccc" + tail},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &ldrProof{
				runs: []*ldrRun{
					{host: "Windows", head: ldrFO7, label: "replacement"},
					{host: "Windows", head: ldrFC1},
					{host: "Windows", head: ldrFH},
				},
				moved:   []ldrMoved{ldrParseMoved(c.line)},
				planGap: true,
			}
			errs := ldrOutcomeCheck(p, ldrNewFake())
			lineErr := slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, strconv.Quote(c.line)) })
			unfollowed := slices.ContainsFunc(errs, func(e string) bool {
				return strings.Contains(e, ldrShort(ldrFC1)) && strings.Contains(e, "not judged, with neither its remake")
			})
			if want := i > 0; lineErr != want || unfollowed != want {
				t.Fatalf("line error %v, run of %s unfollowed %v, want %v for both:\n%s", lineErr, ldrShort(ldrFC1), unfollowed, want, strings.Join(errs, "\n"))
			}
		})
	}
}

func TestLdrNoQualifyingRunAfterTheLastRepairFails(t *testing.T) {
	f := ldrNewFake()
	f.commits = append(f.commits, strings.Repeat("9", 40))
	f.parent[strings.Repeat("9", 40)] = ldrFH
	errs := ldrFixCheck(t, ldrFixture(), f, strings.Repeat("9", 40))
	if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, "has no judged exit 0 self run") }) {
		t.Fatalf("a repair after the proof head passed: %q", errs)
	}
}

func ldrRunWith(exit int, diff []string, fence ...string) *ldrRun {
	return &ldrRun{exit: exit, hasExit: true, diff: diff, fence: fence}
}

func TestLdrOutcomeFollowsTheFirstRuleThatHolds(t *testing.T) {
	inDiff := func(n string) (bool, error) { return n == "TestInDiff", nil }
	diff := []string{"tools/harness-gate/lanediag_test.go"}
	cases := []struct {
		name  string
		r     *ldrRun
		first bool
		want  string
	}{
		{"exit 0", ldrRunWith(0, diff), true, "a"},
		{"a named test of its diff", ldrRunWith(1, diff, "--- FAIL: TestInDiff (1s)", "--- FAIL: TestElsewhere (1s)", "FAIL\tpkg [build failed]"), true, "b"},
		{"a timed-out test of its diff", ldrRunWith(1, diff, "panic: test timed out after 10m0s", "running tests:", "TestInDiff/sub (6s)"), true, "b"},
		{"a build failure naming a diff file", ldrRunWith(1, diff, "lanediag_test.go:3:4: undefined: x", "FAIL\tpkg [build failed]"), true, "e1"},
		{"a timeout naming no test", ldrRunWith(1, diff, "panic: test timed out after 10m0s", "running tests:"), true, "e2"},
		{"a setup failure elsewhere", ldrRunWith(1, diff, "FAIL\tpkg [setup failed]", "--- FAIL: TestElsewhere (1s)"), true, "e2"},
		{"a test elsewhere, first", ldrRunWith(1, diff, "--- FAIL: TestElsewhere (1s)", "    --- FAIL: TestElsewhere/sub (1s)"), true, "c"},
		{"a test elsewhere, after (c)", ldrRunWith(1, diff, "--- FAIL: TestElsewhere (1s)"), false, "d"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, err := ldrOutcome(c.r, inDiff, c.first); err != nil || got != c.want {
				t.Fatalf("outcome %q (%v), want %q", got, err, c.want)
			}
		})
	}
}

const ldrLanediagSrc = `package x
func TestLanediagCheckBoundsQueueBusy(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		BEFORE
		b, _ := os.ReadFile("diag")
		AFTER
		_ = b
	})
	t.Run("b", func(t *testing.T) { t.Log("reads nothing") })
}
`

func TestLdrAttemptCheck(t *testing.T) {
	const checked = `if code, msg := diagAttempt(r); code != 0 { t.Fatalf("diagAttempt: exit %d: %s", code, msg) }`
	cases := []struct {
		name, before, after string
		ok                  bool
	}{
		{"checked first", checked, "", true},
		{"unchecked attempt", "diagAttempt(r)", "", false},
		{"message without msg", `if code, msg := diagAttempt(r); code != 0 { t.Fatalf("exit %d", code); _ = msg }`, "", false},
		{"checked after the read", "", checked, false},
		{"no attempt at all", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := strings.NewReplacer("BEFORE", c.before, "AFTER", c.after).Replace(ldrLanediagSrc)
			if err := ldrAttemptCheck([]byte(src)); (err == nil) != c.ok {
				t.Fatalf("ok %v, got %v", c.ok, err)
			}
		})
	}
}

func TestLdrInFlightCheck(t *testing.T) {
	const src = `package x
func TestWithdrawnConsentDropsTheField(t *testing.T) {
	t.Run("in flight", func(t *testing.T) {
		if COND { t.Fatalf("%d requests, want the cut one with the field and its replacement without", len(reqs)) }
		if len(reqs) == 0 { t.Fatalf("%d requests, want the cut one with the field and its replacement without", len(reqs)) }
	})
}
`
	for cond, ok := range map[string]bool{
		"len(reqs) != 2 || !reqs[0].Contributed() || reqs[1].Contributed()": true,
		"len(reqs) < 1 || !reqs[0].Contributed() || reqs[1].Contributed()":  false,
		"len(reqs) != 2 || !reqs[0].Contributed()":                          false,
	} {
		if err := ldrInFlightCheck([]byte(strings.Replace(src, "COND", cond, 1))); (err == nil) != ok {
			t.Errorf("%s: ok %v, got %v", cond, ok, err)
		}
	}
}

func TestLdrDiffGuardAndLimits(t *testing.T) {
	diff := "--- a/x_test.go\n+++ b/x_test.go\n+\tt.Fatalf(\"new\")\n-\t// old\n"
	if errs := ldrDiffGuard(diff); len(errs) > 0 {
		t.Fatalf("a clean diff: %q", errs)
	}
	for _, bad := range []string{"+\tt.Skip(\"later\")", "-func TestGone(t *testing.T) {", "-\t\tt.Errorf(\"x\")", "-\tt.Fatal(err)"} {
		if errs := ldrDiffGuard(diff + bad + "\n"); len(errs) != 1 {
			t.Errorf("%q: %q", bad, errs)
		}
	}
	block := "Cause found: x. Regression test: y in lanediag.go."
	ok := []string{"tools/harness-gate/lanediag_test.go", "tools/harness-gate/analyzers/a_test.go", "src/harness/internal/session/logupload/logupload_test.go",
		"src/harness/internal/testkit/vendorlog/vendorlog.go", "tools/harness-gate/lanediag.go"}
	if errs := ldrLimits(ok, block); len(errs) > 0 {
		t.Fatalf("files inside the limits: %q", errs)
	}
	for _, bad := range []string{"tools/harness-gate/lanes/win.ps1", "tools/harness-gate/gates.go", "tools/harness-gate/coverage.go", "tools/harness-gate/testdata/x.golden",
		"tools/harness-gate/evidence/runs/win-97068ad-20261222T0509Z.txt", "tools/harness-gate/lockbusy-x.txt", "src/harness/internal/session/logupload/upload.go",
		"src/harness/internal/llm/transport/contrib.go", "src/harness/internal/session/other_test.go"} {
		if errs := ldrLimits([]string{bad}, block); len(errs) == 0 {
			t.Errorf("%s passed the limits", bad)
		}
	}
	if errs := ldrLimits([]string{"tools/harness-gate/lanediag.go"}, "lanediag.go changed"); len(errs) == 0 {
		t.Error("a production file with no cause and regression test passed")
	}
}

// A sealed record replays only when its seal holds and it names this head,
// this command and its own host, on a clean worktree.
func TestLdrRecordIsReadOnlyWhenSealedForItsCommitCommandAndHost(t *testing.T) {
	const head = "25c3db6ae707f76de1e21369cf119635284fad7e"
	out := "ok  \t" + ldrGatePkg + "\t2.1s\n--- output ---\n--- end of output ---\n"
	good := ldrRecordText(head, ldrLanediag.text, "GOWORK=off go x", "linux/amd64", "go version go1.27.5 linux/amd64", "2026-12-22T21:00:00Z", 2.5, 0, out)
	r, err := ldrParseRecord(ldrRec{path: "rec"}, good, head, ldrLanediag.text, "linux/amd64")
	if err != nil || r.code != 0 || r.out != out || r.elapsed != 2.5 {
		t.Fatalf("a good record: %+v, %v", r, err)
	}
	if _, err := ldrParseRecord(ldrRec{path: "rec"}, strings.ReplaceAll(good, "\n", "\r\n"), head, ldrLanediag.text, "linux/amd64"); err != nil {
		t.Errorf("a good record with CRLF line ends: %v", err)
	}
	if p := ldrRecPath(head, "wsl", ldrLanediag.text); !regexp.MustCompile(`^run-25c3db6-wsl-[0-9a-f]{8}\.txt$`).MatchString(filepath.Base(p)) || filepath.Dir(p) != ldrRecDir {
		t.Errorf("record path %s", p)
	}
	if ldrRecPath(head, "win", ldrConsent.text) == ldrRecPath(head, "win", ldrConsentRace.text) {
		t.Error("two commands share a record")
	}
	resealed := func(from, to string) string {
		body := good[:strings.LastIndex(good, "sha256: ")]
		return ldrSeal(strings.Replace(body, from, to, 1))
	}
	cases := map[string]string{
		"an edited output":   strings.Replace(good, "2.1s", "2.2s", 1),
		"no seal":            good[:strings.LastIndex(good, "sha256: ")],
		"another commit":     resealed("commit: "+head, "commit: "+strings.Repeat("0", 40)),
		"another command":    resealed("-count=100", "-count=10"),
		"another host":       resealed("host: linux/amd64", "host: windows/amd64"),
		"a dirty worktree":   resealed("worktree: clean before the run", "worktree: dirty before the run"),
		"another toolchain":  resealed("go1.27.5 linux/amd64", "go1.27.5 windows/amd64"),
		"no exit":            resealed("exit: 0\n", "exit: \n"),
		"no output end":      ldrSeal(strings.Replace(good[:strings.LastIndex(good, "sha256: ")], "--- end of output ---\n", "", 2)),
		"no resolved line":   resealed("resolved: GOWORK=off go x\n", ""),
		"a seal of the head": good + "x\n",
	}
	for name, raw := range cases {
		if _, err := ldrParseRecord(ldrRec{path: "rec"}, raw, head, ldrLanediag.text, "linux/amd64"); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// A replayed run passes only with exit 0, the package's ok line, no --- FAIL
// line and no test timeout.
func TestLdrRecordedRunMustPass(t *testing.T) {
	ok := "ok  \t" + ldrLogPkg + "\t40.1s\n"
	if err := ldrOK(ldrRec{code: 0, out: ok}, ldrLogPkg); err != nil {
		t.Fatalf("a passing run: %v", err)
	}
	for name, r := range map[string]ldrRec{
		"exit 1":         {code: 1, out: ok},
		"a --- FAIL":     {code: 0, out: "--- FAIL: TestWithdrawnConsentDropsTheField (0.2s)\n" + ok},
		"a timeout":      {code: 0, out: "panic: test timed out after 10m0s\n" + ok},
		"no ok line":     {code: 0, out: "?   \t" + ldrLogPkg + "\t[no test files]\n"},
		"another pkg ok": {code: 0, out: "ok  \t" + ldrLogPkg + "/sub\t1s\n"},
	} {
		if err := ldrOK(r, ldrLogPkg); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

// The packages Forge's commands must report are read from git as go test's
// ./... finds them.
func TestLdrPkgsAreReadAsGoTestFindsThem(t *testing.T) {
	const head, mod = "h", "tools/harness-gate"
	files := []string{"a.go", "a_test.go", "b/b.go", "c/c.go", "c/c_test.go", "d/d_windows_test.go", "d/d.go",
		"testdata/t/t_test.go", "_x/x_test.go", "nested/go.mod", "nested/n_test.go", "e2e/e_test.go", "e2e/e.go", "f/f_test.go"}
	git := func(args ...string) (string, error) {
		var b strings.Builder
		for _, f := range files {
			b.WriteString(mod + "/" + f + "\n")
		}
		return b.String(), nil
	}
	gitCode := func(args ...string) (int, string, error) {
		return 0, head + ":" + mod + "/e2e/e_test.go\n" + head + ":" + mod + "/e2e/e.go\n", nil
	}
	ps, err := ldrPkgs(git, gitCode, head, mod)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range ps {
		got = append(got, fmt.Sprintf("%s:%v", strings.TrimPrefix(p.path, ldrMod), p.tests))
	}
	want := "tools/harness-gate:true tools/harness-gate/b:false tools/harness-gate/c:true tools/harness-gate/f:true"
	if strings.Join(got, " ") != want {
		t.Errorf("packages %v, want %s", got, want)
	}
	if ps, err := ldrPkgs(git, gitCode, head, mod, "b", "c"); err != nil || len(ps) != 2 {
		t.Errorf("only b and c: %v, %v", ps, err)
	}
	if _, err := ldrPkgs(git, gitCode, head, mod, "gone"); err == nil {
		t.Error("a missing package was accepted")
	}
}

// A record's command: line is the scenario's text, but the recorder runs the
// args: the two must say the same, so a record never names a run it did not
// make. P-188 (1)'s lanediag limit is in both.
func TestLdrCommandTextIsTheRunItsRecordNames(t *testing.T) {
	for _, c := range []ldrGoCmd{ldrLanediag, ldrConsentRace, ldrConsent, ldrForgeGate, ldrForgeHarness} {
		text := strings.ReplaceAll(strings.TrimPrefix(c.text, "GOWORK=off go "), "'", "")
		if args := strings.Join(c.args, " "); text != args {
			t.Errorf("text %q runs %q", c.text, args)
		}
	}
	if !strings.Contains(ldrLanediag.text, " -timeout 60m ") || ldrLanediag.text == ldrCmds["(i)"] {
		t.Errorf("lanediag command %q lacks P-188 (1)'s own limit", ldrLanediag.text)
	}
}

// A git that fails prints nothing, so an unchecked exit code reads a broken
// worktree as clean: the recorder must take no record from it.
func TestLdrRecorderRefusesAWorktreeWhoseGitFails(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		code, out, se, err := ldrExec(time.Minute, dir, ldrGitEnv(), "git", args...)
		if err != nil || code != 0 {
			t.Fatalf("git %v: exit %d %v %s", args, code, err, se)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-q")
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "c")
	head := git("rev-parse", "HEAD")
	if err := ldrCleanWorktree(dir, head); err != nil {
		t.Fatalf("a clean worktree is refused: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("not an index"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ldrCleanWorktree(dir, head); err == nil || !strings.Contains(err.Error(), "git status --porcelain exits") {
		t.Errorf("a worktree whose git status fails is taken as clean: %v", err)
	}
	if err := ldrCleanWorktree(t.TempDir(), head); err == nil || !strings.Contains(err.Error(), "git rev-parse HEAD exits") {
		t.Errorf("a directory with no repository is taken as a worktree of the head: %v", err)
	}
}
