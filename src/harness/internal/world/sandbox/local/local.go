// Package local is the sandbox seam for world local (C37, DH-D-SANDBOX-3): it
// probes each backend of the platform chain with a canary at start-up, selects
// the first that passed, and is the one maker of a plan for a Policy (Prepare).
// On a stage's ready its decision computes the Confinement from the start-up
// probe and that ready (sandbox.Enforce: the weaker evidence wins), refuses a
// start whose policy requires full enforcement it cannot give, and only then lets
// the stage receive go.
//
// The backends themselves are DH-D-SANDBOX-4 (impl.md 13.4): on Linux the chain
// is bubblewrap (bwrap found once by absolute path; the stage runs as its
// command, BwrapArgv) and then Landlock (the stage restricts itself through
// go-landlock, launch.LandlockRules); both probe with the real stage (ProbeOn).
// Prepare refuses a root that would make the harness binary or home writable
// where the backend cannot keep it read-only (protect, DH-ADR-SANDBOX-5).
// Windows has no backend in M2 (M2-C-8): a confined policy is refused with
// sandbox/unavailable and only danger-full-access runs, reported Unconfined.
package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
)

// The defaults of Config (sandbox-ssh.md sec. 6.2, local.Config).
const (
	DefaultProbeTimeout  = 5 * time.Second
	DefaultLaunchTimeout = 5 * time.Second
)

// Probe is what one backend's start-up probe showed: the canary result of a
// stage it confined, and the effects that stage governed and could reach.
type Probe struct {
	Canary   launch.Canary
	Governed []sandbox.Effect
	Exposed  []sandbox.Effect
}

// Backend is one entry of the chain the service probes and selects from.
type Backend interface {
	// Name is the backend a confined plan under it names.
	Name() sandbox.Backend
	// Custom reports an operator's runner, which is never Full.
	Custom() bool
	// Probe confines a probe stage and has it try to open canary, an existing
	// file, for writing. An error is a failed probe.
	Probe(ctx context.Context, canary string) (Probe, error)
}

// Config is local.Config. The zero Config is the defaults.
type Config struct {
	// ProbeTimeout bounds each backend's probe (DefaultProbeTimeout when zero).
	ProbeTimeout time.Duration `json:"probeTimeout,omitempty"`
	// LaunchTimeout bounds each start from Confirm's call until the command has
	// started (DefaultLaunchTimeout when zero).
	LaunchTimeout time.Duration `json:"launchTimeout,omitempty"`
	// Backends, when set, reduces the chain to these names in chain order; it may
	// only remove entries.
	Backends []sandbox.Backend `json:"backends,omitempty"`
	// CanaryDir is the absolute directory the canaries are created in; empty is
	// a fresh directory under the system temp directory, removed by Close.
	CanaryDir string `json:"canaryDir,omitempty"`
	// Home is the harness home, absolute and clean: a confined stage keeps it
	// read-only and reports harness-home governed only when it can show that,
	// and Prepare refuses a root that would make it writable (protect).
	// Empty names no home, and no start governs harness-home. Whoever builds
	// the service sets it from the resolved harness home (storage/home): the
	// sandbox.local component (Component) does.
	Home string `json:"home,omitempty"`
}

// Validate reports a malformed Config.
func (c Config) Validate() error {
	if c.ProbeTimeout < 0 || c.LaunchTimeout < 0 {
		return herr.New(sandbox.CodeUnavailable, "sandbox time limits must be positive")
	}
	for _, b := range c.Backends {
		if !b.Valid() || b == sandbox.BackendNone {
			return herr.Newf(sandbox.CodeUnavailable, "backend %q is not a confining backend", b)
		}
	}
	if c.CanaryDir != "" && (!filepath.IsAbs(c.CanaryDir) || filepath.Clean(c.CanaryDir) != c.CanaryDir) {
		return herr.Newf(sandbox.CodeUnavailable, "canary directory %q is not an absolute, clean path", c.CanaryDir)
	}
	if c.Home != "" && (!filepath.IsAbs(c.Home) || filepath.Clean(c.Home) != c.Home) {
		return herr.Newf(sandbox.CodeUnavailable, "harness home %q is not an absolute, clean path", c.Home)
	}
	return nil
}

