//go:build testhook

// Package crashtest is the test-only crash component diag.crashtest (K11,
// DH-E-HOST-4): configured to fail, it makes a launch end in each of the host's
// crash paths, so the HOST-4 legs can drive them on a testhook build. Only
// internal/boot/builtin/testhook.go mounts it; no release build compiles it
// (INV-G3).
package crashtest

import (
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
)

// Name is the component's catalogue name.
const Name = "diag.crashtest"

// The failures the component can be configured with.
const (
	// Load fails the component's construct, reported as the launch's fatal
	// error.
	Load = "load"
	// Panic panics in a goroutine started with diag.Go after Delay.
	Panic = "panic"
	// Fault reads through a pointer to memory that is not mapped, after Delay, in
	// a diag.Go goroutine with debug.SetPanicOnFault on: a runtime fault.
	Fault = "fault"
)

// Failures are the allowed values of Config.Failure.
var Failures = []string{Load, Panic, Fault}

// Config is the component's configuration.
type Config struct {
	// Failure is how the component fails: load, panic or fault.
	Failure string `json:"failure"`
	// Delay is how long the panic and fault goroutines wait before they fail;
	// zero fails at once. It is text in Go duration syntax ("100ms").
	Delay time.Duration `json:"delay,omitempty"`
}

// configJSON is Config without its methods, so its encoding is the fields'.
type configJSON Config

// MarshalJSON writes the delay as its text (schema.Marshal).
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON reads the delay from its text; a number there is refused.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

// Validate refuses a failure that is not one of Failures and a negative delay, as
// a *cordis.ConfigError.
func (c Config) Validate() error {
	var issues []cordis.ConfigIssue
	if !slices.Contains(Failures, c.Failure) {
		issues = append(issues, cordis.ConfigIssue{Path: "failure", Message: fmt.Sprintf("failure %q is not one of %s", c.Failure, strings.Join(Failures, ", "))})
	}
	if c.Delay < 0 {
		issues = append(issues, cordis.ConfigIssue{Path: "delay", Message: fmt.Sprintf("delay %s is negative", c.Delay)})
	}
	if len(issues) > 0 {
		return &cordis.ConfigError{Issues: issues}
	}
	return nil
}

// ErrLoad is the error the load failure's construct returns.
var ErrLoad = fmt.Errorf("%s: configured to fail at load (failure: %s)", Name, Load)

// Component is diag.crashtest. It reads the fatal path and the app, which the
// boot tree provides, so its goroutines reach diag.Go's report and stop.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	switch cfg.Failure {
	case Load:
		// Boot only warns about a construct error of an entry no profile
		// requires, so the component raises it as the launch's fatal error
		// itself, as diag.Go does for a panic: one report, then a fatal stop.
		if path, ok := diag.Key.Lookup(ctx); ok {
			path.Fatal(Name, ErrLoad)
		}
		if app, ok := launch.AppKey.Lookup(ctx); ok {
			app.Stop(launch.Fatal, output.Fatal)
		}
		return ErrLoad
	case Panic:
		diag.Go(ctx, Name, func() {
			wait(cfg.Delay)
			panic(fmt.Sprintf("%s: configured to panic (failure: %s)", Name, Panic))
		})
	case Fault:
		diag.Go(ctx, Name, func() {
			wait(cfg.Delay)
			debug.SetPanicOnFault(true)
			b := fault()
			panic(fmt.Sprintf("%s: read %d from an unmapped page without a fault", Name, b))
		})
	}
	return nil
}, cordis.WithInject(diag.Key.Name(), launch.AppKey.Name()))

// wait blocks for d; zero returns at once.
func wait(d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	<-t.C
}

// fault reads and returns the first byte of a page reserved with no access, which
// no memory backs: the read faults, and with SetPanicOnFault on the runtime panics
// with a runtime.Error rather than ending the process. Its caller uses the byte,
// so the read is not optimised away.
func fault() byte {
	p, err := unmapped()
	if err != nil {
		panic(fmt.Sprintf("%s: no unmapped page to fault on: %v", Name, err))
	}
	return *p
}
