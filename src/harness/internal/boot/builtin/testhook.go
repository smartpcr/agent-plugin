//go:build testhook

package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag/crashtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shellenv "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/env"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// TestRouteName is the catalogue name of the keyless fake model route a testhook
// build adds, so a built-binary test layer can insert it. No release build
// carries the tag.
const TestRouteName = "llm.testkit-route"

// TestRouteConfig is the route item's configuration: the route id and the
// loopback URL serving the kit's SSE dialect. HoldStop makes the item's release
// never return, so a stop runs into the launch's shutdown bound (status 124).
type TestRouteConfig struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	HoldStop bool   `json:"holdStop,omitempty"`
}

var testRoute = cordis.Define(TestRouteName, func(ctx *cordis.Context, cfg TestRouteConfig) error {
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	// The test kit builds the fixture's client (archtest.HTTPClients exempts
	// internal/testkit, never this package): a nil round tripper is the standard
	// transport, and the loopback URL is never proxied.
	adapter := model.NewAdapter(nil)
	adapter.URL = cfg.URL
	_, err = ctx.Effect("llm.testkit-route.register", func() (cordis.Disposer, error) {
		reg, err := rt.Register(TestRouteName, llm.Route{
			ID:      vocab.RouteID(cfg.ID),
			Models:  []llm.Model{{Name: model.ModelName}},
			Adapter: adapter,
		})
		if err != nil {
			return nil, err
		}
		return func() error {
			reg.Close()
			if cfg.HoldStop {
				select {}
			}
			return nil
		}, nil
	})
	return err
}, cordis.WithInject(llm.RuntimeKey.Name()))

// TestClaudeCodeName is the catalogue name of the testhook claude-code route
// item: it registers the real claude-code route (claudecode.Route) over the
// client program it names, so a built-binary test runs the route adapter against
// an ephemeral stand-in client (DH-E-SDK-1). No release build mounts the route
// yet, and no configuration layer can let a helper run unconfined, so the item
// plans the client's launch with a resolver of its own that lets only
// claudecode.RouteID run unconfined.
const TestClaudeCodeName = "llm.testkit-claude-code"

// TestClaudeCodeConfig is the item's configuration: the client's absolute path,
// extra NAME=value entries for it (each still checked by claudecode.Route) and
// its temporary directory.
type TestClaudeCodeConfig struct {
	Program string   `json:"program"`
	Env     []string `json:"env,omitempty"`
	TempDir string   `json:"tempDir,omitempty"`
}

var testClaudeCode = cordis.Define(TestClaudeCodeName, func(ctx *cordis.Context, cfg TestClaudeCodeConfig) error {
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(cfg.Program) {
		return fmt.Errorf("%s: program %q is not an absolute path", TestClaudeCodeName, cfg.Program)
	}
	res, err := policy.New(policy.Config{UnconfinedHelpers: map[string]string{
		string(claudecode.RouteID): TestClaudeCodeName + ": the stand-in client of a testhook build",
	}}, policy.Deps{Owner: ctx})
	if err != nil {
		return err
	}
	route, err := claudecode.Route(claudecode.Config{Program: cfg.Program, Env: cfg.Env, TempDir: cfg.TempDir, Sandbox: res})
	if err != nil {
		return err
	}
	_, err = ctx.Effect("llm.testkit-claude-code.register", func() (cordis.Disposer, error) {
		reg, err := rt.Register(TestClaudeCodeName, route)
		if err != nil {
			return nil, err
		}
		return func() error { reg.Close(); return nil }, nil
	})
	return err
}, cordis.WithInject(llm.RuntimeKey.Name()))

// TestCommandName is the catalogue name of the testhook command item: it
// registers /echo, whose output is its rest, so a built-binary test can run
// `dsh headless --command`.
const TestCommandName = "human.testkit-command"

var testCommand = cordis.Define(TestCommandName, func(ctx *cordis.Context, _ struct{}) error {
	reg, err := command.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.Register(ctx, command.Command{Name: "echo", Summary: "echoes its rest", Run: func(_ context.Context, c command.Call) (string, error) {
		return c.Rest, nil
	}})
	return err
}, cordis.WithInject(command.Key.Name()))

