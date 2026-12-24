// Package fleet runs the configured MCP servers (DH-D-CONNECT-2): it starts each
// stdio server through world/subprocess under the entry's sandbox plan, dials it
// with connect/mcp/conn, supervises the session, restarts a server that ends
// within the entry's budget with capped backoff, and stops the process tree on
// Remove and Close. Every entry has one status cell; a change is sent to the
// watchers after the cell changes, and an equal value is absorbed.
//
// A tool call in flight when its server ends fails with conn.ServerRestarted
// when the fleet starts the server again, and with conn.ConnectionClosed when
// it does not; either way the outcome is unknown. Once the budget is spent the
// entry is Failed and its calls fail conn.ServerUnavailable.
package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Defaults of an Entry's zero fields (area doc §6.2).
const (
	DefaultStartupTimeout = 30 * time.Second
	DefaultCallTimeout    = 60 * time.Second
	DefaultCloseTimeout   = 5 * time.Second
	DefaultInitialDelay   = 500 * time.Millisecond
	DefaultMaxDelay       = 30 * time.Second
)

// State is the closed set of entry states.
type State string

const (
	Connecting   State = "connecting"
	Connected    State = "connected"
	Reconnecting State = "reconnecting"
	// Failed is terminal until the entry is added again: the first start failed
	// (Stage "start"), or the server ended with its budget spent (Stage "restart").
	Failed              State = "failed"
	Closed              State = "closed"
	StoppingUnconfirmed State = "stopping-unconfirmed"
)

// Status is the value of an entry's status cell.
type Status struct {
	State    State
	Tools    int    // Connected: callable tools listed
	Skipped  int    // Connected: tools skipped because they need tasks
	Revision string // Connected: the negotiated protocol revision
	// Generation, when Connected, identifies the published listing: a fresh
	// value on every connection and every tool listing change, drawn from one
	// counter for the whole fleet, so an entry removed and added again under
	// the same name never repeats a value an earlier registration used.
	Generation  int
	Confinement string // Connected, stdio: the sandbox state the child runs under
	Attempt     int    // Reconnecting: the restart being attempted, from 1
	Next        time.Time
	Stage       string // Failed: start or restart
	Message     string // Failed, StoppingUnconfirmed: why
	// Kind, when Reconnecting or Failed, is the kind of the last start's error,
	// if a start failed and its error has one.
	Kind conn.Kind
}

// Budget bounds restarts: MaxRestarts over the entry's lifetime, each after a
// delay doubling from InitialDelay up to MaxDelay. Zero MaxRestarts means none:
// the first end of the server fails the entry.
type Budget struct {
	MaxRestarts            int
	InitialDelay, MaxDelay time.Duration
}

// Entry is one configured server. Exactly one of Argv (stdio) or HTTP is set.
type Entry struct {
	Name string
	// Argv is the stdio server's absolute program path and arguments, run in Dir
	// with the host environment filtered by subprocess.BuildEnv, plus Env.
	Argv []string
	Dir  string
	Env  []string
	// Secrets names the host variables scrubbed from the child's environment
	// (the secret store); nil scrubs only DSH_* and credential names.
	Secrets subprocess.SecretNames
	Launch  sandbox.Launch // the child's sandbox plan; required for stdio unless Prepare is set
	// Prepare, when set, makes the plan for each start (a confined plan holds
	// per-start state); its error fails the start and nothing runs.
	Prepare func(ctx context.Context) (sandbox.Launch, error)
	// Sent, when set, is told each message written to a stdio child's
	// standard input once its write returned: evidence that a request was
	// transmitted to the child, not only handed to the client.
	Sent func(msg []byte)
	HTTP *conn.HTTP

	Revision                                  string
	MaxPages                                  int
	StartupTimeout, CallTimeout, CloseTimeout time.Duration
	Restart                                   Budget
}

// Options configure a fleet.
type Options struct {
	Version string // the harness version announced to servers
}

// Fleet is the set of running servers.
type Fleet struct {
	opts     Options
	mu       sync.Mutex
	servers  map[string]*server
	watchMu  sync.Mutex
	watchers map[int]func(name string, s Status)
	nextW    int
	gens     atomic.Int64
	// stopTree stops a child's process tree; a test replaces it to make a stop
	// unconfirmed.
	stopTree func(ctx context.Context, p *subprocess.Process, grace time.Duration) error
	// listTools re-lists a session's tools; a test replaces it to delay a listing.
	listTools func(ctx context.Context, sess *conn.Session) ([]conn.Tool, error)
}

