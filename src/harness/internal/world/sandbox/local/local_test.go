package local_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/internal/mint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// reexecEnv marks the test binary re-executed as the stage or as the marker
// command the stage becomes.
const reexecEnv = "LOCALTEST_REEXEC"

const markerRole = "marker"

// dialRole connects to a Unix socket and then to a TCP address: it exits 0 when
// the socket answers and the TCP connection fails, 10 when the socket cannot be
// reached and 11 when the TCP connection succeeds.
const dialRole = "dial"

func dial(sock, tcp string) int {
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "unix:", err)
		return 10
	}
	_ = c.Close()
	if c, err = net.DialTimeout("tcp", tcp, 2*time.Second); err == nil {
		_ = c.Close()
		return 11
	}
	fmt.Fprintln(os.Stderr, "tcp:", err)
	return 0
}

// stageEnv makes the re-executed stage fail before ready: "dies" exits at once,
// "hangs" never sends ready. stageLogEnv names a file each such stage appends a
// line to, so a test can count the stages started.
const (
	stageEnv    = "LOCALTEST_STAGE"
	stageLogEnv = "LOCALTEST_STAGE_LOG"
)

func TestMain(m *testing.M) {
	if os.Getenv(reexecEnv) == "1" {
		os.Exit(reexec(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func reexec(args []string) int {
	if mode := os.Getenv(fakeBwrapEnv); mode != "" {
		return fakeBwrap(mode, args)
	}
	if len(args) > 0 && args[0] == launch.Mode && os.Getenv(stageEnv) != "" {
		if log := os.Getenv(stageLogEnv); log != "" {
			f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				return 1
			}
			_, _ = f.WriteString("stage\n")
			_ = f.Close()
		}
		if os.Getenv(stageEnv) == "hangs" {
			<-time.After(time.Minute)
		}
		return 3
	}
	if code, ok := launch.ServeIfAsked(args, os.Stderr); ok {
		return code
	}
	if len(args) == 3 && args[0] == dialRole {
		return dial(args[1], args[2])
	}
	if len(args) == 2 && args[0] == markerRole {
		if err := os.WriteFile(args[1], []byte("ran"), 0o644); err != nil {
			return 1
		}
		return 0
	}
	if len(args) == 2 && args[0] == readRole {
		if _, err := os.ReadFile(args[1]); err != nil {
			fmt.Fprintln(os.Stderr, "read:", err)
			return 1
		}
		return 0
	}
	return 3
}

// readRole reads a file: it exits 0 when it could and 1 when it could not.
const readRole = "read"

// fake is a backend whose probe reports a fixed result.
type fake struct {
	name   sandbox.Backend
	custom bool
	probe  local.Probe
	err    error
	calls  int
	canary []string
}

func (f *fake) Name() sandbox.Backend { return f.name }
func (f *fake) Custom() bool          { return f.custom }
func (f *fake) Probe(_ context.Context, canary string) (local.Probe, error) {
	f.calls++
	f.canary = append(f.canary, canary)
	return f.probe, f.err
}

// passing is a backend whose probe refused the canary and governed governed.
func passing(name sandbox.Backend, governed ...sandbox.Effect) *fake {
	return &fake{name: name, probe: local.Probe{Canary: launch.CanaryRefused, Governed: governed}}
}

func newService(t *testing.T, chain ...local.Backend) *local.Service {
	t.Helper()
	s, err := local.New(context.Background(), local.Config{}, chain)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func issue(t *testing.T, s mint.Spec) sandbox.Policy {
	t.Helper()
	p, err := sandbox.Issue(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func command(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe, markerRole, filepath.Join(t.TempDir(), "marker")}
}

// TestFourStepHostDecision: with fake backends, the host's decision on each ready
// follows architecture.md sec. 4.2: a confined plan whose canary was written or
// not tried is rejected (and the chain re-probed once), an unconfined plan
// reporting not-tried is accepted Unconfined, and an unconfined plan under
// require: full is refused sandbox/enforcement-insufficient (TC-04a).
//
//dsh:test DH-T-SANDBOX-3, DH-T-SANDBOX-7
func TestFourStepHostDecision(t *testing.T) {
	all := []sandbox.Effect{sandbox.EffectFSWrite, sandbox.EffectNetwork, sandbox.EffectHarnessHome, sandbox.EffectDelegatedExecution}
	confined := sandboxtest.Policy(sandbox.WorkspaceWrite, t.TempDir())
	unconfined := sandboxtest.Policy(sandbox.DangerFullAccess)
	unconfinedFull := issue(t, mint.Spec{Mode: string(sandbox.DangerFullAccess), Require: string(sandbox.RequireFull)})
	for _, row := range []struct {
		name      string
		policy    sandbox.Policy
		ready     launch.Ready
		want      herr.Reason
		state     sandbox.State
		reprobing bool
	}{
		{"confined, canary written", confined, launch.Ready{Backend: sandbox.BackendBwrap, Governed: all, Canary: launch.CanaryWritten}, sandbox.CodeLaunchFailed, "", true},
		{"confined, canary not tried", confined, launch.Ready{Backend: sandbox.BackendBwrap, Governed: all, Canary: launch.CanaryNotTried}, sandbox.CodeLaunchFailed, "", true},
		{"unconfined, canary not tried", unconfined, launch.Ready{Backend: sandbox.BackendNone, Governed: []sandbox.Effect{}, Canary: launch.CanaryNotTried}, "", sandbox.StateUnconfined, false},
		{"unconfined under require full", unconfinedFull, launch.Ready{Backend: sandbox.BackendNone, Governed: []sandbox.Effect{}, Canary: launch.CanaryNotTried}, sandbox.CodeEnforcementInsufficient, "", false},
		{"confined, canary refused", confined, launch.Ready{Backend: sandbox.BackendBwrap, Governed: all, Canary: launch.CanaryRefused}, "", sandbox.StateFull, false},
		{"unconfined, canary refused", unconfined, launch.Ready{Backend: sandbox.BackendNone, Governed: []sandbox.Effect{}, Canary: launch.CanaryRefused}, sandbox.CodeLaunchFailed, "", false},
		{"confined, other backend", confined, launch.Ready{Backend: sandbox.BackendLandlock, Governed: all, Canary: launch.CanaryRefused}, sandbox.CodeLaunchFailed, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newService(t, passing(sandbox.BackendBwrap, all...))
			before := s.Probes()
			_, c, err := local.Decide(context.Background(), s, row.policy, command(t), row.ready)
			if row.want != "" {
				if herr.Kind(err) != row.want || c.Valid() {
					t.Fatalf("Confirm = %+v, %v; want a rejection with %s", c, err, row.want)
				}
			} else if err != nil || c.State != row.state {
				t.Fatalf("Confirm = %+v, %v; want %s", c, err, row.state)
			}
			if row.state == sandbox.StateUnconfined && (c.Backend != sandbox.BackendNone || !slices.Equal(c.Missing, sandbox.Effects)) {
				t.Fatalf("unconfined Confinement = %+v, want backend none and every effect missing", c)
			}
			if got, want := s.Probes()-before, map[bool]int{true: 1, false: 0}[row.reprobing]; got != want {
				t.Fatalf("the decision re-probed %d times, want %d", got, want)
			}
		})
	}
}

// TestPrepareFixesThePlanKind: Prepare selects the first backend that passed its
// probe for a confined policy and backend none for danger-full-access; a confined
// policy with no passing backend is refused sandbox/unavailable (TC-04a).
//
//dsh:test DH-T-SANDBOX-7
func TestPrepareFixesThePlanKind(t *testing.T) {
	broken := &fake{name: sandbox.BackendBwrap, err: errors.New("user namespaces are restricted")}
	written := &fake{name: sandbox.BackendLandlock, probe: local.Probe{Canary: launch.CanaryWritten}}
	s := newService(t, broken, passing(sandbox.BackendLandlock, sandbox.EffectFSWrite))
	ready := launch.Ready{Backend: sandbox.BackendLandlock, Governed: []sandbox.Effect{sandbox.EffectFSWrite}, Canary: launch.CanaryRefused}
	plan, c, err := local.Decide(context.Background(), s, sandboxtest.Policy(sandbox.ReadOnly), command(t), ready)
	if err != nil || plan.Kind != launch.Confined || plan.Backend != sandbox.BackendLandlock || plan.Canary == "" {
		t.Fatalf("Prepare = %v, %v; want a confined landlock plan with a canary", plan, err)
	}
	if c.State != sandbox.StatePartial || c.Backend != sandbox.BackendLandlock {
		t.Fatalf("Confinement = %+v, want Partial under landlock", c)
	}
	if _, err := os.Stat(plan.Canary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the start's canary %s outlived Release: %v", plan.Canary, err)
	}
	st := s.Describe(context.Background())
	if len(st) != 2 || st[0].Available || st[0].Reason == "" || !st[1].Available || st[1].Reason != "" {
		t.Fatalf("Describe = %+v", st)
	}
	if len(broken.canary) != 1 || filepath.Dir(broken.canary[0]) == "" {
		t.Fatalf("the probe was given canaries %v", broken.canary)
	}

	none := newService(t, broken, written)
	for _, m := range []sandbox.Mode{sandbox.ReadOnly, sandbox.WorkspaceWrite} {
		roots := []string{}
		if m == sandbox.WorkspaceWrite {
			roots = append(roots, t.TempDir())
		}
		l, err := none.Prepare(context.Background(), sandboxtest.Policy(m, roots...), command(t))
		if herr.Kind(err) != sandbox.CodeUnavailable || l.Valid() {
			t.Fatalf("Prepare(%s) with no passing backend = %v, %v; want %s", m, l, err, sandbox.CodeUnavailable)
		}
	}
	plan, _, err = local.Decide(context.Background(), none, sandboxtest.Policy(sandbox.DangerFullAccess), command(t),
		launch.Ready{Backend: sandbox.BackendNone, Governed: []sandbox.Effect{}, Canary: launch.CanaryNotTried})
	if err != nil || plan.Kind != launch.Unconfined || plan.Backend != sandbox.BackendNone || plan.Canary != "" {
		t.Fatalf("Prepare(danger-full-access) = %v, %v; want an unconfined plan", plan, err)
	}
	if _, err := none.Prepare(context.Background(), sandbox.Policy{}, command(t)); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("Prepare(zero policy) = %v, want %s", err, sandbox.CodeUnavailable)
	}
	if _, err := none.Prepare(context.Background(), sandboxtest.Policy(sandbox.DangerFullAccess), []string{"sh"}); herr.Kind(err) != sandbox.CodeLaunchFailed {
		t.Fatalf("Prepare(relative program) = %v, want %s", err, sandbox.CodeLaunchFailed)
	}
}

// TestWeakerEvidenceWinsAtConfirm: a probe that showed every effect governed and
// a ready that leaves out the network give Partial, Missing [network]; under
// require: full the same start is refused (TC-04a, INV-3, INV-4).
//
//dsh:test DH-T-SANDBOX-3
func TestWeakerEvidenceWinsAtConfirm(t *testing.T) {
	all := []sandbox.Effect{sandbox.EffectFSWrite, sandbox.EffectNetwork, sandbox.EffectHarnessHome, sandbox.EffectDelegatedExecution}
	s := newService(t, passing(sandbox.BackendBwrap, all...))
	scratch := t.TempDir()
	p := issue(t, mint.Spec{Mode: string(sandbox.WorkspaceWrite), Roots: []mint.Root{
		{Path: t.TempDir(), Source: string(sandbox.SourceWorkingDirectory)},
		{Path: scratch, Source: string(sandbox.SourceScratch)},
	}})
	ready := launch.Ready{Backend: sandbox.BackendBwrap, Governed: []sandbox.Effect{sandbox.EffectFSWrite, sandbox.EffectHarnessHome, sandbox.EffectDelegatedExecution}, Canary: launch.CanaryRefused}
	_, c, err := local.Decide(context.Background(), s, p, command(t), ready)
	if err != nil || c.State != sandbox.StatePartial || !slices.Equal(c.Missing, []sandbox.Effect{sandbox.EffectNetwork}) || c.Scratch != scratch {
		t.Fatalf("Confirm = %+v, %v; want Partial missing [network] with scratch %s", c, err, scratch)
	}
	full := issue(t, mint.Spec{Mode: string(sandbox.ReadOnly), Require: string(sandbox.RequireFull)})
	if _, c, err := local.Decide(context.Background(), s, full, command(t), ready); herr.Kind(err) != sandbox.CodeEnforcementInsufficient || c.Valid() {
		t.Fatalf("require full on a partial start = %+v, %v; want %s", c, err, sandbox.CodeEnforcementInsufficient)
	}
	custom := &fake{name: sandbox.BackendBwrap, custom: true, probe: local.Probe{Canary: launch.CanaryRefused, Governed: all}}
	ready.Governed = all
	if _, c, err := local.Decide(context.Background(), newService(t, custom), full, command(t), ready); herr.Kind(err) != sandbox.CodeEnforcementInsufficient {
		t.Fatalf("require full under a custom runner = %+v, %v; want %s", c, err, sandbox.CodeEnforcementInsufficient)
	}
}

// TestConfigMayOnlyRemoveBackends: Backends reduces the chain in chain order and
// refuses a name the chain lacks; Reprobe after a repair changes the selection.
//
//dsh:test DH-T-SANDBOX-7
func TestConfigMayOnlyRemoveBackends(t *testing.T) {
	bwrap, landlock := passing(sandbox.BackendBwrap), passing(sandbox.BackendLandlock)
	s, err := local.New(context.Background(), local.Config{Backends: []sandbox.Backend{sandbox.BackendLandlock}}, []local.Backend{bwrap, landlock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if st := s.Describe(context.Background()); len(st) != 1 || st[0].Backend != sandbox.BackendLandlock || bwrap.calls != 0 {
		t.Fatalf("Describe = %+v, bwrap probed %d times", st, bwrap.calls)
	}
	if _, err := local.New(context.Background(), local.Config{Backends: []sandbox.Backend{sandbox.BackendBwrap}}, []local.Backend{landlock}); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("New with a backend the chain lacks = %v, want %s", err, sandbox.CodeUnavailable)
	}

	repaired := &fake{name: sandbox.BackendBwrap, err: errors.New("bwrap not found")}
	r := newService(t, repaired)
	if _, err := r.Prepare(context.Background(), sandboxtest.Policy(sandbox.ReadOnly), command(t)); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("Prepare before the repair = %v", err)
	}
	repaired.err, repaired.probe = nil, local.Probe{Canary: launch.CanaryRefused}
	if st := r.Reprobe(context.Background()); !st[0].Available {
		t.Fatalf("Reprobe after the repair = %+v", st)
	}
	if l, err := r.Prepare(context.Background(), sandboxtest.Policy(sandbox.ReadOnly), command(t)); err != nil || !l.Valid() {
		t.Fatalf("Prepare after the repair = %v, %v", l, err)
	}
}

// A canary below a write root proves nothing: the confined start is refused.
func TestCanaryBelowAWriteRootIsRefused(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "canaries")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := local.New(context.Background(), local.Config{CanaryDir: dir}, []local.Backend{passing(sandbox.BackendBwrap)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prepare(context.Background(), sandboxtest.Policy(sandbox.WorkspaceWrite, root), command(t)); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("Prepare = %v, want %s", err, sandbox.CodeUnavailable)
	}
}

// start runs argv through the one starter under l, the test binary re-executed.
func start(t *testing.T, l sandbox.Launch, argv []string, extra ...string) (*subprocess.Process, error) {
	t.Helper()
	env := subprocess.Env{reexecEnv + "=1"}
	env = append(env, extra...)
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	p, err := subprocess.Start(ctx, subprocess.Spec{Argv: argv, Env: env, Launch: l})
	if p != nil {
		t.Cleanup(func() { _ = p.StopTree(context.Background(), 0) })
	}
	return p, err
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// TestEmptyChainRefusesConfinedStart: with no backend in the chain (a platform
// without one), Prepare refuses workspace-write with sandbox/unavailable and
// nothing starts; danger-full-access runs through the real stage, reported
// Unconfined (TC-06b, M2-C-8). The Windows chain itself is the restricted
// token (TestRestrictedTokenConfinesForReal).
//
//dsh:test DH-T-SANDBOX-7
func TestEmptyChainRefusesConfinedStart(t *testing.T) {
	s := newService(t)
	argv := command(t)
	l, err := s.Prepare(context.Background(), sandboxtest.Policy(sandbox.WorkspaceWrite, t.TempDir()), argv)
	if herr.Kind(err) != sandbox.CodeUnavailable || l.Valid() {
		t.Fatalf("Prepare(workspace-write) = %v, %v; want %s and no plan", l, err, sandbox.CodeUnavailable)
	}
	if p, err := start(t, l, argv); p != nil || err == nil {
		t.Fatalf("Start without a plan = %v, %v; want a refusal", p, err)
	}
	if exists(t, argv[2]) {
		t.Fatal("a command ran although its confined policy was refused")
	}
	unconfinedRuns(t, s)
}

// TestUnconfinedPlanRunsThroughTheStage: Prepare's danger-full-access plan runs
// the real stage, the decision accepts its not-tried ready, and the command runs
// reported Unconfined (TC-04b).
//
//dsh:test DH-T-SANDBOX-7
func TestUnconfinedPlanRunsThroughTheStage(t *testing.T) {
	unconfinedRuns(t, newService(t))
}

func unconfinedRuns(t *testing.T, s *local.Service) {
	t.Helper()
	argv := command(t)
	l, err := s.Prepare(context.Background(), sandboxtest.Policy(sandbox.DangerFullAccess), argv)
	if err != nil {
		t.Fatal(err)
	}
	p, err := start(t, l, argv)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := p.Wait(); err != nil || p.ExitCode() != 0 {
		t.Fatalf("Wait = %v, exit %d", err, p.ExitCode())
	}
	if !exists(t, argv[2]) {
		t.Fatal("the unconfined command did not run")
	}
	if c := p.Confinement(); c.State != sandbox.StateUnconfined || c.Backend != sandbox.BackendNone {
		t.Fatalf("Confinement = %+v, want Unconfined, backend none", c)
	}
}

// TestFailedConfinementRunsNothing: a confined plan under a backend whose stage
// does not really confine (the fake bwrap: no wrapper) reports its canary
// written; the decision rejects it, the command never runs, the canary is
// removed and the chain is re-probed once (TC-04b, INV-14).
//
//dsh:test DH-T-SANDBOX-7
func TestFailedConfinementRunsNothing(t *testing.T) {
	s := newService(t, passing(sandbox.BackendBwrap, sandbox.Effects...))
	argv := command(t)
	l, err := s.Prepare(context.Background(), sandboxtest.Policy(sandbox.ReadOnly), argv)
	if err != nil {
		t.Fatal(err)
	}
	before := s.Probes()
	p, err := start(t, l, argv)
	if p != nil || herr.Kind(err) != sandbox.CodeLaunchFailed {
		t.Fatalf("Start = %v, %v; want no handle and %s", p, err, sandbox.CodeLaunchFailed)
	}
	if exists(t, argv[2]) {
		t.Fatal("the command ran although its confinement failed")
	}
	if n := s.Probes() - before; n != 1 {
		t.Fatalf("re-probed %d times after the failed confinement, want 1", n)
	}
}

// recorded is a prepared plan's stage whose Confirm first waits for the stage
// process to record itself in log (stageLogEnv), then is the plan's own. The
// launch limit runs from Confirm's call (launch.Hooks.Limit), not from the
// stage's first instruction, and a failed Confirm has the starter stop the
// stage's tree (DH-D-EXEC-4): a stage the machine had not yet run as far as its
// record when the limit ran out was killed before it wrote the line, or between
// creating the file and writing to it, leaving no file or an empty one for a
// stage that did start. The wait ends with the caller's ctx, and a stage that
// never recorded then fails the count. The record is a fact only the stage
// process can make true, so the wait is the test kit's poll helper for another
// process's log (procwait, M1-D-GATE-24 rule 4), not a sleep; its error, the end
// of ctx, is left to the plan's Confirm and the count.
type recorded struct {
	sandbox.Stage
	log string
}

func (r recorded) Confirm(ctx context.Context) (sandbox.Confinement, error) {
	_ = procwait.Poll(ctx, func() bool {
		b, _ := os.ReadFile(r.log)
		return len(b) > 0
	})
	return r.Stage.Confirm(ctx)
}

// TestStageFailureBeforeReadyReprobesOnce: a stage that dies or hangs before
// ready is sandbox/launch-failed; the command never runs, it is not retried (one
// stage started), and a confined plan's chain is re-probed exactly once while an
// unconfined plan's is not (sandbox-ssh.md sec. 6.1).
//
// Each row's plan runs through recorded, so the stage has recorded itself
// before the 500ms launch limit starts: the count is of stages started, and a
// stage the host killed before its record would be a start counted as none.
//
//dsh:test DH-T-SANDBOX-7
func TestStageFailureBeforeReadyReprobesOnce(t *testing.T) {
	const stageLaunchLimit = 10 * time.Second
	for _, row := range []struct {
		name, stage string
		mode        sandbox.Mode
		reprobes    int
	}{
		{"confined stage dies", "dies", sandbox.ReadOnly, 1},
		{"confined stage hangs past the launch limit", "hangs", sandbox.ReadOnly, 1},
		{"unconfined stage dies", "dies", sandbox.DangerFullAccess, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			// The launch limit must cover two starts of this race-built test
			// binary (the fake bwrap, then the stage) before the stage writes
			// its line. With 500 ms a Windows host with real-time scanning
			// killed the stage first (one start took 1.5-2.5 s) and the test
			// saw 0 stages. The hanging stage waits a minute, so it still
			// outlives this limit.
			s, err := local.New(context.Background(), local.Config{LaunchTimeout: stageLaunchLimit},
				[]local.Backend{passing(sandbox.BackendBwrap, sandbox.Effects...)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			argv := command(t)
			l, err := s.Prepare(context.Background(), sandboxtest.Policy(row.mode), argv)
			if err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(t.TempDir(), "stages")
			l = sandbox.Staged(l.Policy(), recorded{Stage: l.Stage(), log: log}, l.Reason())
			before := s.Probes()
			p, err := start(t, l, argv, stageEnv+"="+row.stage, stageLogEnv+"="+log)
			if p != nil || herr.Kind(err) != sandbox.CodeLaunchFailed {
				t.Fatalf("Start = %v, %v; want no handle and %s", p, err, sandbox.CodeLaunchFailed)
			}
			if exists(t, argv[2]) {
				t.Fatal("the command ran although its stage failed before ready")
			}
			stages, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(stages), "stage\n"); n != 1 {
				t.Fatalf("%d stages started, want 1: the command is not retried", n)
			}
			if n := s.Probes() - before; n != row.reprobes {
				t.Fatalf("re-probed %d times, want %d", n, row.reprobes)
			}
		})
	}
}
