//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
)

// crRehearsalBinaries are the six release targets of QG-8 and their GOOS/GOARCH.
var crRehearsalBinaries = map[string][2]string{
	"dsh-linux-amd64":       {"linux", "amd64"},
	"dsh-linux-arm64":       {"linux", "arm64"},
	"dsh-darwin-amd64":      {"darwin", "amd64"},
	"dsh-darwin-arm64":      {"darwin", "arm64"},
	"dsh-windows-amd64.exe": {"windows", "amd64"},
	"dsh-windows-arm64.exe": {"windows", "arm64"},
}

// crLanes are the hosted CI lanes of decision platforms-windows-wsl: regression
// signals on Linux and Windows; macOS is out of M1 scope.
var crLanes = []string{"ubuntu-latest", "windows-latest"}

// crModelMarkers name the environment variables that could carry a model
// credential. The preflight reads none (models-signed-in-claude-copilot), so the
// scenarios run it with every such variable removed.
var crModelMarkers = []string{"API_KEY", "DEEPSEEK", "ANTHROPIC", "OPENAI", "CLAUDE", "COPILOT"}

func crIsModelVar(name string) bool {
	upper := strings.ToUpper(name)
	return slices.ContainsFunc(crModelMarkers, func(m string) bool { return strings.Contains(upper, m) })
}

// crEnvWithoutModelVars is crEnv with every model variable removed as well.
func crEnvWithoutModelVars(drop []string, extra ...string) []string {
	env := slices.DeleteFunc(crEnv(drop), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return crIsModelVar(k)
	})
	return append(env, extra...)
}

// crProductModules are the module directories the gate and the scenario index scan.
var crProductModules = []string{"src/go", "src/sdk", "src/harness"}

// crRepoRoot is the repository root, two levels above tools/harness-gate.
func crRepoRoot() (string, error) {
	mod, err := moduleRoot()
	if err != nil {
		return "", err
	}
	root := filepath.Clean(filepath.Join(mod, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(acceptance.IndexPath))); err != nil {
		return "", fmt.Errorf("acceptance index not found under %s: %w", root, err)
	}
	return root, nil
}

// crEnv is a child environment without the variables a scenario controls, plus extra.
func crEnv(drop []string, extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(drop, strings.ToUpper(k))
	})
	return append(env, extra...)
}

var crGoDrop = []string{"CI", "GOFLAGS", "GOWORK", "CGO_ENABLED", "GOOS", "GOARCH"}

// This suite builds its own binaries: the sibling suites remove theirs when they end.
var (
	crBuildOnce sync.Once
	crBuildDir  string
	crGateBin   string // the real harness-gate command
	crDriverBin string // harness-gate with main.go replaced by tlGateDriverSource: one named gate
	crBuildErr  error
)

func crBuild() error {
	crBuildOnce.Do(func() {
		mod, err := moduleRoot()
		if err != nil {
			crBuildErr = err
			return
		}
		if crBuildDir, err = os.MkdirTemp("", "harness-gate-e2e-ci-"); err != nil {
			crBuildErr = err
			return
		}
		env := crEnv(crGoDrop, "GOWORK=off")
		crGateBin = filepath.Join(crBuildDir, exe("harness-gate"))
		if out, _, code, err := crRun(mod, env, "go", "build", "-o", crGateBin, "."); err != nil || code != 0 {
			crBuildErr = fmt.Errorf("build harness-gate (exit %d): %v\n%s", code, err, out)
			return
		}
		src := filepath.Join(crBuildDir, "driver.go")
		if err := os.WriteFile(src, []byte(tlGateDriverSource), 0o644); err != nil {
			crBuildErr = err
			return
		}
		overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(mod, "main.go"): src}})
		ov := filepath.Join(crBuildDir, "overlay.json")
		if err := os.WriteFile(ov, overlay, 0o644); err != nil {
			crBuildErr = err
			return
		}
		crDriverBin = filepath.Join(crBuildDir, exe("gate-driver"))
		if out, errOut, code, err := crRun(mod, env, "go", "build", "-overlay", ov, "-o", crDriverBin, "."); err != nil || code != 0 {
			crBuildErr = fmt.Errorf("build one-gate driver (exit %d): %v\n%s%s", code, err, out, errOut)
		}
	})
	return crBuildErr
}

func crRun(dir string, env []string, name string, args ...string) (string, string, int, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), stderr.String(), 0, nil
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	default:
		return stdout.String(), stderr.String(), -1, fmt.Errorf("run %s %v: %w\n%s", name, args, err, stderr.String())
	}
}

type ciRehearsal struct {
	dirs []string
	root string

	// preflight
	index     *acceptance.Index
	scenarios []acceptance.Scenario
	env       map[string]string
	plan      acceptance.Plan
	planErr   error

	// processes
	stdout, stderr string
	exitCode       int

	// rehearsal
	rehearseEnv []string
	outDir      string
	tagsBefore  string

	// recorded hosted-lane gate (historical: no gate runs in this scenario)
	head       string
	gated      string // story-branch commit recorded in the evidence's Source and build identity row
	closing    string // the squash of that commit on this checkout's history
	closingMsg string // the squash's commit message
	recEnv     string // the record's Environment row
	recIntro   string // the record's sentence above its gate output
	recOutput  string // the record's gate output block

	// scenario index
	vetOut     string
	vetCode    int
	authored   map[string][]string // ID -> scenario files, scanned independently of the gate
	authoredFn map[string]string   // ID -> TestXxx
	formFn     map[string]string   // TestXxx of a //dsh:scenario-form -> the ID it is a form of
}

func (s *ciRehearsal) tempDir() (string, error) {
	dir, err := os.MkdirTemp("", "dsh-e2e-ci-")
	if err != nil {
		return "", err
	}
	s.dirs = append(s.dirs, dir)
	return dir, nil
}

func (s *ciRehearsal) cleanup() {
	for _, d := range s.dirs {
		os.RemoveAll(d)
	}
}

func (s *ciRehearsal) repo() (string, error) {
	if s.root == "" {
		root, err := crRepoRoot()
		if err != nil {
			return "", err
		}
		s.root = root
	}
	return s.root, nil
}

