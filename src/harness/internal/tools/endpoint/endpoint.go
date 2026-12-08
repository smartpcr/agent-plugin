// Package endpoint is the tools.endpoint component (DH-D-TOOLS-4, C109): the
// host's tool endpoint, through which a script started by a hosting tool calls
// tools back with `dsh tool`. It listens on a Unix socket in a private
// per-instance directory, takes one JSON-RPC request per connection, and binds
// every request to its outer call through an in-memory call token. Every nested
// call enters tools.Service (INV-1); a token is never written anywhere (INV-2).
package endpoint

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
)

// Name is the component's catalogue name.
const Name = "tools.endpoint"

// The defaults of Config (areas/tools.md sec. 6.2).
const (
	DefaultNestedCallsPerMinute = 1024
	DefaultMaxNestedCalls       = 8192
	DefaultMaxPending           = 128
	DefaultMaxParallelNested    = 10
	DefaultMaxNestedValueBytes  = 4 << 20
	DefaultMaxConnections       = 256
	DefaultRequestTimeout       = 10 * time.Second
)

// MaxNestedValueBytesCeiling is the largest MaxNestedValueBytes New accepts. A
// reply is one frame of at most scriptwire.MaxFrameBytes, and it carries the
// value beside the result's text (JSON-escaped, so possibly several times its
// raw size) and the envelope; half the frame is kept for those, so an admitted
// value always fits a frame both ends accept rather than failing as unavailable
// after the nested call has run.
const MaxNestedValueBytesCeiling = scriptwire.MaxFrameBytes / 2

// Over MaxConnections, at most MaxRefusals more connections are read, each
// within RefusalTimeout, to answer limit; any further one is closed unread.
const (
	MaxRefusals    = 8
	RefusalTimeout = 2 * time.Second
)

// Config is the endpoint's bounds; a zero field takes its default.
type Config struct {
	// NestedCallsPerMinute bounds the nested calls one outer call admits in any
	// minute.
	NestedCallsPerMinute int `json:"nestedCallsPerMinute,omitempty"`
	// MaxNestedCalls bounds the nested calls of one outer call.
	MaxNestedCalls int `json:"maxNestedCalls,omitempty"`
	// MaxPending bounds one outer call's nested calls admitted and not settled.
	MaxPending int `json:"maxPending,omitempty"`
	// MaxParallelNested bounds one outer call's nested bodies that overlap.
	MaxParallelNested int `json:"maxParallelNested,omitempty"`
	// MaxNestedValueBytes bounds the encoded value a reply carries; it may not
	// exceed MaxNestedValueBytesCeiling.
	MaxNestedValueBytes int `json:"maxNestedValueBytes,omitempty"`
	// MaxConnections bounds the connections served at once.
	MaxConnections int `json:"maxConnections,omitempty"`
	// RequestTimeout bounds the time to read a connection's request.
	RequestTimeout time.Duration `json:"requestTimeout,omitempty"`
	// Dir is the socket's directory, for tests; "" is a fresh private directory
	// under $XDG_RUNTIME_DIR or the system temporary directory.
	Dir string `json:"-"`
}

func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.NestedCallsPerMinute, DefaultNestedCallsPerMinute)
	def(&c.MaxNestedCalls, DefaultMaxNestedCalls)
	def(&c.MaxPending, DefaultMaxPending)
	def(&c.MaxParallelNested, DefaultMaxParallelNested)
	def(&c.MaxNestedValueBytes, DefaultMaxNestedValueBytes)
	def(&c.MaxConnections, DefaultMaxConnections)
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	return c
}

func (c Config) validate() error {
	if c.MaxNestedValueBytes > MaxNestedValueBytesCeiling {
		return fmt.Errorf("tools endpoint: maxNestedValueBytes %d is over the %d-byte ceiling (half of the %d-byte reply frame)",
			c.MaxNestedValueBytes, MaxNestedValueBytesCeiling, scriptwire.MaxFrameBytes)
	}
	return nil
}

// Endpoint is one host's tool endpoint and its token table. It is the
// tools.ScriptHost the registry mints tokens through.
type Endpoint struct {
	svc      tools.Service
	cfg      Config
	dir      string
	owned    bool // dir was created here and is removed on Close
	address  string
	ln       net.Listener
	conns    chan struct{}
	overflow chan struct{}
	ctx      context.Context
	stop     context.CancelFunc
	wg       sync.WaitGroup

	mu     sync.Mutex
	leases map[string]*lease
}

