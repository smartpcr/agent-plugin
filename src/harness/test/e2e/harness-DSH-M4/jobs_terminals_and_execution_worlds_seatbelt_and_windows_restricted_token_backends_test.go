//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// The wsl.sh lane from a Windows host: the parent cross-compiles this suite and
// dsh for linux and runs the @lane-linux row inside WSL with sbwChildEnv naming
// the row's tag and sbwDshEnv the linux dsh. The child asserts every step of
// the row itself and records what it observed at sbwReportEnv; the parent
// asserts its Then steps on that record.
const (
	sbwChildEnv  = "SBW_LANE_CHILD"
	sbwReportEnv = "SBW_LANE_REPORT"
	sbwDshEnv    = "SBW_LANE_DSH"
	sbwLanesEnv  = "SBW_LANES"
	sbwTestName  = "TestE2E_jobs_terminals_and_execution_worlds_seatbelt_and_windows_restricted_token_backends"
	sbwRunLimit  = 4 * time.Minute
)

// sbwStallEnv marks this binary re-executed as a restricted-token preparer that
// stalls after journalling its intent row (served by the windows companion
// file's init); sbwJournalled is the line it prints once the row is committed.
const (
	sbwStallEnv   = "SBWE2E_STALL"
	sbwJournalled = "sbw-journalled"
)

var (
	// sbwOuterT is the suite's *testing.T: temp dirs and the dsh build live in it.
	sbwOuterT *testing.T
	// sbwBin is ./cmd/dsh of this checkout for this lane, with the testhook tag
	// (the shell registry and the real shell tools).
	sbwBin string
	// sbwDescriptor and sbwCanonical are the Windows access-control API
	// (winacl.System); set by the windows companion file, nil elsewhere.
	sbwDescriptor func(string) (string, error)
	sbwCanonical  func(string) (string, error)
)

// sbwModRoot is the harness module, relative to this package.
var sbwModRoot = filepath.Join("..", "..", "..")

// sbwState is one scenario's state.
type sbwState struct {
	// Seatbelt.
	sbArgs  local.SeatbeltArgs
	tokens  [][2]string
	profile string

	// Windows restricted token.
	root, scratch string
	before        string
	killed        []sbwGrantRow
	cleanup       sbwCleanupDoc

	// bwrap.
	remote   bool
	runtime  string
	scripts  []string
	obs      sbwObs
	observed bool
}

// --- Seatbelt profile ----------------------------------------------------------

