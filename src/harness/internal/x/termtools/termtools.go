// Package termtools is x.terminal.tools (C220, DH-D-XHOOKS-8, DH-ADR-XHOOKS-8):
// six model-facing tools over the one terminal service (terminal.Service) and,
// when the operator turns them on, two that read the person's own terminals.
//
// A terminal the model opens is Shared: a person can watch it in the browser
// and take it over by typing. From then on the service refuses the model's sends
// and signals with terminal/person-control, its reads go on, and its close only
// releases the terminal, which stays the person's. There is no hand-back.
package termtools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

// The tools' names.
const (
	OpenName     = "terminal_open"
	SendName     = "terminal_send"
	ReadName     = "terminal_read"
	SignalName   = "terminal_signal"
	CloseName    = "terminal_close"
	ListName     = "terminal_list"
	UserListName = "user_terminal_list"
	UserReadName = "user_terminal_read"
)

// The codes the tools add to the terminal service's reasons.
const (
	// CodeInvalidInput: arguments the schema admits but the tool cannot act on.
	CodeInvalidInput herr.Reason = "terminal/invalid-input"
	// CodeJobRefused: the jobs registry did not take the background send.
	CodeJobRefused herr.Reason = "terminal/job-refused"
	// CodeWiderMode: the terminal's shell runs under a wider sandbox mode than
	// the session has now (plan mode's clamp), so nothing is typed into it.
	CodeWiderMode herr.Reason = "terminal/wider-mode"
	// CodeFailed: any failure without a reason of its own.
	CodeFailed herr.Reason = "terminal/failed"
)

const (
	defaultMaxResultBytes = 262144
	defaultCount          = 200
	// ownerPrefix sets an agent's terminals here apart from its shell tool's,
	// which a person can only view.
	ownerPrefix = "agent-terminal:"
	// callTimeout covers sendTimeout and the service's own bound on the first
	// prompt (30 s).
	sendTimeout = 30 * time.Second
	callTimeout = 45 * time.Second
	// jobTimeout bounds a background send.
	jobTimeout = time.Hour
)

// Config is x.terminal.tools' configuration (UP-CFG-dsh-tool-terminal,
// UP-CFG-dsh-terminal-panel).
type Config struct {
	// EnableBackground offers terminal_send's run_in_background while the job
	// tools are registered; nil is true.
	EnableBackground *bool `json:"enableBackground,omitempty"`
	// MaxResultBytes bounds the terminal text of one result (262,144).
	MaxResultBytes int `json:"maxResultBytes,omitempty"`
	// ReadUserTerminals lets the model list and read the person's terminals.
	// Off by default: what the model reads is logged and sent to its provider.
	ReadUserTerminals bool `json:"readUserTerminals,omitempty"`
}

func (c Config) background() bool { return c.EnableBackground == nil || *c.EnableBackground }

// Deps are what the tools run with.
type Deps struct {
	Terminals *terminal.Service // required
	Resolver  sandbox.Resolver  // required
	Sandbox   sandbox.Service   // required: plans each shell under its session's policy
	Workdir   workdir.Lookup    // the terminal's starting directory; nil is the host's
	Env       subprocess.Env    // nil is the host's, scrubbed
	// Backends replace the shipped shells, by type name; tests set them.
	Backends map[string]terminal.Backend
	// User is the person's terminals, when the host has them.
	User func() (*userterm.Service, bool)
	// Depth is an agent's delegation depth; the person's terminals are hidden
	// from a delegated agent.
	Depth func(agent.Ref) (int, error)
}

// Tools is the tool set over one terminal service.
type Tools struct {
	cfg      Config
	deps     Deps
	types    []string // the default first
	releases []func()
	read     func(terminal.Owner, string) (string, uint64, error) // Terminals.Read; tests replace it

	mu sync.Mutex
	// owners are the agents that may have terminals, each with the number of
	// its latest Open. One leaves only when closing its terminals succeeded, so
	// a failed close can be tried again.
	owners map[terminal.Owner]uint64
	last   uint64
	opens  map[*opening]struct{}
	closed bool
}

