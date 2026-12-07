//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/headless"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
)

// trrWithin bounds one run of a built binary; trrGoWithin one child go command.
const (
	trrWithin   = 3 * time.Minute
	trrGoWithin = 20 * time.Minute
)

// trrHomes are the variables a client or dsh reads its home from.
var trrHomes = []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"}

// trrModelKey matches every model-key or token variable name (harness-gate's
// modelKeyMarker); a keyless child sees none of them.
var trrModelKey = regexp.MustCompile(`(?i)[a-z0-9_]*(api_key|auth_token|oauth_token|gh_token|github_token|anthropic|openai|deepseek)[a-z0-9_]*`)

// trrRehearsal is the committed keyless rehearsal scenario, relative to the module.
const trrRehearsal = "internal/testkit/scenarios/testdata/rehearsal-replay"

// Suite state: the temp root every scenario's dirs hang off, and the binaries
// and the replay-suite child run each built or run once per suite.
var (
	trrRoot string

	trrBuildOnce sync.Once
	trrBins      struct{ dsh, standin, front string }
	trrBuildErr  error

	trrSuiteOnce sync.Once
	trrSuite     struct {
		out           string
		code          int
		err           error
		before, after map[string][]byte
	}
)

type trrWorld struct {
	mod, repo string

	scenario string
	homes    []string
	code     int
	out      string
	keptWS   string

	words []string

	manifests []string

	seedRoot, seedDir string
	seedBefore        map[string][]byte
	probeOut          string

	recordCopy   string
	recordBefore map[string][]byte
	stdout       string

	clauseDir string
}

// --- helpers -----------------------------------------------------------------

func trrModuleDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the test directory")
		}
		dir = parent
	}
}

func (w *trrWorld) path(rel string) string { return filepath.Join(w.mod, filepath.FromSlash(rel)) }

func trrTemp(prefix string) (string, error) { return os.MkdirTemp(trrRoot, prefix) }

func trrExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// trrKeyless is env without any model-key variable, any home and any replay
// knob, so a child runs offline and as committed.
func trrKeyless(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case trrModelKey.MatchString(name):
		case slices.ContainsFunc(trrHomes, func(h string) bool { return strings.EqualFold(h, name) }):
		case strings.HasPrefix(strings.ToUpper(name), "DSH_REPLAY_"), strings.HasPrefix(strings.ToUpper(name), "STANDIN_"):
		default:
			out = append(out, kv)
		}
	}
	return out
}

// trrTempHomes is one NAME=dir entry per trrHomes variable, each a fresh empty
// temp dir, and those dirs. A child that needs the user's home (dsh's
// context.instructions resolves ~/.agents, DH-D-CONTEXT-2) finds one, and it
// holds no key and no config, so the child stays keyless.
func trrTempHomes() ([]string, []string, error) {
	base, err := trrTemp("homes-")
	if err != nil {
		return nil, nil, err
	}
	var env, dirs []string
	for _, name := range trrHomes {
		d := filepath.Join(base, strings.ToLower(name))
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, nil, err
		}
		dirs = append(dirs, d)
		env = append(env, name+"="+d)
	}
	return env, dirs, nil
}

// trrGoCacheVars are the go dirs a child go command resolves from its home
// unless they are set.
var trrGoCacheVars = []string{"GOCACHE", "GOMODCACHE", "GOPATH"}

// The go dirs of this process, resolved once per test binary.
var (
	trrGoCacheOnce sync.Once
	trrGoCacheEnv  []string
	trrGoCacheErr  error
)

// trrGoCaches is GOCACHE, GOMODCACHE and GOPATH as this process's go resolves
// them, as NAME=value entries, so a child go command with a temp home keeps
// the warm build and module caches instead of starting cold or, on Linux with
// no GOCACHE and GOPATH set, finding none. They hold build output and module
// sources, never a key.
func trrGoCaches() ([]string, error) {
	trrGoCacheOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), trrWithin)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", append([]string{"env"}, trrGoCacheVars...)...)
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.Output()
		if err != nil {
			trrGoCacheErr = fmt.Errorf("go env %s: %w", strings.Join(trrGoCacheVars, " "), err)
			return
		}
		vals := strings.Split(strings.TrimRight(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n"), "\n")
		if len(vals) != len(trrGoCacheVars) {
			trrGoCacheErr = fmt.Errorf("go env %s printed %q", strings.Join(trrGoCacheVars, " "), out)
			return
		}
		for i, name := range trrGoCacheVars {
			if vals[i] != "" {
				trrGoCacheEnv = append(trrGoCacheEnv, name+"="+vals[i])
			}
		}
	})
	return trrGoCacheEnv, trrGoCacheErr
}

// trrGoEnv is the environment of a child go command: keyless, every home at a
// fresh empty temp dir (trrTempHomes), this process's go caches, GOWORK=off and
// GOFLAGS without -tags, so each child picks its own tags.
func trrGoEnv(extra ...string) ([]string, error) {
	var keep []string
	for _, f := range strings.Fields(os.Getenv("GOFLAGS")) {
		if !strings.HasPrefix(f, "-tags") && !strings.HasPrefix(f, "--tags") {
			keep = append(keep, f)
		}
	}
	caches, err := trrGoCaches()
	if err != nil {
		return nil, err
	}
	homes, _, err := trrTempHomes()
	if err != nil {
		return nil, err
	}
	var env []string
	for _, kv := range trrKeyless(os.Environ()) {
		name, _, _ := strings.Cut(kv, "=")
		if !strings.EqualFold(name, "GOFLAGS") && !strings.EqualFold(name, "GOWORK") &&
			!slices.ContainsFunc(trrGoCacheVars, func(v string) bool { return strings.EqualFold(v, name) }) {
			env = append(env, kv)
		}
	}
	env = append(append(env, homes...), caches...)
	return append(append(env, "GOWORK=off", "GOFLAGS="+strings.Join(keep, " ")), extra...), nil
}

// trrGoRun runs a child go command (argv) in dir under trrGoEnv(extra...),
// bounded by trrGoWithin, as trrRun does.
func trrGoRun(dir string, extra []string, argv ...string) (int, string, error) {
	env, err := trrGoEnv(extra...)
	if err != nil {
		return -1, "", err
	}
	return trrRun(trrGoWithin, dir, env, argv...)
}