// --- Preflight ------------------------------------------------------------------

func (s *ciRehearsal) anInMemoryIndex(id, stage, authored string) error {
	x, err := acceptance.ParseIndex(strings.NewReader(fmt.Sprintf(
		"built-through: DH-S-1\nstages:\n  %s:\n    - id: %s\n      authored: %s\n      credential: none\n", stage, id, authored)))
	if err != nil {
		return fmt.Errorf("parse in-memory index: %w", err)
	}
	src := fmt.Sprintf("//go:build scenario\n\npackage x\n\nimport \"testing\"\n\n//dsh:scenario %s\nfunc TestX(t *testing.T) {}\n", id)
	scenarios, err := acceptance.ParseScenarioFile("x_scenario_test.go", []byte(src))
	if err != nil {
		return fmt.Errorf("parse in-memory scenario file: %w", err)
	}
	if err := acceptance.Check(x, scenarios); err != nil {
		return fmt.Errorf("in-memory index and scenario disagree before the preflight: %w", err)
	}
	s.index, s.scenarios = x, scenarios
	return nil
}

// envWithoutModelVars injects an environment with no model variable at all: the
// preflight must decide without a key (models-signed-in-claude-copilot).
func (s *ciRehearsal) envWithoutModelVars(require string) error {
	s.env = map[string]string{acceptance.RequireEnv: require, "PATH": "/usr/bin", "DSH_HOME": "/nonexistent"}
	for k := range s.env {
		if crIsModelVar(k) {
			return fmt.Errorf("injected environment holds model variable %s", k)
		}
	}
	return nil
}

func (s *ciRehearsal) preflightRuns() error {
	s.plan, s.planErr = acceptance.Preflight(s.env, s.index, s.scenarios)
	return nil
}

func (s *ciRehearsal) preflightFailsNaming(name string) error {
	if s.planErr == nil {
		return fmt.Errorf("preflight passed with plan %v, want a failure naming %s", s.plan.Tests(), name)
	}
	if !strings.Contains(s.planErr.Error(), name) {
		return fmt.Errorf("preflight failure does not name %s:\n%v", name, s.planErr)
	}
	return nil
}

func (s *ciRehearsal) noScenarioStarted() error {
	if len(s.plan.Scenarios) != 0 || s.plan.RunPattern() != "" || len(s.plan.Tests()) != 0 {
		return fmt.Errorf("failed preflight still plans scenarios: %v (run %q)", s.plan.Tests(), s.plan.RunPattern())
	}
	return nil
}

func (s *ciRehearsal) emptyRequiredRuns() error {
	s.env[acceptance.RequireEnv] = ""
	return s.preflightRuns()
}

func (s *ciRehearsal) preflightPassesEmpty() error {
	if s.planErr != nil {
		return fmt.Errorf("preflight with an empty required list failed: %v", s.planErr)
	}
	return s.noScenarioStarted()
}

// runPreflightSubcommand runs the built "harness-gate preflight" on the repository
// with no model variable in its environment and DSH_REQUIRE_SCENARIOS=require; it
// returns the output, the exit status and the GITHUB_OUTPUT path.
func (s *ciRehearsal) runPreflightSubcommand(require string) (stdout, stderr string, code int, ghOut string, err error) {
	if err = crBuild(); err != nil {
		return
	}
	root, err := s.repo()
	if err != nil {
		return
	}
	dir, err := s.tempDir()
	if err != nil {
		return
	}
	ghOut = filepath.Join(dir, "github_output")
	env := crEnvWithoutModelVars([]string{acceptance.RequireEnv, "GITHUB_OUTPUT"},
		acceptance.RequireEnv+"="+require, "GITHUB_OUTPUT="+ghOut)
	stdout, stderr, code, err = crRun(root, env, crGateBin, "preflight", "--root", root)
	return
}

func (s *ciRehearsal) preflightSubcommandPasses(require string, count int) error {
	stdout, stderr, got, ghOut, err := s.runPreflightSubcommand(require)
	if err != nil {
		return err
	}
	if got != 0 {
		return fmt.Errorf("preflight subcommand exited %d, want 0:\n%s%s", got, stdout, stderr)
	}
	if want := fmt.Sprintf("harness-gate preflight: passed; %d required scenarios", count); !strings.Contains(stdout, want) {
		return fmt.Errorf("preflight subcommand output lacks %q:\n%s", want, stdout)
	}
	data, err := os.ReadFile(ghOut)
	if err != nil {
		return fmt.Errorf("passing preflight wrote no GITHUB_OUTPUT: %w", err)
	}
	if want := fmt.Sprintf("count=%d\n", count); !strings.HasPrefix(string(data), want) {
		return fmt.Errorf("GITHUB_OUTPUT = %q, want it to start with %q", data, want)
	}
	return nil
}

func (s *ciRehearsal) preflightSubcommand(require string, code int, name string) error {
	stdout, stderr, got, ghOut, err := s.runPreflightSubcommand(require)
	if err != nil {
		return err
	}
	if got != code {
		return fmt.Errorf("preflight subcommand exited %d, want %d:\n%s%s", got, code, stdout, stderr)
	}
	if !strings.Contains(stdout, name) || !strings.Contains(stdout, "no scenario is started") {
		return fmt.Errorf("preflight subcommand output does not name %s and say no scenario is started:\n%s", name, stdout)
	}
	if _, err := os.Stat(ghOut); !errors.Is(err, fs.ErrNotExist) {
		data, _ := os.ReadFile(ghOut)
		return fmt.Errorf("failed preflight wrote a scenario plan to GITHUB_OUTPUT (%v):\n%s", err, data)
	}
	return nil
}

// --- Release rehearsal ------------------------------------------------------------

