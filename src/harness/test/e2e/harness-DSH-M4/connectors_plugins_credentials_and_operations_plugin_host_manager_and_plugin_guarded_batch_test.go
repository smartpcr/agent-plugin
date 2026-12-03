//go:build e2e

package e2e

// Stage 6.4 "Plugin Host Manager and Plugin Guarded Batch" (harness:DSH-M4,
// impl.md DH-S-34; DH-D-EXT-4, DH-D-BOOT-9, TC-20, H-9, H-12, DH-E-BOOT-3).
//
// Every scenario drives the impl's real code over the real stub plugin child
// (service:stub-plugin, testkit/stubplugin's program):
//   - TC-20 supervises it through wire/plugin/host.Start with a restart budget
//     of 2 and records plugin.StateChanged on a cordis tree;
//   - the skill scenario runs the release dsh (service:dsh-process) for dsh
//     plugin inspect/add/list on a private temp home, then plugin.host's
//     Manager runs that home's approved copy beside skill.registry and
//     host.inventory;
//   - DH-E-BOOT-3 runs the dsh plugin verbs and real dsh web hosts on the Linux
//     lane (natively, or inside WSL from a Windows host through this package's
//     test binary cross-compiled for Linux: TestPHMBoot3Lane).

import (
	"bufio"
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
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// phmDshPackage is the release dsh the dsh-process steps run.
const phmDshPackage = "github.com/smartpcr/agent-plugin/src/harness/cmd/dsh"

// Environment of TestPHMBoot3Lane: the Linux dsh and stub plugin binaries the
// DH-E-BOOT-3 lifecycle runs. Unset, that test has nothing to run.
const (
	phmBoot3DshEnv  = "PHM_BOOT3_DSH"
	phmBoot3StubEnv = "PHM_BOOT3_STUB"
)

var (
	phmOuterT *testing.T
	phmDsh    string // the release dsh for this host, built once per suite
	phmStub   string // the stub plugin for this host, built once per suite
)

// phmWithin is the bound of every wait on a plugin process or a host.
const phmWithin = 2 * time.Minute

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type phmState struct {
	cleanups []func()

	// TC-20
	root *cordis.Context
	rec  *phmRecorder
	m    *plugin.Manifest
	e    plugin.Entry
	code string
	p    *host.Plugin
	got  []plugin.Descriptor

	// skill merged and listed
	home    string
	src     string
	digest  string
	grants  []plugin.Capability
	mgr     *host.Manager
	reg     *skill.Service
	cat     skill.Catalogue
	invRows inventory.Plugins
	desc    []plugin.Descriptor

	// DH-E-BOOT-3
	lane  string
	boot3 phmBoot3Result
	b3err error
}

func (s *phmState) cleanup(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *phmState) close() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// tempDir is a directory removed when the scenario ends; Windows releases a
// stopped child's handles shortly after it is reported gone, so removal retries.
func (s *phmState) tempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", err
	}
	s.cleanup(func() { phmRemoveAll(dir) })
	return dir, nil
}

func phmRemoveAll(dir string) {
	for range 40 {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// phmRecorder collects plugin.StateChanged on a tree.
type phmRecorder struct {
	mu  sync.Mutex
	got []plugin.Descriptor
}

func phmListen(root *cordis.Context) (*phmRecorder, error) {
	r := &phmRecorder{}
	_, err := plugin.StateChanged.On(root, func(_ *cordis.Context, d plugin.Descriptor) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.got = append(r.got, d)
		return nil
	})
	return r, err
}

func (r *phmRecorder) snapshot() []plugin.Descriptor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

func (r *phmRecorder) await(st plugin.State, within time.Duration) ([]plugin.Descriptor, error) {
	deadline := time.Now().Add(within)
	for {
		got := r.snapshot()
		if slices.ContainsFunc(got, func(d plugin.Descriptor) bool { return d.Status.State == st }) {
			return got, nil
		}
		if time.Now().After(deadline) {
			return got, fmt.Errorf("no %s within %s; plugin.StateChanged recorded %v", st, within, phmStates(got))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func phmStates(ds []plugin.Descriptor) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = string(d.Status.State)
	}
	return out
}

func phmWait(within time.Duration, what string, ok func() bool) error {
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

// phmSource lays out the stub's plugin directory: its binary (named with the
// host's executable suffix) and a manifest requesting caps, running it with o.
func phmSource(dir string, o stubplugin.Options, caps []plugin.Capability) (*plugin.Manifest, error) {
	bin, err := os.ReadFile(phmStub)
	if err != nil {
		return nil, err
	}
	name := "stub-plugin" + filepath.Ext(phmStub)
	if err := os.WriteFile(filepath.Join(dir, name), bin, 0o755); err != nil {
		return nil, err
	}
	m := &plugin.Manifest{Format: plugin.ManifestFormat, Name: plugin.ID(o.Name), Version: o.Version, Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Run: plugin.Run{Command: "./" + name, Args: o.Flags()}, Capabilities: caps}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return m, os.WriteFile(filepath.Join(dir, plugin.ManifestFile), raw, 0o644)
}

// ---------------------------------------------------------------------------
// Scenario: Plugin crash restarted within budget (TC-20)
// ---------------------------------------------------------------------------

func (s *phmState) stubInCrashMode() error {
	src, err := s.tempDir("phm-src-")
	if err != nil {
		return err
	}
	homeDir, err := s.tempDir("phm-home-")
	if err != nil {
		return err
	}
	caps := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	m, err := phmSource(src, stubplugin.Options{Name: "stub", Version: "1.0.0", ExitAfter: 300 * time.Millisecond}, caps)
	if err != nil {
		return err
	}
	digest, err := manifest.Digest(src)
	if err != nil {
		return err
	}
	code, err := manifest.Copy(src, filepath.Join(homeDir, "plugins", "stub", "code"), digest)
	if err != nil {
		return err
	}
	s.m, s.code = m, code
	s.e = plugin.Entry{Dir: src, Digest: digest, Version: "1.0.0", Grants: caps}
	return nil
}

func (s *phmState) supervisedWithBudget(n int) error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.cleanup(root.Dispose)
	rec, err := phmListen(root)
	if err != nil {
		return err
	}
	state, err := s.tempDir("phm-state-")
	if err != nil {
		return err
	}
	p, err := host.Start(context.Background(), host.Spec{
		Manifest: s.m, Entry: s.e, Code: s.code, StateDir: state, Trust: host.TrustInstalled,
		Launch:       sandbox.Trusted("e2e: the stub plugin, built by the suite"),
		Budget:       host.Budget{MaxRestarts: n, InitialDelay: 50 * time.Millisecond, MaxDelay: time.Second},
		CloseTimeout: 2 * time.Second, StartupTimeout: 20 * time.Second,
		OnChange: host.Notifier(root),
	})
	if err != nil {
		return err
	}
	s.cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			phmOuterT.Errorf("closing the supervised stub: %v", err)
		}
	})
	s.root, s.rec, s.p = root, rec, p
	return nil
}