// opening is an Open under way. The terminal service knows it only from its
// own Open on, so an owner that ends before that cancels it here.
type opening struct {
	owner  terminal.Owner
	cancel context.CancelCauseFunc
}

var errAgentEnded = errors.New("the agent has ended")

type policyKey struct{}

// New registers the shell backends with deps.Terminals; Close undoes it.
func New(deps Deps, cfg Config) (*Tools, error) {
	if deps.Terminals == nil || deps.Resolver == nil || deps.Sandbox == nil {
		return nil, fmt.Errorf("%s: the terminal service, the policy resolver and the sandbox are required", Name)
	}
	if cfg.MaxResultBytes < 0 {
		return nil, fmt.Errorf("%s: maxResultBytes %d is negative", Name, cfg.MaxResultBytes)
	}
	if cfg.MaxResultBytes == 0 {
		cfg.MaxResultBytes = defaultMaxResultBytes
	}
	t := &Tools{cfg: cfg, deps: deps, read: deps.Terminals.Read, owners: map[terminal.Owner]uint64{}, opens: map[*opening]struct{}{}}
	backends := deps.Backends
	if backends == nil {
		env := deps.Env
		if env == nil {
			env = subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
		}
		backends = map[string]terminal.Backend{}
		for _, d := range []shellpty.Dialect{shellpty.Bash, shellpty.Pwsh} {
			// shellpty runs no start-up file of the person's and keeps no history.
			b, err := shellpty.New(shellpty.Config{Dialect: d, Env: env, Plan: t.plan})
			if err != nil {
				return nil, err
			}
			backends[string(d)] = b
		}
	}
	native := string(shellpty.Bash)
	if runtime.GOOS == "windows" {
		native = string(shellpty.Pwsh)
	}
	for typ, b := range backends {
		release, err := deps.Terminals.Register(ownerPrefix+typ, b)
		if err != nil {
			t.release()
			return nil, err
		}
		t.releases = append(t.releases, release)
		t.types = append(t.types, typ)
	}
	slices.Sort(t.types)
	if i := slices.Index(t.types, native); i > 0 {
		t.types[0], t.types[i] = t.types[i], t.types[0]
	}
	return t, nil
}

func (t *Tools) release() {
	for _, r := range t.releases {
		r()
	}
}

func (t *Tools) plan(ctx context.Context, _ terminal.StartRequest, argv []string) (sandbox.Launch, error) {
	pol, ok := ctx.Value(policyKey{}).(sandbox.Policy)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "an agent terminal starts only from a call")
	}
	return t.deps.Sandbox.Prepare(ctx, pol, argv)
}

func ownerOf(ref agent.Ref) terminal.Owner { return terminal.Owner(ownerPrefix + ref.String()) }

// begin files an Open of owner; the context it returns ends when owner does.
func (t *Tools) begin(ctx context.Context, owner terminal.Owner) (context.Context, func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, nil, refuse(terminal.ReasonShutdown, "the terminal tools have unloaded")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	op := &opening{owner: owner, cancel: cancel}
	t.last++
	t.owners[owner] = t.last
	t.opens[op] = struct{}{}
	return ctx, func() {
		t.mu.Lock()
		delete(t.opens, op)
		t.mu.Unlock()
		cancel(nil)
	}, nil
}

// Forget closes the terminals of an agent that ended; those a person took over
// stay theirs. An Open still under way is cancelled first: the service
// publishes no terminal for it any more, and CloseOwner ends one it published.
// After an error, Forget again or Close closes what is left.
func (t *Tools) Forget(ctx context.Context, ref agent.Ref) error {
	owner := ownerOf(ref)
	t.mu.Lock()
	open, ok := t.owners[owner]
	for op := range t.opens {
		if op.owner == owner {
			op.cancel(errAgentEnded)
		}
	}
	t.mu.Unlock()
	if !ok {
		return nil
	}
	return t.closeOwner(ctx, owner, open)
}