func (s *ciRehearsal) rehearsalEnvironment() error {
	// The gate runs every child on the go floor and fails setup when "go version" is
	// not the floor (M1-G-TOOL-14). Offline, Go cannot fetch or verify a toolchain,
	// so the floor is resolved here, once, with the normal environment, and the
	// offline run starts with that toolchain first on PATH: its "go version" is
	// already the floor and nothing is fetched. The floor check itself stays strict.
	root, err := s.repo()
	if err != nil {
		return err
	}
	floor := "go" + modcheck.Floor
	out, errOut, code, err := crRun(root, crEnv([]string{"GOTOOLCHAIN", "GOWORK"}, "GOTOOLCHAIN="+floor, "GOWORK=off"), "go", "env", "GOROOT")
	if err != nil || code != 0 {
		return fmt.Errorf("resolve the %s toolchain (exit %d): %v\n%s%s", floor, code, err, out, errOut)
	}
	goroot := strings.TrimSpace(out)
	path := filepath.Join(goroot, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	// GOPROXY=off and a dead proxy make any module download or HTTP call fail; the
	// parent's CGO_ENABLED=1 and GOFLAGS=-race must not reach the binaries.
	s.rehearseEnv = crEnv(append(crGoDrop, "GOPROXY", "GOSUMDB", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "PATH", "GOROOT", "GOTOOLCHAIN"),
		"GOWORK=off", "CGO_ENABLED=1", "GOFLAGS=-race", "GOPROXY=off", "GOSUMDB=off",
		"HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9",
		"PATH="+path, "GOROOT="+goroot, "GOTOOLCHAIN=local")
	return nil
}

func (s *ciRehearsal) gitTags(root string) (string, error) {
	out, stderr, code, err := crRun(root, os.Environ(), "git", "for-each-ref", "refs/tags")
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git for-each-ref refs/tags exited %d: %s", code, stderr)
	}
	return out, nil
}

func (s *ciRehearsal) rehearseRuns() error {
	if err := crBuild(); err != nil {
		return err
	}
	root, err := s.repo()
	if err != nil {
		return err
	}
	if s.tagsBefore, err = s.gitTags(root); err != nil {
		return err
	}
	if s.outDir, err = s.tempDir(); err != nil {
		return err
	}
	s.stdout, s.stderr, s.exitCode, err = crRun(root, s.rehearseEnv, crGateBin, "rehearse", "--root", root, "--out", s.outDir)
	return err
}

func (s *ciRehearsal) rehearsalExits0(text string) error {
	if s.exitCode != 0 {
		return fmt.Errorf("rehearse exited %d:\n%s%s", s.exitCode, s.stdout, s.stderr)
	}
	if !strings.Contains(s.stdout, "rehearse: 6 binaries, "+text) {
		return fmt.Errorf("rehearse output lacks %q:\n%s", "rehearse: 6 binaries, "+text, s.stdout)
	}
	return nil
}

func (s *ciRehearsal) sixBinaries() error {
	entries, err := os.ReadDir(s.outDir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		// dist/ is goreleaser's snapshot (the archives and checksums.txt the binaries
		// were extracted from and verified against; plan 19.1.1).
		if e.IsDir() && e.Name() == "dist" {
			continue
		}
		names = append(names, e.Name())
	}
	var want []string
	for n := range crRehearsalBinaries {
		want = append(want, n)
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		return fmt.Errorf("rehearsal directory holds %v, want exactly %v", names, want)
	}
	return nil
}

func (s *ciRehearsal) buildInfoPureGo() error {
	var errs []error
	for name, target := range crRehearsalBinaries {
		info, err := buildinfo.ReadFile(filepath.Join(s.outDir, name))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		set := map[string]string{}
		for _, kv := range info.Settings {
			set[kv.Key] = kv.Value
		}
		want := map[string]string{"CGO_ENABLED": "0", "-trimpath": "true", "GOOS": target[0], "GOARCH": target[1]}
		for k, v := range want {
			if set[k] != v {
				errs = append(errs, fmt.Errorf("%s: build setting %s=%q, want %q", name, k, set[k], v))
			}
		}
		if strings.Contains(set["-tags"], "race") || set["-race"] == "true" {
			errs = append(errs, fmt.Errorf("%s: parent GOFLAGS=-race leaked into the build: %v", name, set))
		}
		if info.Path != "github.com/smartpcr/agent-plugin/src/harness/cmd/dsh" {
			errs = append(errs, fmt.Errorf("%s: main package is %s, want cmd/dsh of src/harness", name, info.Path))
		}
	}
	return errors.Join(errs...)
}

var crShaLine = regexp.MustCompile(`(?m)^([0-9a-f]{64})  (\S+)  version=\S+ vcs\.revision=\S+ vcs\.modified=\S+\r?$`)

func (s *ciRehearsal) shaMatches() error {
	printed := map[string]string{}
	for _, m := range crShaLine.FindAllStringSubmatch(s.stdout, -1) {
		printed[m[2]] = m[1]
	}
	var errs []error
	for name := range crRehearsalBinaries {
		data, err := os.ReadFile(filepath.Join(s.outDir, name))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); printed[name] != got {
			errs = append(errs, fmt.Errorf("%s: printed SHA-256 %q, content hashes to %s", name, printed[name], got))
		}
	}
	if len(printed) != len(crRehearsalBinaries) {
		errs = append(errs, fmt.Errorf("rehearse printed %d SHA-256 lines, want %d:\n%s", len(printed), len(crRehearsalBinaries), s.stdout))
	}
	return errors.Join(errs...)
}

func (s *ciRehearsal) tagsUnchanged() error {
	after, err := s.gitTags(s.root)
	if err != nil {
		return err
	}
	if after != s.tagsBefore {
		return fmt.Errorf("rehearsal changed the repository's tags:\nbefore:\n%s\nafter:\n%s", s.tagsBefore, after)
	}
	return nil
}

// --- Gate on both hosted CI operating systems (recorded runs) ----------------------
//
// This scenario is historical. It runs no gate: it reads the hosted run that the
// Stage 1.4 section of the DH-S-1 evidence record holds for the stage-closing
// commit, and checks that record against what the checkout's history keeps of that
// commit. Its pass says the record is intact and consistent, never that the gate
// passes on this host or on HEAD.

// crClosingSubject finds, on the checkout's history, the squash that put the
// stage-closing commit of Stage 1.4 on main. The commit the evidence record names
// is its story-branch original, which a squash leaves off the history of main.
const crClosingSubject = `^CI and Release Rehearsal \(#13\)$`

