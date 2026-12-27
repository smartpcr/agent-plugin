package termtools

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	jobtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

const (
	// Name is the component's catalogue name.
	Name = "x.terminal.tools"
	// JobKind is the jobs-registry kind of a background send.
	JobKind = "terminal"
	// SectionName is the prompt section's name.
	SectionName = "terminal-tools"
)

// SectionText is the guidance a step with the tools gets.
const SectionText = "Use the terminal_* tools for a program that needs a real terminal or several steps of input; use the shell tool for a single command." +
	" A person can watch your terminals and take one over by typing into it. When a send or signal fails with terminal/person-control, the terminal is theirs for good:" +
	" you may still read it, and closing it only releases it. Never ask for it back; open a new terminal if you need one. When a send fails with terminal/wider-mode, the session has become more restricted since the terminal was opened, as in plan mode:" +
	" open a new terminal, which runs under the current policy. Close the terminals you no longer need."

const sendText = "Type into one of your terminals: text, then keys, then Enter when submit is true. It waits until the terminal is ready for input again, is quiet, or 30 seconds passed," +
	" and returns what it showed since, and the reason the wait ended (prompt, stdin_wait, inferred_idle, timeout or session_exit). To run a command, set submit."

const jobText = " With run_in_background true it returns a job id at once, and the job ends when the terminal is back at its prompt, its program ends or an hour passed." +
	" It also ends when the program asks for input, but only where the system can tell; elsewhere the job goes on and further sends fail with terminal/send-busy." +
	" So check " + ReadName + " while the job runs: if the program is asking for input, stop the job with " + jobtools.KillName + ", which leaves the program running, and answer with another send." +
	" " + jobtools.OutputName + " has what the terminal showed only once the job has ended or was stopped."

// Declarations is the tool set; reg, when set, gives terminal_send its job form
// in a step view that holds the job tools too: without them the model could
// neither read nor stop the job.
func (t *Tools) Declarations(reg jobs.Registry) []*htools.Declaration {
	starts := []htools.Effect{htools.EffectFiles, htools.EffectProcess, htools.EffectNetwork}
	process := []htools.Effect{htools.EffectProcess}
	none := []htools.Effect{htools.EffectNone}
	free := func(NoIn) htools.Overlap { return htools.Free }
	send := htools.Define(htools.Spec[SendIn, SendOut]{Name: SendName, Run: t.Send, Timeout: callTimeout, BoundsOwnOutput: true, Effects: starts, Description: sendText})
	if reg != nil {
		send = send.WithForm(htools.Define(htools.Spec[BackgroundSendIn, SendOut]{Name: SendName, Timeout: callTimeout, BoundsOwnOutput: true, Effects: starts, Description: sendText + jobText,
			Run: func(ctx context.Context, in BackgroundSendIn, run htools.Run) (SendOut, error) {
				if in.RunInBackground {
					return t.sendJob(ctx, reg, in.in(), run)
				}
				return t.Send(ctx, in.in(), run)
			}}), jobtools.OutputName, jobtools.ListName, jobtools.KillName)
	}
	ds := []*htools.Declaration{
		htools.Define(htools.Spec[OpenIn, OpenOut]{Name: OpenName, Run: t.Open, Timeout: callTimeout, BoundsOwnOutput: true, Effects: starts,
			Description: "Open a terminal that runs a shell under the session's sandbox policy and stays open between calls. Returns its sessionId, status and start-up screen." +
				" The shell runs no start-up files and keeps no history. A person can watch it and take it over."}),
		send,
		htools.Define(htools.Spec[ReadIn, ReadOut]{Name: ReadName, Run: t.Read, BoundsOwnOutput: true, Effects: none,
			Overlap:     func(in ReadIn) htools.Overlap { return htools.Reads(ownerPrefix + in.SessionID) },
			Description: "Read a page of one of your terminals: the newest lines of its screen and scrollback as displayed, full-screen programs included. It does not wait."}),
		htools.Define(htools.Spec[SignalIn, SignalOut]{Name: SignalName, Run: t.Signal, Effects: process,
			Description: "Send interrupt, terminate or hangup to the program in the foreground of one of your terminals. A signal the system does not support is refused."}),
		htools.Define(htools.Spec[SessionIn, CloseOut]{Name: CloseName, Run: t.End, Effects: process,
			Description: "Close one of your terminals and end its programs: closed. When a person controls it, it stays open for them: released."}),
		htools.Define(htools.Spec[NoIn, ListOut]{Name: ListName, Run: t.List, Effects: none, Overlap: free,
			Description: "List your open terminals with their status and who controls each, agent (you) or person."}),
	}
	if !t.cfg.ReadUserTerminals {
		return ds
	}
	when := func(g htools.Target) (bool, error) { return t.seesUser(g.Agent) }
	return append(ds,
		htools.Define(htools.Spec[NoIn, UserListOut]{Name: UserListName, Run: t.UserList, When: when, Effects: none, Overlap: free,
			Description: "List the terminals the person has open in this session. They are the person's: you can only read them."}),
		htools.Define(htools.Spec[UserReadIn, ReadOut]{Name: UserReadName, Run: t.UserRead, When: when, BoundsOwnOutput: true, Effects: none,
			Overlap:     func(UserReadIn) htools.Overlap { return htools.Free },
			Description: "Read the newest lines of one of the person's terminals as they are now. Read one only when the person's request needs it: it may show private text."}))
}

