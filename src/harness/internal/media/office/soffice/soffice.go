// Package soffice is office.libreoffice (DH-D-MEDIA-2, C142): the only code that
// knows LibreOffice's command line. It finds the operator-installed soffice (the
// configured path, then the standard install locations, then PATH), checks its
// version against the minimum, and runs one headless soffice per job under a
// sandbox plan through internal/world/subprocess, keeping only a bounded tail of
// what it prints. With no usable LibreOffice every operation is the typed
// office/unavailable refusal (M4-C-17) and the state is published on
// office.StatusChanged; nothing is downloaded and the host starts normally.
package soffice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Program is the executable name looked up on PATH.
const Program = "soffice"

// Provider is the EngineInfo.Provider of this engine.
const Provider = "libreoffice"

// HelperKind is the sandbox helper kind soffice runs as (Resolver.ForHelper).
const HelperKind = "office"

// The confinement settings of office.libreoffice.confinement.
const (
	// ConfinementRequired runs soffice confined at the deployment's level.
	ConfinementRequired = "required"
	// ConfinementStrict runs soffice only when the sandbox confines it fully.
	ConfinementStrict = "strict"
	// ConfinementOff runs soffice unconfined; the operator must also list the
	// helper kind "office" in the sandbox's unconfined helpers.
	ConfinementOff = "off"
)

// Defaults of Config and Options.
const (
	// DefaultMinVersion is the oldest LibreOffice accepted (the minimum is open in
	// document-browser-computer.md §10; 7.0 is the first release whose headless
	// conversion and Calc load settings this provider relies on).
	DefaultMinVersion      = "7.0.0"
	DefaultReprobeInterval = 30 * time.Second
	DefaultSlots           = 2
	DefaultTimeout         = 60 * time.Second
	// DefaultTailBytes bounds what is kept of each run's output.
	DefaultTailBytes = 4 << 10
	// probeOutput bounds what `soffice --version` may print.
	probeOutput  = 64 << 10
	probeTimeout = 30 * time.Second
)

// Config is office.libreoffice's configuration; a zero field is its default.
type Config struct {
	// Path is the soffice executable; empty discovers it.
	Path string `json:"path,omitempty"`
	// Confinement is required (the default), strict or off.
	Confinement string `json:"confinement,omitempty"`
	// ReprobeInterval is how long a probe result is trusted before an operation
	// probes again, so an install or upgrade is noticed without a restart.
	ReprobeInterval time.Duration `json:"reprobeInterval,omitempty"`
	// MinVersion is the oldest accepted LibreOffice, as major.minor.patch.
	MinVersion string `json:"minVersion,omitempty"`
}

// Planner returns the sandbox plan of one soffice start: argv is the command and
// writeRoots the only directories it may write (the job's scratch directory and
// the slot profile). The network is never granted.
type Planner func(ctx context.Context, argv, writeRoots []string) (sandbox.Launch, error)

// Run is what one soffice run reported, for logs and tests.
type Run struct {
	Argv        []string
	ExitCode    int
	Confinement sandbox.Confinement
	// Tail is the end of the run's combined output, at most TailBytes.
	Tail []byte
	// Written is how many bytes the run printed in all.
	Written int64
	Err     error
}