// trrRun runs argv in dir with env and returns its exit code and combined output.
func trrRun(within time.Duration, dir string, env []string, argv ...string) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = 10 * time.Second
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if ctx.Err() != nil {
		return -1, buf.String(), fmt.Errorf("%s did not finish within %s:\n%s", filepath.Base(argv[0]), within, buf.String())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), buf.String(), nil
	}
	if err != nil {
		return -1, buf.String(), err
	}
	return 0, buf.String(), nil
}

// trrRunSplit is trrRun keeping stdout apart.
func trrRunSplit(dir string, env []string, argv ...string) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), trrWithin)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = 10 * time.Second
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if ctx.Err() != nil {
		return -1, so.String(), se.String(), fmt.Errorf("%s did not finish within %s", filepath.Base(argv[0]), trrWithin)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), so.String(), se.String(), nil
	}
	return 0, so.String(), se.String(), err
}

func (w *trrWorld) build() error {
	trrBuildOnce.Do(func() {
		dir, err := trrTemp("bin-")
		if err != nil {
			trrBuildErr = err
			return
		}
		trrBins.dsh = filepath.Join(dir, trrExe("dsh"))
		trrBins.standin = filepath.Join(dir, trrExe("claude-standin"))
		trrBins.front = filepath.Join(dir, trrExe("dsh-replay"))
		for _, b := range []struct{ out, tags, pkg string }{
			{trrBins.dsh, "", "./cmd/dsh"},
			{trrBins.standin, "e2e", "./internal/testkit/claudestandin/cmd/claude-standin"},
			{trrBins.front, "replay", "./test/replay/cmd/dsh-replay"},
		} {
			args := []string{"go", "build", "-o", b.out}
			if b.tags != "" {
				args = append(args, "-tags", b.tags)
			}
			code, out, err := trrGoRun(w.mod, nil, append(args, b.pkg)...)
			if err == nil && code != 0 {
				err = fmt.Errorf("go build %s: exit %d\n%s", b.pkg, code, out)
			}
			if err != nil {
				trrBuildErr = err
				return
			}
		}
	})
	return trrBuildErr
}

// dshEnv is a keyless env with every home at a fresh empty temp dir.
func (w *trrWorld) dshEnv() ([]string, error) {
	homes, dirs, err := trrTempHomes()
	if err != nil {
		return nil, err
	}
	w.homes = dirs
	return append(trrKeyless(os.Environ()), homes...), nil
}

func (w *trrWorld) dsh(args ...string) error {
	env, err := w.dshEnv()
	if err != nil {
		return err
	}
	cwd, err := trrTemp("cwd-")
	if err != nil {
		return err
	}
	w.code, w.out, err = trrRun(trrWithin, cwd, env, append([]string{trrBins.dsh}, args...)...)
	return err
}

func trrCopy(src, name string) (string, error) {
	base, err := trrTemp("copy-")
	if err != nil {
		return "", err
	}
	dst := filepath.Join(base, name)
	return dst, replay.CopyTree(src, dst)
}

func trrSameTree(a, b map[string][]byte) error {
	ka, kb := slices.Sorted(maps.Keys(a)), slices.Sorted(maps.Keys(b))
	if !slices.Equal(ka, kb) {
		return fmt.Errorf("files changed: %v, then %v", ka, kb)
	}
	for _, k := range ka {
		if !bytes.Equal(a[k], b[k]) {
			return fmt.Errorf("%s was rewritten", k)
		}
	}
	return nil
}

// trrTrees snapshots every dir into one map keyed by dir-relative path.
func trrTrees(dirs ...string) (map[string][]byte, error) {
	all := map[string][]byte{}
	for _, d := range dirs {
		t, err := fixture.Tree(d)
		if err != nil {
			return nil, err
		}
		for k, v := range t {
			all[filepath.Base(d)+"/"+k] = v
		}
	}
	return all, nil
}

func trrWrite(p, body string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o600)
}

// trrOverlay writes src as a probe file target (absent from the tree) through a
// go -overlay file and returns the overlay's path.
func trrOverlay(target, src string) (string, error) {
	if _, err := os.Stat(target); err == nil {
		return "", fmt.Errorf("overlay target %s exists in the tree", target)
	}
	dir, err := trrTemp("overlay-")
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, filepath.Base(target))
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]any{"Replace": map[string]string{target: file}})
	if err != nil {
		return "", err
	}
	ov := filepath.Join(dir, "overlay.json")
	return ov, os.WriteFile(ov, b, 0o600)
}

var trrResultLine = regexp.MustCompile(`^\s*--- (PASS|SKIP|FAIL): (\S+)`)

// trrRunLine starts the streamed output of a test in -v mode.
var trrRunLine = regexp.MustCompile(`^=== (?:RUN|NAME|CONT)\s+(\S+)`)

// trrResults maps each test or subtest of go test -v output to its status and
// the text logged under its result line.
func trrResults(out string) (map[string]string, map[string]string) {
	status, logs := map[string]string{}, map[string]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if m := trrResultLine.FindStringSubmatch(l); m != nil {
			cur = m[2]
			status[cur] = m[1]
			continue
		}
		if m := trrRunLine.FindStringSubmatch(l); m != nil {
			cur = m[1]
			continue
		}
		if strings.HasPrefix(l, "=== ") || strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "PASS") {
			cur = ""
			continue
		}
		if cur != "" {
			logs[cur] += l + "\n"
		}
	}
	return status, logs
}

// --- keyless release replay ----------------------------------------------------

func (w *trrWorld) aReleaseDsh() error { return w.build() }

func (w *trrWorld) replayRunsTheRehearsal() error {
	w.scenario = w.path(trrRehearsal)
	before, err := fixture.Tree(w.scenario)
	if err != nil {
		return err
	}
	w.recordBefore = before
	if err := w.dsh("headless", "--json", "--replay", w.scenario); err != nil {
		return err
	}
	// A second run keeps its workspace so the copy itself can be compared.
	first := struct {
		code int
		out  string
	}{w.code, w.out}
	base, err := trrTemp("kept-")
	if err != nil {
		return err
	}
	w.keptWS = filepath.Join(base, "ws")
	if err := w.dsh("headless", "--json", "--replay", w.scenario, "--replay-workspace", w.keptWS); err != nil {
		return err
	}
	if w.code != 0 {
		return fmt.Errorf("the --replay-workspace run exited %d:\n%s", w.code, w.out)
	}
	w.code, w.out = first.code, first.out
	return nil
}