func (s *phmState) crashesThreeTimes() error {
	got, err := s.rec.await(plugin.StateFailed, 90*time.Second)
	s.got = got
	return err
}

func (s *phmState) twoRestarts() error {
	var restarts []plugin.Status
	for _, d := range s.got {
		if d.Status.State == plugin.StateRestarting {
			restarts = append(restarts, d.Status)
		}
	}
	if len(restarts) != 2 {
		return fmt.Errorf("%d restarts recorded (%v), want 2", len(restarts), phmStates(s.got))
	}
	if a, b := restarts[0], restarts[1]; a.Attempt != 1 || b.Attempt != 2 || a.Next != 50*time.Millisecond || b.Next != 100*time.Millisecond {
		return fmt.Errorf("restarts = %+v, %+v; want attempts 1 and 2 after 50ms and 100ms", a, b)
	}
	return nil
}

func (s *phmState) thirdCrashLeaves(state string) error {
	last := s.got[len(s.got)-1]
	if string(last.Status.State) != state {
		return fmt.Errorf("the last recorded state is %s, want %s", last.Status.State, state)
	}
	if last.Status.Stage != plugin.StageRestart || last.Restarts != 2 || last.Pid != 0 {
		return fmt.Errorf("failed descriptor = %+v; want stage restart after 2 restarts and no process", last)
	}
	if !strings.Contains(last.LastExit, "code 3") {
		return fmt.Errorf("last exit = %q; want the crash's exit code 3", last.LastExit)
	}
	// It stays failed: the budget is spent and nothing restarts it.
	time.Sleep(500 * time.Millisecond)
	if d := s.p.Descriptor(); d.Status.State != plugin.StateFailed || s.p.Session() != nil {
		return fmt.Errorf("after the budget: %+v, session %v", d.Status, s.p.Session())
	}
	if got := s.rec.snapshot(); len(got) != len(s.got) {
		return fmt.Errorf("plugin.StateChanged went on after failed: %v", phmStates(got))
	}
	return nil
}

func (s *phmState) recordedEachStep() error {
	want := []string{"starting", "running", "restarting", "starting", "running", "restarting", "starting", "running", "failed"}
	if !slices.Equal(phmStates(s.got), want) {
		return fmt.Errorf("plugin.StateChanged recorded %v, want %v", phmStates(s.got), want)
	}
	for _, d := range s.got {
		if d.ID != "stub" || d.Digest != s.e.Digest || d.Code != s.code {
			return fmt.Errorf("descriptor %+v is not the approved stub at %s", d, s.code)
		}
	}
	return nil
}

func (s *phmState) eachRunningOwnProcess() error {
	var pids []int
	for _, d := range s.got {
		if d.Status.State == plugin.StateRunning {
			if d.Pid == 0 {
				return fmt.Errorf("running descriptor without a process: %+v", d)
			}
			if slices.Contains(pids, d.Pid) {
				return fmt.Errorf("process %d ran twice; running pids so far %v", d.Pid, pids)
			}
			pids = append(pids, d.Pid)
		}
	}
	if len(pids) != 3 {
		return fmt.Errorf("%d running processes, want 3", len(pids))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Plugin skill merged and listed (H-12, H-9)
// ---------------------------------------------------------------------------

type phmTrustedSeam struct{}

func (phmTrustedSeam) Describe(context.Context) []sandbox.Status { return nil }
func (phmTrustedSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (phmTrustedSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("e2e: the stub plugin, built by the suite"), nil
}

type phmRun struct {
	stdout, stderr string
	code           int
}

// phmDshRun runs the release dsh with DSH_HOME naming home.
func phmDshRun(dsh, homeDir string, args ...string) (phmRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), phmWithin)
	defer cancel()
	cmd := exec.CommandContext(ctx, dsh, args...)
	cmd.Env = append(os.Environ(), "DSH_HOME="+homeDir)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := phmRun{stdout: out.String(), stderr: errb.String(), code: cmd.ProcessState.ExitCode()}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return r, fmt.Errorf("dsh %v: %w", args, err)
	}
	return r, nil
}