// New returns an empty fleet.
func New(o Options) *Fleet {
	return &Fleet{opts: o, servers: map[string]*server{}, watchers: map[int]func(string, Status){},
		stopTree: func(ctx context.Context, p *subprocess.Process, grace time.Duration) error {
			return p.StopTree(ctx, grace)
		},
		listTools: func(ctx context.Context, sess *conn.Session) ([]conn.Tool, error) {
			return sess.ListTools(ctx)
		},
	}
}

// Watch calls fn after every status change of every entry, in order per entry.
// fn runs with the entry's cell locked: it must not block or call the fleet.
func (f *Fleet) Watch(fn func(name string, s Status)) (stop func()) {
	f.watchMu.Lock()
	id := f.nextW
	f.nextW++
	f.watchers[id] = fn
	f.watchMu.Unlock()
	return func() { f.watchMu.Lock(); delete(f.watchers, id); f.watchMu.Unlock() }
}

// Status returns the entry's status cell.
func (f *Fleet) Status(name string) (Status, bool) {
	s := f.get(name)
	if s == nil {
		return Status{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, true
}

// Tools returns the callable tools of a connected entry.
func (f *Fleet) Tools(name string) []conn.Tool {
	s := f.get(name)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return nil
	}
	return s.cur.tools
}

// Session returns the live session of a connected entry, for the prompt and
// resource surfaces; nil when it is not connected.
func (f *Fleet) Session(name string) *conn.Session {
	s := f.get(name)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil {
		return nil
	}
	return s.cur.sess
}

// Output is the tail of the named server's current process's standard error and
// its pid, for a failure report; with none running, the last process's that
// ended or failed to start; "" and 0 for an HTTP entry or none ever launched.
func (f *Fleet) Output(name string) (stderr string, pid int) {
	s := f.get(name)
	if s == nil {
		return "", 0
	}
	s.mu.Lock()
	inst := s.cur
	if inst == nil {
		inst = s.last
	}
	s.mu.Unlock()
	if inst == nil || inst.proc == nil {
		return "", 0
	}
	if inst.stderr != nil {
		b, _ := inst.stderr.Since(0)
		stderr = string(b)
	}
	return stderr, inst.proc.Pid()
}

// Names returns the listed entries, sorted.
func (f *Fleet) Names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.servers))
	for n := range f.servers {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func (f *Fleet) get(name string) *server {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.servers[name]
}

// Add starts the entry's server and waits for its first connection (bounded by
// StartupTimeout and ctx). A failed start leaves the entry Failed{Stage: start}
// and returns the error; the entry stays listed until Remove.
func (f *Fleet) Add(ctx context.Context, e Entry) error {
	_, err := f.add(ctx, e)
	return err
}

// add is Add, with the server it listed (nil when the entry was refused).
func (f *Fleet) add(ctx context.Context, e Entry) (*server, error) {
	if e.Name == "" || strings.Contains(e.Name, "__") {
		return nil, fmt.Errorf("fleet: invalid server name %q", e.Name)
	}
	if (len(e.Argv) > 0) == (e.HTTP != nil) {
		return nil, fmt.Errorf("fleet: %s: exactly one of Argv and HTTP must be set", e.Name)
	}
	e = withDefaults(e)
	life, cancel := context.WithCancel(context.Background())
	s := &server{f: f, e: e, life: life, cancel: cancel, stopped: make(chan struct{})}
	f.mu.Lock()
	if _, dup := f.servers[e.Name]; dup {
		f.mu.Unlock()
		cancel()
		return nil, fmt.Errorf("fleet: server %q already added", e.Name)
	}
	f.servers[e.Name] = s
	f.mu.Unlock()

	s.set(Status{State: Connecting})
	inst, err := s.start(ctx)
	if err != nil {
		if errors.Is(err, errUnconfirmed) {
			s.set(Status{State: StoppingUnconfirmed, Message: err.Error()})
		} else {
			s.set(Status{State: Failed, Stage: "start", Message: err.Error(), Kind: conn.KindOf(err)})
		}
		close(s.stopped)
		return s, err
	}
	s.connected(inst)
	go s.supervise(inst)
	return s, nil
}

// Register implements Service: Add, whose entry stays listed (Failed) after a
// failed first start, with the remover of that one registration. A refused
// entry (an invalid or taken name) lists nothing and returns no remover.
func (f *Fleet) Register(ctx context.Context, e Entry) (func(context.Context) error, error) {
	s, err := f.add(ctx, e)
	if s == nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		if f.get(e.Name) != s {
			return nil // already gone: the fleet closed, or a remove succeeded
		}
		return f.Remove(ctx, e.Name)
	}, err
}