// closeOwner ends owner's terminals and then unfiles it, unless it opened
// another after its Open number open.
func (t *Tools) closeOwner(ctx context.Context, owner terminal.Owner, open uint64) error {
	if err := t.deps.Terminals.CloseOwner(ctx, owner); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.owners[owner] == open {
		delete(t.owners, owner)
	}
	return nil
}

// Close forgets every agent and unregisters the backends; it is the unload.
// After an error, Close again closes what is left.
func (t *Tools) Close(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	owners := maps.Clone(t.owners)
	for op := range t.opens {
		op.cancel(herr.New(terminal.ReasonShutdown, "the terminal tools have unloaded"))
	}
	t.mu.Unlock()
	t.release() // no Open starts from here on; CloseOwner ends the ones under way
	var errs []error
	for o, open := range owners {
		errs = append(errs, t.closeOwner(ctx, o, open))
	}
	return errors.Join(errs...)
}

// OpenIn is terminal_open's input.
type OpenIn struct {
	Type string `json:"type,omitempty" jsonschema:"the shell to run, bash or pwsh; default the machine's own"`
	Name string `json:"name,omitempty" jsonschema:"a short title that tells the person what the terminal is for"`
	Cwd  string `json:"cwd,omitempty" jsonschema:"the starting directory, absolute or relative to the working directory; default the working directory"`
}