// New listens on a fresh socket and serves until Close. Nested calls enter svc.
func New(svc tools.Service, cfg Config) (*Endpoint, error) {
	cfg = cfg.withDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	dir, owned := cfg.Dir, false
	if dir == "" {
		base := os.Getenv("XDG_RUNTIME_DIR")
		if base == "" {
			base = os.TempDir()
		}
		d, err := os.MkdirTemp(base, "dsh-")
		if err != nil {
			return nil, fmt.Errorf("tools endpoint: %w", err)
		}
		dir, owned = d, true
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("tools endpoint: %w", err)
	}
	address := filepath.Join(dir, "t.sock")
	ln, err := net.Listen("unix", address)
	if err != nil {
		if owned {
			_ = os.RemoveAll(dir)
		}
		return nil, fmt.Errorf("tools endpoint: %w", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	e := &Endpoint{svc: svc, cfg: cfg, dir: dir, owned: owned, address: address, ln: ln,
		conns: make(chan struct{}, cfg.MaxConnections), overflow: make(chan struct{}, MaxRefusals),
		ctx: ctx, stop: stop, leases: map[string]*lease{}}
	e.wg.Add(1)
	go e.accept()
	return e, nil
}

// Address is the socket path, the value of DSH_TOOL_ENDPOINT.
func (e *Endpoint) Address() string { return e.address }

// Dir is the socket's directory (tools.ScriptHost).
func (e *Endpoint) Dir() string { return e.dir }

// Limits is the bounds in force (tools.ScriptHost).
func (e *Endpoint) Limits() tools.ScriptLimits {
	c := e.cfg
	return tools.ScriptLimits{NestedCallsPerMinute: c.NestedCallsPerMinute, MaxNestedCalls: c.MaxNestedCalls,
		MaxPending: c.MaxPending, MaxParallelNested: c.MaxParallelNested, MaxNestedValueBytes: c.MaxNestedValueBytes,
		MaxConnections: c.MaxConnections, RequestTimeout: c.RequestTimeout}
}

// Open mints the token of grant g (tools.ScriptHost): 32 bytes of the system
// generator, held only in this table.
func (e *Endpoint) Open(g tools.ScriptGrant) (tools.ScriptLease, error) {
	if g.View == nil || g.Log == nil || g.CallID == "" {
		return nil, &tools.Error{Code: tools.CodeEndpointUnavailable, Tool: g.Tool, Msg: "a grant needs its outer call, step view and log"}
	}
	if e.ctx.Err() != nil {
		return nil, &tools.Error{Code: tools.CodeEndpointUnavailable, Tool: g.Tool, Msg: "the tool endpoint is closed"}
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, &tools.Error{Code: tools.CodeEndpointUnavailable, Tool: g.Tool, Msg: "no token: " + err.Error()}
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	parent := g.Ctx
	if parent == nil {
		parent = context.Background()
	}
	// A job-form grant's lease follows its call until Detach cuts it loose; any
	// other lease ends with its call.
	var ctx context.Context
	var cancel context.CancelFunc
	unhook := func() bool { return false }
	if g.Hosting == tools.HostsJob {
		ctx, cancel = context.WithCancel(context.WithoutCancel(parent))
		unhook = context.AfterFunc(parent, cancel)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	l := &lease{e: e, token: token, grant: g, ctx: ctx, cancel: cancel, unhook: unhook, view: g.View}
	e.mu.Lock()
	e.leases[token] = l
	e.mu.Unlock()
	return l, nil
}

// lookup is the live lease of token, nil for none.
func (e *Endpoint) lookup(token string) *lease {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.leases[token]
}

// Tokens is how many tokens are live, for diagnostics; never their values.
func (e *Endpoint) Tokens() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.leases)
}

// Close stops listening, revokes every token, waits for the connections, and
// removes the directory it created.
func (e *Endpoint) Close() error {
	e.stop()
	err := e.ln.Close()
	e.mu.Lock()
	ls := make([]*lease, 0, len(e.leases))
	for _, l := range e.leases {
		ls = append(ls, l)
	}
	e.mu.Unlock()
	for _, l := range ls {
		l.Revoke()
	}
	e.wg.Wait()
	if e.owned {
		_ = os.RemoveAll(e.dir)
	}
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	return err
}

// lease is one live token: its grant, and the bounds of its outer call.
type lease struct {
	e      *Endpoint
	token  string
	grant  tools.ScriptGrant
	ctx    context.Context
	cancel context.CancelFunc
	// unhook detaches ctx from the outer call's context (job-form grants only).
	unhook func() bool
	// sched admits nested bodies in arrival order: one starts when fewer than
	// MaxParallelNested run, and it conflicts with none running and none
	// waiting ahead of it (the batch scheduler's Overlap.Conflicts).
	sched   sync.Mutex
	running []*slot
	waiting []*slot

	mu      sync.Mutex
	revoked bool
	// view is the step view nested calls resolve against: the grant's, or the
	// lease's own once Detach resolved it (owned, released on Revoke).
	view     tools.StepView
	owned    bool
	detached bool
	total    int
	pending  int
	recent   []time.Time // admissions of the last minute
	seq      int
	wg       sync.WaitGroup
}

func (l *lease) Env() []string {
	return []string{tools.EnvEndpoint + "=" + l.e.address, tools.EnvToken + "=" + l.token}
}

// stepView is the view the lease's nested calls resolve against.
func (l *lease) stepView() tools.StepView {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.view
}

// Detach cuts a job-form lease loose from its outer call (tools.ScriptJobLease):
// it lives until Revoke, and its nested calls resolve against a view of its
// own, resolved now for the grant's target, the call's view ending with its
// step. A lease of any other grant, one already revoked, or one whose call has
// ended is refused.
func (l *lease) Detach() error {
	if l.grant.Hosting != tools.HostsJob {
		return &tools.Error{Code: tools.CodeEndpointUnavailable, Tool: l.grant.Tool, Msg: "only a job-form call's token may outlive its call"}
	}
	l.mu.Lock()
	revoked, detached := l.revoked, l.detached
	l.mu.Unlock()
	if revoked {
		return &tools.Error{Code: tools.CodeTokenRejected, Tool: l.grant.Tool, Msg: "the call's script token was revoked"}
	}
	if detached {
		return nil
	}
	if !l.unhook() || l.ctx.Err() != nil {
		return &tools.Error{Code: tools.CodeTokenRejected, Tool: l.grant.Tool, Msg: "the call ended before its token was handed to a job"}
	}
	v, err := l.e.svc.Resolve(l.ctx, l.grant.View.Target())
	if err != nil {
		l.cancel()
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revoked {
		v.Release()
		return &tools.Error{Code: tools.CodeTokenRejected, Tool: l.grant.Tool, Msg: "the call's script token was revoked"}
	}
	l.view, l.owned, l.detached = v, true, true
	return nil
}

// Revoke deletes the token, cancels the nested calls in flight and waits until
// they settled.
func (l *lease) Revoke() {
	l.e.mu.Lock()
	if l.e.leases[l.token] == l {
		delete(l.e.leases, l.token)
	}
	l.e.mu.Unlock()
	l.mu.Lock()
	l.revoked = true
	l.mu.Unlock()
	l.cancel()
	l.wg.Wait()
	l.mu.Lock()
	v, owned := l.view, l.owned
	l.owned = false
	l.mu.Unlock()
	if owned {
		v.Release()
	}
}

// admit counts one nested call against the bounds, or names the bound that
// refuses it; ok false with no bound means the token was revoked.
func (l *lease) admit(now time.Time) (id string, bound string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revoked {
		return "", "", false
	}
	cut := now.Add(-time.Minute)
	i := 0
	for i < len(l.recent) && !l.recent[i].After(cut) {
		i++
	}
	l.recent = l.recent[i:]
	cfg := l.e.cfg
	switch {
	case l.total >= cfg.MaxNestedCalls:
		return "", "maxNestedCalls", false
	case l.pending >= cfg.MaxPending:
		return "", "maxPending", false
	case len(l.recent) >= cfg.NestedCallsPerMinute:
		return "", "nestedCallsPerMinute", false
	}
	l.total++
	l.pending++
	l.seq++
	l.recent = append(l.recent, now)
	l.wg.Add(1)
	return fmt.Sprintf("%s:sub:%d", l.grant.CallID, l.seq), "", true
}

func (l *lease) done() {
	l.mu.Lock()
	l.pending--
	l.mu.Unlock()
	l.wg.Done()
}

// slot is one nested body, waiting or running.
type slot struct {
	ov    tools.Overlap
	ready chan struct{}
}

// schedule waits until the nested call of overlap ov may start. The returned
// release ends it.
func (l *lease) schedule(ctx context.Context, ov tools.Overlap) (func(), error) {
	s := &slot{ov: ov, ready: make(chan struct{})}
	l.sched.Lock()
	l.waiting = append(l.waiting, s)
	l.admitWaiting()
	l.sched.Unlock()
	select {
	case <-s.ready:
	case <-ctx.Done():
		l.sched.Lock()
		started := !slices.Contains(l.waiting, s)
		l.waiting = slices.DeleteFunc(l.waiting, func(w *slot) bool { return w == s })
		if !started {
			l.admitWaiting()
			l.sched.Unlock()
			return nil, context.Cause(ctx)
		}
		l.sched.Unlock()
	}
	return func() {
		l.sched.Lock()
		l.running = slices.DeleteFunc(l.running, func(r *slot) bool { return r == s })
		l.admitWaiting()
		l.sched.Unlock()
	}, nil
}

// admitWaiting starts every waiting slot that may start, in order; a slot that
// may not start holds back each later one it conflicts with, so a barrier is
// never overtaken. Callers hold sched.
func (l *lease) admitWaiting() {
	var ahead []tools.Overlap
	kept := l.waiting[:0]
	for _, w := range l.waiting {
		ok := len(l.running) < l.e.cfg.MaxParallelNested
		for _, r := range l.running {
			ok = ok && !w.ov.Conflicts(r.ov)
		}
		for _, o := range ahead {
			ok = ok && !w.ov.Conflicts(o)
		}
		if ok {
			l.running = append(l.running, w)
			close(w.ready)
			continue
		}
		ahead = append(ahead, w.ov)
		kept = append(kept, w)
	}
	clear(l.waiting[len(kept):])
	l.waiting = kept
}