// Remove stops the entry's server and forgets it. A stop that cannot be
// confirmed leaves the entry listed as StoppingUnconfirmed, holding its process
// tree, so the name cannot be added again; a later Remove retries the stop
// (DH-ADR-CONNECT-3).
func (f *Fleet) Remove(ctx context.Context, name string) error {
	s := f.get(name)
	if s == nil {
		return fmt.Errorf("fleet: no server %q", name)
	}
	if err := s.stop(ctx); err != nil {
		return err
	}
	f.forget(s)
	return nil
}

// Close stops every server; entries whose stop is unconfirmed stay listed, as
// with Remove.
func (f *Fleet) Close(ctx context.Context) error {
	f.mu.Lock()
	all := make([]*server, 0, len(f.servers))
	for _, s := range f.servers {
		all = append(all, s)
	}
	f.mu.Unlock()
	var errs []error
	for _, s := range all {
		if err := s.stop(ctx); err != nil {
			errs = append(errs, err)
			continue
		}
		f.forget(s)
	}
	return errors.Join(errs...)
}

func (f *Fleet) forget(s *server) {
	f.mu.Lock()
	if f.servers[s.e.Name] == s {
		delete(f.servers, s.e.Name)
	}
	f.mu.Unlock()
}

// Call calls a tool on the named server, bounded by the entry's CallTimeout.
func (f *Fleet) Call(ctx context.Context, name, tool string, args json.RawMessage) (conn.Result, error) {
	return f.call(ctx, name, 0, tool, args)
}

// CallAt is Call on the connection whose status Generation is gen: the
// generation is checked and the connection taken under one lock, so a
// connection that replaced it, or a changed listing, refuses the call as
// conn.ServerUnavailable with nothing sent.
func (f *Fleet) CallAt(ctx context.Context, name string, gen int, tool string, args json.RawMessage) (conn.Result, error) {
	return f.call(ctx, name, gen, tool, args)
}

// call is Call bound to generation gen; 0 is whichever connection is current.
func (f *Fleet) call(ctx context.Context, name string, gen int, tool string, args json.RawMessage) (conn.Result, error) {
	s := f.get(name)
	if s == nil {
		return conn.Result{}, &conn.Error{Kind: conn.ServerUnavailable, Message: "no server " + name}
	}
	s.mu.Lock()
	inst, st := s.cur, s.status
	s.mu.Unlock()
	if inst == nil || st.State != Connected {
		return conn.Result{}, &conn.Error{Kind: conn.ServerUnavailable, Message: name + " is " + string(st.State)}
	}
	if gen != 0 && st.Generation != gen {
		return conn.Result{}, &conn.Error{Kind: conn.ServerUnavailable,
			Message: fmt.Sprintf("%s connection %d was replaced (now connection %d)", name, gen, st.Generation)}
	}
	cctx, cancel := context.WithTimeout(ctx, s.e.CallTimeout)
	defer cancel()
	res, err := inst.sess.CallTool(cctx, tool, args)
	if conn.KindOf(err) != conn.ConnectionClosed {
		return res, err
	}
	// The session ended under the call: wait for the supervisor's verdict.
	select {
	case <-inst.decided:
	case <-ctx.Done():
		return res, err
	}
	if inst.restarted {
		return res, &conn.Error{Kind: conn.ServerRestarted, Message: name + " ended during the call and is being restarted", Err: err}
	}
	return res, err
}

type instance struct {
	sess      *conn.Session
	proc      *subprocess.Process // nil for HTTP
	stderr    *subprocess.Collector
	tools     []conn.Tool
	skipped   int
	decided   chan struct{} // closed once restarted is set
	restarted bool

	// listMu serializes re-listings (notification and Resync) from request to
	// publish, so the published listing is from the request that started last.
	listMu sync.Mutex
	// kickMu guards dirty and relisting: a notification sets dirty, and one
	// goroutine (relisting) drains it until no notification is pending.
	kickMu    sync.Mutex
	dirty     bool
	relisting bool
}

type server struct {
	f       *Fleet
	e       Entry
	life    context.Context
	cancel  context.CancelFunc
	stopped chan struct{} // closed when the supervisor has returned

	mu     sync.Mutex
	status Status
	cur    *instance
	// last is the most recent process instance that ended or failed to start,
	// kept so Output can still report its standard error.
	last     *instance
	restarts int
	// orphan is an instance whose cleanup was not confirmed: while it is set no
	// instance starts, and stop retries its cleanup.
	orphan *instance
}