// Options are what an Engine is built over.
type Options struct {
	Config Config
	// Home is the directory slot profiles are made in.
	Home string
	// Slots is how many soffice children may run at once; zero is DefaultSlots.
	Slots int
	// Env is the child environment and the PATH looked in; nil is BuildEnv of the
	// host environment.
	Env subprocess.Env
	// LookPath finds a program on Env's PATH; nil is subprocess.Lookup.
	LookPath func(name string, env subprocess.Env) (string, error)
	// Locations are the standard install locations tried before PATH; nil is
	// the platform's list.
	Locations []string
	// Plan is the sandbox plan seam; nil means no sandbox (state no-sandbox).
	Plan Planner
	// Publish is told each new Status (office.StatusChanged).
	Publish func(office.Status)
	// Observe, when set, is told about every soffice run.
	Observe func(Run)
	// Log receives each failed run's output tail; engine diagnostics never reach
	// the caller's error (DH-LIB-LIBREOFFICEKIT-R10). nil discards.
	Log *slog.Logger
	// Timeout bounds one run; zero is DefaultTimeout.
	Timeout time.Duration
	// TailBytes bounds the output kept of one run; zero is DefaultTailBytes.
	TailBytes int
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Engine is the LibreOffice office.Engine.
type Engine struct {
	o     Options
	min   version.Version
	slots chan int

	probing sync.Mutex // one probe at a time
	mu      sync.Mutex
	status  office.Status
	probed  time.Time
	dirty   []bool // per slot: the profile must be rebuilt before its next run

	// life is cancelled by Close; ops counts the runs and probes in flight,
	// which Close waits for before the caller removes the profiles.
	life   context.Context
	stop   context.CancelCauseFunc
	ops    sync.WaitGroup
	closed bool
}

// errClosed is the cause of the operations Close cancels.
var errClosed = errors.New("office.libreoffice was unloaded")

var _ office.Engine = (*Engine)(nil)

// New checks o and returns an engine that has not probed yet; its status is
// missing until Probe runs.
func New(o Options) (*Engine, error) {
	switch o.Config.Confinement {
	case "":
		o.Config.Confinement = ConfinementRequired
	case ConfinementRequired, ConfinementStrict, ConfinementOff:
	default:
		return nil, fmt.Errorf("office.libreoffice: confinement %q is not required, strict or off", o.Config.Confinement)
	}
	if o.Config.MinVersion == "" {
		o.Config.MinVersion = DefaultMinVersion
	}
	min, err := version.Parse(o.Config.MinVersion)
	if err != nil {
		return nil, fmt.Errorf("office.libreoffice: minVersion: %w", err)
	}
	if o.Config.Path != "" && !filepath.IsAbs(o.Config.Path) {
		return nil, fmt.Errorf("office.libreoffice: path %q is not absolute", o.Config.Path)
	}
	if o.Home == "" || !filepath.IsAbs(o.Home) {
		return nil, fmt.Errorf("office.libreoffice: home %q is not an absolute directory", o.Home)
	}
	if o.Config.ReprobeInterval <= 0 {
		o.Config.ReprobeInterval = DefaultReprobeInterval
	}
	if o.Slots <= 0 {
		o.Slots = DefaultSlots
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.TailBytes <= 0 {
		o.TailBytes = DefaultTailBytes
	}
	if o.Env == nil {
		o.Env = subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	}
	if o.LookPath == nil {
		o.LookPath = subprocess.Lookup
	}
	if o.Locations == nil {
		o.Locations = Locations(runtime.GOOS, o.Env)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	e := &Engine{o: o, min: min, slots: make(chan int, o.Slots), dirty: make([]bool, o.Slots)}
	e.life, e.stop = context.WithCancelCause(context.Background())
	for i := range o.Slots {
		e.slots <- i
	}
	e.status = office.Status{State: office.StateMissing, Reason: "has not been looked for yet", Engine: office.EngineInfo{Provider: Provider}, Confinement: o.Config.Confinement}
	return e, nil
}

// Locations are the standard install locations of soffice on goos.
func Locations(goos string, env subprocess.Env) []string {
	switch goos {
	case "windows":
		var out []string
		for _, v := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
			if d := env.Get(v); d != "" {
				out = append(out, filepath.Join(d, "LibreOffice", "program", "soffice.exe"))
			}
		}
		return out
	case "darwin":
		return []string{"/Applications/LibreOffice.app/Contents/MacOS/soffice"}
	}
	return []string{"/usr/bin/soffice", "/usr/local/bin/soffice", "/usr/lib/libreoffice/program/soffice", "/opt/libreoffice/program/soffice", "/snap/bin/libreoffice"}
}

// Info names the engine of the current status.
func (e *Engine) Info() office.EngineInfo { return e.Status().Engine }

// Status is the result of the last probe.
func (e *Engine) Status() office.Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// Close cancels every run and probe in flight and waits for them, so the
// profiles and scratch files they use can be removed; later operations are
// refused as unavailable. It is idempotent.
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.stop(errClosed)
	e.ops.Wait()
	return nil
}

// enter admits one operation: its context is cancelled by Close as well, and
// Close waits until done is called. False when the engine is closed.
func (e *Engine) enter(ctx context.Context) (_ context.Context, done func(), ok bool) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return ctx, nil, false
	}
	e.ops.Add(1)
	e.mu.Unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	unhook := context.AfterFunc(e.life, func() { cancel(context.Cause(e.life)) })
	return ctx, func() { unhook(); cancel(nil); e.ops.Done() }, true
}