func (w *trrWorld) theRunExits(code int) error {
	if w.code != code {
		return fmt.Errorf("exit %d, want %d:\n%s", w.code, code, w.out)
	}
	return nil
}

func (w *trrWorld) reportsNeither(a, b string) error {
	for _, s := range []string{a, b} {
		if strings.Contains(w.out, s) {
			return fmt.Errorf("the run reports %s:\n%s", s, w.out)
		}
	}
	return nil
}

func (w *trrWorld) servedByReplay() error {
	n := strings.Count(w.out, `"type":"assistant/message"`)
	if n == 0 || strings.Count(w.out, `served_by\":\"replay\"`) != n {
		return fmt.Errorf("%d assistant messages, not all served by replay:\n%s", n, w.out)
	}
	if !strings.Contains(w.out, `"type":"run/result"`) {
		return fmt.Errorf("no run/result:\n%s", w.out)
	}
	return nil
}

func (w *trrWorld) keptWorkspaceEqualsExpected() error {
	return replay.CompareTrees(w.keptWS, filepath.Join(w.scenario, replay.ExpectedWorkspaceDir))
}

func (w *trrWorld) rehearsalUnchanged() error {
	after, err := fixture.Tree(w.scenario)
	if err != nil {
		return err
	}
	return trrSameTree(w.recordBefore, after)
}

// --- tampered replays ------------------------------------------------------------

func trrEditSession(dir string, fn func([]string) []string) error {
	p := filepath.Join(dir, replay.SessionFile)
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	lines := fn(strings.Split(strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n"))
	return os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func trrMessages(lines []string) []int {
	var at []int
	for i, l := range lines {
		if strings.Contains(l, `"type":"assistant/message"`) {
			at = append(at, i)
		}
	}
	return at
}

func (w *trrWorld) aTamperedCopy(tamper string) error {
	dir, err := trrCopy(w.path(trrRehearsal), "rehearsal-replay")
	if err != nil {
		return err
	}
	w.scenario = dir
	switch tamper {
	case "one extra recorded turn":
		return trrEditSession(dir, func(lines []string) []string {
			at := trrMessages(lines)
			end := len(lines) - 1
			return append(lines[:end:end], lines[at[len(at)-1]], lines[end])
		})
	case "a truncated session.jsonl":
		return trrEditSession(dir, func(lines []string) []string {
			at := trrMessages(lines)
			return lines[:at[len(at)-1]]
		})
	case "an edited workspace.expected":
		return os.WriteFile(filepath.Join(dir, replay.ExpectedWorkspaceDir, "README.md"), []byte("edited\n"), 0o600)
	}
	return fmt.Errorf("unknown tamper %q", tamper)
}

func (w *trrWorld) replayRunsTheTamperedCopy() error {
	return w.dsh("headless", "--json", "--replay", w.scenario)
}

func (w *trrWorld) outputNames(s string) error {
	if !strings.Contains(w.out, s) {
		return fmt.Errorf("the output does not name %q:\n%s", s, w.out)
	}
	return nil
}

// --- bad usage -------------------------------------------------------------------

func (w *trrWorld) theHeadlessWords(usage string) error {
	switch usage {
	case "--replay combined with --session":
		w.words = []string{"--replay", w.path(trrRehearsal), "--session", "s1"}
	case "--replay of a missing directory":
		base, err := trrTemp("missing-")
		if err != nil {
			return err
		}
		w.words = []string{"--replay", filepath.Join(base, "absent")}
	case "--replay of a scenario.json with an unknown field":
		dir, err := trrCopy(w.path(trrRehearsal), "rehearsal-replay")
		if err != nil {
			return err
		}
		p := filepath.Join(dir, replay.ScenarioFile)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), "{", `{"extra":1,`, 1)), 0o600); err != nil {
			return err
		}
		w.words = []string{"--replay", dir}
	default:
		return fmt.Errorf("unknown usage %q", usage)
	}
	return nil
}

func (w *trrWorld) parsesInProcess() error { return nil }

func (w *trrWorld) anyParseRefusalIsUsage() error {
	if _, err := headless.Parse(w.words); err != nil && !output.IsUsage(err) {
		return fmt.Errorf("Parse(%q) = %v, not a cli/usage error", w.words, err)
	}
	return nil
}

func (w *trrWorld) noReplayEntryConfigured() error {
	cwd, err := trrTemp("cwd-")
	if err != nil {
		return err
	}
	if cfg, ok := headless.ReplayConfig(w.words, cwd, runtime.GOOS); ok {
		return fmt.Errorf("ReplayConfig(%q) configured %+v", w.words, cfg)
	}
	return nil
}

func (w *trrWorld) releaseRunsWithTheWords() error {
	return w.dsh(append([]string{"headless", "--json"}, w.words...)...)
}

func (w *trrWorld) noRouteStarted() error {
	for _, s := range []string{" on route ", "served_by", `"type":"turn/start"`} {
		if strings.Contains(w.out, s) {
			return fmt.Errorf("a route started (%q):\n%s", s, w.out)
		}
	}
	return nil
}

// --- launcher layer ---------------------------------------------------------------

const trrBootProbe = `package boot

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

type trrProbeEntry struct {
	Name, ID string
	Group    bool
	Children int
	Config   json.RawMessage
}

type trrProbeOp struct {
	Kind, ID string
	Entries  []trrProbeEntry
}

func TestE2EToolchainLauncherLayerProbe(t *testing.T) {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	res := map[string][]trrProbeOp{}
	for name, words := range map[string]string{"words": os.Getenv("TRR_E2E_WORDS"), "session": os.Getenv("TRR_E2E_WORDS") + "\x1f--session\x1fses_1"} {
		ops, err := launcherOps(def, launch.Data{Cwd: t.TempDir(), OS: runtime.GOOS, Words: strings.Split(words, "\x1f")})
		if err != nil {
			t.Fatal(err)
		}
		out := []trrProbeOp{}
		for _, o := range ops {
			p := trrProbeOp{Kind: fmt.Sprint(o.Kind), ID: o.ID}
			for _, e := range o.Entries {
				p.Entries = append(p.Entries, trrProbeEntry{e.Name, e.ID, e.Group, len(e.Children), json.RawMessage(e.Config)})
			}
			out = append(out, p)
		}
		res[name] = out
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("TRR_E2E_OUT"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}
`