// TestSleepName is the catalogue name of the testhook tool item: it registers
// the tool testkit_sleep, a long fake tool whose body announces itself on the
// diagnostic stream and returns only when its call is cancelled, so a
// built-binary test can stop a launch during a tool call.
const TestSleepName = "tools.testkit-sleep"

// SleepRunning is the line testkit_sleep writes on standard error once its body
// runs.
const SleepRunning = "testkit_sleep: running"

type sleepIn struct{}

type sleepOut struct {
	Text string `json:"text"`
}

var testSleep = cordis.Define(TestSleepName, func(ctx *cordis.Context, _ struct{}) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.Register(ctx, tools.Define(tools.Spec[sleepIn, sleepOut]{
		Name: "testkit_sleep", Description: "Sleeps until the call is cancelled.", Timeout: tools.NoDeadline,
		Effects: []tools.Effect{tools.EffectNone},
		Run: func(c context.Context, _ sleepIn, _ tools.Run) (sleepOut, error) {
			fmt.Fprintln(os.Stderr, SleepRunning)
			<-c.Done()
			return sleepOut{}, c.Err()
		},
	}))
	return err
}, cordis.WithInject(tools.Key.Name()))

// TestStuckName is the catalogue name of the testhook stuck tool item: it
// registers the tool testkit_stuck, whose body ignores its call's cancellation
// and returns only once the configured release file exists, so a built-binary
// test sees a call detached as outcome-unknown and then its late return
// (DH-E-UICONV-5).
const TestStuckName = "tools.testkit-stuck"

// TestStuckConfig is the stuck tool item's configuration: the release file, an
// absolute path.
type TestStuckConfig struct {
	Release string `json:"release"`
}

var testStuck = cordis.Define(TestStuckName, func(ctx *cordis.Context, cfg TestStuckConfig) error {
	if !filepath.IsAbs(cfg.Release) {
		return fmt.Errorf("%s: release %q is not an absolute path", TestStuckName, cfg.Release)
	}
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.Register(ctx, tools.Define(tools.Spec[sleepIn, sleepOut]{
		Name: "testkit_stuck", Description: "Ignores cancellation until released. Takes no input.", Timeout: tools.NoDeadline,
		Effects: []tools.Effect{tools.EffectNone},
		Run: func(context.Context, sleepIn, tools.Run) (sleepOut, error) {
			for {
				if _, err := os.Stat(cfg.Release); err == nil {
					return sleepOut{Text: "released"}, nil
				}
				time.Sleep(50 * time.Millisecond)
			}
		},
	}))
	return err
}, cordis.WithInject(tools.Key.Name()))

// TestJobName is the catalogue name of the testhook job tool item: it registers
// the job kind testkit and the tool testkit_job, whose body starts a job of
// that kind that runs 60 seconds unless stopped (writing a tick line every JobTick), writes JobStarted and the job
// id on standard error and returns, so a built-binary test can kill the host
// while a job runs (DH-D-JOBS-2). No shipped tool starts a job yet.
const TestJobName = "tools.testkit-job"

// JobTick is how often the testkit job writes a line "tick N" to its output,
// so a view of its output sees bytes arrive while it runs.
const JobTick = 500 * time.Millisecond

// JobStarted is the line testkit_job writes on standard error, followed by the
// job id, once its job is admitted.
const JobStarted = "testkit_job: started"

var testJob = cordis.Define(TestJobName, func(ctx *cordis.Context, _ struct{}) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	jr, err := jobs.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := jr.RegisterKind(ctx, "testkit"); err != nil {
		return err
	}
	_, err = reg.Register(ctx, tools.Define(tools.Spec[sleepIn, sleepOut]{
		Name: "testkit_job", Description: "Starts a 60-second background job. Takes no input.",
		Effects: []tools.Effect{tools.EffectNone},
		Run: func(c context.Context, _ sleepIn, r tools.Run) (sleepOut, error) {
			id, err := jr.Start(c, jobs.Spec{Kind: "testkit", Label: "sleep 60", Owner: r.Agent,
				Run: func(jc context.Context, h jobs.Handle) jobs.Outcome {
					end := time.After(time.Minute)
					tick := time.NewTicker(JobTick)
					defer tick.Stop()
					for n := 1; ; n++ {
						select {
						case <-jc.Done():
							return jobs.Outcome{Status: jobs.StatusFailed, Detail: "stopped"}
						case <-end:
							return jobs.Outcome{Status: jobs.StatusCompleted}
						case <-tick.C:
							h.Append(jobs.Stdout, fmt.Appendf(nil, "tick %d\n", n))
						}
					}
				}})
			if err != nil {
				return sleepOut{}, err
			}
			fmt.Fprintln(os.Stderr, JobStarted, id)
			return sleepOut{Text: string(id)}, nil
		},
	}))
	return err
}, cordis.WithInject(tools.Key.Name(), jobs.Key.Name()))