// Probe looks for soffice, reads its version and checks that it can be planned,
// then records and publishes the status if it changed.
func (e *Engine) Probe(ctx context.Context) office.Status {
	ctx, done, ok := e.enter(ctx)
	if !ok {
		return e.Status()
	}
	defer done()
	e.probing.Lock()
	defer e.probing.Unlock()
	s := e.probe(ctx)
	if ctx.Err() != nil {
		// A probe cut short says nothing about the install.
		return e.Status()
	}
	e.mu.Lock()
	e.probed = e.o.Now()
	changed := s.State != e.status.State || s.Engine != e.status.Engine || s.Reason != e.status.Reason || e.status.Generation == 0
	if !changed {
		s = e.status
		e.mu.Unlock()
		return s
	}
	s.Generation = e.status.Generation + 1
	e.status = s
	e.mu.Unlock()
	if e.o.Publish != nil {
		e.o.Publish(s)
	}
	return s
}

// Current returns the status, probing again once ReprobeInterval has passed.
func (e *Engine) Current(ctx context.Context) office.Status {
	e.mu.Lock()
	stale := e.probed.IsZero() || e.o.Now().Sub(e.probed) >= e.o.Config.ReprobeInterval
	s := e.status
	e.mu.Unlock()
	if stale {
		return e.Probe(ctx)
	}
	return s
}

func (e *Engine) probe(ctx context.Context) office.Status {
	s := office.Status{Engine: office.EngineInfo{Provider: Provider}, Confinement: e.o.Config.Confinement}
	path, searched := e.discover()
	if path == "" {
		s.State, s.Reason = office.StateMissing, "was not found on this machine (searched "+searched+")"
		return s
	}
	s.Engine.Path = path
	v, conf, err := e.readVersion(ctx, path)
	s.Engine.Enforcement, s.Engine.Ungoverned = string(conf.State), strings.Join(effectNames(conf.Missing), ", ")
	var noPlan noPlanError
	switch {
	case errors.As(err, &noPlan):
		s.State, s.Reason = office.StateNoSandbox, fmt.Sprintf("was found at %q, but no sandbox is available to run it in (%v)", path, noPlan.err)
		return s
	case err != nil:
		s.State, s.Reason = office.StateTooOld, fmt.Sprintf("was found at %q, but its version could not be read (%v)", path, err)
		return s
	}
	s.Engine.Version = v.String()
	if !version.AtLeast(v, e.min) {
		s.State, s.Reason = office.StateTooOld, fmt.Sprintf("was found at %q, but its version %s is older than the supported minimum %s", path, v, e.min)
		return s
	}
	s.State = office.StateAvailable
	return s
}