type trrProbeOp struct {
	Kind, ID string
	Entries  []struct {
		Name, ID string
		Group    bool
		Children int
		Config   json.RawMessage
	}
}

func (w *trrWorld) aValidScenarioDir() error {
	dir, err := trrCopy(w.path(trrRehearsal), "rehearsal-replay")
	w.scenario = dir
	return err
}

var trrLayer map[string][]trrProbeOp

func (w *trrWorld) buildsItsLauncherLayer(words string) error {
	w.words = strings.Fields(strings.ReplaceAll(words, "<dir>", "\x01"))
	for i, s := range w.words {
		if s == "\x01" {
			w.words[i] = w.scenario
		}
	}
	ov, err := trrOverlay(w.path("internal/boot/zz_e2e_toolchain_launcher_probe_test.go"), trrBootProbe)
	if err != nil {
		return err
	}
	outFile := filepath.Join(filepath.Dir(ov), "ops.json")
	code, out, err := trrGoRun(w.mod, []string{"TRR_E2E_WORDS=" + strings.Join(w.words, "\x1f"), "TRR_E2E_OUT=" + outFile},
		"go", "test", "-overlay", ov, "-run", "^TestE2EToolchainLauncherLayerProbe$", "./internal/boot/")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the launcher-layer probe exited %d:\n%s", code, out)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		return err
	}
	trrLayer = nil
	return json.Unmarshal(b, &trrLayer)
}

func (w *trrWorld) oneRootInsertOfOneItem() error {
	ops := trrLayer["words"]
	if len(ops) != 1 || ops[0].Kind != string(loader.OpInsert) || ops[0].ID != "" || len(ops[0].Entries) != 1 {
		return fmt.Errorf("launcher ops %+v, want one root insert of exactly one item", ops)
	}
	return nil
}

func (w *trrWorld) itemNamed(name, id string) error {
	e := trrLayer["words"][0].Entries[0]
	if e.Name != name || e.Name != replay.Name || e.ID != id || e.Group || e.Children != 0 {
		return fmt.Errorf("item %+v, want %s with id %s and no children", e, name, id)
	}
	return nil
}

func (w *trrWorld) configNamesTheScenario() error {
	var cfg replay.Config
	if err := json.Unmarshal(trrLayer["words"][0].Entries[0].Config, &cfg); err != nil {
		return err
	}
	m, err := replay.ReadScenario(w.scenario)
	if err != nil {
		return err
	}
	if want := (replay.Config{Scenario: w.scenario, Route: m.Route, Model: m.Model}); cfg != want {
		return fmt.Errorf("config %+v, want %+v", cfg, want)
	}
	return nil
}

func (w *trrWorld) sessionBuildsNoLayer() error {
	if ops := trrLayer["session"]; len(ops) != 0 {
		return fmt.Errorf("--replay with --session built %+v", ops)
	}
	return nil
}

// --- manifest move ----------------------------------------------------------------

func (w *trrWorld) everyCommittedManifest() error {
	w.manifests = nil
	err := filepath.WalkDir(w.mod, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == replay.ScenarioFile {
			w.manifests = append(w.manifests, filepath.Dir(p))
		}
		return nil
	})
	if err == nil && len(w.manifests) < 2 {
		err = fmt.Errorf("found only %d committed scenario.json files", len(w.manifests))
	}
	return err
}

func (w *trrWorld) decodedByBoth() error { return nil }

func (w *trrWorld) bothDecodesEqual() error {
	ok := 0
	for _, dir := range w.manifests {
		a, errA := replay.ReadScenario(dir)
		b, errB := fixture.ReadManifest(dir)
		if fmt.Sprint(errA) != fmt.Sprint(errB) {
			return fmt.Errorf("%s: ReadScenario %v, ReadManifest %v", dir, errA, errB)
		}
		va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
		if va.Type() != vb.Type() {
			return fmt.Errorf("decoded types differ: %s and %s", va.Type(), vb.Type())
		}
		for i := range va.NumField() {
			if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
				return fmt.Errorf("%s: field %s: %v vs %v", dir, va.Type().Field(i).Name, va.Field(i), vb.Field(i))
			}
		}
		if errA == nil {
			ok++
		}
	}
	if ok == 0 {
		return errors.New("no committed manifest decoded")
	}
	return nil
}

func (w *trrWorld) fieldsEqualCommittedJSON() error {
	for _, dir := range w.manifests {
		m, err := replay.ReadScenario(dir)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, replay.ScenarioFile))
		if err != nil {
			return err
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(b, &raw); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		v := reflect.ValueOf(m)
		seen := 0
		for i := range v.NumField() {
			tag, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			r, present := raw[tag]
			if !present {
				if !v.Field(i).IsZero() {
					return fmt.Errorf("%s: %s is set but absent from the JSON", dir, tag)
				}
				continue
			}
			seen++
			want := reflect.New(v.Field(i).Type())
			if err := json.Unmarshal(r, want.Interface()); err != nil {
				return err
			}
			if !reflect.DeepEqual(want.Elem().Interface(), v.Field(i).Interface()) {
				return fmt.Errorf("%s: %s decoded %v, JSON holds %s", dir, tag, v.Field(i), r)
			}
		}
		if seen != len(raw) {
			return fmt.Errorf("%s: %d JSON keys, %d decoded fields", dir, len(raw), seen)
		}
	}
	return nil
}

func (w *trrWorld) fixtureTestsPass() error {
	code, out, err := trrGoRun(w.mod, nil, "go", "test", "./internal/testkit/fixture/")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("fixture tests exit %d:\n%s", code, out)
	}
	return nil
}

// --- the replay suite child run -----------------------------------------------------

func (w *trrWorld) replaySuite() error {
	trrSuiteOnce.Do(func() {
		dirs := []string{w.path(trrRehearsal), w.path("test/replay/testdata")}
		if trrSuite.before, trrSuite.err = trrTrees(dirs...); trrSuite.err != nil {
			return
		}
		trrSuite.code, trrSuite.out, trrSuite.err = trrGoRun(w.mod, nil,
			"go", "test", "-tags", "replay", "-v", "./test/replay/...")
		if trrSuite.err == nil {
			trrSuite.after, trrSuite.err = trrTrees(dirs...)
		}
	})
	return trrSuite.err
}