// Terminal is one of the caller's terminals as the model sees it.
type Terminal struct {
	SessionID string `json:"sessionId"`
	Type      string `json:"type"`
	Name      string `json:"name,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	// Status is idle (at its prompt), busy, unknown or exited.
	Status string `json:"status"`
	// Control is agent, or person once a person typed into it.
	Control string `json:"control"`
}

// OpenOut is terminal_open's result.
type OpenOut struct {
	Terminal  Terminal `json:"terminal"`
	Screen    string   `json:"screen"`
	Truncated bool     `json:"truncated,omitempty"`
}

func shown(i terminal.Info) Terminal {
	out := Terminal{SessionID: i.ID, Type: strings.TrimPrefix(i.Type, ownerPrefix), Name: i.Title, Cwd: i.Dir, Status: string(i.Activity), Control: userterm.ControlAgent}
	if i.Exited {
		out.Status = "exited"
	}
	if i.Control == terminal.ControlPerson {
		out.Control = userterm.ControlPerson
	}
	return out
}

// Open is terminal_open's body.
func (t *Tools) Open(ctx context.Context, in OpenIn, run htools.Run) (OpenOut, error) {
	if run.Agent.Session == "" {
		return OpenOut{}, refuse(sandbox.CodeUnavailable, "a terminal needs a session")
	}
	typ := in.Type
	if typ == "" {
		typ = t.types[0]
	}
	if !slices.Contains(t.types, typ) {
		return OpenOut{}, refuse(terminal.ReasonUnknownType, fmt.Sprintf("no terminal type %q; use %s", typ, strings.Join(t.types, " or ")))
	}
	owner := ownerOf(run.Agent)
	ctx, done, err := t.begin(ctx, owner)
	if err != nil {
		return OpenOut{}, err
	}
	defer done()
	// Admit orders the policy and the launch against a mode change (the fence).
	pol, release, err := t.deps.Terminals.Admit(ctx, run.Agent.Session, t.deps.Resolver)
	if err != nil {
		return OpenOut{}, failed(err, "")
	}
	defer release()
	if err := pol.Validate(); err != nil {
		return OpenOut{}, failed(err, "")
	}
	dir := in.Cwd
	if t.deps.Workdir != nil && !filepath.IsAbs(dir) {
		a, err := t.deps.Workdir.Access(run.Agent.Session)
		if err != nil {
			return OpenOut{}, failed(err, "")
		}
		root, err := a.Path()
		if err != nil {
			return OpenOut{}, failed(err, "")
		}
		dir = filepath.Join(root, dir)
	}
	if err := context.Cause(ctx); err != nil {
		return OpenOut{}, failed(err, "")
	}
	info, err := t.deps.Terminals.Open(context.WithValue(ctx, policyKey{}, pol), ownerPrefix+typ, terminal.StartRequest{
		Owner: owner, Session: run.Agent.Session, Size: proc.Size{Cols: 160, Rows: 40}, Dir: dir, Title: in.Name, Shared: true, Mode: pol.Mode()})
	if err != nil {
		return OpenOut{}, failed(err, "")
	}
	text, _, err := t.read(owner, info.ID)
	if err != nil {
		// The model never learns the id, so the terminal ends here, unless a
		// person took it over already: End leaves it to them.
		if _, eerr := t.deps.Terminals.End(context.WithoutCancel(ctx), owner, info.ID); eerr != nil && !herr.Has(eerr, terminal.ReasonNotFound) {
			err = errors.Join(err, eerr)
		}
		return OpenOut{}, failed(err, "")
	}
	out := OpenOut{Terminal: shown(info)}
	out.Screen, out.Truncated = tail(text, t.cfg.MaxResultBytes)
	return out, nil
}

// SendIn is terminal_send's input without the job form.
type SendIn struct {
	SessionID string `json:"sessionId" dsh:"required" jsonschema:"the terminal's id"`
	Text      string `json:"text,omitempty" jsonschema:"text to type as it is"`
	Keys      string `json:"keys,omitempty" jsonschema:"named keys pressed after the text, separated by spaces, such as escape, up up tab, f5 or ctrl-c"`
	Submit    bool   `json:"submit,omitempty" jsonschema:"press Enter last"`
}

// BackgroundSendIn is terminal_send's input with the job form.
type BackgroundSendIn struct {
	SessionID       string `json:"sessionId" dsh:"required" jsonschema:"the terminal's id"`
	Text            string `json:"text,omitempty" jsonschema:"text to type as it is"`
	Keys            string `json:"keys,omitempty" jsonschema:"named keys pressed after the text, separated by spaces, such as escape, up up tab, f5 or ctrl-c"`
	Submit          bool   `json:"submit,omitempty" jsonschema:"press Enter last"`
	RunInBackground bool   `json:"run_in_background,omitempty" jsonschema:"return a job id at once and wait for the terminal in a background job"`
}

func (b BackgroundSendIn) in() SendIn {
	return SendIn{SessionID: b.SessionID, Text: b.Text, Keys: b.Keys, Submit: b.Submit}
}

// SendOut is terminal_send's result: what the terminal showed since the send
// and why the wait ended, or the job that waits.
type SendOut struct {
	Output    string `json:"output,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Reason is the service's: prompt, stdin_wait, inferred_idle, timeout or
	// session_exit.
	Reason string `json:"reason,omitempty"`
	JobID  string `json:"jobId,omitempty"`
}

// bytes is what in types; application is keyBytes'.
func (in SendIn) bytes(application bool) ([]byte, error) {
	b := []byte(in.Text)
	for _, k := range strings.Fields(in.Keys) {
		p, ok := keyBytes(k, application)
		if !ok {
			return nil, refuse(CodeInvalidInput, fmt.Sprintf("unknown key %q; use %s", k, keyHelp))
		}
		b = append(b, p...)
	}
	if in.Submit {
		b = append(b, '\r')
	}
	if len(b) == 0 {
		return nil, refuse(CodeInvalidInput, "nothing to send: set text, keys or submit")
	}
	return b, nil
}

// input is the bytes in types into its terminal in the terminal's current cursor
// key mode, or why the caller may not type them.
func (t *Tools) input(ctx context.Context, in SendIn, run htools.Run) ([]byte, error) {
	info, err := t.mayType(ctx, run, in.SessionID)
	if err != nil {
		return nil, err
	}
	return in.bytes(info.CursorKeys)
}