// Service is the seam for world local.
type Service struct {
	cfg       Config
	chain     []Backend
	host      Host
	canaryDir string
	ownDir    bool

	// probeMu serializes Reprobe rounds so an older, slower round can never
	// overwrite a newer one's statuses. It is taken before mu, never after.
	probeMu sync.Mutex

	// pending counts the re-probes failed starts handed off; Probes and Close
	// wait for them.
	pending sync.WaitGroup

	mu       sync.Mutex
	statuses []sandbox.Status
	// cut marks, per status, a probe that was cut short: it says nothing about
	// its backend, so Prepare asks again before it refuses (settle).
	cut    []bool
	probes int
}

var _ sandbox.Service = (*Service)(nil)

// New probes chain, reduced by cfg.Backends, and returns the service. A chain in
// which no backend passes still gives a service: it reports every backend
// unavailable and refuses confined starts (sandbox-ssh.md sec. 6.3, "A load
// fails"). The production chain is Platform().
func New(ctx context.Context, cfg Config, chain []Backend) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.ProbeTimeout == 0 {
		cfg.ProbeTimeout = DefaultProbeTimeout
	}
	if cfg.LaunchTimeout == 0 {
		cfg.LaunchTimeout = DefaultLaunchTimeout
	}
	kept, err := reduce(chain, cfg.Backends)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, chain: kept, host: resolveHost(cfg.Home), canaryDir: cfg.CanaryDir}
	if s.canaryDir == "" {
		dir, err := os.MkdirTemp("", "dsh-canary-")
		if err != nil {
			return nil, herr.Wrap(sandbox.CodeUnavailable, err, "create the canary directory")
		}
		s.canaryDir, s.ownDir = dir, true
	}
	s.Reprobe(ctx)
	return s, nil
}

// reduce keeps the entries of chain named in names, in chain order; nil names
// keep the whole chain. A name the chain lacks is refused: Backends may only
// remove entries.
func reduce(chain []Backend, names []sandbox.Backend) ([]Backend, error) {
	for i, b := range chain {
		if b == nil || !b.Name().Valid() || b.Name() == sandbox.BackendNone {
			return nil, herr.Newf(sandbox.CodeUnavailable, "chain entry %d is not a confining backend", i)
		}
	}
	if names == nil {
		return slices.Clone(chain), nil
	}
	for _, n := range names {
		if !slices.ContainsFunc(chain, func(b Backend) bool { return b.Name() == n }) {
			return nil, herr.Newf(sandbox.CodeUnavailable, "backend %s is not in this platform's chain; Backends may only remove entries", n)
		}
	}
	return slices.DeleteFunc(slices.Clone(chain), func(b Backend) bool { return !slices.Contains(names, b.Name()) }), nil
}

// Close waits for any re-probe in progress and removes the canary directory New
// created.
func (s *Service) Close() error {
	s.pending.Wait()
	if !s.ownDir {
		return nil
	}
	return os.RemoveAll(s.canaryDir)
}

// Describe implements sandbox.Service.
func (s *Service) Describe(context.Context) []sandbox.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneStatuses(s.statuses)
}

// Reprobe implements sandbox.Service: every backend is probed again, in chain
// order, each bounded by ProbeTimeout. Concurrent calls run one round at a
// time, so the stored statuses are always those of the last round to run;
// Describe does not wait for a round in progress, and Prepare waits for one
// only when it would otherwise refuse on a probe that was cut short (settle).
func (s *Service) Reprobe(ctx context.Context) []sandbox.Status {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	return s.round(ctx)
}