// crGit runs git in the repository with the caller's GIT_DIR and GIT_WORK_TREE removed.
func crGit(root string, args ...string) (string, string, int, error) {
	return crRun(root, crEnv([]string{"GIT_DIR", "GIT_WORK_TREE"}), "git", args...)
}

// closingCommitOnHistory anchors the scenario on the squash of the stage-closing
// commit, which every descendant of #13 has, and takes the gated commit from the
// evidence record. The gated commit is the story-branch original: no ref of main
// reaches it, so a fresh clone does not hold it. Its SHA is therefore checked as a
// value (against the record's own text and the squash's message), and its tree is
// compared with the squash's only where the object is present.
func (s *ciRehearsal) closingCommitOnHistory(ctx context.Context) error {
	root, err := s.repo()
	if err != nil {
		return err
	}
	out, stderr, code, err := crGit(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git rev-parse HEAD exited %d: %s", code, stderr)
	}
	s.head = strings.TrimSpace(out)
	for _, rel := range []string{
		".github/workflows/ci.yml", ".github/workflows/harness-scenarios.yml",
		"tools/harness-gate/rehearse.go", "tools/harness-gate/acceptance/scenarios.go",
		"docs/stories/harness-DSH-M1/evidence/DH-S-1.md",
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("HEAD %s does not hold the deliverables of Stage 1.4: %s missing", s.head, rel)
		}
	}

	// The squash, found by subject as the M2 built records find their merged commit.
	// git log walks HEAD's history, so a match is an ancestor of HEAD (or HEAD).
	out, stderr, code, err = crGit(root, "log", "--format=%H", "-E", "--grep", crClosingSubject, "-n", "1", "HEAD")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git log --grep on HEAD %s exited %d: %s", s.head, code, stderr)
	}
	if s.closing = strings.TrimSpace(out); s.closing == "" {
		return fmt.Errorf("HEAD %s has no commit %q on its history (a shallow clone must fetch its full history)", s.head, crClosingSubject)
	}
	out, stderr, code, err = crGit(root, "log", "-n", "1", "--format=%B", s.closing)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git log %s exited %d: %s", s.closing, code, stderr)
	}
	s.closingMsg = out

	// The gated commit, as the record names it.
	sec, err := s.stage14Evidence()
	if err != nil {
		return err
	}
	row := regexp.MustCompile(`(?m)^\| Source and build identity \| .*$`).FindString(sec)
	m := regexp.MustCompile("Commit `([0-9a-f]{40})`").FindStringSubmatch(row)
	if m == nil {
		return fmt.Errorf("Source and build identity row names no 40-hex commit: %q", row)
	}
	s.gated = m[1]

	// The record must name one commit throughout: every build revision and every
	// "at <commit>" of the section is the gated commit.
	var errs []error
	revs := regexp.MustCompile(`vcs\.revision=([0-9a-f]{40})`).FindAllStringSubmatch(sec, -1)
	if len(revs) == 0 {
		errs = append(errs, errors.New("Stage 1.4 record holds no vcs.revision of a built binary"))
	}
	for _, r := range revs {
		if r[1] != s.gated {
			errs = append(errs, fmt.Errorf("Stage 1.4 record holds a binary built at %s, not at the gated commit %s", r[1], s.gated))
		}
	}
	for _, r := range regexp.MustCompile("\\bat `([0-9a-f]{7,40})`").FindAllStringSubmatch(sec, -1) {
		if !strings.HasPrefix(s.gated, r[1]) {
			errs = append(errs, fmt.Errorf("Stage 1.4 record cites commit %s, not the gated commit %s", r[1], s.gated))
		}
	}
	// The squash's message keeps the branch commits it folded; the one that closed
	// the record cites the gated commit, which ties that SHA to this squash without
	// needing the object.
	if !regexp.MustCompile(`\bat ` + s.gated[:7] + `\b`).MatchString(s.closingMsg) {
		errs = append(errs, fmt.Errorf("the message of the squash %s does not cite the gated commit %s", s.closing, s.gated[:7]))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	// Where the object survives (the clone it was made in, or one that fetched the
	// head of pull request #13, which descends from it), the gated code must be
	// identical to the squash's. HEAD is not compared: the record is evidence for
	// the stage-closing code only.
	if _, _, code, err := crGit(root, "rev-parse", "--verify", "--quiet", s.gated+"^{commit}"); err != nil {
		return err
	} else if code != 0 {
		godog.Logf(ctx, "gated commit %s is not in this clone: its tree is not compared with the squash %s, and its identity rests on the record's text and the squash's message (fetching refs/pull/13/head from the GitHub remote brings the commit)",
			s.gated, s.closing)
		return nil
	}
	out, stderr, code, err = crGit(root, "diff", "--stat", s.gated, s.closing, "--", "src", "tools", ".github")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff %s %s exited %d: %s", s.gated, s.closing, code, stderr)
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("the squash %s differs from the gated commit %s under src, tools, .github:\n%s", s.closing, s.gated, out)
	}
	return nil
}

// stage14Evidence returns the Stage 1.4 section of the DH-S-1 evidence record.
func (s *ciRehearsal) stage14Evidence() (string, error) {
	root, err := s.repo()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M1", "evidence", "DH-S-1.md"))
	if err != nil {
		return "", err
	}
	doc := strings.ReplaceAll(string(data), "\r\n", "\n")
	i := strings.Index(doc, "## Stage 1.4")
	if i < 0 {
		return "", errors.New("DH-S-1 evidence record has no Stage 1.4 section")
	}
	sec := doc[i:]
	if j := strings.Index(sec[1:], "\n## "); j >= 0 {
		sec = sec[:j+1]
	}
	return sec, nil
}

// crJob returns the body of the top-level job name of a workflow file.
func crJob(workflow, name string) (string, bool) {
	workflow = strings.ReplaceAll(workflow, "\r\n", "\n")
	start := strings.Index(workflow, "\n  "+name+":\n")
	if start < 0 {
		return "", false
	}
	body := workflow[start+1:]
	next := regexp.MustCompile(`\n  [A-Za-z0-9_-]+:\n`).FindStringIndex(body[1:])
	if next != nil {
		body = body[:next[0]+1]
	}
	return body, true
}