var errUnconfirmed = errors.New("cleanup of the previous instance not confirmed")

// set stores st in the cell and tells the watchers; an equal value is absorbed.
func (s *server) set(st Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setLocked(st)
}

func (s *server) setLocked(st Status) {
	if st == s.status {
		return
	}
	s.status = st
	s.f.watchMu.Lock()
	ws := make([]func(string, Status), 0, len(s.f.watchers))
	for _, w := range s.f.watchers {
		ws = append(ws, w)
	}
	s.f.watchMu.Unlock()
	for _, w := range ws {
		w(s.e.Name, st)
	}
}

// start launches (stdio) or reaches (HTTP) the server and lists its tools. The
// handshake and listing are bounded by StartupTimeout and ctx; the child process
// lives for the entry (s.life), not for the start, and ends through discard.
// A start that fails and cannot confirm its cleanup holds the instance as the
// orphan and returns errUnconfirmed.
func (s *server) start(ctx context.Context) (*instance, error) {
	s.mu.Lock()
	held := s.orphan != nil
	s.mu.Unlock()
	if held {
		return nil, fmt.Errorf("fleet: %s: %w", s.e.Name, errUnconfirmed)
	}
	sctx, cancel := context.WithTimeout(ctx, s.e.StartupTimeout)
	defer cancel()
	inst := &instance{decided: make(chan struct{})}
	spec := conn.Spec{HTTP: s.e.HTTP, Revision: s.e.Revision, MaxPages: s.e.MaxPages, Version: s.f.opts.Version}
	if s.e.HTTP == nil {
		stdio, err := s.launch(s.life, inst)
		if err != nil {
			return nil, err
		}
		spec.Stdio = stdio
	}
	fail := func(err error) (*instance, error) {
		if inst.proc != nil {
			s.mu.Lock()
			s.last = inst
			s.mu.Unlock()
		}
		if !s.release(context.Background(), inst) {
			return nil, fmt.Errorf("%w; %w", err, errUnconfirmed)
		}
		return nil, err
	}
	sess, err := conn.Dial(sctx, spec)
	if err != nil {
		return fail(s.withStderr(inst, fmt.Errorf("fleet: %s: handshake: %w", s.e.Name, err)))
	}
	inst.sess = sess
	tools, err := sess.ListTools(sctx)
	if err != nil {
		return fail(fmt.Errorf("fleet: %s: listing tools: %w", s.e.Name, err))
	}
	for _, t := range tools {
		if t.TaskRequired {
			inst.skipped++
			continue
		}
		inst.tools = append(inst.tools, t)
	}
	return inst, nil
}

// launch starts the child under life: the subprocess watch stops the tree when
// life ends, so it must be the entry's lifetime, never a startup deadline.
func (s *server) launch(life context.Context, inst *instance) (*conn.Stdio, error) {
	plan := s.e.Launch
	if s.e.Prepare != nil {
		l, err := s.e.Prepare(life)
		if err != nil {
			return nil, fmt.Errorf("fleet: %s: sandbox: %w", s.e.Name, err)
		}
		plan = l
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	inst.stderr = subprocess.NewCollector(subprocess.CollectOptions{TailBytes: 4 << 10})
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: s.e.Env, Secrets: s.e.Secrets})
	p, err := subprocess.Start(life, subprocess.Spec{
		Argv: s.e.Argv, Dir: s.e.Dir, Env: env,
		Stdin: inR, Stdout: outW, Stderr: inst.stderr,
		Grace: s.e.CloseTimeout, Launch: plan,
	})
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, fmt.Errorf("fleet: %s: start: %w", s.e.Name, err)
	}
	inst.proc = p
	if s.e.Sent != nil {
		return &conn.Stdio{In: outR, Out: sentWriter{inW, s.e.Sent}}, nil
	}
	return &conn.Stdio{In: outR, Out: inW}, nil
}

// sentWriter tells sent each message it wrote whole.
type sentWriter struct {
	*os.File
	sent func([]byte)
}

func (w sentWriter) Write(b []byte) (int, error) {
	n, err := w.File.Write(b)
	if err == nil {
		w.sent(b)
	}
	return n, err
}