// round probes the chain once and stores what it found. The caller holds
// probeMu.
func (s *Service) round(ctx context.Context) []sandbox.Status {
	out := make([]sandbox.Status, 0, len(s.chain))
	cut := make([]bool, 0, len(s.chain))
	for _, b := range s.chain {
		st, c := s.probe(ctx, b)
		out, cut = append(out, st), append(cut, c)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses, s.cut = out, cut
	s.probes++
	return cloneStatuses(out)
}

// settle is what Prepare does before it refuses for want of a backend: when a
// probe of the last round was cut short, by its time limit (a host too busy to
// start the stage in time) or by the end of its caller, it probes the chain
// again and returns the selection of that round. A probe that was cut short
// showed nothing about its backend, and nothing else asks again: a failed
// start re-probes, but with no backend selected no confined start is made, so
// one slow probe at start-up would refuse every confined command until the
// service was rebuilt. A probe that ended with a verdict (an error, a canary
// that was not refused) is not repeated. The round runs under the caller's ctx
// and is bounded as every round is; callers that arrive together share one
// round, since a round that ran while a caller waited for its turn answers for
// it. While the backend keeps outliving its limit, each confined Prepare waits
// up to one round before it is refused.
func (s *Service) settle(ctx context.Context) (sandbox.Status, bool) {
	s.mu.Lock()
	seen, cut := s.probes, slices.Contains(s.cut, true)
	s.mu.Unlock()
	if !cut {
		// Nothing to ask again; a round that ended since the caller looked may
		// still have selected a backend.
		return s.selected()
	}
	s.probeMu.Lock()
	s.mu.Lock()
	stale := s.probes == seen
	s.mu.Unlock()
	if stale {
		s.round(ctx)
	}
	s.probeMu.Unlock()
	return s.selected()
}

// Probes is the number of times the chain was probed: once by New, once per
// Reprobe, once after each failed confinement, and once by a Prepare that found
// no backend selected and a probe cut short. It first waits for the
// re-probes failed starts handed off, so a count taken after a failed start
// includes that start's re-probe.
func (s *Service) Probes() int {
	s.pending.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.probes
}

func cloneStatuses(in []sandbox.Status) []sandbox.Status {
	out := make([]sandbox.Status, len(in))
	for i, st := range in {
		out[i] = st.Clone()
	}
	return out
}

// probe runs b's probe against a fresh canary and turns the result into a
// Status: available only with no error, within the time limit, and the canary
// refused. It also reports whether the probe was cut short, by its time limit
// or by the end of its caller: such a probe is unavailable like a failed one,
// but it is no verdict on the backend (settle).
func (s *Service) probe(ctx context.Context, b Backend) (sandbox.Status, bool) {
	st := sandbox.Status{Backend: b.Name(), Custom: b.Custom()}
	canary, release, err := s.newCanary("probe-" + string(b.Name()))
	if err != nil {
		st.Reason = err.Error()
		return st, false
	}
	defer release()
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, s.cfg.ProbeTimeout)
	defer cancel()
	var p Probe
	if hb, ok := b.(HostBackend); ok {
		p, err = hb.ProbeOn(ctx, s.host, canary)
	} else {
		p, err = b.Probe(ctx, canary)
	}
	st.Canary = string(p.Canary)
	// Read once: the limit may pass while the result is being judged, and the
	// reason and the cut-short report must agree.
	gone, ended := parent.Err(), ctx.Err()
	limit := gone == nil && errors.Is(ended, context.DeadlineExceeded)
	switch {
	case err != nil && limit:
		// A stage stopped at the limit ends with an error of its own ("ended
		// before ready"), which reads as a backend that does not work.
		st.Reason = fmt.Sprintf("the probe passed its time limit of %v: %v", s.cfg.ProbeTimeout, err)
	case err != nil:
		st.Reason = err.Error()
	case gone != nil:
		st.Reason = fmt.Sprintf("the probe was abandoned: %v", gone)
	case limit:
		st.Reason = fmt.Sprintf("the probe passed its time limit of %v", s.cfg.ProbeTimeout)
	case ended != nil:
		st.Reason = fmt.Sprintf("the probe was abandoned: %v", ended)
	case p.Canary != launch.CanaryRefused:
		st.Reason = fmt.Sprintf("the probe stage reports canary %q; confinement failed", p.Canary)
	default:
		st.Available = true
		st.Governed = slices.Clone(p.Governed)
		st.Exposed = slices.Clone(p.Exposed)
	}
	return st, ended != nil
}

// newCanary creates an empty file in the canary directory and returns its path
// and the function that removes it.
func (s *Service) newCanary(prefix string) (string, func(), error) {
	f, err := os.CreateTemp(s.canaryDir, prefix+"-*")
	if err != nil {
		return "", nil, herr.Wrap(sandbox.CodeUnavailable, err, "create a canary")
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", nil, herr.Wrap(sandbox.CodeUnavailable, err, "create a canary")
	}
	return path, func() { _ = os.Remove(path) }, nil
}

// selected is the first backend whose last probe passed, and its status.
func (s *Service) selected() (sandbox.Status, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.statuses {
		if st.Available {
			return st.Clone(), true
		}
	}
	return sandbox.Status{}, false
}