func (s *ciRehearsal) ciHarnessJob() error {
	data, err := os.ReadFile(filepath.Join(s.root, ".github", "workflows", "ci.yml"))
	if err != nil {
		return err
	}
	job, ok := crJob(string(data), "harness")
	if !ok {
		return errors.New("ci.yml has no harness job")
	}
	var errs []error
	for _, want := range []string{
		"os: [" + strings.Join(crLanes, ", ") + "]",
		"runs-on: ${{ matrix.os }}",
		`CGO_ENABLED: "1"`,
		"GOWORK=off go -C tools/harness-gate run . --root ../..",
	} {
		if !strings.Contains(job, want) {
			errs = append(errs, fmt.Errorf("harness job of ci.yml lacks %q", want))
		}
	}
	if regexp.MustCompile(`(?i)secrets\.`).MatchString(job) {
		errs = append(errs, errors.New("harness job of ci.yml reads a secret; it must be keyless"))
	}
	rehearse := regexp.MustCompile(`if: runner\.os == 'Linux'\n\s+run: \|\n(?:.*\n)*?.*run \. rehearse --root \.\./\.\.`)
	if !rehearse.MatchString(job) {
		errs = append(errs, errors.New("harness job of ci.yml does not run the rehearsal on the Linux lane only"))
	}
	return errors.Join(errs...)
}

// ciVerifiesCCompiler checks the workflow, not this host: -race needs a C compiler
// on every hosted lane, so the harness job must provision one on Windows and verify
// it on every lane before the gate step.
func (s *ciRehearsal) ciVerifiesCCompiler() error {
	data, err := os.ReadFile(filepath.Join(s.root, ".github", "workflows", "ci.yml"))
	if err != nil {
		return err
	}
	job, ok := crJob(string(data), "harness")
	if !ok {
		return errors.New("ci.yml has no harness job")
	}
	var errs []error
	// The lines between are the step's own: a line starting "- " would be the next step.
	provision := regexp.MustCompile(`- name: Provision a C compiler \(Windows\)\n\s+if: runner\.os == 'Windows'\n(?:\s+[^\s-].*\n)*?\s+install: mingw-w64-ucrt-x86_64-gcc\n`)
	if !provision.MatchString(job) {
		errs = append(errs, errors.New("harness job of ci.yml does not provision MSYS2 UCRT64 gcc on the Windows lane"))
	}
	// "run:" directly under the name: the step has no "if:", so it runs on every lane.
	verify := regexp.MustCompile(`- name: Verify the C compiler\n\s+run: \|\n\s+cc="\$\(go env CC\)"\n(?:\s+[^\s-].*\n)*?\s+"\$cc" --version\n`).FindStringIndex(job)
	gate := strings.Index(job, "GOWORK=off go -C tools/harness-gate run . --root ../..")
	switch {
	case verify == nil:
		errs = append(errs, errors.New(`harness job of ci.yml has no unconditional step that runs "$(go env CC)" --version`))
	case gate >= 0 && gate < verify[1]:
		errs = append(errs, errors.New("harness job of ci.yml does not verify the C compiler before the gate step"))
	}
	return errors.Join(errs...)
}

// recordedHostedRunRead reads, from the Stage 1.4 record, the environment of the
// hosted run and the gate output the record gives for its lanes. Nothing runs.
func (s *ciRehearsal) recordedHostedRunRead() error {
	sec, err := s.stage14Evidence()
	if err != nil {
		return err
	}
	if s.recEnv = regexp.MustCompile(`(?m)^\| Environment \| .*$`).FindString(sec); s.recEnv == "" {
		return errors.New("Stage 1.4 record has no Environment row")
	}
	i := strings.Index(sec, "\n### Gate output")
	if i < 0 {
		return errors.New("Stage 1.4 record has no Gate output subsection")
	}
	sub := sec[i+1:]
	if j := strings.Index(sub, "\n### "); j >= 0 {
		sub = sub[:j]
	}
	loc := regexp.MustCompile("(?s)\n```text\n(.*?)\n```\n").FindStringSubmatchIndex(sub)
	if loc == nil {
		return errors.New("Gate output subsection of the Stage 1.4 record holds no text block")
	}
	s.recIntro, s.recOutput = sub[:loc[0]], sub[loc[2]:loc[3]]
	return nil
}

func (s *ciRehearsal) recordedEnvironmentHosted() error {
	wants := []string{"GitHub-hosted", "`CGO_ENABLED=1`"}
	for _, lane := range crLanes {
		wants = append(wants, "`"+lane+"`")
	}
	var errs []error
	for _, want := range wants {
		if !strings.Contains(s.recEnv, want) {
			errs = append(errs, fmt.Errorf("Environment row of the Stage 1.4 record lacks %s: %q", want, s.recEnv))
		}
	}
	return errors.Join(errs...)
}

// crClosingGates is the gate list of the stage-closing code, read from the squash:
// the gates the recorded run had to pass. Today's list is longer and is not used.
func (s *ciRehearsal) crClosingGates() ([]string, error) {
	const file = "tools/harness-gate/gates.go"
	out, stderr, code, err := crGit(s.root, "show", s.closing+":"+file)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("git show %s:%s exited %d: %s", s.closing, file, code, stderr)
	}
	var gates []string
	for _, m := range regexp.MustCompile(`(?m)^\t\t\{Name: "([a-z-]+)", Title: `).FindAllStringSubmatch(out, -1) {
		gates = append(gates, m[1])
	}
	if len(gates) == 0 {
		return nil, fmt.Errorf("%s of the squash %s lists no gate", file, s.closing)
	}
	return gates, nil
}