func phmMust(dsh, homeDir, step string, args ...string) (phmRun, error) {
	r, err := phmDshRun(dsh, homeDir, args...)
	if err == nil && r.code != 0 {
		err = fmt.Errorf("(%s) dsh %v exited %d:\n%s%s", step, args, r.code, r.stdout, r.stderr)
	}
	return r, err
}

var phmDigest = regexp.MustCompile(`(?m)^digest (sha256:[0-9a-f]+)\r?$`)

func phmDigestOf(out string) (string, error) {
	m := phmDigest.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("dsh plugin inspect printed no digest:\n%s", out)
	}
	return m[1], nil
}

func (s *phmState) stubProvidingSkill(name string) error {
	src, err := s.tempDir("phm-skill-src-")
	if err != nil {
		return err
	}
	root, err := s.tempDir("phm-skill-home-")
	if err != nil {
		return err
	}
	// A fresh private home, as boot requires of a host's home.
	s.home = filepath.Join(root, "home")
	if err := home.Ensure(home.New(s.home)); err != nil {
		return err
	}
	s.grants = []plugin.Capability{{Name: plugin.CapToolsOffer, Reason: "offers greet"}, {Name: plugin.CapSkillsProvide, Reason: "provides " + name}}
	if err := os.WriteFile(filepath.Join(src, "greeting.txt"), []byte("hello from the stub"), 0o644); err != nil {
		return err
	}
	if _, err := phmSource(src, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt", Skill: name}, s.grants); err != nil {
		return err
	}
	s.src = src
	return nil
}

func (s *phmState) dshAddsToProfile(profile string) error {
	r, err := phmMust(phmDsh, s.home, "inspect", "plugin", "inspect", s.src)
	if err != nil {
		return err
	}
	for _, c := range s.grants {
		if !strings.Contains(r.stdout, "requests "+c.Name) {
			return fmt.Errorf("dsh plugin inspect does not print the request for %s:\n%s", c.Name, r.stdout)
		}
	}
	if s.digest, err = phmDigestOf(r.stdout); err != nil {
		return err
	}
	args := []string{"plugin", "add", "--profile", profile, "--digest", s.digest}
	for _, c := range s.grants {
		args = append(args, "--grant", c.Name)
	}
	if _, err := phmMust(phmDsh, s.home, "add", append(args, s.src)...); err != nil {
		return err
	}
	layer, _ := os.ReadFile(filepath.Join(s.home, "config", "profiles", profile, "layer.yml"))
	if !strings.Contains(string(layer), s.digest) || !strings.Contains(string(layer), plugin.CapSkillsProvide) {
		return fmt.Errorf("the %s layer does not hold the approved entry:\n%s", profile, layer)
	}
	if _, err := os.Stat(filepath.Join(s.home, "plugins", "stub", "code", strings.TrimPrefix(s.digest, "sha256:"))); err != nil {
		return fmt.Errorf("dsh plugin add made no approved copy: %v", err)
	}
	return nil
}

func phmSecond[T any](_ T, err error) error { return err }

func (s *phmState) hostRunsEntry() error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.cleanup(root.Dispose)
	use := func(f *cordis.Fiber, err error) error {
		if err == nil {
			err = f.Wait()
		}
		return err
	}
	if err := use(root.Use(scope.Component, cordis.None{})); err != nil {
		return err
	}
	var tab scope.Table
	if err := use(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})); err != nil {
		return err
	}
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	s.reg = skill.New(skill.Default(), nil)
	s.mgr = host.NewManager(s.home, false, "0.0.0-e2e")
	for _, err := range []error{
		phmSecond(tools.Key.Provide(root, svc)),
		phmSecond(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		phmSecond(sandbox.ServiceKey.Provide(root, sandbox.Service(phmTrustedSeam{}))),
		phmSecond(skill.Key.Provide(root, skill.Registry(s.reg))),
		phmSecond(plugin.Key.Provide(root, plugin.Service(s.mgr))),
	} {
		if err != nil {
			return err
		}
	}
	rec, err := phmListen(root)
	if err != nil {
		return err
	}
	h, err := s.mgr.Run(root, plugin.Entry{Dir: s.src, Digest: s.digest, Version: "1.0.0", Grants: s.grants})
	if err != nil {
		return err
	}
	s.cleanup(h.Dispose)
	s.root, s.rec = root, rec
	_, err = rec.await(plugin.StateRunning, 30*time.Second)
	return err
}

func (s *phmState) catalogueAndInventoryRead() error {
	ctx := context.Background()
	err := phmWait(30*time.Second, "the plugin's skill in the catalogue", func() bool {
		cat, err := s.reg.Snapshot(ctx, skill.View{})
		if err != nil {
			return false
		}
		s.cat = cat
		_, ok := cat.Lookup("deploy")
		return ok
	})
	s.invRows = inventory.New(s.root).Plugins()
	s.desc = s.mgr.Plugins()
	return err
}