// reasons is why each backend of the last round is unavailable, for the
// refusal of a confined start: without it the refusal names no cause, and the
// statuses that hold one may have been replaced by the time anyone looks.
func (s *Service) reasons() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, st := range s.statuses {
		if !st.Available {
			out = append(out, string(st.Backend)+": "+st.Reason)
		}
	}
	if len(out) == 0 {
		return "the chain has no backend"
	}
	return strings.Join(out, "; ")
}

// Prepare implements sandbox.Service. The plan it returns executes one start of
// argv; its Release removes the start's canary.
func (s *Service) Prepare(ctx context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	plan, d, err := s.prepare(ctx, p, argv)
	if err != nil {
		return sandbox.Launch{}, err
	}
	l, err := launch.NewLaunch(p, plan, launch.Hooks{Confirm: d.confirm, Failed: d.failed, Release: d.release, Limit: s.cfg.LaunchTimeout, Exe: s.host.Exe, Prefix: d.prefix, Token: d.token})
	if err != nil {
		_ = d.release(ctx)
		return sandbox.Launch{}, err
	}
	return l, nil
}

// prepare fixes the plan's kind, backend and canary for p (architecture.md sec.
// 4.2, "Launch plan Kind") and returns the decision that confirms its start.
func (s *Service) prepare(ctx context.Context, p sandbox.Policy, argv []string) (launch.Plan, *decision, error) {
	if err := p.Validate(); err != nil {
		return launch.Plan{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return launch.Plan{}, nil, herr.Wrap(sandbox.CodeUnavailable, err, "prepare")
	}
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return launch.Plan{}, nil, herr.New(sandbox.CodeLaunchFailed, "the command's program must be an absolute path")
	}
	d := &decision{svc: s, policy: p, argv: slices.Clone(argv)}
	if p.Mode() == sandbox.DangerFullAccess {
		return launch.Plan{Kind: launch.Unconfined, Backend: sandbox.BackendNone}, d, nil
	}
	st, ok := s.selected()
	if !ok {
		st, ok = s.settle(ctx)
	}
	if !ok {
		return launch.Plan{}, nil, herr.Newf(sandbox.CodeUnavailable,
			"no sandbox backend passed the start-up probe on %s (%s); a %s command cannot be confined and was not started", runtime.GOOS, s.reasons(), p.Mode())
	}
	for _, r := range p.WriteRoots() {
		if within(r.Path, s.canaryDir) {
			return launch.Plan{}, nil, herr.Newf(sandbox.CodeUnavailable,
				"the canary directory %s lies below write root %s, so a refused canary would prove nothing", s.canaryDir, r.Path)
		}
		if r.Source == sandbox.SourceScratch && d.scratch == "" {
			d.scratch = r.Path
		}
	}
	if err := protect(st.Backend, s.host, p.WriteRoots()); err != nil {
		return launch.Plan{}, nil, err
	}
	canary, release, err := s.newCanary("start")
	if err != nil {
		return launch.Plan{}, nil, err
	}
	d.probe, d.releaseCanary = st, release
	if hb, ok := s.backend(st.Backend).(HostBackend); ok {
		if d.prefix, err = hb.Prefix(s.host, p, canary); err != nil {
			release()
			return launch.Plan{}, nil, err
		}
	}
	if tb, ok := s.backend(st.Backend).(TokenBackend); ok {
		ts, err := tb.Token(ctx, s.host, p, canary, slices.Clone(argv))
		if err != nil {
			release()
			return launch.Plan{}, nil, err
		}
		d.token, d.releaseToken = ts.Token, ts.Release
		d.program, d.pathFirst = ts.Program, slices.Clone(ts.PathFirst)
	}
	return launch.Plan{Kind: launch.Confined, Backend: st.Backend, Canary: canary, Write: rootPaths(p), Home: s.cfg.Home,
		Program: d.program, PathFirst: slices.Clone(d.pathFirst)}, d, nil
}

// backend is the chain entry named name; nil when there is none.
func (s *Service) backend(name sandbox.Backend) Backend {
	for _, b := range s.chain {
		if b.Name() == name {
			return b
		}
	}
	return nil
}