// TestMarkName is the catalogue name of the testhook marker tool item: it
// registers the tool testkit_mark, whose body's first act is to append its call
// id as one line to the configured file, so a built-binary test sees which
// calls' bodies were entered, whatever they returned (DH-E-HUMAN-2).
const TestMarkName = "tools.testkit-mark"

// TestMarkConfig is the marker tool item's configuration: the file, an absolute
// path, its body appends to.
type TestMarkConfig struct {
	File string `json:"file"`
}

type markIn struct{}

var testMark = cordis.Define(TestMarkName, func(ctx *cordis.Context, cfg TestMarkConfig) error {
	if !filepath.IsAbs(cfg.File) {
		return fmt.Errorf("%s: file %q is not an absolute path", TestMarkName, cfg.File)
	}
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.Register(ctx, tools.Define(tools.Spec[markIn, sleepOut]{
		Name: "testkit_mark", Description: "Marks that it ran. Takes no input.",
		Effects: []tools.Effect{tools.EffectNone},
		Run: func(_ context.Context, _ markIn, r tools.Run) (sleepOut, error) {
			return sleepOut{Text: "marked"}, AppendMark(cfg.File, r.CallID)
		},
	}))
	return err
}, cordis.WithInject(tools.Key.Name()))

// AppendMark appends id as one line to file in a single write, so a reader sees
// whole lines and at most an incomplete last one.
func AppendMark(file, id string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(id + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// TestAskName is the catalogue name of the testhook approval policy item: it
// puts every call of the named tools to approval, standing in for the permission
// presets (C34) the binary does not boot yet, so a built-binary test drives the
// approval round trip (DH-E-SDK-1).
const TestAskName = "tools.testkit-ask"

// TestAskConfig is the approval policy item's configuration: the tools to ask
// before, and optionally the directory each ask names as its subject, so an
// "allow for this session" answer grants it (DH-E-SUBAGENT-3).
type TestAskConfig struct {
	Tools   []string `json:"tools"`
	Subject string   `json:"subject,omitempty"`
}

var testAsk = cordis.Define(TestAskName, func(ctx *cordis.Context, cfg TestAskConfig) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = reg.Decide(ctx, TestAskName, func(_ context.Context, c tools.Call) tools.Decision {
		if slices.Contains(cfg.Tools, c.Name()) {
			reason := TestAskName + " asks before " + c.Name()
			if cfg.Subject != "" {
				return tools.AskFor(reason, "", tools.Subject{Kind: tools.SubjectDirectory, Name: cfg.Subject, Label: "marks under " + cfg.Subject})
			}
			return tools.Ask(reason, "")
		}
		return tools.Allow()
	})
	return err
}, cordis.WithInject(tools.Key.Name()))

// TestWorkdirName is the catalogue name of the testhook working-directory item:
// it provides workdir.Key with one fixed directory as every session's directory
// and project root, standing in for session.workdir, whose fold registry
// (session.views) the binary does not boot yet, so a built-binary test layer can
// mount the real sandbox.policy, fs.ops and fs.tools (DH-E-FS-3).
const TestWorkdirName = "session.testkit-workdir"

// TestWorkdirConfig is the working-directory item's configuration: the
// directory, absolute and clean.
type TestWorkdirConfig struct {
	Root string `json:"root"`
}

type fixedDir string

func (d fixedDir) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d fixedDir) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: string(d), Root: string(d)}, nil
}
func (d fixedDir) Path() (string, error) { return string(d), nil }
func (d fixedDir) Root() (string, error) { return string(d), nil }