func (s *phmState) skillWithSource(name, source string) error {
	e, ok := s.cat.Lookup(name)
	if !ok {
		return fmt.Errorf("%s is not in the skill catalogue", name)
	}
	if e.Provider != source || e.Provider != host.SkillProvider("stub") || e.Class != skill.ClassPlugin {
		return fmt.Errorf("%s in the catalogue: provider %q class %q; want %q, class plugin", name, e.Provider, e.Class, source)
	}
	return nil
}

func (s *phmState) skillBodyFromPlugin(name string) error {
	def, err := s.reg.Load(context.Background(), skill.View{}, name, skill.ByModel)
	if err != nil {
		return err
	}
	if !strings.Contains(def.Body.Text, "Steps the stub plugin gives for "+name+".") {
		return fmt.Errorf("%s's body %q is not the plugin's", name, def.Body.Text)
	}
	return nil
}

func (s *phmState) inventoryListsStub(state string) error {
	want := inventory.Plugin{Directory: s.src, Name: "stub", Version: "1.0.0", State: state}
	if !s.invRows.Available || !slices.Equal(s.invRows.Rows, []inventory.Plugin{want}) {
		return fmt.Errorf("host.inventory plugins = %+v, want available with %+v", s.invRows, want)
	}
	if len(s.desc) != 1 || s.desc[0].Pid == 0 || !slices.Equal(s.desc[0].Skills, []string{"deploy"}) {
		return fmt.Errorf("plugin.host descriptors = %+v; want the running stub with its process and skill deploy", s.desc)
	}
	if want := filepath.Join(s.home, "plugins", "stub", "code"); !strings.HasPrefix(s.desc[0].Code, want) || s.desc[0].Digest != s.digest {
		return fmt.Errorf("the process runs %s (%s), want dsh's approved copy under %s at %s", s.desc[0].Code, s.desc[0].Digest, want, s.digest)
	}
	return nil
}

func (s *phmState) inventorySectionNamesStub() error {
	html, err := inventory.PluginsView.HTML(ui.Req{Lang: "en"}, s.invRows)
	if err != nil {
		return err
	}
	if !strings.Contains(html.String(), `data-plugin="stub"`) || strings.Contains(html.String(), "not-available-yet") {
		return fmt.Errorf("the inventory's plugin section does not list the stub:\n%s", html)
	}
	return nil
}

func (s *phmState) dshListsEntry(id, profile string) error {
	r, err := phmMust(phmDsh, s.home, "list", "plugin", "list", "--profile", profile)
	if err != nil {
		return err
	}
	if !phmListed(r.stdout, id, "enabled") {
		return fmt.Errorf("dsh plugin list does not show %s enabled:\n%s", id, r.stdout)
	}
	return nil
}

// phmListed reports whether a dsh plugin list text line names id in state.
func phmListed(out, id, state string) bool {
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Split(strings.TrimRight(line, "\r"), "\t"); len(f) >= 3 && f[0] == id && f[2] == state {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Scenario: Guarded DH-E-BOOT-3 lifecycle
// ---------------------------------------------------------------------------

// phmBoot3Result is what the DH-E-BOOT-3 runner reports.
type phmBoot3Result struct {
	Verdict string   `json:"verdict"`
	Steps   []string `json:"steps"`
	// After lists the scratch root once the runner tore the run down, by path
	// relative to it, slash-separated.
	After []string `json:"after"`
	Error string   `json:"error,omitempty"`
}

const phmBoot3Line = "PHM-BOOT3 result: "

func (s *phmState) scratchOnLinuxLane() error {
	switch runtime.GOOS {
	case "linux":
		if out, err := exec.Command("bwrap", "--version").CombinedOutput(); err != nil || !strings.HasPrefix(string(out), "bubblewrap ") {
			return fmt.Errorf("the Linux lane has no bubblewrap to confine the plugin: %v: %q", err, out)
		}
		s.lane = "linux"
	case "windows":
		if out, err := phmWSL(time.Minute, "bwrap", "--version"); err != nil || !strings.HasPrefix(out, "bubblewrap ") {
			return fmt.Errorf("the Linux lane is unreachable: `bwrap --version` in WSL: %v: %q", err, out)
		}
		s.lane = "wsl"
	default:
		return fmt.Errorf("the Linux lane is not reachable from a %s host", runtime.GOOS)
	}
	return nil
}

func phmWSL(within time.Duration, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wsl.exe", append([]string{"-e"}, argv...)...).CombinedOutput()
	return string(out), err
}

func (s *phmState) batchRuns() error {
	if s.lane == "linux" {
		s.boot3, s.b3err = phmBoot3(phmDsh, phmStub, phmOuterT.Logf)
		return nil
	}
	res, out, err := phmBoot3InWSL()
	fmt.Printf("    [wsl lane, TestPHMBoot3Lane]\n%s\n", out)
	if err != nil {
		return err
	}
	s.boot3 = res
	if res.Error != "" {
		s.b3err = errors.New(res.Error)
	}
	return nil
}

// phmBoot3InWSL cross-compiles dsh, the stub plugin and this package's tests for
// Linux and runs TestPHMBoot3Lane inside WSL.
func phmBoot3InWSL() (phmBoot3Result, string, error) {
	var res phmBoot3Result
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "phm-wsl-")
	if err != nil {
		return res, "", err
	}
	defer os.RemoveAll(dir)
	env := append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	gobuild := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go %v for the Linux lane: %v\n%s", args, err, out)
		}
		return nil
	}
	dsh, stub, test := filepath.Join(dir, "dsh"), filepath.Join(dir, "stub-plugin"), filepath.Join(dir, "m4-e2e.test")
	for _, args := range [][]string{
		{"build", "-o", dsh, phmDshPackage},
		{"build", "-o", stub, stubplugin.Package},
		{"test", "-c", "-tags", "e2e", "-o", test, "."},
	} {
		if err := gobuild(args...); err != nil {
			return res, "", err
		}
	}
	wsl := map[string]string{}
	for _, p := range []string{dsh, stub, test} {
		w, err := phmWSL(30*time.Second, "wslpath", "-a", p)
		if err != nil {
			return res, "", fmt.Errorf("wslpath %s: %v: %s", p, err, w)
		}
		wsl[p] = strings.TrimSpace(w)
	}
	// The binaries are copied into WSL's own file system: the run's homes and
	// plugin directories live there too, where Linux permissions hold.
	script := `set -e; T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; cp "$1" "$T/dsh"; cp "$2" "$T/stub-plugin"; cp "$3" "$T/e2e.test"; chmod +x "$T/dsh" "$T/stub-plugin" "$T/e2e.test"; cd "$T"; ` +
		phmBoot3DshEnv + `="$T/dsh" ` + phmBoot3StubEnv + `="$T/stub-plugin" "$T/e2e.test" -test.run '^TestPHMBoot3Lane$' -test.v -test.count=1 -test.timeout 20m`
	cmd := exec.CommandContext(ctx, "wsl.exe", "-e", "bash", "-c", script, "phm", wsl[dsh], wsl[stub], wsl[test])
	raw, runErr := cmd.CombinedOutput()
	out := string(raw)
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	found := false
	for sc.Scan() {
		if i := strings.Index(sc.Text(), phmBoot3Line); i >= 0 {
			if err := json.Unmarshal([]byte(sc.Text()[i+len(phmBoot3Line):]), &res); err != nil {
				return res, out, fmt.Errorf("the lane's result line: %v", err)
			}
			found = true
		}
	}
	if !found {
		return res, out, fmt.Errorf("the Linux lane reported no DH-E-BOOT-3 result (%v)", runErr)
	}
	return res, out, nil
}