var trrOracleTests = []string{"TestReplayMatchesTheCommittedOracle", "TestReplayIsDeterministicAndLeavesTheFixture"}

func (w *trrWorld) committedRehearsalWithOracles() error {
	for _, name := range []string{"log.expected.jsonl", "requests.expected", replay.SessionFile} {
		if _, err := os.Stat(filepath.Join(w.path(trrRehearsal), name)); err != nil {
			return err
		}
	}
	return nil
}

func (w *trrWorld) replaySuiteReplaysIt() error { return w.replaySuite() }

func (w *trrWorld) rehearsalOraclesPass() error {
	status, _ := trrResults(trrSuite.out)
	for _, test := range trrOracleTests {
		if s := status[test+"/rehearsal-replay"]; s != "PASS" {
			return fmt.Errorf("%s/rehearsal-replay is %q, want PASS:\n%s", test, s, trrSuite.out)
		}
	}
	return nil
}

func (w *trrWorld) noOracleRewritten() error { return trrSameTree(trrSuite.before, trrSuite.after) }

func (w *trrWorld) committedSeedHasNoSession() error {
	dir := w.path("test/replay/testdata/toolchain-1")
	if _, err := os.Stat(filepath.Join(dir, replay.SessionFile)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("toolchain-1 has a session.jsonl (%v)", err)
	}
	m, err := replay.ReadScenario(dir)
	if err != nil {
		return err
	}
	if m.Recording != "live" {
		return fmt.Errorf("toolchain-1 recording %q, want live", m.Recording)
	}
	return nil
}

func (w *trrWorld) replayPackagesRun() error { return w.replaySuite() }

func (w *trrWorld) replayPackagesExit0() error {
	if trrSuite.code != 0 {
		return fmt.Errorf("go test -tags replay ./test/replay/... exit %d:\n%s", trrSuite.code, trrSuite.out)
	}
	return nil
}

func (w *trrWorld) seedSkippedInBoth(msg string) error {
	status, logs := trrResults(trrSuite.out)
	for _, test := range trrOracleTests {
		name := test + "/toolchain-1"
		if status[name] != "SKIP" || !strings.Contains(logs[name], msg) {
			return fmt.Errorf("%s is %q logging %q, want SKIP with %q:\n%s", name, status[name], logs[name], msg, trrSuite.out)
		}
	}
	return nil
}

func (w *trrWorld) everyRecordedPasses() error {
	status, _ := trrResults(trrSuite.out)
	dirs := []string{w.path(trrRehearsal)}
	entries, err := os.ReadDir(w.path("test/replay/testdata"))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, w.path("test/replay/testdata/"+e.Name()))
		}
	}
	n := 0
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, "layer.yml")); err == nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, replay.SessionFile)); err != nil {
			continue
		}
		n++
		for _, test := range trrOracleTests {
			if s := status[test+"/"+filepath.Base(d)]; s != "PASS" {
				return fmt.Errorf("%s/%s is %q, want PASS", test, filepath.Base(d), s)
			}
		}
	}
	if n < 2 {
		return fmt.Errorf("only %d recorded scenarios found", n)
	}
	return nil
}

// --- seed-only classification -----------------------------------------------------

const trrReplayProbe = `//go:build replay

package replay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestE2EToolchainClassifyProbe(t *testing.T) {
	root := os.Getenv("TRR_E2E_ROOT")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		k, err := classify(filepath.Join(root, e.Name()))
		t.Logf("e2e-kind %s=%s err=%v", e.Name(), k, err != nil)
	}
}

func TestE2EToolchainDriverProbe(t *testing.T) {
	each(t, discoverIn(t, os.Getenv("TRR_E2E_ROOT")), func(t *testing.T, dir string) {
		t.Logf("e2e-played %s", filepath.Base(dir))
		if os.Getenv(RefreshEnv) == "1" {
			if err := os.WriteFile(filepath.Join(dir, "log.expected.jsonl"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
}
`

func (w *trrWorld) aSeedRoot(seedName string) error {
	root, err := trrTemp("seedroot-")
	if err != nil {
		return err
	}
	w.seedRoot, w.seedDir = root, filepath.Join(root, seedName)
	if err := replay.CopyTree(w.path("test/replay/testdata/unregistered-tool"), filepath.Join(root, "recorded")); err != nil {
		return err
	}
	if err := replay.CopyTree(w.path("test/replay/testdata/toolchain-1"), w.seedDir); err != nil {
		return err
	}
	for rel, body := range map[string]string{
		"layered/layer.yml":          "- insert: []\n",
		"layered/scenario.json":      `{"profile":"headless","input":"hi","recording":"authored","route":"replay","model":"replay"}`,
		"broken/scenario.json":       `{"profile":"headless","input":"hi","recording":"authored","route":"replay","model":"replay"}`,
		"broken/workspace/README.md": "broken\n",
	} {
		if err := trrWrite(filepath.Join(root, filepath.FromSlash(rel)), body); err != nil {
			return err
		}
	}
	w.seedBefore, err = fixture.Tree(w.seedDir)
	return err
}

func (w *trrWorld) classifyAndDriverRun() error {
	ov, err := trrOverlay(w.path("test/replay/zz_e2e_toolchain_seed_probe_test.go"), trrReplayProbe)
	if err != nil {
		return err
	}
	// The broken entry fails its subtest, so the child's exit is 1 by design;
	// the results are read per subtest.
	_, w.probeOut, err = trrGoRun(w.mod, []string{"TRR_E2E_ROOT=" + w.seedRoot, "DSH_REPLAY_REFRESH=1"},
		"go", "test", "-tags", "replay", "-v", "-overlay", ov, "-run", "^TestE2EToolchain(Classify|Driver)Probe$", "./test/replay/")
	return err
}