// recordedOutputAllPassed checks the recorded gate output against the gate list of
// the stage-closing code: one PASS line per gate, in order, nothing else from the
// runner, and the closing line counting them all.
func (s *ciRehearsal) recordedOutputAllPassed() error {
	gates, err := s.crClosingGates()
	if err != nil {
		return err
	}
	var errs []error
	if !strings.Contains(s.recIntro, "Every lane ends identically") {
		errs = append(errs, fmt.Errorf("the record does not give its gate output as the end of every lane: %q", s.recIntro))
	}
	lines := strings.Split(s.recOutput, "\n")
	want := fmt.Sprintf("harness-gate: PASSED all %d gates", len(gates))
	if last := lines[len(lines)-1]; last != want {
		errs = append(errs, fmt.Errorf("recorded gate output ends with %q, want %q", last, want))
	}
	var passed []string
	for _, l := range lines[:len(lines)-1] {
		rest, ok := strings.CutPrefix(l, "harness-gate: ")
		if !ok {
			continue // a gate's own output, such as the scenario-index count
		}
		name, ok := strings.CutPrefix(rest, "PASS ")
		if !ok {
			errs = append(errs, fmt.Errorf("recorded gate output holds a runner line that is not a pass: %q", l))
			continue
		}
		passed = append(passed, name)
	}
	if !slices.Equal(passed, gates) {
		errs = append(errs, fmt.Errorf("recorded gate output passes %v, want the gates of the stage-closing commit %v", passed, gates))
	}
	return errors.Join(errs...)
}

func (s *ciRehearsal) evidenceRecordsLanes() error {
	sec, err := s.stage14Evidence()
	if err != nil {
		return err
	}
	var errs []error
	runRow := regexp.MustCompile(`(?m)^\| Run identifiers \| .*$`).FindString(sec)
	run := regexp.MustCompile(`actions/runs/(\d+)\)`).FindStringSubmatch(runRow)
	if run == nil {
		errs = append(errs, fmt.Errorf("Run identifiers row names no CI run id: %q", runRow))
	}
	if s.gated != "" && !strings.Contains(runRow, "at `"+s.gated[:7]+"`") {
		errs = append(errs, fmt.Errorf("Run identifiers row does not name the gated commit %s: %q", s.gated[:7], runRow))
	}
	// The squash's message cites the run that closed the record; it must be this one.
	if run != nil && !strings.Contains(s.closingMsg, "CI run "+run[1]+" at ") {
		errs = append(errs, fmt.Errorf("the message of the squash %s does not cite the recorded run %s", s.closing, run[1]))
	}
	jobIDs := map[string]int64{}
	for _, lane := range crLanes {
		m := regexp.MustCompile("`harness \\(" + regexp.QuoteMeta(lane) + "\\)` (\\d+)").FindStringSubmatch(runRow)
		if m == nil {
			errs = append(errs, fmt.Errorf("Run identifiers row names no job id for harness (%s)", lane))
		} else {
			var id int64
			fmt.Sscan(m[1], &id)
			jobIDs["harness ("+lane+")"] = id
		}
		if !regexp.MustCompile(`(?m)^\| ` + "`harness \\(" + regexp.QuoteMeta(lane) + "\\)`" + ` \| pass, all 8 gates \|$`).MatchString(sec) {
			errs = append(errs, fmt.Errorf("lane table records no pass of all 8 gates for harness (%s)", lane))
		}
	}
	if !strings.Contains(runRow, "all success") {
		errs = append(errs, fmt.Errorf("Run identifiers row does not record all lanes successful: %q", runRow))
	}
	if !strings.Contains(sec, "harness-gate: PASSED all 8 gates\n```") {
		errs = append(errs, errors.New("recorded lane output does not end with every gate passed"))
	}
	if run != nil && len(jobIDs) == len(crLanes) {
		errs = append(errs, s.recordedRunMatches(run[1], jobIDs))
	}
	return errors.Join(errs...)
}

type crGHJob struct {
	DatabaseID int64  `json:"databaseId"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// recordedRunMatches confirms through the GitHub API, when a token is supplied,
// that the recorded run ran on the gated commit and each recorded harness job
// succeeded. Without a token only the offline commit identity check applies.
func (s *ciRehearsal) recordedRunMatches(runID string, jobIDs map[string]int64) error {
	if os.Getenv("GH_TOKEN") == "" && os.Getenv("GITHUB_TOKEN") == "" {
		return nil
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("GH_TOKEN is set but gh is not on PATH: %w", err)
	}
	out, stderr, code, err := crRun(s.root, os.Environ(), "gh", "run", "view", runID,
		"-R", "smartpcr/agent-plugin", "--json", "headSha,conclusion,jobs")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("gh run view %s exited %d: %s", runID, code, stderr)
	}
	var got struct {
		HeadSha    string    `json:"headSha"`
		Conclusion string    `json:"conclusion"`
		Jobs       []crGHJob `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		return fmt.Errorf("gh run view %s: %w", runID, err)
	}
	var errs []error
	if got.HeadSha != s.gated {
		errs = append(errs, fmt.Errorf("run %s ran on %s, evidence records %s", runID, got.HeadSha, s.gated))
	}
	if got.Conclusion != "success" {
		errs = append(errs, fmt.Errorf("run %s concluded %q, want success", runID, got.Conclusion))
	}
	for name, id := range jobIDs {
		i := slices.IndexFunc(got.Jobs, func(j crGHJob) bool {
			return j.DatabaseID == id
		})
		switch {
		case i < 0:
			errs = append(errs, fmt.Errorf("run %s has no job %d (%s)", runID, id, name))
		case got.Jobs[i].Name != name:
			errs = append(errs, fmt.Errorf("job %d is %q, evidence records %q", id, got.Jobs[i].Name, name))
		case got.Jobs[i].Conclusion != "success":
			errs = append(errs, fmt.Errorf("job %d (%s) concluded %q, want success", id, name, got.Jobs[i].Conclusion))
		}
	}
	return errors.Join(errs...)
}

// --- Scenario index ---------------------------------------------------------------

// crDirective matches a scenario test's directive and, with its first group
// set, a //dsh:scenario-form one: a further test of an indexed scenario, which
// is not that scenario's test (acceptance.VariantDirective).
var crDirective = regexp.MustCompile(`(?m)^//dsh:scenario(-form)? (\S+)\s*\nfunc (Test\w+)\(`)