// withStderr adds the tail of the child's standard error to a start failure.
func (s *server) withStderr(inst *instance, err error) error {
	if inst.stderr == nil {
		return err
	}
	if b, _ := inst.stderr.Since(0); len(b) > 0 {
		return fmt.Errorf("%w; stderr: %s", err, strings.TrimSpace(string(b)))
	}
	return err
}

func (s *server) connected(inst *instance) {
	st := Status{State: Connected, Tools: len(inst.tools), Skipped: inst.skipped, Revision: inst.sess.Server().Revision}
	if inst.proc != nil {
		st.Confinement = string(inst.proc.Confinement().State)
	}
	s.mu.Lock()
	s.cur = inst
	st.Generation = int(s.f.gens.Add(1))
	s.setLocked(st)
	s.mu.Unlock()
	inst.sess.OnToolsChanged(func() { s.toolsChanged(inst) })
}

// toolsChanged records a tool-list-changed notification and, unless a drain is
// already running, starts one. The drain re-lists until no notification arrived
// after its last request started, so the final listing is never older than the
// last notification; bursts of notifications coalesce into one more listing.
func (s *server) toolsChanged(inst *instance) {
	inst.kickMu.Lock()
	inst.dirty = true
	if inst.relisting {
		inst.kickMu.Unlock()
		return
	}
	inst.relisting = true
	inst.kickMu.Unlock()
	go func() {
		for {
			inst.kickMu.Lock()
			if !inst.dirty || s.life.Err() != nil {
				inst.dirty, inst.relisting = false, false
				inst.kickMu.Unlock()
				return
			}
			inst.dirty = false
			inst.kickMu.Unlock()
			_ = s.relist(s.life, inst)
		}
	}()
}

// Resync lists the named entry's tools again, as a tool-list-changed
// notification does; a changed listing bumps the status Generation.
func (f *Fleet) Resync(ctx context.Context, name string) error {
	s := f.get(name)
	if s == nil {
		return fmt.Errorf("fleet: no server %q", name)
	}
	s.mu.Lock()
	inst := s.cur
	s.mu.Unlock()
	if inst == nil {
		return &conn.Error{Kind: conn.ServerUnavailable, Message: name + " is not connected"}
	}
	return s.relist(ctx, inst)
}

