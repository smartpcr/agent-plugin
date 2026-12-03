// Package boot runs one launch of a profile (DH-D-BOOT-5): the launch facts, the
// home check, the guards, the layers, the composition, the tree, the audit,
// readiness, the run and a bounded shutdown. Run is the only code that unloads the
// root tree; launch.App.Stop is the only way to end it.
package boot

import (
	"context"
	"fmt"
	"io"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Error codes of the boot sequence.
const (
	// ReasonRequired: a required entry is absent, disabled or not active (status 78).
	ReasonRequired herr.Reason = "boot/required"
	// ReasonHost: the tree could not be prepared (status 70).
	ReasonHost herr.Reason = "boot/host-preparation"
	// ReasonPanic: the boot goroutine panicked (status 70).
	ReasonPanic herr.Reason = "boot/panic"
)

// Clock is the time boot bounds its waits with; the test kit's manual clock
// shortens a 20 s bound to no wall time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options are the inputs of one launch.
type Options struct {
	// Request is what the command line resolved: arguments, home flag, profile.
	Request launch.Request
	// Profile is the definition of the profile launched.
	Profile profile.Definition
	// Stderr is the diagnostic stream; nil discards. Boot never writes standard
	// output, which may carry a protocol.
	Stderr io.Writer
	// Catalog resolves entry names; nil is the built-in catalogue.
	Catalog *catalog.Catalog
	// App is the stop control; nil makes a new one.
	App *launch.Control
	// Clock bounds start-up and shutdown; nil is wall time.
	Clock Clock
	// Steps replaces the real steps; nil runs them. A test passes fakes.
	Steps Steps
	// Secrets is the process's secret store, when the caller has one: the fatal
	// path then masks every value it has released and the launch value of every
	// name it reports (SP-11). Nil masks the credential-shaped launch values only.
	Secrets *secret.Store
	// UserManager is asked for the delegated Linux scope at the process provider's
	// start (gap-closure 19.4.1); nil is the real user service manager. The test
	// kit passes one that refuses, so a composed test tree never asks the
	// developer's systemd for a scope.
	UserManager subprocess.UserManager
	// Stdio replaces the process's standard streams for the stdio carrier; nil
	// lets wire.stdio claim them. An in-process boot passes pipes.
	Stdio *launch.Stdio
	// Terminal reports that the launch runs on a terminal: Process then has a
	// host (web) launch's first Ctrl-C print the running work and stop only on a
	// second press (DH-ADR-CLI-5).
	Terminal bool
	// SystemProxy reads the operating system's proxy setting in step 1, frozen in
	// the launch environment as the source "system" (DH-D-UTIL-9) unless
	// Request.SystemProxy is already set; nil is egress.ReadSystemProxy.
	SystemProxy egress.SettingsReader
	// Enabling is the enabling table a gated profile is admitted against; nil is
	// profile.Recorded(). Boot only reads it.
	Enabling profile.EnablingTable
	// Ledger reads the acceptance runner's run ledger, consulted only when a gated
	// profile without a recorded pass is launched with DSH_ACCEPTANCE_RUN; nil reads
	// profile.LedgerPath().
	Ledger func() (profile.RunLedger, error)

	// onHost, set by Process, receives the live tree once the Tree step built it.
	onHost func(Host)
}

// Host is the live tree as shutdown sees it.
type Host interface {
	// Unload disposes the root, leaves first, and returns once every cleanup
	// returned.
	Unload()
	// Stuck lists the cleanups still running: the watchdog's view.
	Stuck() []string
	// Processes is the registry of the process trees the tree started.
	Processes() *subprocess.Registry
}

// State is what the steps build, step by step.
type State struct {
	Options Options
	App     *launch.Control
	Clock   Clock
	Stderr  io.Writer

	// Facts
	Data launch.Data
	Env  *launch.Snapshot
	// SystemProxy are the diagnostics of reading the system proxy setting, which
	// the Tree step logs on the root.
	SystemProxy []egress.Diagnostic
	// Admission is the profile's admission (enabled or acceptance candidate).
	Admission profile.Admission
	// Home
	Home home.Layout
	// Guards
	Diag    *diag.Path
	Ring    *diag.Ring
	release []func()
	// Layers
	Layers []loader.Layer
	Issues []loader.Issue
	// layerFiles are the layer files as Layers read them (nil: missing), the
	// baseline the reload compares the disk against.
	layerFiles map[string][]byte
	// Compose
	Composed []loader.EntryOptions
	Index    *loader.Index
	// Tree
	Host      Host
	Service   *loader.Service
	catalog   *catalog.Catalog
	evaluator loader.Evaluator
	root      *cordis.Context
	// Settle
	ApplyErr error
	// Audit
	Audit Audit
	// Sharing is the gate every outbound permit comes from; nil until the audit
	// builds one from the launch environment with every kind off.
	Sharing *sharing.Gate
	// Ready: the validated reload and the one edit path of the layers, when the
	// profile reloads (DH-D-BOOT-7).
	Config     *config.Service
	stopReload func(budget time.Duration)
	// reloads is Config for the goroutines that read it after Ready (layerOwner).
	reloads atomic.Pointer[config.Service]
}

// testkitControl, set only in a testhook build (testkit_testhook.go), starts the
// launch's test control once it is ready.
var testkitControl func(ctx context.Context, s *State)

// OnRelease registers a function Run calls when it returns, last registered first.
func (s *State) OnRelease(f func()) { s.release = append(s.release, f) }

// Steps are the steps of the boot sequence, in the order Run calls them. Each
// reads and fills the State.
type Steps interface {
	Facts(ctx context.Context, s *State) error
	Home(ctx context.Context, s *State) error
	Guards(ctx context.Context, s *State) error
	Layers(ctx context.Context, s *State) error
	Compose(ctx context.Context, s *State) error
	Tree(ctx context.Context, s *State) error
	Settle(ctx context.Context, s *State) error
	Audit(ctx context.Context, s *State) error
}

// Run runs one launch and returns its exit status: 0 or the status the first stop
// gave; a failure of the facts, home or layers is printed as one line with its own
// status (5 unknown profile, 78 a broken layer); 70 a fatal error with a report; 78
// a required entry that did not load, with a report; 124 the shutdown bound passed.
func Run(ctx context.Context, o Options) (status int) {
	s := &State{Options: o, App: o.App, Clock: o.Clock, Stderr: o.Stderr}
	if s.App == nil {
		s.App = launch.NewApp()
	}
	if s.Clock == nil {
		s.Clock = wallClock{}
	}
	if s.Stderr == nil {
		s.Stderr = io.Discard
	}
	steps := o.Steps
	if steps == nil {
		steps = Real{}
	}
	defer func() {
		for i := len(s.release) - 1; i >= 0; i-- {
			s.release[i]()
		}
	}()
	defer func() {
		if v := recover(); v != nil {
			err := herr.Newf(ReasonPanic, "panic: %v\n%s", v, debug.Stack())
			s.fatal("panic", err)
			status = s.shutdown(output.Fatal, s.limits().FatalReleaseTimeout)
		}
	}()

	// Steps 1 to 4: nothing is loaded yet; a failure is one line. A gated profile is
	// admitted (or refused) on the facts, before the home is touched.
	if err := steps.Facts(ctx, s); err != nil {
		return s.fail(err)
	}
	if err := s.admit(); err != nil {
		return s.fail(err)
	}
	if err := steps.Home(ctx, s); err != nil {
		return s.fail(err)
	}
	if err := steps.Guards(ctx, s); err != nil {
		return s.fail(err)
	}
	if s.Diag == nil {
		s.Diag = diag.New(diag.Config{Stderr: s.Stderr})
	}
	s.printAdmission()
	for _, step := range []func(context.Context, *State) error{steps.Layers, steps.Compose} {
		if err := step(ctx, s); err != nil {
			return s.fail(err)
		}
	}
	// Step 5: the tree.
	if err := steps.Tree(ctx, s); err != nil {
		s.fatal("boot", herr.Wrap(ReasonHost, err, "host preparation failed"))
		return s.shutdown(output.Fatal, s.limits().FatalReleaseTimeout)
	}
	if o.onHost != nil && s.Host != nil {
		o.onHost(s.Host)
	}
	// The composed tree's whole-tree rules (the agent presets as one set), before
	// anything is applied, whether or not the profile reloads.
	if err := s.checkTree(); err != nil {
		forced := s.shutdown(output.Status(err), s.limits().ShutdownTimeout)
		s.fatal("boot", err)
		return forced
	}
	// Steps 6 and 7: apply, settle and audit.
	if err := steps.Settle(ctx, s); err != nil {
		s.fatal("boot", herr.Wrap(ReasonHost, err, "host preparation failed"))
		return s.shutdown(output.Fatal, s.limits().FatalReleaseTimeout)
	}
	// A stop during start-up (a component's App.Stop, the fatal path's release, the
	// context's end) skips the audit and readiness.
	if s.stopRequested(ctx) {
		return s.shutdownStopped()
	}
	if err := steps.Audit(ctx, s); err != nil {
		if s.stopRequested(ctx) {
			return s.shutdownStopped()
		}
		// The tree is unloaded first, so the report is the last word.
		forced := s.shutdown(output.Status(err), s.limits().ShutdownTimeout)
		s.fatal("boot", err)
		return forced
	}
	// Step 8: ready, unless a stop came first; MarkReady refuses then. The audit
	// is the launch's readiness report: it is written before Ready closes, so it
	// precedes the launch link host.launch prints once Ready has closed
	// (DH-T-WEBAPP-2). A stop that lands between the audit and MarkReady makes
	// MarkReady refuse; the audit is then followed by a line saying the launch
	// never became ready, so the report is not read as a successful launch.
	if s.stopRequested(ctx) {
		return s.shutdownStopped()
	}
	s.printAudit()
	if !s.App.MarkReady() {
		s.printNotReady()
		return s.shutdownStopped()
	}
	// The layer watch runs from readiness; shutdown stops it first.
	s.startReload(ctx)
	if testkitControl != nil {
		testkitControl(ctx, s)
	}
	// Step 9: run until the first stop.
	select {
	case <-s.App.Stopping():
	case <-ctx.Done():
		s.App.Stop(launch.Interrupted, output.Interrupted)
	}
	// Step 10: bounded shutdown.
	return s.shutdownStopped()
}

// stopRequested reports whether the app is stopping; the context's end is an
// Interrupted stop.
func (s *State) stopRequested(ctx context.Context) bool {
	if ctx.Err() != nil {
		s.App.Stop(launch.Interrupted, output.Interrupted)
	}
	select {
	case <-s.App.Stopping():
		return true
	default:
		return false
	}
}

// shutdownStopped runs the bounded shutdown with the first stop's status; a fatal
// stop has FatalReleaseTimeout, any other ShutdownTimeout.
func (s *State) shutdownStopped() int {
	reason, code, _ := s.App.Result()
	budget := s.limits().ShutdownTimeout
	if reason == launch.Fatal {
		budget = s.limits().FatalReleaseTimeout
	}
	return s.shutdown(code, budget)
}

// limits are the profile's limits, defaults filling what is unset.
func (s *State) limits() profile.Limits {
	l, d := s.Options.Profile.Limits, profile.DefaultLimits()
	if l.StartupTimeout <= 0 {
		l.StartupTimeout = d.StartupTimeout
	}
	if l.ShutdownTimeout <= 0 {
		l.ShutdownTimeout = d.ShutdownTimeout
	}
	if l.FatalReleaseTimeout <= 0 {
		l.FatalReleaseTimeout = d.FatalReleaseTimeout
	}
	if l.CleanupWarnAfter <= 0 {
		l.CleanupWarnAfter = d.CleanupWarnAfter
	}
	return l
}

// fail prints a failure of a step that loaded nothing, as the command line prints
// any failure, and returns its status.
func (s *State) fail(err error) int {
	name := s.Options.Profile.Name
	if name == "" {
		name = s.Options.Request.Profile
	}
	return output.New(io.Discard, s.Stderr, output.Text).Fail(name, err)
}

// fatal reports err once through the fatal path.
func (s *State) fatal(source string, err error) {
	if s.Diag == nil {
		s.Diag = diag.New(diag.Config{Stderr: s.Stderr})
	}
	s.Diag.Fatal(source, err)
}

// printAudit writes the boot audit: every outbound permit, every outbound kind with
// its state, and one warning for the entries that are not active.
func (s *State) printAudit() {
	_, _ = io.WriteString(s.Stderr, s.Audit.PermitLine()+"\n")
	if len(s.Audit.Permits) > 0 {
		_, _ = io.WriteString(s.Stderr, s.Audit.KindsLine()+"\n")
	}
	if s.Ring != nil {
		_, _ = fmt.Fprintf(s.Ring, "%s\n", s.Audit.PermitLine())
		if len(s.Audit.Permits) > 0 {
			_, _ = fmt.Fprintf(s.Ring, "%s\n", s.Audit.KindsLine())
		}
	}
	if line := s.Audit.WarningLine(); line != "" {
		_, _ = io.WriteString(s.Stderr, line+"\n")
	}
}

// notReadyLine follows the audit when a stop arrived after it was printed and
// before readiness: the launch was abandoned, not ready.
const notReadyLine = "dsh: audit: launch stopped before ready"

// printNotReady writes notReadyLine to the diagnostic stream and the ring.
func (s *State) printNotReady() {
	_, _ = io.WriteString(s.Stderr, notReadyLine+"\n")
	if s.Ring != nil {
		_, _ = fmt.Fprintf(s.Ring, "%s\n", notReadyLine)
	}
}