func (w *trrWorld) theKindsAre() error {
	want := map[string]string{"recorded": "recorded err=false", filepath.Base(w.seedDir): "seed err=false", "layered": "layered err=false", "broken": " err=true"}
	re := regexp.MustCompile(`e2e-kind (\S+)=(\S*) err=(\w+)`)
	got := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(w.probeOut, -1) {
		got[m[1]] = m[2] + " err=" + m[3]
	}
	for name, kind := range want {
		if strings.TrimSpace(got[name]) != strings.TrimSpace(kind) {
			return fmt.Errorf("classify(%s) = %q, want %q:\n%s", name, got[name], kind, w.probeOut)
		}
	}
	return nil
}

func (w *trrWorld) driverStatus(sub, want string) (string, error) {
	status, logs := trrResults(w.probeOut)
	name := "TestE2EToolchainDriverProbe/" + sub
	if status[name] != want {
		return "", fmt.Errorf("%s is %q, want %s:\n%s", name, status[name], want, w.probeOut)
	}
	return logs[name], nil
}

func (w *trrWorld) seedSkippedWith(msg string) error {
	log, err := w.driverStatus(filepath.Base(w.seedDir), "SKIP")
	if err != nil {
		return err
	}
	if !strings.Contains(log, msg) || !strings.Contains(log, filepath.Base(w.seedDir)) {
		return fmt.Errorf("the seed's skip logs %q, want %q naming the dir", log, msg)
	}
	return nil
}

func (w *trrWorld) layeredSkipped() error {
	_, err := w.driverStatus("layered", "SKIP")
	return err
}

func (w *trrWorld) brokenFails() error {
	_, err := w.driverStatus("broken", "FAIL")
	return err
}

func (w *trrWorld) onlyRecordedReachesPlay() error {
	if _, err := w.driverStatus("recorded", "PASS"); err != nil {
		return err
	}
	played := regexp.MustCompile(`e2e-played (\S+)`).FindAllStringSubmatch(w.probeOut, -1)
	if len(played) != 1 || played[0][1] != "recorded" {
		return fmt.Errorf("play reached %v, want only recorded:\n%s", played, w.probeOut)
	}
	return nil
}

func (w *trrWorld) seedUnchanged() error {
	after, err := fixture.Tree(w.seedDir)
	if err != nil {
		return err
	}
	return trrSameTree(w.seedBefore, after)
}

// --- record -----------------------------------------------------------------------

var trrFixture string

func (w *trrWorld) releaseStandinAndFront(fx string) error {
	trrFixture = w.path("internal/llm/provider/claudecode/testdata/" + fx)
	if _, err := os.Stat(trrFixture); err != nil {
		return err
	}
	return w.build()
}

func (w *trrWorld) freshSeedCopy() error {
	dir, err := trrCopy(w.path("test/replay/testdata/toolchain-1"), "toolchain-1")
	w.recordCopy = dir
	return err
}

func (w *trrWorld) freshSeedCopyWithUnreachableExpected() error {
	if err := w.freshSeedCopy(); err != nil {
		return err
	}
	return trrWrite(filepath.Join(w.recordCopy, replay.ExpectedWorkspaceDir, "README.md"), "not what the run leaves\n")
}

func (w *trrWorld) frontRun(verb string, extra ...string) error {
	before, err := fixture.Tree(w.recordCopy)
	if err != nil {
		return err
	}
	w.recordBefore = before
	base, err := trrTemp("front-")
	if err != nil {
		return err
	}
	env, err := w.dshEnv()
	if err != nil {
		return err
	}
	env = append(env, standin.FixtureEnv+"="+trrFixture)
	args := append([]string{trrBins.front, verb, "--bin", trrBins.dsh, "--scenario", w.recordCopy,
		"--home", filepath.Join(base, "home"), "--workspace", filepath.Join(base, "ws")}, extra...)
	var errOut string
	w.code, w.stdout, errOut, err = trrRunSplit(base, env, args...)
	w.out = w.stdout + errOut
	return err
}

func (w *trrWorld) recordRuns() error { return w.frontRun("record", "--program", trrBins.standin) }

func (w *trrWorld) frontExits(code int) error { return w.theRunExits(code) }

func (w *trrWorld) stdoutHas(s string) error {
	if !strings.Contains(w.stdout, s) {
		return fmt.Errorf("stdout lacks %q:\n%s", s, w.out)
	}
	return nil
}

func (w *trrWorld) stdoutLacks(s string) error {
	if strings.Contains(w.stdout, s) {
		return fmt.Errorf("stdout has %q:\n%s", s, w.out)
	}
	return nil
}

func (w *trrWorld) copyGainsOracles() error {
	for _, name := range []string{replay.SessionFile, "log.expected.jsonl"} {
		if st, err := os.Stat(filepath.Join(w.recordCopy, name)); err != nil || st.Size() == 0 {
			return fmt.Errorf("the copy lacks a non-empty %s (%v)", name, err)
		}
	}
	reqs, err := os.ReadDir(filepath.Join(w.recordCopy, "requests.expected"))
	if err != nil || len(reqs) == 0 {
		return fmt.Errorf("the copy lacks requests.expected/ files (%v)", err)
	}
	if _, had := w.recordBefore[replay.SessionFile]; had {
		return errors.New("the copy had a session.jsonl before the record")
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(w.recordCopy), ".*"))
	if err != nil || len(left) > 0 {
		return fmt.Errorf("record left %v (%v)", left, err)
	}
	return nil
}

func (w *trrWorld) replayOfRecordedPrints(s string) error {
	if err := w.frontRun("replay"); err != nil {
		return err
	}
	if w.code != 0 {
		return fmt.Errorf("dsh-replay replay exit %d:\n%s", w.code, w.out)
	}
	return w.stdoutHas(s)
}

func (w *trrWorld) copyUnchanged() error {
	after, err := fixture.Tree(w.recordCopy)
	if err != nil {
		return err
	}
	if err := trrSameTree(w.recordBefore, after); err != nil {
		return err
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(w.recordCopy), ".*"))
	if err != nil || len(left) > 0 {
		return fmt.Errorf("record left %v (%v)", left, err)
	}
	return nil
}

// --- TOOLCHAIN-2 replay clause -------------------------------------------------------