// mayType is the terminal the caller is about to type into. It refuses one the
// caller cannot type into, or whose shell was launched under a wider mode than
// the session's current one: the shell keeps its launch policy, so a command
// typed into it would escape a clamp set since. Plan mode admits a send because
// it runs under that clamp (DH-ADR-JOBS-11).
func (t *Tools) mayType(ctx context.Context, run htools.Run, id string) (terminal.Info, error) {
	owner := ownerOf(run.Agent)
	if err := t.deps.Terminals.Commands(owner, id); err != nil {
		return terminal.Info{}, failed(err, "")
	}
	pol, err := t.deps.Resolver.Resolve(ctx, sandbox.Request{Session: run.Agent.Session})
	if err == nil {
		err = pol.Validate()
	}
	if err != nil {
		return terminal.Info{}, failed(err, "")
	}
	for _, i := range t.deps.Terminals.List(owner) {
		if i.ID != id {
			continue
		}
		if i.Mode.Wider(pol.Mode()) {
			return terminal.Info{}, refuse(CodeWiderMode, fmt.Sprintf("nothing was typed: this terminal was opened under %s and the session is now limited to %s, as in plan mode; "+
				"open a new terminal with %s, which runs under %s. %s, %s and %s still work on this one",
				i.Mode, pol.Mode(), OpenName, pol.Mode(), ReadName, SignalName, CloseName))
		}
		return i, nil
	}
	return terminal.Info{}, nil // closed meanwhile: the send reports it
}

// Send is terminal_send's body.
func (t *Tools) Send(ctx context.Context, in SendIn, run htools.Run) (SendOut, error) {
	b, err := t.input(ctx, in, run)
	if err != nil {
		return SendOut{}, err
	}
	res, err := t.deps.Terminals.Send(ctx, ownerOf(run.Agent), in.SessionID, terminal.SendRequest{Input: b, Timeout: sendTimeout})
	text, cut := tail(res.Text, t.cfg.MaxResultBytes)
	if err != nil {
		return SendOut{}, failed(err, text)
	}
	return SendOut{Output: text, Truncated: cut || res.Truncated, Reason: string(res.Ready)}, nil
}

// sendJob starts in as a job that ends when the terminal waits for input again
// or its program ends. Silence does not end it: a long build may print nothing.
// So where stdin_wait is not detected (it is Linux only), a program that asks
// for input keeps the job running until jobTimeout; jobText tells the model to
// look for that and stop the job. The job's output is written once, as it ends:
// what the terminal showed since the send, also when the job was stopped.
func (t *Tools) sendJob(ctx context.Context, reg jobs.Registry, in SendIn, run htools.Run) (SendOut, error) {
	// A terminal the send could not type into is refused now, not in the job.
	b, err := t.input(ctx, in, run)
	if err != nil {
		return SendOut{}, err
	}
	owner := ownerOf(run.Agent)
	id, err := reg.Start(ctx, jobs.Spec{Kind: JobKind, Label: in.SessionID, Owner: run.Agent, ToolCall: jobs.ToolCallRef{CallID: run.CallID},
		Run: func(jctx context.Context, h jobs.Handle) jobs.Outcome {
			res, err := t.deps.Terminals.Send(jctx, owner, in.SessionID, terminal.SendRequest{Input: b, Timeout: jobTimeout, Idle: jobTimeout})
			text, _ := tail(res.Text, t.cfg.MaxResultBytes)
			h.Append(jobs.Stdout, []byte(text))
			if err != nil {
				return jobs.Outcome{Status: jobs.StatusFailed, Detail: failed(err, "").Error()}
			}
			return jobs.Outcome{Status: jobs.StatusCompleted, Detail: string(res.Ready)}
		}})
	if err != nil {
		return SendOut{}, refuse(CodeJobRefused, "the background job was refused: "+err.Error())
	}
	return SendOut{JobID: string(id)}, nil
}