// discover returns the soffice to run and, when none is found, what was searched.
func (e *Engine) discover() (path, searched string) {
	if p := e.o.Config.Path; p != "" {
		if isFile(p) {
			return p, ""
		}
		return "", fmt.Sprintf("the configured path %q", p)
	}
	for _, p := range e.o.Locations {
		if isFile(p) {
			return p, ""
		}
	}
	if p, err := e.o.LookPath(Program, e.o.Env); err == nil {
		return p, ""
	}
	where := append([]string{Program + " on PATH"}, e.o.Locations...)
	return "", strings.Join(where, ", ")
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// noPlanError marks a probe that could not get a sandbox plan.
type noPlanError struct{ err error }

func (e noPlanError) Error() string { return "no sandbox plan: " + e.err.Error() }

// versionPattern finds the release in `soffice --version` output, such as
// "LibreOffice 24.2.0.3 420(Build:3)" or "LibreOfficeDev 7.6.1.0.0".
var versionPattern = regexp.MustCompile(`LibreOffice(?:Dev)?\s+(\d+)\.(\d+)(?:\.(\d+))?`)

// ParseVersion reads the release of `soffice --version` output as major.minor.patch.
func ParseVersion(out string) (version.Version, error) {
	m := versionPattern.FindStringSubmatch(out)
	if m == nil {
		line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
		return version.Version{}, fmt.Errorf("no LibreOffice release in %q", line)
	}
	patch := m[3]
	if patch == "" {
		patch = "0"
	}
	return version.Parse(trimZeros(m[1]) + "." + trimZeros(m[2]) + "." + trimZeros(patch))
}

func trimZeros(s string) string {
	s = strings.TrimLeft(s, "0")
	if s == "" {
		return "0"
	}
	return s
}

func (e *Engine) readVersion(ctx context.Context, path string) (version.Version, sandbox.Confinement, error) {
	if err := os.MkdirAll(e.o.Home, 0o700); err != nil {
		return version.Version{}, sandbox.Confinement{}, err
	}
	dir, err := os.MkdirTemp(e.o.Home, "probe-")
	if err != nil {
		return version.Version{}, sandbox.Confinement{}, err
	}
	defer os.RemoveAll(dir)
	argv := []string{path, "-env:UserInstallation=" + fileURL(dir), "--version"}
	launch, err := e.plan(ctx, argv, []string{dir})
	if err != nil {
		return version.Version{}, sandbox.Confinement{}, noPlanError{err}
	}
	r, err := subprocess.Run(ctx, subprocess.Spec{Argv: argv, Dir: dir, Env: e.o.Env, Launch: launch},
		subprocess.RunOptions{Timeout: probeTimeout, MaxOutput: probeOutput, TailBytes: e.o.TailBytes})
	r.Confinement = networkAllowed(launch, r.Confinement)
	if err != nil {
		return version.Version{}, r.Confinement, err
	}
	if r.ExitCode != 0 {
		return version.Version{}, r.Confinement, fmt.Errorf("--version exited %d", r.ExitCode)
	}
	v, err := ParseVersion(string(r.Stdout.Bytes) + string(r.Stderr.Bytes))
	return v, r.Confinement, err
}

// SandboxPlanner is the production Planner: the helper policy r issues for kind
// "office" (read-only plus the write roots, no network), then seam's confining
// plan. Strict asks for full confinement; off asks r for an unconfined helper,
// which it grants only when the operator listed the kind. A nil r or seam
// refuses with sandbox/unavailable; nothing falls back to an unconfined plan.
func SandboxPlanner(r sandbox.Resolver, seam sandbox.Service, confinement string) Planner {
	return func(ctx context.Context, argv, roots []string) (sandbox.Launch, error) {
		if r == nil {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
		}
		req := sandbox.HelperRequest{Kind: HelperKind, WriteRoots: roots, Owned: true}
		switch confinement {
		case ConfinementStrict:
			req.Require = sandbox.RequireFull
		case ConfinementOff:
			req.Unconfined, req.WriteRoots = true, nil
		}
		p, err := r.ForHelper(ctx, req)
		if err != nil {
			return sandbox.Launch{}, err
		}
		if req.Unconfined {
			return sandbox.Helper(p, HelperKind)
		}
		if seam == nil {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so LibreOffice cannot run confined")
		}
		l, err := seam.Prepare(ctx, p, argv)
		// required runs with what the backend governs: one that cannot deny the
		// network (Windows) runs soffice with it allowed, every other confinement
		// kept (DH-ADR-MEDIA-3, "on Windows so is its network"); strict refuses.
		if err != nil && confinement != ConfinementStrict && herr.Kind(err) == sandbox.CodeNetworkUnenforceable {
			req.Network = true
			if p, err = r.ForHelper(ctx, req); err != nil {
				return sandbox.Launch{}, err
			}
			return seam.Prepare(ctx, p, argv)
		}
		return l, err
	}
}

func (e *Engine) plan(ctx context.Context, argv, roots []string) (sandbox.Launch, error) {
	if e.o.Plan == nil {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox plan is configured")
	}
	return e.o.Plan(ctx, argv, roots)
}

// fileURL is the file: URL of an absolute directory, as -env:UserInstallation
// takes it. Every byte outside the path-safe set is percent-encoded, so a '#',
// '%', '?' or space in the directory cannot end the path or start an escape.
func fileURL(dir string) string {
	p := filepath.ToSlash(dir)
	u := url.URL{Scheme: "file"}
	if strings.HasPrefix(p, "//") { // a UNC path: //host/share/...
		host, rest, _ := strings.Cut(p[2:], "/")
		u.Host, p = host, "/"+rest
	} else if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u.Path = p
	if u.Host == "" {
		return "file://" + u.EscapedPath()
	}
	return u.String()
}

// networkAllowed is c with the network named ungoverned when l's policy lets
// the start reach the network (SandboxPlanner's retry on a backend that cannot
// deny it): the confinement then holds, but the network is not governed, so a
// full start is partial.
func networkAllowed(l sandbox.Launch, c sandbox.Confinement) sandbox.Confinement {
	if !l.Policy().Network() || c.State == "" || c.State == sandbox.StateUnconfined || slices.Contains(c.Missing, sandbox.EffectNetwork) {
		return c
	}
	c = c.Clone()
	c.State = sandbox.StatePartial
	c.Missing = append([]sandbox.Effect{sandbox.EffectNetwork}, c.Missing...)
	return c
}

// effectNames are the names of effects, nil for none.
func effectNames(es []sandbox.Effect) []string {
	var out []string
	for _, e := range es {
		out = append(out, string(e))
	}
	return out
}