// filing keeps the registered set in step with the jobs registry: terminal_send
// has a job form only while there is one. The job tools inject it, so their
// arrival (Changed) comes after it.
type filing struct {
	ctx   *cordis.Context
	svc   htools.Service
	tools *Tools

	dirty atomic.Bool
	mu    sync.Mutex // one refile at a time; the Changed it causes only marks dirty
	ds    []*htools.Declaration
	h     *cordis.EffectHandle // owns ds
	reg   jobs.Registry
	kinds []jobs.Registry // where JobKind is registered
}

func (f *filing) sync() error {
	f.dirty.Store(true)
	for f.dirty.Load() && f.mu.TryLock() {
		f.dirty.Store(false)
		err := f.refile()
		f.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func (f *filing) wanted() jobs.Registry {
	if !f.tools.cfg.background() {
		return nil
	}
	reg, _ := jobs.Key.Lookup(f.ctx)
	return reg
}

func (f *filing) refile() error {
	reg := f.wanted()
	if f.ds != nil && reg == f.reg {
		return nil
	}
	if reg != nil && !slices.Contains(f.kinds, reg) {
		if _, err := reg.RegisterKind(f.ctx, JobKind); err != nil {
			return err
		}
		f.kinds = append(f.kinds, reg)
	}
	ds := f.tools.Declarations(reg)
	for _, d := range ds {
		if err := d.Err(); err != nil {
			return err
		}
	}
	var h *cordis.EffectHandle
	var err error
	if f.ds == nil {
		h, err = f.svc.RegisterSet(f.ctx, ds)
	} else if r, ok := f.svc.(htools.Replacer); ok {
		h, err = r.ReplaceSet(f.ctx, f.ds, ds)
	} else {
		err = fmt.Errorf("%s: the tool registry cannot replace a set", Name)
	}
	if err != nil {
		return err
	}
	old := f.h
	f.ds, f.h, f.reg = ds, h, reg
	if old != nil {
		old.Dispose()
	}
	return nil
}

// Component is x.terminal.tools: it registers the tools and their prompt
// section, closes an agent's terminals when it is disposed and all of them at
// unload, except those a person took over.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	terms, err := terminal.Key.Get(ctx)
	if err != nil {
		return err
	}
	resolver, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	sb, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := Mount(ctx, svc, Deps{Terminals: terms, Resolver: resolver, Sandbox: sb, Workdir: wd,
		User: func() (*userterm.Service, bool) {
			s, ok := userterm.Key.Lookup(ctx)
			return s, ok && s != nil
		},
		Depth: func(ref agent.Ref) (int, error) { return depth(ctx, ref) },
	}, cfg); err != nil {
		return err
	}
	_, err = ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderTools, Literal: true, Func: section})
	return err
}, cordis.WithInject(terminal.Key.Name(), sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name(), workdir.Key.Name(), htools.Key.Name(), prompt.Key.Name()))

// section is SectionText for a step that has the tools.
func section(in prompt.Input) (string, error) {
	if in.View == nil {
		return "", nil
	}
	if _, ok := in.View.Lookup(OpenName); !ok {
		return "", nil
	}
	return SectionText, nil
}

func depth(ctx *cordis.Context, ref agent.Ref) (int, error) {
	agents, ok := agent.Agents.Lookup(ctx)
	if !ok || agents == nil {
		return 0, fmt.Errorf("%s: no agent registry", Name)
	}
	a, err := agents.Resolve(ref)
	if err != nil {
		return 0, err
	}
	return a.Session().Header().DelegationDepth, nil
}

// Mount builds the tools over deps, registers them in svc and binds them to
// ctx's lifetime.
func Mount(ctx *cordis.Context, svc htools.Service, deps Deps, cfg Config) error {
	t, err := New(deps, cfg)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name, func() (cordis.Disposer, error) {
		return func() error {
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return t.Close(cctx)
		}, nil
	}); err != nil {
		_ = t.Close(context.Background())
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		return t.Forget(context.Background(), n.Ref)
	}); err != nil {
		return err
	}
	f := &filing{ctx: ctx, svc: svc, tools: t}
	if _, err := htools.Changed.On(ctx, func(*cordis.Context, htools.ChangedArgs) error { return f.sync() }); err != nil {
		return err
	}
	return f.sync()
}

// Item is the x.terminal.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