var testWorkdir = cordis.Define(TestWorkdirName, func(ctx *cordis.Context, cfg TestWorkdirConfig) error {
	if !filepath.IsAbs(cfg.Root) || filepath.Clean(cfg.Root) != cfg.Root {
		return fmt.Errorf("%s: root %q is not an absolute, clean path", TestWorkdirName, cfg.Root)
	}
	_, err := workdir.Key.Provide(ctx, fixedDir(cfg.Root))
	return err
})

// TestShellsName is the catalogue name of the testhook shell-registry item: it
// provides shellexec.Key with the PowerShell and bash executors this machine has,
// each over the mounted sandbox seam (sandbox.local), standing in for the
// executor items no profile mounts yet, so a built-binary test layer can mount
// the real shellexec.tools and stop or kill a launch while a real shell child
// runs (DH-E-AGENT-3).
const TestShellsName = "shellexec.testkit-shells"

var testShells = cordis.Define(TestShellsName, func(ctx *cordis.Context, _ struct{}) error {
	seam, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	h := shellexec.LocalHost(os.Environ())
	o := shellexec.Options{Sandbox: seam, Env: &shellenv.Builder{Registry: shellenv.NewRegistry(shellenv.Builtins{})}}
	reg := shellexec.NewRegistry()
	var found []error
	if e, err := pwsh.New(pwsh.DefaultConfig(), h, o); err != nil {
		found = append(found, err)
	} else if _, err := reg.Register(e); err != nil {
		return err
	}
	if e, err := bash.New(bash.Config{}, h, o); err != nil {
		found = append(found, err)
	} else if _, err := reg.Register(e); err != nil {
		return err
	}
	if len(found) == 2 {
		return fmt.Errorf("%s: no shell on this machine: %v; %v", TestShellsName, found[0], found[1])
	}
	_, err = shellexec.Key.Provide(ctx, reg)
	return err
}, cordis.WithInject(sandbox.ServiceKey.Name()))

// TestUploadHoldName is the catalogue name of the testhook upload-hold item: once
// armed, it holds the next image an upload stores after its object and named
// link are published and before the upload returns to be recorded, until the
// host ends, so a built-binary test can kill the host mid-upload
// (DH-E-STORAGE-2). It arms when the file Dir/UploadHoldArm exists, which it
// removes, and writes the held object's path to Dir/UploadHoldHeld.
const TestUploadHoldName = "storage.testkit-upload-hold"

// The upload-hold item's files under its Dir.
const (
	UploadHoldArm  = "arm"
	UploadHoldHeld = "held"
)

// TestUploadHoldConfig is the upload-hold item's configuration: its directory,
// an absolute path.
type TestUploadHoldConfig struct {
	Dir string `json:"dir"`
}

var testUploadHold = cordis.Define(TestUploadHoldName, func(ctx *cordis.Context, cfg TestUploadHoldConfig) error {
	if !filepath.IsAbs(cfg.Dir) {
		return fmt.Errorf("%s: dir %q is not an absolute path", TestUploadHoldName, cfg.Dir)
	}
	store, err := attachments.Key.Get(ctx)
	if err != nil {
		return err
	}
	life := ctx.Lifetime()
	_, err = ctx.Effect(TestUploadHoldName+".hook", func() (cordis.Disposer, error) {
		store.OnImagePublished(func(_ context.Context, _ attachments.ImageRef, object string) error {
			if os.Remove(filepath.Join(cfg.Dir, UploadHoldArm)) != nil {
				return nil
			}
			held := filepath.Join(cfg.Dir, UploadHoldHeld)
			if err := os.WriteFile(held+".tmp", []byte(object), 0o600); err != nil {
				return err
			}
			if err := os.Rename(held+".tmp", held); err != nil {
				return err
			}
			<-life.Done()
			return life.Err()
		})
		return func() error { store.OnImagePublished(nil); return nil }, nil
	})
	return err
}, cordis.WithInject(attachments.Key.Name()))

// TestRetentionRoundName is the catalogue name of the testhook item that runs a
// retention round, under the home's duty lease and whether or not one is due,
// each time the file Dir/RetentionRoundArm exists, which it removes first. A
// built-binary test so has its round after its own files are in place.
const TestRetentionRoundName = "storage.testkit-retention-round"