func (s *ciRehearsal) theCheckoutFiles(scenarioFile, index string) error {
	root, err := s.repo()
	if err != nil {
		return err
	}
	for _, rel := range []string{scenarioFile, index} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("%s not in the checkout: %w", rel, err)
		}
	}
	// Scan the authored scenarios independently of the gate's scanner.
	s.authored, s.authoredFn, s.formFn = map[string][]string{}, map[string]string{}, map[string]string{}
	for _, mod := range crProductModules {
		base := filepath.Join(root, filepath.FromSlash(mod))
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != base && (d.Name() == "testdata" || d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), "_scenario_test.go") {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			src := strings.ReplaceAll(string(data), "\r\n", "\n")
			if !strings.HasPrefix(src, "//go:build scenario\n") {
				return fmt.Errorf("%s does not start with //go:build scenario", p)
			}
			rel, _ := filepath.Rel(root, p)
			ms := crDirective.FindAllStringSubmatch(src, -1)
			if len(ms) == 0 {
				return fmt.Errorf("%s has no //dsh:scenario directive on a TestXxx function", rel)
			}
			for _, m := range ms {
				if m[1] != "" {
					// A form authors no ID: the index sees one test per ID.
					s.formFn[m[3]] = m[2]
					continue
				}
				s.authored[m[2]] = append(s.authored[m[2]], filepath.ToSlash(rel))
				s.authoredFn[m[2]] = m[3]
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if got := s.authored["DH-E-TOOLCHAIN-2"]; !slices.Equal(got, []string{scenarioFile}) {
		return fmt.Errorf("DH-E-TOOLCHAIN-2 authored in %v, want exactly %s", got, scenarioFile)
	}
	if s.index, err = acceptance.ReadIndex(root); err != nil {
		return err
	}
	return nil
}

func (s *ciRehearsal) scenarioIndexGateRuns() error {
	if err := crBuild(); err != nil {
		return err
	}
	var err error
	s.stdout, s.stderr, s.exitCode, err = crRun(s.root, crEnv(crGoDrop, "GOWORK=off"), crDriverBin, "scenario-index", s.root)
	return err
}

func (s *ciRehearsal) vetRuns(command string) error {
	args := strings.Fields(command)
	if len(args) < 2 || args[0] != "go" {
		return fmt.Errorf("unexpected command %q", command)
	}
	out, errOut, code, err := crRun(s.root, crEnv(crGoDrop, "GOWORK=off"), "go", args[1:]...)
	s.vetOut, s.vetCode = out+errOut, code
	return err
}

func (s *ciRehearsal) scenarioIndexPasses() error {
	if s.exitCode != 0 || !strings.Contains(s.stdout, "harness-gate: PASS scenario-index") {
		return fmt.Errorf("scenario-index gate exited %d:\n%s%s", s.exitCode, s.stdout, s.stderr)
	}
	return nil
}

func (s *ciRehearsal) exactlyOneIndexEntry() error {
	raw, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(acceptance.IndexPath)))
	if err != nil {
		return err
	}
	var errs []error
	for id, files := range s.authored {
		if len(files) != 1 {
			errs = append(errs, fmt.Errorf("%s is authored %d times: %v", id, len(files), files))
		}
		var stages []string
		for _, st := range s.index.Stages {
			for _, e := range st.Scenarios {
				if e.ID == id {
					stages = append(stages, st.ID)
				}
			}
		}
		lines := regexp.MustCompile(`(?m)^\s*- id: `+regexp.QuoteMeta(id)+`\s*$`).FindAllString(string(raw), -1)
		if len(stages) != 1 || len(lines) != 1 {
			errs = append(errs, fmt.Errorf("%s (%v) appears in %d index entries %v (%d raw lines), want exactly one", id, files, len(stages), stages, len(lines)))
		}
	}
	return errors.Join(errs...)
}

func (s *ciRehearsal) indexedUnder(id, stage string) error {
	st, ok := s.index.Stage(stage)
	if !ok {
		return fmt.Errorf("index has no stage %s", stage)
	}
	if !slices.ContainsFunc(st.Scenarios, func(e acceptance.Entry) bool { return e.ID == id }) {
		return fmt.Errorf("%s is not indexed under %s: %v", id, stage, st.Scenarios)
	}
	return nil
}

func (s *ciRehearsal) builtThroughHaveFiles() error {
	built, ok := acceptance.StageNumber(s.index.BuiltThrough)
	if !ok {
		return fmt.Errorf("built-through %q is not a stage", s.index.BuiltThrough)
	}
	var errs []error
	checked := 0
	for _, st := range s.index.Stages {
		for _, e := range st.Scenarios {
			n, _ := acceptance.StageNumber(e.Authored)
			if n > built {
				continue
			}
			checked++
			if len(s.authored[e.ID]) == 0 {
				errs = append(errs, fmt.Errorf("%s (under %s, authored %s, built through %s) has no scenario file", e.ID, st.ID, e.Authored, s.index.BuiltThrough))
			}
		}
	}
	if checked == 0 {
		errs = append(errs, fmt.Errorf("no index ID is authored at or before %s; the check proves nothing", s.index.BuiltThrough))
	}
	return errors.Join(errs...)
}

func (s *ciRehearsal) vetExits0() error {
	if s.vetCode != 0 {
		return fmt.Errorf("go vet -tags scenario exited %d:\n%s", s.vetCode, s.vetOut)
	}
	return nil
}

// crList runs go test -list over every package of src/harness with tags, as the gate does.
func (s *ciRehearsal) crList(tags string) (map[string]bool, error) {
	out, errOut, code, err := crRun(filepath.Join(s.root, "src", "harness"), crEnv(crGoDrop, "GOWORK=off"),
		"go", "test", tags, "-list", ".", "./...")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("go test %s -list exited %d:\n%s%s", tags, code, out, errOut)
	}
	listed := map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		listed[strings.TrimSpace(l)] = true
	}
	return listed, nil
}