// relist replaces inst's tool listing; a failed listing keeps the previous one.
// Re-listings of one instance run one at a time (inst.listMu).
func (s *server) relist(ctx context.Context, inst *instance) error {
	inst.listMu.Lock()
	defer inst.listMu.Unlock()
	lctx, cancel := context.WithTimeout(ctx, s.e.StartupTimeout)
	defer cancel()
	listed, err := s.f.listTools(lctx, inst.sess)
	if err != nil {
		return fmt.Errorf("fleet: %s: listing tools: %w", s.e.Name, err)
	}
	var keep []conn.Tool
	skipped := 0
	for _, t := range listed {
		if t.TaskRequired {
			skipped++
			continue
		}
		keep = append(keep, t)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != inst || s.status.State != Connected {
		return nil
	}
	inst.tools, inst.skipped = keep, skipped
	st := s.status
	st.Tools, st.Skipped, st.Generation = len(keep), skipped, int(s.f.gens.Add(1))
	s.setLocked(st)
	return nil
}

// supervise waits for the instance to end and restarts it within the budget.
func (s *server) supervise(inst *instance) {
	defer close(s.stopped)
	for {
		var exited <-chan struct{}
		if inst.proc != nil {
			exited = inst.proc.Exited()
		}
		select {
		case <-s.life.Done():
			close(inst.decided)
			return
		case <-inst.sess.Done():
		case <-exited:
		}
		s.mu.Lock()
		restart := s.life.Err() == nil && s.restarts < s.e.Restart.MaxRestarts
		inst.restarted = restart
		close(inst.decided)
		s.cur = nil
		if inst.proc != nil {
			s.last = inst
		}
		if !restart && s.life.Err() == nil {
			s.setLocked(Status{State: Failed, Stage: "restart", Message: fmt.Sprintf(
				"%s ended; restart budget of %d spent", s.e.Name, s.e.Restart.MaxRestarts)})
		}
		s.mu.Unlock()
		// The ended instance's tree must be gone before a replacement starts.
		if !s.release(context.Background(), inst) {
			return
		}
		if !restart {
			return
		}
		next, ok := s.restart()
		if !ok {
			return
		}
		inst = next
	}
}

// restart spends budget until a start succeeds, the budget runs out or the
// entry is stopped.
func (s *server) restart() (*instance, bool) {
	var lastErr error
	for {
		s.mu.Lock()
		if s.life.Err() != nil {
			s.mu.Unlock()
			return nil, false
		}
		if s.restarts >= s.e.Restart.MaxRestarts {
			s.setLocked(Status{State: Failed, Stage: "restart", Message: fmt.Sprintf(
				"%s: restart budget of %d spent: %v", s.e.Name, s.e.Restart.MaxRestarts, lastErr), Kind: conn.KindOf(lastErr)})
			s.mu.Unlock()
			return nil, false
		}
		s.restarts++
		delay := backoff(s.e.Restart, s.restarts)
		s.setLocked(Status{State: Reconnecting, Attempt: s.restarts, Next: time.Now().Add(delay), Kind: conn.KindOf(lastErr)})
		s.mu.Unlock()

		t := time.NewTimer(delay)
		select {
		case <-s.life.Done():
			t.Stop()
			return nil, false
		case <-t.C:
		}
		inst, err := s.start(s.life)
		if err == nil {
			s.connected(inst)
			return inst, true
		}
		if errors.Is(err, errUnconfirmed) {
			return nil, false
		}
		lastErr = err
	}
}

func backoff(b Budget, attempt int) time.Duration {
	d := b.InitialDelay
	for i := 1; i < attempt && d < b.MaxDelay; i++ {
		d *= 2
	}
	return min(d, b.MaxDelay)
}

// discard ends an instance's session and process tree, bounded by CloseTimeout
// and ctx, and reports whether both ends were confirmed.
func (s *server) discard(ctx context.Context, inst *instance) bool {
	ctx, cancel := context.WithTimeout(ctx, s.e.CloseTimeout)
	defer cancel()
	ok := true
	if inst.sess != nil {
		ok = inst.sess.Close(ctx).Confirmed
	}
	if inst.proc != nil {
		if err := s.f.stopTree(ctx, inst.proc, s.e.CloseTimeout); err != nil {
			ok = false
		}
	}
	return ok
}

// release discards inst; when the cleanup is not confirmed it holds inst as the
// orphan and marks the entry StoppingUnconfirmed, which blocks any replacement
// until a later stop confirms it.
func (s *server) release(ctx context.Context, inst *instance) bool {
	if s.discard(ctx, inst) {
		return true
	}
	s.mu.Lock()
	s.orphan = inst
	s.setLocked(Status{State: StoppingUnconfirmed, Message: s.e.Name + ": the stop of its process tree was not confirmed"})
	s.mu.Unlock()
	return false
}

// stop ends the supervisor and the current instance, or retries the cleanup of
// an orphan; it may be called again after it failed.
func (s *server) stop(ctx context.Context) error {
	s.cancel()
	select {
	case <-s.stopped:
	case <-ctx.Done():
		s.set(Status{State: StoppingUnconfirmed, Message: "the supervisor did not stop: " + ctx.Err().Error()})
		return ctx.Err()
	}
	s.mu.Lock()
	inst := s.cur
	if inst == nil {
		inst = s.orphan
	}
	s.cur, s.orphan = nil, nil
	s.mu.Unlock()
	if inst != nil && !s.release(ctx, inst) {
		return fmt.Errorf("fleet: %s: stop not confirmed", s.e.Name)
	}
	s.set(Status{State: Closed})
	return nil
}

func withDefaults(e Entry) Entry {
	if e.StartupTimeout <= 0 {
		e.StartupTimeout = DefaultStartupTimeout
	}
	if e.CallTimeout <= 0 {
		e.CallTimeout = DefaultCallTimeout
	}
	if e.CloseTimeout <= 0 {
		e.CloseTimeout = DefaultCloseTimeout
	}
	if e.Restart.InitialDelay <= 0 {
		e.Restart.InitialDelay = DefaultInitialDelay
	}
	if e.Restart.MaxDelay <= 0 {
		e.Restart.MaxDelay = DefaultMaxDelay
	}
	return e
}

// ToolError carries an MCP failure across the tool pipeline: a conn.Error
// becomes a tools.Error of the same "mcp/<reason>" code, so the model and the
// log see server-restarted, server-unavailable or tool-error rather than
// tools/failed. Other errors pass unchanged.
func ToolError(err error) error {
	var ce *conn.Error
	if err == nil || !errors.As(err, &ce) {
		return err
	}
	msg := ce.Message
	if !ce.Kind.OutcomeKnown() {
		msg = strings.TrimSpace(msg + " (the call's outcome on the server is unknown)")
	}
	return &tools.Error{Code: tools.Code(ce.Kind), Msg: msg}
}