func (s *phmState) recordsVerdict(want string) error {
	for _, step := range s.boot3.Steps {
		fmt.Printf("    evidence: DH-E-BOOT-3 (%s lane, keyless) %s\n", s.lane, step)
	}
	fmt.Printf("    evidence: DH-E-BOOT-3 (%s lane, keyless) verdict %s\n", s.lane, s.boot3.Verdict)
	if s.boot3.Verdict != want {
		return fmt.Errorf("DH-E-BOOT-3 recorded %q, want %q: %v", s.boot3.Verdict, want, s.b3err)
	}
	return nil
}

func (s *phmState) afterListingNoCopy() error {
	if s.boot3.After == nil {
		return errors.New("the runner reported no after-listing")
	}
	fmt.Printf("    evidence: DH-E-BOOT-3 after-listing: %v\n", s.boot3.After)
	for _, p := range s.boot3.After {
		if strings.HasPrefix(p, "home/plugins/stub/") || p == "home/plugins/stub" || (strings.HasPrefix(p, "home/") && filepath.Base(p) == "stub-plugin") {
			return fmt.Errorf("the after-listing still holds a plugin copy: %s (listing %v)", p, s.boot3.After)
		}
	}
	if !slices.Contains(s.boot3.After, "stub/stub-plugin") {
		return fmt.Errorf("the after-listing lost the operator's plugin directory: %v", s.boot3.After)
	}
	return nil
}

// TestPHMBoot3Lane is the DH-E-BOOT-3 runner on the Linux lane when a Windows
// host drives it inside WSL (phmBoot3InWSL sets its environment). Run any other
// way it has no binaries and nothing to do.
func TestPHMBoot3Lane(t *testing.T) {
	dsh, stub := os.Getenv(phmBoot3DshEnv), os.Getenv(phmBoot3StubEnv)
	if dsh == "" || stub == "" {
		t.Logf("%s and %s are unset: the DH-E-BOOT-3 lane runner runs only when the plugin guarded batch scenario drives it", phmBoot3DshEnv, phmBoot3StubEnv)
		return
	}
	res, err := phmBoot3(dsh, stub, t.Logf)
	raw, _ := json.Marshal(res)
	fmt.Printf("%s%s\n", phmBoot3Line, raw)
	if err != nil {
		t.Fatal(err)
	}
}