func (s *ciRehearsal) defaultListsNoScenario() error {
	listed, err := s.crList("-tags=")
	if err != nil {
		return err
	}
	var leaked []string
	for id, fn := range s.authoredFn {
		if listed[fn] {
			leaked = append(leaked, id+" "+fn)
		}
	}
	for fn, id := range s.formFn {
		if listed[fn] {
			leaked = append(leaked, id+" "+fn+" (form)")
		}
	}
	if len(leaked) > 0 {
		return fmt.Errorf("the default gate test run lists scenario tests: %v", leaked)
	}
	return nil
}

func (s *ciRehearsal) taggedLists(tags, test string) error {
	listed, err := s.crList(tags)
	if err != nil {
		return err
	}
	if !listed[test] {
		return fmt.Errorf("go test %s -list does not list %s", tags, test)
	}
	return nil
}

// InitializeScenario_repository_modules_and_quality_gates_ci_and_release_rehearsal
// registers the steps of Stage 1.4 (CI and release rehearsal).
func InitializeScenario_repository_modules_and_quality_gates_ci_and_release_rehearsal(ctx *godog.ScenarioContext) {
	s := &ciRehearsal{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^an in-memory acceptance index with "([^"]*)" under "([^"]*)" authored at "([^"]*)" and its scenario test$`, s.anInMemoryIndex)
	ctx.Step(`^an injected environment map with no model variables and DSH_REQUIRE_SCENARIOS "([^"]*)"$`, s.envWithoutModelVars)
	ctx.Step(`^the preflight decision function runs$`, s.preflightRuns)
	ctx.Step(`^it returns a failure naming "([^"]*)"$`, s.preflightFailsNaming)
	ctx.Step(`^no scenario is started$`, s.noScenarioStarted)
	ctx.Step(`^DSH_REQUIRE_SCENARIOS is empty and the preflight decision function runs$`, s.emptyRequiredRuns)
	ctx.Step(`^the preflight passes with an empty plan$`, s.preflightPassesEmpty)
	ctx.Step(`^the preflight subcommand on the repository with no model variables and DSH_REQUIRE_SCENARIOS "([^"]*)" exits (\d+) naming "([^"]*)" and writes no scenario plan$`, s.preflightSubcommand)
	ctx.Step(`^the preflight subcommand on the repository with no model variables and DSH_REQUIRE_SCENARIOS "([^"]*)" exits 0 and plans (\d+) scenarios$`, s.preflightSubcommandPasses)

	ctx.Step(`^GOWORK=off, a parent environment with CGO_ENABLED=1 and GOFLAGS=-race, and no network$`, s.rehearsalEnvironment)
	ctx.Step(`^harness-gate rehearse --out a temporary directory runs on the repository$`, s.rehearseRuns)
	ctx.Step(`^the rehearsal exits 0 and reports "([^"]*)"$`, s.rehearsalExits0)
	ctx.Step(`^the temporary directory holds exactly the six binaries for linux, darwin, windows on amd64 and arm64$`, s.sixBinaries)
	ctx.Step(`^each binary's embedded build info records CGO_ENABLED=0, -trimpath and its own GOOS and GOARCH$`, s.buildInfoPureGo)
	ctx.Step(`^the printed SHA-256 of each binary matches its content$`, s.shaMatches)
	ctx.Step(`^the repository's tags are unchanged$`, s.tagsUnchanged)

	ctx.Step(`^the squash of the Stage 1\.4 stage-closing commit on this checkout's history and the gated commit the DH-S-1 evidence record names$`, s.closingCommitOnHistory)
	ctx.Step(`^the harness job of ci\.yml runs the gate on ubuntu-latest and windows-latest with CGO_ENABLED=1$`, s.ciHarnessJob)
	ctx.Step(`^the harness job of ci\.yml verifies a C compiler for -race on every lane before the gate$`, s.ciVerifiesCCompiler)
	ctx.Step(`^the historical record of the hosted run of the gated commit is read from the DH-S-1 evidence record, with no gate run on this host$`, s.recordedHostedRunRead)
	ctx.Step(`^the recorded environment is GitHub-hosted ubuntu-latest and windows-latest with CGO_ENABLED=1$`, s.recordedEnvironmentHosted)
	ctx.Step(`^the recorded gate output, the same for every lane, ends with every gate of the stage-closing commit passed$`, s.recordedOutputAllPassed)
	ctx.Step(`^the DH-S-1 evidence record names the run id and a passing result for each of ubuntu-latest and windows-latest$`, s.evidenceRecordsLanes)

	ctx.Step(`^"([^"]*)" and "([^"]*)" in the checkout$`, s.theCheckoutFiles)
	ctx.Step(`^the gate's scenario-index check runs on the repository$`, s.scenarioIndexGateRuns)
	ctx.Step(`^"(go -C src/harness vet -tags scenario \./\.\.\.)" runs$`, s.vetRuns)
	ctx.Step(`^the scenario-index check passes$`, s.scenarioIndexPasses)
	ctx.Step(`^every \*_scenario_test\.go ID appears in exactly one index entry$`, s.exactlyOneIndexEntry)
	ctx.Step(`^"([^"]*)" is indexed under "([^"]*)"$`, s.indexedUnder)
	ctx.Step(`^every index ID authored at or before the built-through stage has a scenario file$`, s.builtThroughHaveFiles)
	ctx.Step(`^the vet exits 0$`, s.vetExits0)
	ctx.Step(`^the default gate go test run lists zero scenario tests$`, s.defaultListsNoScenario)
	ctx.Step(`^a "([^"]*)" listing does list "([^"]*)"$`, func(tags, test string) error {
		return s.taggedLists(strings.ReplaceAll(tags, " ", "="), test)
	})
}

func TestE2E_repository_modules_and_quality_gates_ci_and_release_rehearsal(t *testing.T) {
	t.Cleanup(func() {
		if crBuildDir != "" {
			os.RemoveAll(crBuildDir)
		}
	})
	suite := godog.TestSuite{
		Name:                "repository_modules_and_quality_gates_ci_and_release_rehearsal",
		ScenarioInitializer: InitializeScenario_repository_modules_and_quality_gates_ci_and_release_rehearsal,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"repository_modules_and_quality_gates_ci_and_release_rehearsal.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