const trrGateProbe = `package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func trrScript(t *testing.T, name, marker string, code int) string {
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, name+".cmd")
		body := "@echo args: %*\r\n"
		if marker != "" {
			body += "@echo ran> \"" + marker + "\"\r\n"
		}
		body += "@exit /b " + strconv.Itoa(code) + "\r\n"
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := filepath.Join(dir, name)
	body := "#!/bin/sh\necho \"args: $*\"\n"
	if marker != "" {
		body += "echo ran > '" + marker + "'\n"
	}
	body += "exit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestE2EToolchainReplayClauseProbe(t *testing.T) {
	out := os.Getenv("TRR_E2E_OUT")
	saved := ReplayCheck
	t.Cleanup(func() { ReplayCheck = saved })
	ReplayCheck = replayCheckAt(os.Getenv("TRR_E2E_ROOT"))
	cfg := &Config{}
	other := Artifact{GOOS: "plan9", GOARCH: "amd64", Path: trrScript(t, "dsh-other", filepath.Join(out, "other-ran"), 0)}
	host := func(p string) Artifact { return Artifact{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: p} }
	write := func(name string, arts []Artifact) {
		var buf bytes.Buffer
		err := cfg.replay(context.Background(), &buf, arts)
		text := buf.String() + "\n"
		if err != nil {
			text += "ERROR: " + err.Error() + "\n"
		}
		if err := os.WriteFile(filepath.Join(out, name+".txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ok", []Artifact{other, host(trrScript(t, "dsh-ok", "", 0))})
	write("bad", []Artifact{host(trrScript(t, "dsh-bad", "", 1)), other})
	if real := os.Getenv("TRR_E2E_DSH"); real != "" {
		write("real", []Artifact{other, host(real)})
	}
}
`

func (w *trrWorld) replayCheckAtFakes() error {
	if err := w.build(); err != nil {
		return err
	}
	dir, err := trrTemp("clause-")
	w.clauseDir = dir
	return err
}

func (w *trrWorld) configReplayRuns() error {
	gate := filepath.Join(w.repo, "tools", "harness-gate")
	ov, err := trrOverlay(filepath.Join(gate, "zz_e2e_toolchain_replay_clause_test.go"), trrGateProbe)
	if err != nil {
		return err
	}
	code, out, err := trrGoRun(gate, []string{"TRR_E2E_OUT=" + w.clauseDir, "TRR_E2E_ROOT=" + w.repo, "TRR_E2E_DSH=" + trrBins.dsh},
		"go", "test", "-overlay", ov, "-run", "^TestE2EToolchainReplayClauseProbe$", ".")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the replay-clause probe exited %d:\n%s", code, out)
	}
	return nil
}

func (w *trrWorld) clause(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(w.clauseDir, name+".txt"))
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

func trrHostScript(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".cmd"
	}
	return name
}

func (w *trrWorld) passingClausePrints(pre, post string) error {
	text, err := w.clause("ok")
	if err != nil {
		return err
	}
	scenario := filepath.Join(w.repo, filepath.FromSlash("src/harness/"+trrRehearsal))
	for _, s := range []string{pre + " " + trrHostScript("dsh-ok") + " " + post, "args: headless --replay " + scenario} {
		if !strings.Contains(text, s) {
			return fmt.Errorf("the passing clause lacks %q:\n%s", s, text)
		}
	}
	if strings.Contains(text, "ERROR:") {
		return fmt.Errorf("the passing clause failed:\n%s", text)
	}
	return nil
}

func (w *trrWorld) failingClauseReturnsFailure() error {
	text, err := w.clause("bad")
	if err != nil {
		return err
	}
	if !strings.Contains(text, "ERROR: replay of "+trrHostScript("dsh-bad")) || strings.Contains(text, " passed") {
		return fmt.Errorf("the failing clause does not report the host bin's failure:\n%s", text)
	}
	return nil
}

func (w *trrWorld) noClauseOpen(s string) error {
	for _, name := range []string{"ok", "bad", "real"} {
		text, err := w.clause(name)
		if err != nil {
			return err
		}
		if strings.Contains(text, s) {
			return fmt.Errorf("clause %s prints %q:\n%s", name, s, text)
		}
	}
	return nil
}

func (w *trrWorld) foreignNeverExecuted() error {
	if _, err := os.Stat(filepath.Join(w.clauseDir, "other-ran")); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the foreign-platform bin ran (%v)", err)
	}
	return nil
}

func (w *trrWorld) releaseDshPassesClause() error {
	text, err := w.clause("real")
	if err != nil {
		return err
	}
	if want := "replay of " + filepath.Base(trrBins.dsh) + " passed"; !strings.Contains(text, want) || strings.Contains(text, "ERROR:") {
		return fmt.Errorf("the release dsh's clause lacks %q:\n%s", want, text)
	}
	return nil
}

// --- registration -------------------------------------------------------------------