// phmBoot3 runs DH-E-BOOT-3's steps on Linux without a model turn: a scratch
// plugin directory and private home, then (1) inspect; (2) add granting
// tools.offer; (3) a dsh web host runs the plugin; (4) the directory becomes
// version 2, whose digest is approved with dsh plugin grant, and the restarted
// entry runs it; (5) remove --purge; (6) add again, stop the host and start it
// with --safe. The runner then stops the host, removes the entry with --purge and
// lists the scratch root.
func phmBoot3(dsh, stubBin string, logf func(string, ...any)) (res phmBoot3Result, err error) {
	res.Verdict = "fail"
	scratch, err := os.MkdirTemp("", "phm-boot3-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(scratch)
	dir, h := filepath.Join(scratch, "stub"), filepath.Join(scratch, "home")
	copyRoot := filepath.Join(h, "plugins", "stub")
	var hosts []*phmWeb
	defer func() {
		for _, w := range hosts {
			_ = w.stop()
		}
		if err != nil {
			res.Error = err.Error()
		}
	}()
	step := func(f string, a ...any) {
		msg := fmt.Sprintf(f, a...)
		res.Steps = append(res.Steps, msg)
		logf("DH-E-BOOT-3 %s", msg)
	}
	if err := home.Ensure(home.New(h)); err != nil {
		return res, err
	}
	must := func(n string, args ...string) (phmRun, error) { return phmMust(dsh, h, n, args...) }
	web := func(extra ...string) (*phmWeb, error) {
		w, err := phmStartWeb(dsh, h, extra...)
		if err == nil {
			hosts = append(hosts, w)
		}
		return w, err
	}
	running := func(n string, under int, not []int, digest string) ([]int, error) {
		var got []int
		err := phmWait(phmWithin, "("+n+") a new plugin process under the host running "+digest, func() bool {
			got = phmProcs(h, under)
			return len(got) > 0 && !slices.ContainsFunc(got, func(p int) bool { return slices.Contains(not, p) }) &&
				slices.ContainsFunc(got, func(p int) bool { return strings.Contains(phmCmdline(p), strings.TrimPrefix(digest, "sha256:")) })
		})
		return got, err
	}
	gone := func(n string, under int) error {
		return phmWait(phmWithin, "("+n+") no plugin process", func() bool { return len(phmProcs(h, under)) == 0 })
	}
	layer := func() string {
		b, _ := os.ReadFile(filepath.Join(h, "config", "profiles", "web", "layer.yml"))
		return string(b)
	}

	if err := phmBoot3Version(dir, stubBin, "1.0.0"); err != nil {
		return res, err
	}

	// (1) Inspect: both requested capabilities, a digest, no process.
	r, err := must("1", "plugin", "inspect", dir)
	if err != nil {
		return res, err
	}
	if !strings.Contains(r.stdout, "requests tools.offer") || !strings.Contains(r.stdout, "requests tools.call") {
		return res, fmt.Errorf("(1) inspect does not print both requested capabilities:\n%s", r.stdout)
	}
	digest1, err := phmDigestOf(r.stdout)
	if err != nil {
		return res, err
	}
	if p := phmProcs(h, 0); len(p) != 0 {
		return res, fmt.Errorf("(1) inspect started plugin processes %v", p)
	}
	step("(1) inspect: %s requests tools.offer and tools.call, no process", digest1)

	// (2) Grant one capability: one entry with the digest and that grant, and
	// the approved copy.
	if _, err := must("2", "plugin", "add", "--profile", "web", "--digest", digest1, "--grant", "tools.offer", dir); err != nil {
		return res, err
	}
	if pl := layer(); !strings.Contains(pl, digest1) || !strings.Contains(pl, "tools.offer") || strings.Contains(pl, "tools.call") {
		return res, fmt.Errorf("(2) the profile layer does not hold one entry with the digest and the one grant:\n%s", pl)
	}
	if _, err := os.Stat(copyRoot); err != nil {
		return res, fmt.Errorf("(2) no approved copy: %v", err)
	}
	step("(2) add --grant tools.offer: entry plugins:stub at %s, approved copy made", digest1)

	// (3) Run: a dsh web host starts the approved copy as its descendant.
	w, err := web()
	if err != nil {
		return res, err
	}
	first, err := running("3", w.pid(), nil, digest1)
	if err != nil {
		return res, fmt.Errorf("%v; host stderr:\n%s", err, w.out.String())
	}
	if r, err := must("3", "plugin", "list", "--profile", "web"); err != nil {
		return res, err
	} else if !phmListed(r.stdout, "plugins:stub", "enabled") {
		return res, fmt.Errorf("(3) list does not show plugins:stub enabled:\n%s", r.stdout)
	}
	step("(3) run: dsh web (pid %d) runs the plugin as %v", w.pid(), first)

	// (4) Replace: version 2 in the directory, its digest approved with grant,
	// and the restarted entry runs the second copy; the host never restarts.
	if err := os.RemoveAll(dir); err != nil {
		return res, err
	}
	if err := phmBoot3Version(dir, stubBin, "2.0.0"); err != nil {
		return res, err
	}
	placed, err := phmTree(dir)
	if err != nil {
		return res, err
	}
	r, err = must("4", "plugin", "inspect", dir)
	if err != nil {
		return res, err
	}
	digest2, err := phmDigestOf(r.stdout)
	if err != nil {
		return res, err
	}
	if digest2 == digest1 {
		return res, fmt.Errorf("(4) version 2 has version 1's digest %s", digest1)
	}
	if _, err := must("4", "plugin", "grant", "--profile", "web", "--digest", digest2, "--grant", "tools.offer", "plugins:stub"); err != nil {
		return res, err
	}
	if _, err := must("4", "plugin", "restart", "--profile", "web", "plugins:stub"); err != nil {
		return res, err
	}
	second, err := running("4", w.pid(), first, digest2)
	if err != nil {
		return res, fmt.Errorf("%v; host stderr:\n%s", err, w.out.String())
	}
	if pl := layer(); !strings.Contains(pl, digest2) {
		return res, fmt.Errorf("(4) the entry does not hold the second digest:\n%s", pl)
	}
	if w.exited() {
		return res, fmt.Errorf("(4) the host exited:\n%s", w.out.String())
	}
	step("(4) replace: grant --digest %s and restart; the host runs version 2 as %v", digest2, second)

	// (5) remove --purge: no process, no entry, no copy; the directory unchanged.
	// A purge the running host still owned is retried with dsh plugin purge.
	if r, err := phmDshRun(dsh, h, "plugin", "remove", "--purge", "--profile", "web", "plugins:stub"); err != nil {
		return res, err
	} else if r.code != 0 {
		logf("(5) remove --purge exited %d (the host still owned the copy): %s", r.code, r.stderr)
		if l, err := must("5", "plugin", "list", "--profile", "web"); err != nil {
			return res, err
		} else if strings.Contains(l.stdout, "plugins:stub") {
			return res, fmt.Errorf("(5) remove --purge left the entry:\n%s\nlist:\n%s", r.stderr, l.stdout)
		}
		if err := phmWait(phmWithin, "(5) the purge retry", func() bool {
			r, err := phmDshRun(dsh, h, "plugin", "purge", "--profile", "web", "stub")
			return err == nil && r.code == 0
		}); err != nil {
			return res, err
		}
	}
	if err := gone("5", 0); err != nil {
		return res, err
	}
	if r, err := must("5", "plugin", "list", "--profile", "web"); err != nil {
		return res, err
	} else if strings.Contains(r.stdout, "plugins:stub") {
		return res, fmt.Errorf("(5) list still shows plugins:stub:\n%s", r.stdout)
	}
	if _, err := os.Stat(copyRoot); !errors.Is(err, fs.ErrNotExist) {
		return res, fmt.Errorf("(5) the approved copy remains: %v", err)
	}
	if now, err := phmTree(dir); err != nil || !maps.EqualFunc(now, placed, bytes.Equal) {
		return res, fmt.Errorf("(5) the operator's directory changed (%v)", err)
	}
	step("(5) remove --purge: no process, no entry, no copy; the plugin directory unchanged")

	// (6) Add again, stop the host, start it with --safe: no plugin process, and
	// list shows the entry off for the safe launch while the layer keeps it.
	if _, err := must("6", "plugin", "add", "--profile", "web", "--digest", digest2, "--grant", "tools.offer", dir); err != nil {
		return res, err
	}
	if _, err := running("6", w.pid(), second, digest2); err != nil {
		return res, err
	}
	if err := w.stop(); err != nil {
		return res, fmt.Errorf("(6) stopping the host: %v", err)
	}
	if err := gone("6", 0); err != nil {
		return res, err
	}
	safe, err := web("--safe")
	if err != nil {
		return res, err
	}
	var listed string
	if err := phmWait(phmWithin, "(6) list showing plugins:stub off (safe launch)", func() bool {
		r, err := phmDshRun(dsh, h, "plugin", "list", "--profile", "web")
		listed = r.stdout
		return err == nil && r.code == 0 && phmListed(r.stdout, "plugins:stub", "off (safe launch)")
	}); err != nil {
		return res, fmt.Errorf("%v:\n%s\nhost stderr:\n%s", err, listed, safe.out.String())
	}
	time.Sleep(3 * time.Second)
	if p := phmProcs(h, 0); len(p) != 0 || safe.exited() {
		return res, fmt.Errorf("(6) the safe launch started plugin processes %v (exited %v)", p, safe.exited())
	}
	if pl := layer(); !strings.Contains(pl, digest2) {
		return res, fmt.Errorf("(6) the profile layer lost the entry:\n%s", pl)
	}
	step("(6) safe start: dsh --safe web (pid %d) runs no plugin; list shows plugins:stub off (safe launch)", safe.pid())

	// Teardown: the runner stops the host and removes the entry with --purge.
	if err := safe.stop(); err != nil {
		return res, fmt.Errorf("stopping the safe host: %v", err)
	}
	if _, err := must("teardown", "plugin", "remove", "--purge", "--profile", "web", "plugins:stub"); err != nil {
		return res, err
	}
	if p := phmProcs(h, 0); len(p) != 0 {
		return res, fmt.Errorf("plugin processes outlive the run: %v", p)
	}
	after, err := phmTree(scratch)
	if err != nil {
		return res, err
	}
	res.After = slices.Sorted(maps.Keys(after))
	res.Verdict = "pass"
	return res, nil
}

// phmBoot3Version lays out version v of the plugin directory: the stub binary,
// the greeting greet answers with and a manifest requesting tools.offer and
// tools.call (relay calls the host tool plugin_manager).
func phmBoot3Version(dir, bin, v string) error {
	data, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	m := map[string]any{"manifest": 1, "name": "stub", "version": v, "protocol": "plugin", "protocolVersions": []int{1},
		"run": map[string]any{"command": "./stub-plugin", "args": []string{"-name", "stub", "-version", v, "-text-file", "greeting.txt", "-relay", "plugin_manager"}},
		"capabilities": []map[string]any{{"name": "tools.offer", "reason": "offers greet"},
			{"name": "tools.call", "parameters": map[string]any{"tools": []string{"plugin_manager"}}, "reason": "relay calls a host tool"}}}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, body := range map[string][]byte{"stub-plugin": data, "greeting.txt": []byte("greeting " + v), plugin.ManifestFile: raw} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// phmTree is every file under dir by slash-separated relative path.
func phmTree(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = b
		return err
	})
	return files, err
}