// RetentionRoundArm is the retention-round item's file under its Dir.
const RetentionRoundArm = "arm"

// TestRetentionRoundConfig is the retention-round item's configuration: its
// directory, an absolute path.
type TestRetentionRoundConfig struct {
	Dir string `json:"dir"`
}

var testRetentionRound = cordis.Define(TestRetentionRoundName, func(ctx *cordis.Context, cfg TestRetentionRoundConfig) error {
	if !filepath.IsAbs(cfg.Dir) {
		return fmt.Errorf("%s: dir %q is not an absolute path", TestRetentionRoundName, cfg.Dir)
	}
	c, err := retention.Key.Get(ctx)
	if err != nil {
		return err
	}
	st, err := session.StoreKey.Get(ctx)
	if err != nil {
		return err
	}
	duty, ok := st.(retention.DutyRunner)
	if !ok {
		return fmt.Errorf("%s: the session store %T runs no duties", TestRetentionRoundName, st)
	}
	log := ctx.Logger()
	_, err = ctx.Effect(TestRetentionRoundName+".rounds", func() (cordis.Disposer, error) {
		life, cancel := context.WithCancel(ctx.Lifetime())
		done := make(chan struct{})
		go func() {
			defer close(done)
			armed := func() bool { return os.Remove(filepath.Join(cfg.Dir, RetentionRoundArm)) == nil }
			for procwait.Poll(life, armed) == nil {
				_, err := duty.RunDuty(life, retention.DutyName, 0, func(ctx context.Context) error {
					_, err := c.Run(ctx)
					return err
				})
				if err != nil {
					log.Warnf("%s: %v", TestRetentionRoundName, err)
				}
			}
		}()
		return func() error { cancel(); <-done; return nil }, nil
	})
	return err
}, cordis.WithInject(session.StoreKey.Name(), retention.Key.Name()))

func init() {
	extra = append(extra,
		catalog.Item{Name: TestShellsName, Component: testShells, Provides: []string{shellexec.Key.Name()}},
		// The model-facing shell tools (bash, pwsh), which no profile mounts
		// yet, over the registry above (DH-E-AGENT-3).
		shelltools.Item(),
		catalog.Item{Name: TestWorkdirName, Component: testWorkdir, Config: reflect.TypeFor[TestWorkdirConfig](), Provides: []string{workdir.Key.Name()}},
		catalog.Item{Name: TestRouteName, Component: testRoute, Config: reflect.TypeFor[TestRouteConfig]()},
		catalog.Item{Name: TestClaudeCodeName, Component: testClaudeCode, Config: reflect.TypeFor[TestClaudeCodeConfig]()},
		catalog.Item{Name: TestCommandName, Component: testCommand},
		catalog.Item{Name: TestSleepName, Component: testSleep},
		catalog.Item{Name: TestStuckName, Component: testStuck, Config: reflect.TypeFor[TestStuckConfig]()},
		catalog.Item{Name: TestJobName, Component: testJob},
		catalog.Item{Name: TestAskName, Component: testAsk, Config: reflect.TypeFor[TestAskConfig]()},
		catalog.Item{Name: TestMarkName, Component: testMark, Config: reflect.TypeFor[TestMarkConfig]()},
		catalog.Item{Name: TestUploadHoldName, Component: testUploadHold, Config: reflect.TypeFor[TestUploadHoldConfig]()},
		catalog.Item{Name: TestRetentionRoundName, Component: testRetentionRound, Config: reflect.TypeFor[TestRetentionRoundConfig]()},
		// The probe of the two-process edits (DH-E-BOOT-2): records each start.
		catalog.Item{Name: probe.Name, Component: probe.Component, Config: reflect.TypeFor[probe.Config]()},
		// The crash component of the HOST-4 legs: fails at load, or panics or
		// faults in a diag.Go goroutine (DH-E-HOST-4, K11).
		catalog.Item{Name: crashtest.Name, Component: crashtest.Component, Config: reflect.TypeFor[crashtest.Config]()},
		// The kit gallery (C75, DH-D-UIKIT-10): dev and test builds only, so no
		// release profile mounts GET /gallery.
		catalog.Item{Name: gallery.Name, Component: gallery.Component})
}