// sbwFixture is an absolute, clean path on this lane that is never touched.
func sbwFixture(name string) string {
	if runtime.GOOS == "windows" {
		return `C:\sbw-fixture\` + name
	}
	return "/sbw-fixture/" + name
}

// sbwQuoted is p as the profile quotes it.
func sbwQuoted(p string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
}

// seatbeltPolicy mints the policy as the resolver would and admits the
// endpoint through the policy itself (Policy.WithEndpoint), so the profile is
// built from what the shell tool hands the backend. Paths are recorded with
// the golden's tokens so the comparison is the same on every lane.
func (s *sbwState) seatbeltPolicy() error {
	path := func(token, p string) string {
		s.tokens = append(s.tokens, [2]string{sbwQuoted(p), `"` + token + `"`})
		return p
	}
	h := path("<HOME>", sbwFixture("home"))
	path("<HOME>/secrets", filepath.Join(h, "secrets"))
	path("<HOME>/run", filepath.Join(h, "run"))
	p, err := sandboxtest.Issue(sandbox.WorkspaceWrite, false, path("<P>", sbwFixture("project")))
	if err != nil {
		return err
	}
	if p, err = p.WithEndpoint(path("<ENDPOINT>", sbwFixture("endpoint"))); err != nil {
		return err
	}
	if p.Network() || len(p.WriteRoots()) != 1 || p.Mode() != sandbox.WorkspaceWrite {
		return fmt.Errorf("policy = mode %s, network %v, roots %+v; want workspace-write, network denied, one root", p.Mode(), p.Network(), p.WriteRoots())
	}
	s.sbArgs = local.SeatbeltArgs{
		Host:     local.Host{Exe: path("<DSH>", sbwFixture("dsh")), Home: h},
		Canary:   path("<CANARY>", sbwFixture("canary")),
		Temp:     []string{path("<TMP>", sbwFixture("tmp"))},
		Endpoint: p.Endpoint(),
		Policy:   p,
	}
	return nil
}

func (s *sbwState) buildSeatbelt() (string, error) {
	text, err := local.SeatbeltProfile(s.sbArgs)
	if err != nil {
		return "", err
	}
	for _, tok := range s.tokens {
		text = strings.ReplaceAll(text, tok[0], tok[1])
	}
	return text, nil
}

func (s *sbwState) runSeatbeltBuilder() (err error) {
	s.profile, err = s.buildSeatbelt()
	return err
}

func (s *sbwState) profileEqualsGolden(rel string) error {
	want, err := os.ReadFile(filepath.Join(sbwModRoot, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if s.profile != string(want) {
		return fmt.Errorf("the Seatbelt profile differs from %s\n--- got\n%s--- want\n%s", rel, s.profile, want)
	}
	return nil
}

func (s *sbwState) profileStable() error {
	again, err := s.buildSeatbelt()
	if err != nil {
		return err
	}
	if again != s.profile {
		return fmt.Errorf("a second build differs:\n%s\nfirst:\n%s", again, s.profile)
	}
	return nil
}

// --- the win.ps1 lane: restricted-token grant journal ----------------------------

// sbwGrantRow is one row of `dsh sandbox grants --json`.
type sbwGrantRow struct {
	Path  string `json:"path"`
	SID   string `json:"sid"`
	State string `json:"state"`
	Owner string `json:"owner"`
}

// sbwCleanupDoc is `dsh sandbox cleanup --json`.
type sbwCleanupDoc struct {
	Undone []sbwGrantRow `json:"undone"`
	Left   []string      `json:"left"`
	Shared []string      `json:"shared"`
}

func sbwNonElevated() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	groups, err := exec.CommandContext(ctx, "whoami.exe", "/groups").Output()
	if err != nil {
		return fmt.Errorf("preflight could not read the token's integrity level: %w", err)
	}
	if g := string(groups); strings.Contains(g, "S-1-16-12288") || strings.Contains(g, "S-1-16-16384") {
		return errors.New("the win.ps1 lane runs non-elevated; this process is elevated")
	}
	return nil
}

func (s *sbwState) theWinLane() error {
	if runtime.GOOS != "windows" || sbwDescriptor == nil {
		return fmt.Errorf("this host is %s, not the win.ps1 lane", runtime.GOOS)
	}
	if err := sbwNonElevated(); err != nil {
		return err
	}
	s.root = sbwOuterT.TempDir()
	if err := home.Ensure(home.New(s.root)); err != nil {
		return err
	}
	dir, err := sbwCanonical(sbwOuterT.TempDir())
	if err != nil {
		return err
	}
	s.scratch = dir
	s.before, err = sbwDescriptor(dir)
	return err
}

// killBetweenJournalAndGrant re-executes this binary as a preparer whose grant
// reports and stalls: once it says its intent row is committed, it is killed.
func (s *sbwState) killBetweenJournalAndGrant() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), sbwStallEnv+"="+s.root+"|"+s.scratch)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	// The preparer's stalled grant reads its stdin until the kill; hold it open.
	hold, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer hold.Close()
	if err := cmd.Start(); err != nil {
		return err
	}
	var seen []string
	reached := false
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		seen = append(seen, sc.Text())
		if sc.Text() == sbwJournalled {
			reached = true
			break
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !reached {
		return fmt.Errorf("the preparer never reached its grant: stdout %q\nstderr:\n%s", seen, errOut.String())
	}
	s.killed, err = s.grantRows()
	return err
}

func (s *sbwState) dsh(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, sbwBin, append([]string{"--home", s.root}, args...)...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("dsh %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, out.String(), errOut.String())
	}
	return out.String(), nil
}

func (s *sbwState) grantRows() ([]sbwGrantRow, error) {
	out, err := s.dsh("sandbox", "grants", "--json")
	if err != nil {
		return nil, err
	}
	var rows []sbwGrantRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("dsh sandbox grants --json: %w\n%s", err, out)
	}
	return rows, nil
}

func (s *sbwState) journalHoldsIntent(state string) error {
	if len(s.killed) != 1 || s.killed[0].State != state || s.killed[0].Path != s.scratch {
		return fmt.Errorf("journal after the kill = %+v; want one %q row for %s", s.killed, state, s.scratch)
	}
	return nil
}

func (s *sbwState) aclUnchanged() error {
	got, err := sbwDescriptor(s.scratch)
	if err != nil {
		return err
	}
	if got != s.before {
		return fmt.Errorf("the scratch directory's ACL is\n%s\nwant its pre-run ACL\n%s", got, s.before)
	}
	return nil
}

func (s *sbwState) runCleanup() error {
	out, err := s.dsh("sandbox", "cleanup", "--json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), &s.cleanup); err != nil {
		return fmt.Errorf("dsh sandbox cleanup --json: %w\n%s", err, out)
	}
	return nil
}

func (s *sbwState) cleanupUndid() error {
	c := s.cleanup
	if len(c.Undone) != 1 || c.Undone[0].Path != s.scratch || len(c.Left) != 0 {
		return fmt.Errorf("cleanup = %+v; want %s undone and nothing left", c, s.scratch)
	}
	return nil
}

func (s *sbwState) journalEmpty() error {
	rows, err := s.grantRows()
	if err != nil {
		return err
	}
	if len(rows) != 0 {
		return fmt.Errorf("journal after cleanup = %+v; want empty", rows)
	}
	return nil
}

// --- the wsl.sh lane: bwrap admits the endpoint, denies the network -------------

// sbwObs is what the bwrap row observed; a child on the wsl.sh lane records it.
type sbwObs struct {
	GOOS    string               `json:"goos"`
	Exit    int                  `json:"exit"`
	Stdout  string               `json:"stdout"`
	Stderr  string               `json:"stderr"`
	Session string               `json:"session"`
	Calls   []tools.EndpointCall `json:"calls"`
	Results []sbwShellResult     `json:"results"`
}

// sbwShellResult is the part of a shell tool's structured result asserted on.
type sbwShellResult struct {
	ExitCode int `json:"exit_code"`
	Stdout   struct {
		Tail string `json:"tail"`
	} `json:"stdout"`
	Stderr struct {
		Tail string `json:"tail"`
	} `json:"stderr"`
	Confinement struct {
		Mode    string   `json:"mode"`
		State   string   `json:"state"`
		Backend string   `json:"backend"`
		Missing []string `json:"missing"`
		Denied  []string `json:"denied"`
	} `json:"confinement"`
}

func sbwWSL(d time.Duration, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wsl.exe", append([]string{"-e"}, argv...)...).CombinedOutput()
	return string(out), err
}

func (s *sbwState) theWSLLane() error {
	switch runtime.GOOS {
	case "linux":
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "bwrap", "--version").CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "bubblewrap ") {
			return fmt.Errorf("preflight `bwrap --version` failed: %v: %q", err, out)
		}
		out, err = exec.CommandContext(ctx, "curl", "--version").CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "curl ") {
			return fmt.Errorf("preflight `curl --version` failed: %v: %q", err, out)
		}
		return nil
	case "windows":
		if out, err := sbwWSL(60*time.Second, "uname", "-s"); err != nil || strings.TrimSpace(out) != "Linux" {
			return fmt.Errorf("the wsl.sh lane is unreachable: WSL has no running Linux distribution (uname -s = %q): %v", out, err)
		}
		if out, err := sbwWSL(30*time.Second, "bwrap", "--version"); err != nil || !strings.HasPrefix(out, "bubblewrap ") {
			return fmt.Errorf("preflight `bwrap --version` failed on the wsl.sh lane: %v: %q", err, out)
		}
		if out, err := sbwWSL(30*time.Second, "curl", "--version"); err != nil || !strings.HasPrefix(out, "curl ") {
			return fmt.Errorf("preflight `curl --version` failed on the wsl.sh lane: %v: %q", err, out)
		}
		s.remote = true
		return nil
	}
	return fmt.Errorf("this host is %s: the wsl.sh lane is reachable only natively or through WSL on Windows", runtime.GOOS)
}

func (s *sbwState) givenConfinedScript() error {
	s.scripts = []string{"dsh tool call list_session; echo \"list-exit=$?\"\n" +
		"curl -sS -m 10 -o /dev/null http://1.1.1.1; echo \"curl-exit=$?\""}
	return nil
}

// layer mounts the real shell tools over sandbox.local (bwrap first on Linux)
// and session.tools on the standard preset with script calling on, under a
// read-only, network-denied sandbox.policy.
func (s *sbwState) layer() (string, error) {
	q := strconv.Quote
	text := "- insert:\n" +
		"    - id: sandbox.local\n      name: sandbox.local\n      config:\n        canaryDir: " + q(sbwOuterT.TempDir()) + "\n" +
		"    - id: shells\n      name: shellexec.testkit-shells\n" +
		"    - id: shellexec.tools\n      name: shellexec.tools\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: read-only\n    network: denied\n" +
		"- id: preset.standard\n  name: agent.preset\n  merge:\n    children:\n" +
		"      fs.tools: {}\n      shellexec.tools: {}\n      program.mode: {}\n      session.tools: {}\n"
	p := filepath.Join(sbwOuterT.TempDir(), "bwrap-endpoint.yml")
	return p, os.WriteFile(p, []byte(text), 0o600)
}

// replayDir writes a keyless replay whose one turn runs each script as a bash
// call, then ends.
func (s *sbwState) replayDir() (string, error) {
	dir := filepath.Join(sbwOuterT.TempDir(), "bwrap-replay")
	if err := os.MkdirAll(filepath.Join(dir, replay.WorkspaceDir), 0o700); err != nil {
		return "", err
	}
	scenario := `{"profile":"headless","input":"call a tool and the network from a confined script","recording":"authored","route":"replay","model":"replay"}`
	if err := os.WriteFile(filepath.Join(dir, replay.ScenarioFile), []byte(scenario), 0o600); err != nil {
		return "", err
	}
	line := func(data any) (string, error) {
		d, err := json.Marshal(data)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(map[string]any{"type": "assistant/message", "pv": 4, "data": string(d)})
		return string(b), err
	}
	text := func(t string) map[string]any {
		return map[string]any{"kind": "text", "text": map[string]any{"text": t}}
	}
	lines := []string{`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`}
	for i, script := range s.scripts {
		l, err := line(map[string]any{
			"request_digest": fmt.Sprintf("<digest:%d>", i+1),
			"usage":          map[string]any{"input": 10 + i, "output": 5},
			"message": map[string]any{"id": fmt.Sprintf("<msg:%d>", i+1), "role": "assistant", "blocks": []any{
				text(fmt.Sprintf("Script %d.", i+1)),
				map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": fmt.Sprintf("<call:%d>", i+1), "name": "bash", "args": map[string]any{"command": script}}},
			}},
		})
		if err != nil {
			return "", err
		}
		lines = append(lines, l)
	}
	l, err := line(map[string]any{
		"request_digest": fmt.Sprintf("<digest:%d>", len(s.scripts)+1),
		"usage":          map[string]any{"input": 50, "output": 4},
		"message":        map[string]any{"id": fmt.Sprintf("<msg:%d>", len(s.scripts)+1), "role": "assistant", "blocks": []any{text("Done.")}},
	})
	if err != nil {
		return "", err
	}
	lines = append(lines, l)
	return dir, os.WriteFile(filepath.Join(dir, replay.SessionFile), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func (s *sbwState) runTurn() error {
	if s.observed {
		return nil
	}
	s.observed = true
	if s.remote {
		return s.runChild()
	}
	if err := s.runLocal(); err != nil {
		return err
	}
	return s.writeReport()
}

// runLocal runs the real dsh headless over the replay with a copy of dsh first
// on PATH, no keys, no inherited endpoint or token, and a short private runtime
// directory (the endpoint's socket path must fit sun_path).
func (s *sbwState) runLocal() error {
	rt, err := os.MkdirTemp("", "sbw-")
	if err != nil {
		return err
	}
	sbwOuterT.Cleanup(func() { _ = os.RemoveAll(rt) })
	s.runtime = rt
	dir, err := s.replayDir()
	if err != nil {
		return err
	}
	layer, err := s.layer()
	if err != nil {
		return err
	}
	bin := filepath.Join(sbwOuterT.TempDir(), "dsh")
	self, err := os.ReadFile(sbwBin)
	if err != nil {
		return err
	}
	if err := os.WriteFile(bin, self, 0o700); err != nil {
		return err
	}
	root := sbwOuterT.TempDir()
	over := map[string]string{
		"PATH":                    filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"XDG_RUNTIME_DIR":         rt,
		"ANTHROPIC_API_KEY":       "",
		"ANTHROPIC_AUTH_TOKEN":    "",
		"CLAUDE_CODE_OAUTH_TOKEN": "",
		"OPENAI_API_KEY":          "",
		tools.EnvEndpoint:         "",
		tools.EnvToken:            "",
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := over[k]; ok || strings.HasPrefix(k, "SBW_") {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range over {
		env = append(env, k+"="+v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sbwRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--home", root, "--layer", layer, "headless", "--json",
		"--replay", dir, "--replay-workspace", filepath.Join(sbwOuterT.TempDir(), "ws"))
	cmd.Dir, cmd.Env = sbwOuterT.TempDir(), env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	s.obs = sbwObs{GOOS: runtime.GOOS, Stdout: out.String(), Stderr: errOut.String()}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("dsh headless did not end within %s\nstderr:\n%s", sbwRunLimit, s.obs.Stderr)
	case runErr == nil:
	case errors.As(runErr, &exit):
		s.obs.Exit = exit.ExitCode()
		return nil
	default:
		return fmt.Errorf("dsh headless did not run: %v\nstderr:\n%s", runErr, s.obs.Stderr)
	}
	lines := strings.Split(strings.TrimSpace(s.obs.Stdout), "\n")
	var res struct{ Type, Session string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || res.Type != "run/result" || res.Session == "" {
		return fmt.Errorf("the last stdout line is not a run/result (%v):\n%s", err, s.obs.Stdout)
	}
	s.obs.Session = res.Session
	return s.readLog(root)
}

// readLog exports the run's session from the closed home and keeps its
// endpoint calls and its shell results.
func (s *sbwState) readLog(root string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.Open(ctx, home.New(root).DB())
	if err != nil {
		return err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, s.obs.Session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	for _, l := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		var ev struct{ Type, Data string }
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			return fmt.Errorf("export line %q: %w", l, err)
		}
		switch ev.Type {
		case tools.EndpointCallType.Name():
			var c tools.EndpointCall
			if err := json.Unmarshal([]byte(ev.Data), &c); err != nil {
				return fmt.Errorf("%s %s: %w", ev.Type, ev.Data, err)
			}
			s.obs.Calls = append(s.obs.Calls, c)
		case "tool/result":
			var d any
			if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
				return err
			}
			r, ok := sbwFindShellResult(d)
			if !ok {
				return fmt.Errorf("the tool result holds no structured shell result: %s", ev.Data)
			}
			s.obs.Results = append(s.obs.Results, r)
		}
	}
	return nil
}

// sbwFindShellResult finds the structured shell result (a JSON object carrying
// a confinement) among v's string leaves.
func sbwFindShellResult(v any) (sbwShellResult, bool) {
	switch v := v.(type) {
	case string:
		if !strings.HasPrefix(v, "{") || !strings.Contains(v, `"confinement"`) {
			return sbwShellResult{}, false
		}
		var r sbwShellResult
		if json.NewDecoder(strings.NewReader(v)).Decode(&r) == nil && r.Confinement.Backend != "" {
			return r, true
		}
	case []any:
		for _, e := range v {
			if r, ok := sbwFindShellResult(e); ok {
				return r, true
			}
		}
	case map[string]any:
		for _, e := range v {
			if r, ok := sbwFindShellResult(e); ok {
				return r, true
			}
		}
	}
	return sbwShellResult{}, false
}

// writeReport records the row for a parent on another lane.
func (s *sbwState) writeReport() error {
	path := os.Getenv(sbwReportEnv)
	if path == "" {
		return nil
	}
	b, err := json.Marshal(s.obs)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// sbwBuild is this suite and dsh cross-compiled for the wsl.sh lane, once per run.
var sbwBuild struct {
	once     sync.Once
	dir      string
	suite    string // the suite, as WSL names it
	dshLinux string // dsh, as Windows names it
	err      error
}

func sbwLinuxBinaries() error {
	sbwBuild.once.Do(func() {
		pkg, err := os.Getwd()
		if err != nil {
			sbwBuild.err = err
			return
		}
		if sbwBuild.dir, err = os.MkdirTemp("", "sbw-wsl-"); err != nil {
			sbwBuild.err = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		env := append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
		suite := filepath.Join(sbwBuild.dir, "sbw-e2e.linux.test")
		build := exec.CommandContext(ctx, "go", "test", "-c", "-tags", "e2e", "-o", suite, ".")
		build.Dir, build.Env = pkg, env
		if out, err := build.CombinedOutput(); err != nil {
			sbwBuild.err = fmt.Errorf("cross-compile the suite for the wsl.sh lane: %v\n%s", err, out)
			return
		}
		sbwBuild.dshLinux = filepath.Join(sbwBuild.dir, "dsh")
		build = exec.CommandContext(ctx, "go", "build", "-tags", "testhook", "-o", sbwBuild.dshLinux, "./cmd/dsh")
		build.Dir, build.Env = filepath.Join(pkg, sbwModRoot), env
		if out, err := build.CombinedOutput(); err != nil {
			sbwBuild.err = fmt.Errorf("cross-compile dsh for the wsl.sh lane: %v\n%s", err, out)
			return
		}
		out, err := sbwWSL(30*time.Second, "wslpath", "-a", suite)
		if err != nil {
			sbwBuild.err = fmt.Errorf("translate %s into the wsl.sh lane: %w", suite, err)
			return
		}
		sbwBuild.suite = strings.TrimSpace(out)
	})
	return sbwBuild.err
}

// runChild runs the bwrap row on the wsl.sh lane and takes its record.
func (s *sbwState) runChild() error {
	if err := sbwLinuxBinaries(); err != nil {
		return err
	}
	pkg, err := os.Getwd()
	if err != nil {
		return err
	}
	report := filepath.Join(sbwOuterT.TempDir(), "report.json")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, "wsl.exe", "--cd", pkg, "-e", sbwBuild.suite,
		"-test.run", "^"+sbwTestName+"$", "-test.count=1", "-test.v", "-test.timeout=7m")
	wslenv := sbwChildEnv + "/u:" + sbwReportEnv + "/up:" + sbwDshEnv + "/up"
	if prev := os.Getenv("WSLENV"); prev != "" {
		wslenv = prev + ":" + wslenv
	}
	child.Env = append(os.Environ(), sbwChildEnv+"=@lane-linux", sbwReportEnv+"="+report,
		sbwDshEnv+"="+sbwBuild.dshLinux, "WSLENV="+wslenv)
	out, err := child.CombinedOutput()
	if err != nil {
		return fmt.Errorf("the row failed on the wsl.sh lane: %v\n%s", err, out)
	}
	b, err := os.ReadFile(report)
	if err != nil {
		return fmt.Errorf("the wsl.sh lane recorded nothing: %v\n%s", err, out)
	}
	if err := json.Unmarshal(b, &s.obs); err != nil {
		return fmt.Errorf("the wsl.sh lane's record: %w", err)
	}
	if s.obs.GOOS != "linux" {
		return fmt.Errorf("the wsl.sh lane ran on GOOS %q, want linux", s.obs.GOOS)
	}
	fmt.Printf("    [wsl.sh lane via WSL: GOOS=%s, %d shell result(s)]\n", s.obs.GOOS, len(s.obs.Results))
	return nil
}

func (s *sbwState) runExitsZero() error {
	if s.obs.Exit != 0 || s.obs.Session == "" {
		return fmt.Errorf("dsh headless exited %d (session %q)\nstdout:\n%s\nstderr:\n%s", s.obs.Exit, s.obs.Session, s.obs.Stdout, s.obs.Stderr)
	}
	return nil
}

func (s *sbwState) oneEndpointCall(tool, outcome string) error {
	c := s.obs.Calls
	if len(c) != 1 || c[0].Tool != tool || c[0].Outcome != outcome || c[0].Parent == "" {
		return fmt.Errorf("endpoint calls logged = %+v, want exactly one for %q with outcome %q bound to its hosting call", c, tool, outcome)
	}
	return nil
}

func (s *sbwState) result() (sbwShellResult, error) {
	if len(s.obs.Results) != len(s.scripts) || len(s.obs.Results) == 0 {
		return sbwShellResult{}, fmt.Errorf("%d shell results, want %d", len(s.obs.Results), len(s.scripts))
	}
	return s.obs.Results[0], nil
}

var sbwStatusLine = regexp.MustCompile(`(?m)^(list|curl)-exit=(\d+)$`)

func (s *sbwState) status(name string) (int, error) {
	r, err := s.result()
	if err != nil {
		return 0, err
	}
	for _, m := range sbwStatusLine.FindAllStringSubmatch(r.Stdout.Tail, -1) {
		if m[1] == name {
			return strconv.Atoi(m[2])
		}
	}
	return 0, fmt.Errorf("the script printed no %s-exit line:\nstdout:\n%s\nstderr:\n%s", name, r.Stdout.Tail, r.Stderr.Tail)
}

func (s *sbwState) listExitedZero() error {
	code, err := s.status("list")
	if err != nil {
		return err
	}
	if code != 0 {
		r, _ := s.result()
		return fmt.Errorf("dsh tool call list_session exited %d inside the sandbox\nstdout:\n%s\nstderr:\n%s", code, r.Stdout.Tail, r.Stderr.Tail)
	}
	return nil
}

func (s *sbwState) curlFailed() error {
	code, err := s.status("curl")
	if err != nil {
		return err
	}
	if code == 0 {
		return errors.New("curl reached http://1.1.1.1 from inside the sandbox; the network was not denied")
	}
	// Only connection failures prove the network was denied: 6 couldn't resolve,
	// 7 couldn't connect, 28 timed out. Anything else (127 missing, 3 bad URL, ...)
	// is not evidence.
	if code != 6 && code != 7 && code != 28 {
		r, _ := s.result()
		return fmt.Errorf("curl exited %d inside the sandbox, which is not a connection failure (want 6, 7 or 28); no evidence the network was denied\nstderr:\n%s", code, r.Stderr.Tail)
	}
	return nil
}

func (s *sbwState) confinedBy(backend, report string) error {
	r, err := s.result()
	if err != nil {
		return err
	}
	c := r.Confinement
	if c.Backend != backend || !slices.Contains(c.Denied, report) || slices.Contains(c.Missing, "network") {
		return fmt.Errorf("confinement = %+v; want backend %q denying %q with the network not missing", c, backend, report)
	}
	return nil
}

// --- wiring ----------------------------------------------------------------------

func InitializeScenario_jobs_terminals_and_execution_worlds_seatbelt_and_windows_restricted_token_backends(ctx *godog.ScenarioContext) {
	s := &sbwState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sbwState{}
		return c, nil
	})

	ctx.Step(`^a workspace-write policy with one writable root, network denied and the tool endpoint's directory admitted$`, s.seatbeltPolicy)
	ctx.Step(`^the darwin profile builder runs as a pure function on this lane$`, s.runSeatbeltBuilder)
	ctx.Step(`^the profile equals the committed "([^"]+)"$`, s.profileEqualsGolden)
	ctx.Step(`^building the profile again gives the same text$`, s.profileStable)

	ctx.Step(`^the win\.ps1 lane, non-elevated, with a temp home and a scratch directory$`, s.theWinLane)
	ctx.Step(`^a restricted-token preparation of the scratch directory is killed between its journal insert and its grant$`, s.killBetweenJournalAndGrant)
	ctx.Step(`^the home's grant journal holds one "([^"]+)" row for the scratch directory$`, s.journalHoldsIntent)
	ctx.Step(`^the scratch directory's ACL equals its pre-run ACL$`, s.aclUnchanged)
	ctx.Step("^`dsh sandbox cleanup` runs$", s.runCleanup)
	ctx.Step(`^cleanup reports the scratch directory undone and nothing left$`, s.cleanupUndid)
	ctx.Step(`^the home's grant journal is empty$`, s.journalEmpty)

	ctx.Step("^the wsl\\.sh lane with `bwrap --version` passing preflight$", s.theWSLLane)
	ctx.Step("^dsh headless on a temp home under a read-only, network-denied policy whose bash tool runs `dsh tool call list_session` then `curl http://1\\.1\\.1\\.1`$", s.givenConfinedScript)
	ctx.Step(`^the turn runs$`, s.runTurn)
	ctx.Step(`^the dsh run exits 0$`, s.runExitsZero)
	ctx.Step(`^exactly one endpoint call is logged, for tool "([^"]+)" with outcome "([^"]+)"$`, s.oneEndpointCall)
	ctx.Step("^the script's `dsh tool call list_session` exited 0$", s.listExitedZero)
	ctx.Step(`^the script's curl to http://1\.1\.1\.1 failed$`, s.curlFailed)
	ctx.Step(`^the shell result is confined by "([^"]+)" with the typed denial report "([^"]+)"$`, s.confinedBy)
}

// sbwTags selects the rows this run covers: a child runs its one row; else
// SBW_LANES ("windows,linux"); else every lane this host reaches. Windows
// reaches both (Linux through WSL); Linux reaches its own, the Windows row
// running in the Windows job of the CI matrix.
func sbwTags() (string, error) {
	if t := os.Getenv(sbwChildEnv); t != "" {
		return t, nil
	}
	lanes := []string{"windows", "linux"}
	if v := os.Getenv(sbwLanesEnv); v != "" {
		lanes = nil
		for _, l := range strings.Split(v, ",") {
			l = strings.TrimSpace(l)
			if l != "linux" && l != "windows" {
				return "", fmt.Errorf("%s: unknown lane %q", sbwLanesEnv, l)
			}
			lanes = append(lanes, l)
		}
	} else if runtime.GOOS != "windows" {
		lanes = []string{runtime.GOOS}
	}
	var not []string
	for _, l := range []string{"windows", "linux"} {
		if !slices.Contains(lanes, l) {
			not = append(not, "~@lane-"+l)
		}
	}
	return strings.Join(not, " && "), nil
}

func TestE2E_jobs_terminals_and_execution_worlds_seatbelt_and_windows_restricted_token_backends(t *testing.T) {
	sbwOuterT = t
	tags, err := sbwTags()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("seatbelt and restricted-token rows (tags %q)", tags)
	if os.Getenv(sbwChildEnv) != "" {
		if sbwBin = os.Getenv(sbwDshEnv); sbwBin == "" {
			t.Fatalf("a wsl.sh lane child needs %s naming the linux dsh", sbwDshEnv)
		}
	} else {
		// Build here, on t's own goroutine: launcher.Build fails t directly.
		sbwBin = launcher.Build(t, sbwModRoot, "./cmd/dsh", "testhook")
	}
	t.Cleanup(func() {
		if sbwBuild.dir != "" {
			_ = os.RemoveAll(sbwBuild.dir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_jobs_terminals_and_execution_worlds_seatbelt_and_windows_restricted_token_backends,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"jobs_terminals_and_execution_worlds_seatbelt_and_windows_restricted_token_backends.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("seatbelt and restricted-token backend scenarios failed")
	}
}