// phmProcs lists the stub plugin processes of home's approved copy: processes
// whose command line names stub-plugin under home and, when host is not 0, that
// descend from host. Linux only (/proc).
func phmProcs(homeDir string, hostPid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmd := phmCmdline(pid)
		if !strings.Contains(cmd, "stub-plugin") || !strings.Contains(cmd, homeDir) {
			continue
		}
		if hostPid == 0 || phmDescends(pid, hostPid) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func phmCmdline(pid int) string {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	return string(bytes.ReplaceAll(b, []byte{0}, []byte{' '}))
}

func phmDescends(pid, hostPid int) bool {
	for i := 0; i < 64 && pid > 1; i++ {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(f) < 2 {
			return false
		}
		if pid, _ = strconv.Atoi(f[1]); pid == hostPid {
			return true
		}
	}
	return false
}

// phmBuf is a buffer a host's output is copied into while tests read it.
type phmBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *phmBuf) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *phmBuf) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// phmWeb is a running dsh web host on a home.
type phmWeb struct {
	cmd  *exec.Cmd
	out  phmBuf
	done chan struct{}
}

func phmStartWeb(dsh, homeDir string, extra ...string) (*phmWeb, error) {
	args := append(append([]string{"--home", homeDir}, extra...), "web", "--port", "0", "--no-open")
	w := &phmWeb{cmd: exec.Command(dsh, args...), done: make(chan struct{})}
	w.cmd.Env = append(os.Environ(), "DSH_HOME="+homeDir)
	w.cmd.Stdout, w.cmd.Stderr = &w.out, &w.out
	if err := w.cmd.Start(); err != nil {
		return nil, fmt.Errorf("dsh %v: %w", args, err)
	}
	go func() { _ = w.cmd.Wait(); close(w.done) }()
	return w, nil
}