// ReadIn is terminal_read's input.
type ReadIn struct {
	SessionID string `json:"sessionId" dsh:"required" jsonschema:"the terminal's id"`
	Offset    int    `json:"offset,omitempty" dsh:"min=0" jsonschema:"how many of the newest lines to skip; default 0"`
	Count     int    `json:"count,omitempty" dsh:"min=0" jsonschema:"how many lines to return; default 200"`
}

// ReadOut is a page of a terminal's screen and scrollback, oldest line first.
type ReadOut struct {
	Text      string `json:"text"`
	Lines     int    `json:"lines"`
	Total     int    `json:"total"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (t *Tools) page(text string, offset, count int) ReadOut {
	if count == 0 {
		count = defaultCount
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	end := max(len(lines)-offset, 0)
	from := max(end-count, 0)
	out := ReadOut{Lines: end - from, Total: len(lines)}
	out.Text, out.Truncated = tail(strings.Join(lines[from:end], "\n"), t.cfg.MaxResultBytes)
	return out
}

// Read is terminal_read's body. It works under a person's control too.
func (t *Tools) Read(_ context.Context, in ReadIn, run htools.Run) (ReadOut, error) {
	text, _, err := t.deps.Terminals.Read(ownerOf(run.Agent), in.SessionID)
	if err != nil {
		return ReadOut{}, failed(err, "")
	}
	return t.page(text, in.Offset, in.Count), nil
}

var signals = map[string]subprocess.TermSignal{
	"interrupt": subprocess.Interrupt, "terminate": subprocess.Terminate, "hangup": subprocess.Hangup,
}

// SignalIn is terminal_signal's input.
type SignalIn struct {
	SessionID string `json:"sessionId" dsh:"required" jsonschema:"the terminal's id"`
	Signal    string `json:"signal" dsh:"required" jsonschema:"interrupt, terminate or hangup"`
}

// SignalOut is terminal_signal's result.
type SignalOut struct {
	Delivered bool `json:"delivered"`
	// Target is what the signal went to.
	Target string `json:"target"`
}

// Signal is terminal_signal's body.
func (t *Tools) Signal(_ context.Context, in SignalIn, run htools.Run) (SignalOut, error) {
	sig, ok := signals[in.Signal]
	if !ok {
		return SignalOut{}, refuse(CodeInvalidInput, fmt.Sprintf("unknown signal %q; use interrupt, terminate or hangup", in.Signal))
	}
	if err := t.deps.Terminals.Signal(ownerOf(run.Agent), in.SessionID, sig); err != nil {
		return SignalOut{}, failed(err, "")
	}
	return SignalOut{Delivered: true, Target: "foreground process group"}, nil
}

// SessionIn names one of the caller's terminals.
type SessionIn struct {
	SessionID string `json:"sessionId" dsh:"required" jsonschema:"the terminal's id"`
}

// CloseOut is terminal_close's result: closed, or released when a person has
// control and the terminal stays theirs.
type CloseOut struct {
	Status string `json:"status"`
}

// End is terminal_close's body.
func (t *Tools) End(ctx context.Context, in SessionIn, run htools.Run) (CloseOut, error) {
	released, err := t.deps.Terminals.End(ctx, ownerOf(run.Agent), in.SessionID)
	if err != nil {
		return CloseOut{}, failed(err, "")
	}
	if released {
		return CloseOut{Status: "released"}, nil
	}
	return CloseOut{Status: "closed"}, nil
}

// NoIn is the input of a tool without arguments.
type NoIn struct{}

// ListOut is terminal_list's result.
type ListOut struct {
	Terminals []Terminal `json:"terminals"`
}

// List is terminal_list's body.
func (t *Tools) List(_ context.Context, _ NoIn, run htools.Run) (ListOut, error) {
	out := ListOut{Terminals: []Terminal{}}
	for _, i := range t.deps.Terminals.List(ownerOf(run.Agent)) {
		out.Terminals = append(out.Terminals, shown(i))
	}
	return out, nil
}

// UserTerminal is one of the person's terminals.
type UserTerminal struct {
	ID       string `json:"id"`
	Title    string `json:"title,omitempty"`
	Cwd      string `json:"cwd,omitempty"`
	Activity string `json:"activity,omitempty"`
}

// UserListOut is user_terminal_list's result.
type UserListOut struct {
	Terminals []UserTerminal `json:"terminals"`
}

// UserReadIn is user_terminal_read's input.
type UserReadIn struct {
	ID string `json:"id" dsh:"required" jsonschema:"the terminal's id, from user_terminal_list"`
}

// seesUser reports whether agent ref may read the person's terminals: the
// operator turned it on, the host has them and ref is not a delegated agent.
func (t *Tools) seesUser(ref agent.Ref) (bool, error) {
	if !t.cfg.ReadUserTerminals || t.deps.User == nil || t.deps.Depth == nil {
		return false, nil
	}
	if _, ok := t.deps.User(); !ok {
		return false, nil
	}
	depth, err := t.deps.Depth(ref)
	return err == nil && depth == 0, err
}

// person is the person's terminals for ref, checked again at the call: a
// script's call does not pass through a step view.
func (t *Tools) person(ref agent.Ref) (*userterm.Service, error) {
	ok, err := t.seesUser(ref)
	if err != nil {
		return nil, failed(err, "")
	}
	if ok {
		if svc, up := t.deps.User(); up {
			return svc, nil
		}
	}
	return nil, refuse(terminal.ReasonNotFound, "the person's terminals are not available here")
}

// UserList is user_terminal_list's body.
func (t *Tools) UserList(_ context.Context, _ NoIn, run htools.Run) (UserListOut, error) {
	svc, err := t.person(run.Agent)
	if err != nil {
		return UserListOut{}, err
	}
	out := UserListOut{Terminals: []UserTerminal{}}
	for _, i := range svc.List(string(run.Agent.Session)) {
		out.Terminals = append(out.Terminals, UserTerminal{ID: i.ID, Title: i.Title, Cwd: i.Dir, Activity: i.Activity})
	}
	return out, nil
}

// UserRead is user_terminal_read's body: the screen as it is now, without
// waiting for anything.
func (t *Tools) UserRead(_ context.Context, in UserReadIn, run htools.Run) (ReadOut, error) {
	svc, err := t.person(run.Agent)
	if err != nil {
		return ReadOut{}, err
	}
	text, err := svc.Screen(string(run.Agent.Session), in.ID)
	if err != nil {
		return ReadOut{}, failed(err, "")
	}
	return t.page(text, 0, 0), nil
}

func refuse(code herr.Reason, msg string) *htools.Error {
	return &htools.Error{Code: htools.Code(code), Msg: msg}
}

var known = append(slices.Clone(terminal.Reasons), proc.ReasonUnsupported, userterm.ReasonNotFound, userterm.ReasonClosed, sandbox.CodeUnavailable)

// failed is err for the model, with what the terminal showed until then.
func failed(err error, screen string) error {
	msg, code := err.Error(), CodeFailed
	if i := slices.IndexFunc(known, func(r herr.Reason) bool { return herr.Has(err, r) }); i >= 0 {
		code = known[i]
	}
	switch code {
	case terminal.ReasonPersonControl:
		msg = "a person typed into this terminal and controls it from now on: " + ReadName + " still works, " + CloseName +
			" releases it to them, and it is never handed back; open a new terminal to go on"
	case terminal.ReasonForeignOwner: // the same answer as for an id nobody has
		code, msg = terminal.ReasonNotFound, "no such terminal; "+ListName+" lists yours"
	}
	if screen != "" {
		msg += "\nThe terminal showed until then:\n" + screen
	}
	return refuse(code, msg)
}

// tail is the last limit bytes of s on a character boundary.
func tail(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	s = s[len(s)-limit:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s, true
}