func InitializeScenario_model_routes_and_replay_toolchain_record_and_replay(ctx *godog.ScenarioContext) {
	w := &trrWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		mod, err := trrModuleDir()
		if err != nil {
			return c, err
		}
		*w = trrWorld{mod: mod, repo: filepath.Dir(filepath.Dir(mod))}
		return c, nil
	})

	ctx.Step(`^a release dsh built with no tags and every home pointed at an empty temp dir$`, w.aReleaseDsh)
	ctx.Step(`^"dsh headless --replay" runs the committed rehearsal-replay scenario$`, w.replayRunsTheRehearsal)
	ctx.Step(`^the run exits (\d+)$`, w.theRunExits)
	ctx.Step(`^the run reports neither "([^"]*)" nor "([^"]*)"$`, w.reportsNeither)
	ctx.Step(`^every model reply of the run is served by the replay route$`, w.servedByReplay)
	ctx.Step(`^the kept workspace copy equals the scenario's workspace\.expected$`, w.keptWorkspaceEqualsExpected)
	ctx.Step(`^the committed rehearsal-replay directory is unchanged$`, w.rehearsalUnchanged)

	ctx.Step(`^a copy of rehearsal-replay tampered with "([^"]*)"$`, w.aTamperedCopy)
	ctx.Step(`^"dsh headless --replay" runs the tampered copy$`, w.replayRunsTheTamperedCopy)
	ctx.Step(`^the run output names "([^"]*)"$`, w.outputNames)

	ctx.Step(`^the headless words "([^"]*)"$`, w.theHeadlessWords)
	ctx.Step(`^dsh headless parses the words in-process$`, w.parsesInProcess)
	ctx.Step(`^any parse refusal of the words is cli/usage$`, w.anyParseRefusalIsUsage)
	ctx.Step(`^no llm\.replay entry is configured for them$`, w.noReplayEntryConfigured)
	ctx.Step(`^the release dsh runs "headless --json" with the words$`, w.releaseRunsWithTheWords)
	ctx.Step(`^no route is started$`, w.noRouteStarted)

	ctx.Step(`^a valid scenario directory copied from rehearsal-replay$`, w.aValidScenarioDir)
	ctx.Step(`^the headless run builds its launcher layer for "([^"]*)"$`, w.buildsItsLauncherLayer)
	ctx.Step(`^the layer is one root insert of exactly one item$`, w.oneRootInsertOfOneItem)
	ctx.Step(`^that item is named "([^"]*)" with id "([^"]*)" and no children$`, w.itemNamed)
	ctx.Step(`^its config names the scenario directory and the manifest's route and model$`, w.configNamesTheScenario)
	ctx.Step(`^the same words with --session build no launcher layer$`, w.sessionBuildsNoLayer)

	ctx.Step(`^every committed scenario\.json under src/harness$`, w.everyCommittedManifest)
	ctx.Step(`^each is decoded by replay\.ReadScenario and by fixture\.ReadManifest$`, w.decodedByBoth)
	ctx.Step(`^both decodes are equal field by field$`, w.bothDecodesEqual)
	ctx.Step(`^every decoded field equals the committed JSON value$`, w.fieldsEqualCommittedJSON)
	ctx.Step(`^the existing fixture package tests pass unchanged$`, w.fixtureTestsPass)

	ctx.Step(`^the committed rehearsal-replay with its log\.expected\.jsonl and requests\.expected$`, w.committedRehearsalWithOracles)
	ctx.Step(`^the replay-tagged test/replay suite replays it keyless$`, w.replaySuiteReplaysIt)
	ctx.Step(`^every oracle test of rehearsal-replay passes$`, w.rehearsalOraclesPass)
	ctx.Step(`^no file of rehearsal-replay or test/replay/testdata is rewritten$`, w.noOracleRewritten)

	ctx.Step(`^a temp testdata root holding a recorded copy, a live seed "([^"]*)", a layered dir and a broken dir$`, w.aSeedRoot)
	ctx.Step(`^classify runs on each and the per-entry driver runs over the root with DSH_REPLAY_REFRESH=1$`, w.classifyAndDriverRun)
	ctx.Step(`^the kinds are recorded, seed, layered and an error$`, w.theKindsAre)
	ctx.Step(`^the seed subtest is skipped with "([^"]*)"$`, w.seedSkippedWith)
	ctx.Step(`^the layered subtest is skipped$`, w.layeredSkipped)
	ctx.Step(`^the broken subtest fails$`, w.brokenFails)
	ctx.Step(`^only the recorded dir reaches play$`, w.onlyRecordedReachesPlay)
	ctx.Step(`^the seed dir's files and bytes are unchanged$`, w.seedUnchanged)

	ctx.Step(`^the committed test/replay/testdata/toolchain-1 has no session\.jsonl$`, w.committedSeedHasNoSession)
	ctx.Step(`^"go test -tags replay \./test/replay/\.\.\." runs in the worktree with no operator recording$`, w.replayPackagesRun)
	ctx.Step(`^the replay packages exit 0$`, w.replayPackagesExit0)
	ctx.Step(`^toolchain-1 is SKIP with "([^"]*)" in both oracle tests$`, w.seedSkippedInBoth)
	ctx.Step(`^every recorded scenario passes both oracle tests$`, w.everyRecordedPasses)

	ctx.Step(`^a release dsh, claude-standin playing "([^"]*)" and dsh-replay$`, w.releaseStandinAndFront)
	ctx.Step(`^a fresh copy of toolchain-1$`, w.freshSeedCopy)
	ctx.Step(`^a fresh copy of toolchain-1 whose workspace\.expected the run cannot leave$`, w.freshSeedCopyWithUnreachableExpected)
	ctx.Step(`^"dsh-replay record --program <claude-standin>" runs on the copy$`, w.recordRuns)
	ctx.Step(`^dsh-replay exits (\d+)$`, w.frontExits)
	ctx.Step(`^its stdout has "([^"]*)"$`, w.stdoutHas)
	ctx.Step(`^its stdout lacks "([^"]*)"$`, w.stdoutLacks)
	ctx.Step(`^the copy gains session\.jsonl, log\.expected\.jsonl and requests\.expected$`, w.copyGainsOracles)
	ctx.Step(`^"dsh-replay replay" of the recorded copy prints "([^"]*)"$`, w.replayOfRecordedPrints)
	ctx.Step(`^the copy is unchanged$`, w.copyUnchanged)

	ctx.Step(`^replayCheckAt pointed at the repository with a host fake bin that exits 0, one that exits 1 and a foreign-platform bin$`, w.replayCheckAtFakes)
	ctx.Step(`^\(\*Config\)\.replay runs over each artifact list$`, w.configReplayRuns)
	ctx.Step(`^the passing clause prints "([^"]*)" the host bin "([^"]*)"$`, w.passingClausePrints)
	ctx.Step(`^the failing clause returns the host bin's replay failure$`, w.failingClauseReturnsFailure)
	ctx.Step(`^no clause prints "([^"]*)"$`, w.noClauseOpen)
	ctx.Step(`^the foreign-platform bin is never executed$`, w.foreignNeverExecuted)
	ctx.Step(`^the release dsh built in the test passes the same clause on the committed rehearsal-replay$`, w.releaseDshPassesClause)
}

func TestE2E_model_routes_and_replay_toolchain_record_and_replay(t *testing.T) {
	// The build and suite caches live under trrRoot, which testing removes after
	// each invocation; reset them so -count=N rebuilds into the new TempDir.
	trrRoot = t.TempDir()
	trrBuildOnce, trrBuildErr = sync.Once{}, nil
	trrBins = struct{ dsh, standin, front string }{}
	trrSuiteOnce = sync.Once{}
	trrSuite.out, trrSuite.code, trrSuite.err = "", 0, nil
	trrSuite.before, trrSuite.after = nil, nil
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_model_routes_and_replay_toolchain_record_and_replay,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"model_routes_and_replay_toolchain_record_and_replay.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the toolchain record and replay scenarios failed")
	}
}