// decision is the host's decision on one prepared start.
type decision struct {
	svc    *Service
	policy sandbox.Policy
	argv   []string
	// probe is the start-up probe of a confined plan's backend, taken when the
	// plan was prepared.
	probe   sandbox.Status
	scratch string
	// prefix is the outside confiner of a confined plan's stage (bubblewrap);
	// nil when the stage confines itself.
	prefix []string
	// token is the primary token a TokenBackend built for the stage, closed by
	// releaseToken; zero otherwise.
	token        uintptr
	releaseToken func()
	// program and pathFirst are what the stage runs in place of the command's
	// program, and puts first on its PATH (TokenStart); empty otherwise.
	program   string
	pathFirst []string

	once          sync.Once
	releaseCanary func()
	reprobed      sync.Once
}

// reprobe re-probes the chain once per start, after a failed confined start
// (sandbox-ssh.md sec. 6.1: "the command never ran; the seam re-probes once").
// The command itself is never retried. The round runs in the background, so the
// failed start's sandbox/launch-failed is returned at once rather than after up
// to len(chain) x ProbeTimeout; each backend's probe is still bounded by
// ProbeTimeout, and the round outlives the caller's ctx so the stale status is
// always replaced.
func (d *decision) reprobe(ctx context.Context, p launch.Plan) {
	if p.Kind != launch.Confined {
		return
	}
	d.reprobed.Do(func() {
		ctx := context.WithoutCancel(ctx)
		d.svc.pending.Add(1)
		go func() {
			defer d.svc.pending.Done()
			d.svc.Reprobe(ctx)
		}()
	})
}

// failed is the stage's end before ready: it died, sent a malformed frame or
// ran out of the launch limit, so the command never ran and the backend's
// start-up probe may be stale.
func (d *decision) failed(ctx context.Context, p launch.Plan, _ error) {
	d.reprobe(ctx, p)
}

// confirm is the four-step host decision (architecture.md sec. 4.2): (1) a
// confined plan whose stage did not report the canary refused, or named another
// backend, is a failed confinement: sandbox/launch-failed and one re-probe; (2)
// an unconfined plan whose stage reports anything but backend none and canary
// not-tried disagrees with its plan: sandbox/launch-failed; (3) a policy that
// requires full enforcement and a computed state other than Full:
// sandbox/enforcement-insufficient, for either kind; (4) otherwise the
// Confinement the command runs under, after which the stage receives go.
func (d *decision) confirm(ctx context.Context, p launch.Plan, r launch.Ready) (sandbox.Confinement, error) {
	if !slices.Equal(p.Argv, d.argv) || p.Program != d.program || !slices.Equal(p.PathFirst, d.pathFirst) {
		return sandbox.Confinement{}, herr.New(sandbox.CodeLaunchFailed, "the started command is not the one the plan was prepared for")
	}
	if err := r.Agrees(p); err != nil {
		d.reprobe(ctx, p)
		return sandbox.Confinement{}, err
	}
	e := sandbox.Evidence{Backend: p.Backend}
	if p.Kind == launch.Confined {
		e = sandbox.Evidence{
			Backend: p.Backend, Custom: d.probe.Custom,
			Probe: d.probe.Governed, Start: r.Governed, Exposed: d.probe.Exposed,
			Scratch: d.scratch,
		}
	}
	c := sandbox.Enforce(d.policy, e)
	if !c.Valid() {
		return sandbox.Confinement{}, herr.Newf(sandbox.CodeLaunchFailed, "a %s policy cannot run under a %s", d.policy.Mode(), p)
	}
	if d.policy.Require() == sandbox.RequireFull && c.State != sandbox.StateFull {
		return sandbox.Confinement{}, herr.Newf(sandbox.CodeEnforcementInsufficient,
			"the policy requires full enforcement and the start is %s (backend %s, missing %s)", c.State, c.Backend, effects(c.Missing))
	}
	return c, nil
}

// release removes the start's canary and closes its token, once.
func (d *decision) release(context.Context) error {
	d.once.Do(func() {
		if d.releaseCanary != nil {
			d.releaseCanary()
		}
		if d.releaseToken != nil {
			d.releaseToken()
		}
	})
	return nil
}

func effects(es []sandbox.Effect) string {
	if len(es) == 0 {
		return "nothing"
	}
	s := make([]string, len(es))
	for i, e := range es {
		s[i] = string(e)
	}
	return strings.Join(s, ", ")
}

// within reports whether path is root or below it, case-insensitively on Windows.
func within(root, path string) bool {
	if runtime.GOOS == "windows" {
		root, path = strings.ToLower(root), strings.ToLower(path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