func (w *phmWeb) pid() int { return w.cmd.Process.Pid }

func (w *phmWeb) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// stop asks the host to stop (SIGTERM) and kills it after a minute.
func (w *phmWeb) stop() error {
	if w.exited() {
		return nil
	}
	_ = w.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-w.done:
		return nil
	case <-time.After(time.Minute):
	}
	_ = w.cmd.Process.Kill()
	<-w.done
	return errors.New("the host did not stop within a minute of SIGTERM and was killed")
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_plugin_host_manager_and_plugin_guarded_batch(ctx *godog.ScenarioContext) {
	s := &phmState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if phmOuterT == nil || phmDsh == "" || phmStub == "" {
			return c, errors.New("the suite must run from TestE2E_connectors_plugins_credentials_and_operations_plugin_host_manager_and_plugin_guarded_batch")
		}
		*s = phmState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^the stub plugin in crash mode installed on a temp home$`, s.stubInCrashMode)
	ctx.Step(`^plugin\.host supervises it with a restart budget of (\d+)$`, s.supervisedWithBudget)
	ctx.Step(`^it crashes three times$`, s.crashesThreeTimes)
	ctx.Step(`^two restarts occur, attempts 1 and 2 after a doubling delay$`, s.twoRestarts)
	ctx.Step(`^the third crash leaves the plugin state "([^"]+)" with no process$`, s.thirdCrashLeaves)
	ctx.Step(`^plugin\.StateChanged recorded each step in order$`, s.recordedEachStep)
	ctx.Step(`^each running step had its own process$`, s.eachRunningOwnProcess)

	ctx.Step(`^a stub plugin directory providing skill "([^"]+)"$`, s.stubProvidingSkill)
	ctx.Step(`^the dsh process inspects it and adds it to profile "([^"]+)" granting what it requests$`, s.dshAddsToProfile)
	ctx.Step(`^plugin\.host runs that approved entry beside the skill catalogue and host\.inventory$`, s.hostRunsEntry)
	ctx.Step(`^the skill catalogue and host\.inventory are read$`, s.catalogueAndInventoryRead)
	ctx.Step(`^"([^"]+)" appears in the skill catalogue with source "([^"]+)"$`, s.skillWithSource)
	ctx.Step(`^the body of "([^"]+)" is read from the plugin$`, s.skillBodyFromPlugin)
	ctx.Step(`^host\.inventory lists the stub plugin process as "([^"]+)"$`, s.inventoryListsStub)
	ctx.Step(`^the inventory's plugin section names the stub plugin$`, s.inventorySectionNamesStub)
	ctx.Step(`^the dsh process lists entry "([^"]+)" in profile "([^"]+)"$`, s.dshListsEntry)

	ctx.Step(`^a scratch plugin directory and home on the Linux lane$`, s.scratchOnLinuxLane)
	ctx.Step(`^the batch inspects, grants, runs, replaces, removes with --purge and starts in safe mode$`, s.batchRuns)
	ctx.Step(`^the batch records DH-E-BOOT-3 "([^"]+)"$`, s.recordsVerdict)
	ctx.Step(`^the after-listing shows no plugin copy left$`, s.afterListingNoCopy)
}

//dsh:test TC-20
func TestE2E_connectors_plugins_credentials_and_operations_plugin_host_manager_and_plugin_guarded_batch(t *testing.T) {
	phmOuterT = t
	phmDsh = launcher.Build(t, ".", phmDshPackage)
	phmStub = stubplugin.Build(t)
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_plugin_host_manager_and_plugin_guarded_batch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_plugin_host_manager_and_plugin_guarded_batch.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("plugin host manager and plugin guarded batch scenarios failed")
	}
}
