// Package sdkserver is the SDK carrier, component wire.sdk (DH-D-SDK-4, C49): it
// serves the client requests of src/sdk/protocol version 1 over one jsonrpc
// connection per client. A connection owns the sessions it created or resumed;
// it drives only those, and reads any stored session's history.
//
// This file is the session methods; forward.go and runs.go are the scoped event
// forwarder and the run results (DH-D-SDK-5); answer.go is the approval and
// question answerer and the user's time zone (DH-D-SDK-6, U-K2-5); clienttools.go
// is the client-declared tools (DH-D-SDK-7).
package sdkserver

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The history page bounds (sdk-acp-typert.md §6.2, session/history).
const (
	DefaultHistoryLimit = 500
	MaxHistoryLimit     = 5000
)

// Workdir is the working-directory service a connection reads and moves a
// session's directory through; *workdir.Service is one.
type Workdir interface {
	Ensure(ctx context.Context, id session.ID) (workdir.WorkingDirectory, error)
	Change(ctx context.Context, id session.ID, path string) (workdir.WorkingDirectory, error)
}

// Routes lists the model routes a selection may name; *llm.Runtime is one.
type Routes interface {
	Routes() []vocab.RouteID
}

// Permissions selects a session's permission preset (A17); *permission.Service
// is one.
type Permissions interface {
	Lookup(name string) (permission.Preset, bool)
	Set(ctx context.Context, ag agent.Ref, name string, by approval.By) (permission.Preset, error)
}

// The reasons this carrier adds to its owners'.
const (
	// ReasonPermissionUnavailable is a permissionMode on a host that serves no
	// permission presets.
	ReasonPermissionUnavailable = "permission/unavailable"
	// ReasonUnknownPreset is a permissionMode the preset table does not hold.
	ReasonUnknownPreset = "permission/unknown-preset"
)

// Options are what a Server serves with.
type Options struct {
	// Owner is the context every connection's fiber is applied under; the agents
	// a connection creates are owned by its fiber. Required.
	Owner *cordis.Context
	// Agents creates and resumes the agents; required.
	Agents agent.Registry
	// Sessions reads stored sessions for history and resume; required.
	Sessions session.Service
	// Query lists stored sessions for session/list; nil lists none.
	Query *query.Service
	// Workdir serves the working-directory methods; nil answers get from the
	// session header and refuses set with workdir/unavailable.
	Workdir Workdir
	// Routes validates a requested route by exact id; nil accepts any.
	Routes Routes
	// Catalogue returns the model catalogue (C87) a requested route is validated
	// against: when it returns one, model.provider must be one of its ids byte
	// for byte (llm/unknown-route otherwise, with no fallback; H-2) and the
	// selection is that entry's route and model. nil, or a nil result, validates
	// against Routes alone. It is called on every request, so a catalogue
	// provided or replaced after the server started is the one used.
	Catalogue func() *llm.Catalogue
	// Attachments returns the attachment store inline image blocks are admitted
	// into (C88, H-3): each is decoded, admitted by attachments.AdmitImage and
	// stored once before the message is sent. nil, or a nil result, refuses an
	// image block with sdk/invalid-content and initialize reports no images.
	// With a catalogue, the images of one prompt are also held to the image
	// budget of the session's model entry (llm.ImageBudget): an entry with no
	// images block accepts none, and more images than MaxImages, or an admitted
	// image over MaxBytes, is sdk/invalid-content; admission downscales to
	// MaxEdge. Nothing is stored for a refused prompt.
	Attachments func() *attachments.Store
	// Permissions applies a requested permissionMode; nil refuses one with
	// permission/unavailable. A create or resume without one keeps the
	// session's preset (a fresh session's is the table's default).
	Permissions Permissions
	// PermissionsFrom, when Permissions is nil, is asked on each request for
	// the presets service, so one loaded after the server (permission.presets
	// injects the approval service its carrier provides) is the one a request
	// sees; it returns nil while none is loaded.
	PermissionsFrom func() Permissions
	// Presets returns the agent preset registry each created or resumed session is
	// bound to (presetSetup); nil, or a nil result, binds none.
	Presets func() *agentpreset.Registry
	// Interactions is the interaction registry the server answers approvals and
	// questions on, as channel sdk (answer.go); nil answers none.
	Interactions human.Registry
	// OnAnswerError, when set, receives each reply to approval/request or
	// question/ask that failed: sdk/invalid-answer, a client error or a lost
	// transport.
	OnAnswerError func(id human.ID, err error)
	// ClientTools accepts the tools a client declares in initialize
	// (clienttools.go); off, initialize reports clientTools false and ignores
	// them. Off in every shipped profile.
	ClientTools bool
	// Tools returns the tool service client tools are registered in; nil, or a
	// nil result, offers none.
	Tools func() tools.Service
	// Ready is closed when boot reports the tree ready; initialize waits for it.
	// nil is ready.
	Ready <-chan struct{}
	// Info names the host in initialize's serverInfo.
	Info protocol.Implementation
	// Limits are the frame bounds initialize reports.
	Limits protocol.Limits
}

// Server serves the SDK protocol to any number of connections.
type Server struct {
	o Options

	mu sync.Mutex
	// held is which connection owns each session this server drives.
	held  map[session.ID]*Conn
	conns int
	// open is the connections not closed; carried is the sessions a due
	// schedule activated that no connection has taken (activate.go).
	open    map[*Conn]struct{}
	carried map[session.ID]*carried
}

// New is a Server with o.
func New(o Options) (*Server, error) {
	if o.Owner == nil || o.Agents == nil || o.Sessions == nil {
		return nil, errors.New("sdkserver: Owner, Agents and Sessions are required")
	}
	s := &Server{o: o, held: map[session.ID]*Conn{}, open: map[*Conn]struct{}{}, carried: map[session.ID]*carried{}}
	if o.Interactions != nil {
		// One registration per channel; it leaves with Owner.
		if _, err := o.Interactions.RegisterAnswerer(o.Owner, ChannelSDK, answerer{s: s}); err != nil {
			return nil, fmt.Errorf("sdkserver: register the sdk answerer: %w", err)
		}
		if _, err := agent.Created.On(o.Owner, s.bindSubagent); err != nil {
			return nil, fmt.Errorf("sdkserver: listen for subagents: %w", err)
		}
	}
	return s, nil
}

// Conn is one client connection's state: the gate, the defaults initialize
// gave, and the table of the sessions it owns.
type Conn struct {
	s       *Server
	name    string
	fiber   *cordis.Fiber
	owner   *cordis.Context
	methods map[string]jsonrpc.Handler

	mu       sync.Mutex
	client   protocol.Implementation
	defaults protocol.Defaults
	caps     protocol.ClientCapabilities
	// declared is the client's tools initialize accepted (clienttools.go).
	declared []*tools.Declaration
	// zone is initialize's timeZone; zones the session/create overrides.
	zone  string
	zones map[session.ID]string
	owned map[session.ID]agent.Handle
	// models is what this connection selected for each owned session: its
	// creation selection and the catalogue id last chosen (imageBudget).
	models map[session.ID]sessionModel
	closed bool
	// gone is closed when Close has disposed every owned agent.
	gone chan struct{}
	// out is where notifications go, nil until Attach; fwd is the forwarder of
	// each session reported to it (forward.go).
	out Notifier
	fwd map[session.ID]*forwarder
}

// Connect opens a connection: its fiber under Options.Owner and its method table,
// gated by initialize. Close it when the transport ends.
func (s *Server) Connect() (*Conn, error) {
	s.mu.Lock()
	s.conns++
	name := "sdk.conn." + strconv.Itoa(s.conns)
	s.mu.Unlock()
	c := &Conn{s: s, name: name, owned: map[session.ID]agent.Handle{}, zones: map[session.ID]string{}, models: map[session.ID]sessionModel{}, gone: make(chan struct{})}
	f, err := s.o.Owner.Apply(name, func(ctx *cordis.Context) error { c.owner = ctx; return nil })
	if err != nil {
		return nil, fmt.Errorf("sdkserver: open the connection fiber: %w", err)
	}
	if err := f.Wait(); err != nil {
		f.Dispose()
		return nil, fmt.Errorf("sdkserver: open the connection fiber: %w", err)
	}
	c.fiber = f
	s.mu.Lock()
	s.open[c] = struct{}{}
	s.mu.Unlock()
	m, err := protocol.Register(protocol.Requests(protocol.FromClient),
		protocol.Handle(protocol.InitializeMethod, c.initialize),
		protocol.Handle("session/create", c.create),
		protocol.Handle("session/resume", c.resume),
		protocol.Handle("session/list", c.list),
		protocol.Handle("session/prompt", c.prompt),
		protocol.Handle("session/query", c.query),
		protocol.Handle("session/wait", c.wait),
		protocol.Handle("session/cancel", c.cancel),
		protocol.Handle("session/close", c.closeSession),
		c.historyRegistration(),
		protocol.Handle("session/model/set", c.setModel),
		protocol.Handle("session/working-directory/get", c.getWorkdir),
		protocol.Handle("session/working-directory/set", c.setWorkdir),
		protocol.Handle("shutdown", c.shutdown),
	)
	if err != nil {
		s.forget(c)
		f.Dispose()
		return nil, err
	}
	c.methods = protocol.NewGate(m).Methods()
	return c, nil
}

// Serve connects and serves one client over r and w until the transport ends,
// then closes the connection. o.Methods is replaced by the connection's. The
// peer ending its input (EOF) or ctx ending is a clean end and returns the
// close's error alone; any other end (a failed read or write, a stalled writer,
// an oversized line) is returned joined with it.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer, o jsonrpc.Options) error {
	c, err := s.Connect()
	if err != nil {
		return err
	}
	return c.Serve(ctx, r, w, o)
}

// Serve is Server.Serve on a connection already made: it attaches the transport
// (which carries host requests and their rejections, answer.go) and serves the
// client until the transport ends, then closes c.
func (c *Conn) Serve(ctx context.Context, r io.Reader, w io.Writer, o jsonrpc.Options) error {
	rd := &watchedReader{r: r}
	wr := &watchedWriter{w: w}
	o.Methods = c.Methods()
	if onError := o.OnError; onError != nil {
		o.OnError = func(err error) { c.OnFault(err); onError(err) }
	} else {
		o.OnError = c.OnFault
	}
	// Attached before the codec can dispatch, so no session misses a forwarder.
	out := &deferred{ready: make(chan struct{}), w: &lineWriter{w: wr}, max: o.MaxFrameBytes, stall: o.WriteStall}
	if out.max <= 0 {
		out.max = jsonrpc.DefaultMaxLineBytes
	}
	if out.stall <= 0 {
		out.stall = jsonrpc.DefaultWriteStall
	}
	if err := c.Attach(out); err != nil {
		return errors.Join(err, c.Close(context.WithoutCancel(ctx)))
	}
	conn := jsonrpc.Serve(ctx, rd, out.w, o)
	out.set(conn)
	<-conn.Done()
	var ended error
	if ctx.Err() == nil && !(errors.Is(rd.failed(), io.EOF) && wr.failed() == nil && jsonrpc.HasReason(conn.Err(), jsonrpc.ReasonClosed)) {
		ended = fmt.Errorf("sdkserver: the transport failed: %w", errors.Join(conn.Err(), ignoreEOF(rd.failed()), wr.failed()))
	}
	if err := out.failure(); err != nil {
		ended = fmt.Errorf("sdkserver: forwarding failed, the transport was closed: %w", err)
	}
	return errors.Join(ended, c.Close(context.WithoutCancel(ctx)))
}

// firstErr keeps the first error it is given.
type firstErr struct {
	mu  sync.Mutex
	err error
}

func (f *firstErr) keep(err error) error {
	if err != nil {
		f.mu.Lock()
		if f.err == nil {
			f.err = err
		}
		f.mu.Unlock()
	}
	return err
}

func (f *firstErr) failed() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// watchedReader and watchedWriter keep their transport's first error.
type watchedReader struct {
	r io.Reader
	firstErr
}

func (w *watchedReader) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	return n, w.keep(err)
}

type watchedWriter struct {
	w io.Writer
	firstErr
}

func (w *watchedWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	return n, w.keep(err)
}

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// Methods is the connection's gated method table, for jsonrpc.Options.Methods.
func (c *Conn) Methods() map[string]jsonrpc.Handler { return c.methods }

// Close disposes every agent the connection owns (the sessions stay stored and
// resumable) and its fiber. It is idempotent.
func (c *Conn) Close(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	owned := c.owned
	c.owned = map[session.ID]agent.Handle{}
	c.zones = map[session.ID]string{}
	c.models = map[session.ID]sessionModel{}
	c.mu.Unlock()
	c.s.forget(c)
	errs := []error{c.stopForwarders(ctx)}
	for _, id := range slices.Sorted(maps.Keys(owned)) {
		errs = append(errs, owned[id].Dispose(ctx))
		c.s.release(id, c)
	}
	close(c.gone)
	c.fiber.Dispose()
	return errors.Join(errs...)
}

// Owned is the ids of the sessions the connection owns, sorted.
func (c *Conn) Owned() []session.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.owned))
}

// Tree is root and the live agents descended from it (subagents whose header
// names a creator in the tree), root first: what the connection drives and, from
// DH-D-SDK-5, what it is told about.
func (c *Conn) Tree(root session.ID) []agent.Agent {
	a, ok := c.agent(root)
	if !ok {
		return nil
	}
	tree := []agent.Agent{a}
	in := map[string]bool{string(root): true}
	all := c.s.o.Agents.List()
	for grew := true; grew; {
		grew = false
		for _, x := range all {
			h := x.Session().Header()
			if h.Origin == "subagent" && in[h.Creator] && !in[h.ID] {
				in[h.ID], grew = true, true
				tree = append(tree, x)
			}
		}
	}
	return tree
}

// agent is the live agent of a session this connection owns.
func (c *Conn) agent(id session.ID) (agent.Agent, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.owned[id]
	if !ok {
		return nil, false
	}
	return h.Agent(), true
}

// driven is the agent of a session this connection owns, or sdk/session-not-owned.
func (c *Conn) driven(id string) (agent.Agent, error) {
	if a, ok := c.agent(session.ID(id)); ok {
		return a, nil
	}
	return nil, fail(protocol.ReasonSessionNotOwned, fmt.Sprintf("session %q is not owned by this connection; create or resume it first", id))
}

// claim records that c owns id; it fails with session/owned when another
// connection does.
func (s *Server) claim(id session.ID, c *Conn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.held[id]; ok && o != c {
		return fail(string(store.CodeOwned), fmt.Sprintf("session %q is owned by another connection of this host", id))
	}
	s.held[id] = c
	return nil
}

// forget drops c from the open connections.
func (s *Server) forget(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.open, c)
}

// release drops c's claim on id.
func (s *Server) release(id session.ID, c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[id] == c {
		delete(s.held, id)
	}
}

// ------------------------------------------------------------------ lifecycle

func (c *Conn) initialize(ctx context.Context, p protocol.InitializeParams) (protocol.InitializeResult, error) {
	v, err := protocol.Negotiate(p.ProtocolVersions, []int{protocol.Version})
	if err != nil {
		return protocol.InitializeResult{}, err
	}
	if err := checkZone("timeZone", p.TimeZone); err != nil {
		return protocol.InitializeResult{}, err
	}
	if r := c.s.o.Ready; r != nil {
		select {
		case <-r:
		case <-ctx.Done():
			return protocol.InitializeResult{}, ctx.Err()
		}
	}
	declared, err := c.declareClientTools(p.Capabilities.Tools)
	if err != nil {
		return protocol.InitializeResult{}, err
	}
	c.mu.Lock()
	c.client = p.ClientInfo
	c.caps = p.Capabilities
	c.declared = declared
	c.zone = p.TimeZone
	if p.Defaults != nil {
		c.defaults = *p.Defaults
	}
	c.mu.Unlock()
	// Inline images are offered when an attachment store is mounted (H-3): the
	// capability is the host's, and each prompt is still held to its session
	// model's image budget (admit). Client tools are offered when the switch is
	// on and a tool service is mounted (clienttools.go). Commands are a later
	// stage.
	limits := c.s.o.Limits
	images := c.s.attachments() != nil
	if images {
		limits.MaxInlineBytes = c.s.inlineLimit()
	}
	return protocol.InitializeResult{
		ProtocolVersion: v,
		ServerInfo:      c.s.o.Info,
		Capabilities:    protocol.HostCapabilities{Images: images, Commands: []string{}, ClientTools: c.s.toolService() != nil},
		Limits:          limits,
	}, nil
}

func (c *Conn) create(ctx context.Context, p protocol.SessionCreateParams) (protocol.SessionCreateResult, error) {
	d := c.defaultsOf()
	route := p.Model
	if route == nil {
		route = d.Model
	}
	sel, err := c.s.selection(route)
	if err != nil {
		return protocol.SessionCreateResult{}, err
	}
	mode := orElse(p.PermissionMode, d.PermissionMode)
	if err := c.s.knownPreset(mode); err != nil {
		return protocol.SessionCreateResult{}, err
	}
	if err := checkZone("timeZone", p.TimeZone); err != nil {
		return protocol.SessionCreateResult{}, err
	}
	id := session.ID(p.SessionID)
	if id == "" {
		id = newID()
	}
	if err := c.s.claim(id, c); err != nil {
		return protocol.SessionCreateResult{}, err
	}
	preset := c.s.presetID(orElse(p.AgentPreset, d.AgentPreset))
	h, err := c.s.o.Agents.Create(c.owner, agent.CreateOptions{
		Session: id, Preset: preset, Cwd: orElse(p.Cwd, d.Cwd), Model: sel,
		Setup: c.s.presetSetup(ctx, preset, agentpreset.CauseCreate),
	})
	if err != nil {
		c.s.release(id, c)
		return protocol.SessionCreateResult{}, wire(err)
	}
	// The preset is in force before the session is filed in c.owned: until then
	// no drive method of this connection reaches it, and no other owner can.
	if err := c.applyPreset(ctx, h.Agent(), mode); err != nil {
		c.s.release(id, c)
		return protocol.SessionCreateResult{}, errors.Join(err, h.Dispose(ctx))
	}
	a, err := c.adopt(ctx, id, h)
	if err != nil {
		return protocol.SessionCreateResult{}, err
	}
	c.created(id, sel, route)
	// A create that fails after adopt closes the session: the client may never
	// have learned its id, so nothing could close, drive or resume it.
	if err := c.bind(a); err != nil {
		return protocol.SessionCreateResult{}, errors.Join(err, c.drop(ctx, id))
	}
	if p.TimeZone != "" {
		c.mu.Lock()
		c.zones[id] = p.TimeZone
		c.mu.Unlock()
	}
	cwd, err := c.cwdOf(ctx, a)
	if err != nil {
		return protocol.SessionCreateResult{}, errors.Join(err, c.drop(ctx, id))
	}
	last := lastSeq(a.Session())
	c.follow(a.Session(), event.Offset(last+1))
	return protocol.SessionCreateResult{SessionID: string(id), Cwd: cwd, LastSeq: last}, nil
}

func (c *Conn) resume(ctx context.Context, p protocol.SessionResumeParams) (protocol.SessionResumeResult, error) {
	id := session.ID(p.SessionID)
	sel, err := c.s.selection(p.Model)
	if err != nil {
		return protocol.SessionResumeResult{}, err
	}
	if res, ok, err := c.resumeCarried(ctx, id, sel, p); ok {
		return res, err
	}
	if err := c.s.knownPreset(p.PermissionMode); err != nil {
		return protocol.SessionResumeResult{}, err
	}
	if a, ok := c.agent(id); ok {
		// Idempotent for a session this connection already owns. A model is
		// selected as session/model/set does, before the preset, so a refused
		// model leaves the session unchanged; a preset that fails to apply
		// closes it.
		if p.Model != nil {
			if _, err := agent.SelectModel(ctx, a, sel); err != nil {
				return protocol.SessionResumeResult{}, wire(err)
			}
			c.chose(id, p.Model)
		}
		if err := c.applyPreset(ctx, a, p.PermissionMode); err != nil {
			return protocol.SessionResumeResult{}, errors.Join(err, c.drop(ctx, id))
		}
		return c.resumed(ctx, a, false)
	}
	if err := c.s.claim(id, c); err != nil {
		return protocol.SessionResumeResult{}, err
	}
	a, err := c.resumeClaimed(ctx, id, sel, p.PermissionMode)
	if err != nil {
		c.s.release(id, c)
		return protocol.SessionResumeResult{}, err
	}
	c.created(id, sel, p.Model)
	rep, _ := agent.OpenReport(a)
	// As on create, a resume that fails after filing the session closes it. The
	// binding is new: nothing answered on another connection carries over.
	if err := c.bind(a); err != nil {
		return protocol.SessionResumeResult{}, errors.Join(err, c.drop(ctx, id))
	}
	res, err := c.resumed(ctx, a, rep.Interrupted)
	if err != nil {
		return protocol.SessionResumeResult{}, errors.Join(err, c.drop(ctx, id))
	}
	return res, nil
}

// knownPreset refuses a permissionMode the host cannot apply before any work;
// "" is none.
func (s *Server) knownPreset(name string) error {
	if name == "" {
		return nil
	}
	p := s.permissions()
	if p == nil {
		return fail(ReasonPermissionUnavailable, fmt.Sprintf("permissionMode %q: this host serves no permission presets", name))
	}
	if _, ok := p.Lookup(name); !ok {
		return fail(ReasonUnknownPreset, fmt.Sprintf("permissionMode %q is not a permission preset", name))
	}
	return nil
}

// applyPreset switches a's session to the permission preset name; "" keeps the
// session's. The caller closes an agent whose switch failed, so no session runs
// under a preset other than the one requested.
func (c *Conn) applyPreset(ctx context.Context, a agent.Agent, name string) error {
	if name == "" {
		return nil
	}
	p := c.s.permissions()
	if p == nil {
		return fail(ReasonPermissionUnavailable, fmt.Sprintf("permissionMode %q: this host serves no permission presets", name))
	}
	_, err := p.Set(ctx, a.Ref(), name, approval.By{Principal: c.by(), Channel: "sdk"})
	return wire(err)
}

// permissions is the presets service a request uses: Options.Permissions,
// else the one PermissionsFrom finds; nil when there is none.
func (s *Server) permissions() Permissions {
	if s.o.Permissions != nil {
		return s.o.Permissions
	}
	if s.o.PermissionsFrom != nil {
		return s.o.PermissionsFrom()
	}
	return nil
}

// drop disposes the owned session id and releases c's claim.
func (c *Conn) drop(ctx context.Context, id session.ID) error {
	c.mu.Lock()
	h, ok := c.owned[id]
	delete(c.owned, id)
	delete(c.zones, id)
	delete(c.models, id)
	c.mu.Unlock()
	if !ok {
		return nil
	}
	defer c.s.release(id, c)
	_, err := c.unfollow(ctx, id)
	return errors.Join(err, h.Dispose(ctx))
}

// resumeClaimed resumes id, which c has claimed, under the preset mode: a session
// another writer holds live, in this process or another, is session/owned. As on
// create, the preset is in force before the session is filed in c.owned.
func (c *Conn) resumeClaimed(ctx context.Context, id session.ID, sel agent.ModelSelection, mode string) (agent.Agent, error) {
	if _, live := c.s.o.Agents.Get(id); live {
		return nil, fail(string(store.CodeOwned), fmt.Sprintf("session %q is live in this host under another owner", id))
	}
	rs, release, err := c.s.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return nil, wire(err)
	}
	hdr := rs.Header()
	release()
	if hdr.Origin == "subagent" {
		return nil, fail(protocol.ReasonSubagentSession, fmt.Sprintf("session %q is a subagent's; resume its root %q", id, hdr.Creator))
	}
	h, err := c.s.o.Agents.Resume(c.owner, agent.CreateOptions{Session: id, Model: sel,
		Setup: c.s.presetSetup(ctx, "", agentpreset.CauseResume)})
	if err != nil {
		return nil, wire(err)
	}
	if err := c.applyPreset(ctx, h.Agent(), mode); err != nil {
		return nil, errors.Join(err, h.Dispose(ctx))
	}
	return c.adoptClaimed(ctx, id, h)
}

// resumed is the result of a resume, and forwards the session from after its
// lastSeq (a no-op for one already forwarded).
func (c *Conn) resumed(ctx context.Context, a agent.Agent, interrupted bool) (protocol.SessionResumeResult, error) {
	cwd, err := c.cwdOf(ctx, a)
	if err != nil {
		return protocol.SessionResumeResult{}, err
	}
	last := lastSeq(a.Session())
	c.follow(a.Session(), event.Offset(last+1))
	return protocol.SessionResumeResult{
		SessionID: string(a.Ref().Session), Cwd: cwd, LastSeq: last, ClosedInterruptedTurn: interrupted,
	}, nil
}

// adopt files h in c's table; c has claimed id. A closed connection disposes it.
func (c *Conn) adopt(ctx context.Context, id session.ID, h agent.Handle) (agent.Agent, error) {
	a, err := c.adoptClaimed(ctx, id, h)
	if err != nil {
		c.s.release(id, c)
	}
	return a, err
}

func (c *Conn) adoptClaimed(ctx context.Context, id session.ID, h agent.Handle) (agent.Agent, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.Join(fail(protocol.ReasonShuttingDown, "the connection is closing"), h.Dispose(ctx))
	}
	c.owned[id] = h
	c.mu.Unlock()
	return h.Agent(), nil
}

func (c *Conn) list(ctx context.Context, p protocol.SessionListParams) (protocol.SessionListResult, error) {
	out := protocol.SessionListResult{Sessions: []protocol.SessionSummary{}}
	q := c.s.o.Query
	if q == nil {
		return out, nil
	}
	page, err := q.List(ctx, query.ListOptions{Cwd: p.Cwd, Cursor: p.Cursor, Limit: p.Limit})
	if err != nil {
		return out, wire(err)
	}
	for _, e := range page.Entries {
		if e.Header.Origin == "subagent" {
			continue
		}
		out.Sessions = append(out.Sessions, protocol.SessionSummary{
			SessionID: string(e.ID), Cwd: e.Header.Cwd, Title: e.Summary.Preview,
			UpdatedAt: e.LastEventAt.UTC().Format(time.RFC3339Nano),
		})
	}
	out.NextCursor = page.Next
	return out, nil
}

func (c *Conn) closeSession(ctx context.Context, p protocol.SessionRef) (protocol.LastSeqResult, error) {
	id := session.ID(p.SessionID)
	c.mu.Lock()
	h, ok := c.owned[id]
	delete(c.owned, id)
	delete(c.zones, id)
	delete(c.models, id)
	c.mu.Unlock()
	if !ok {
		_, err := c.driven(p.SessionID)
		return protocol.LastSeqResult{}, err
	}
	defer c.s.release(id, c)
	rs := h.Agent().Session()
	// The forwarder stops before the close and the events the close wrote are
	// sent after it, so the reply's lastSeq is the last event the client got.
	// The session is closed either way; a tail not sent fails the reply.
	f, stopped := c.unfollow(ctx, id)
	if err := h.Dispose(ctx); err != nil {
		return protocol.LastSeqResult{}, wire(err)
	}
	last := lastSeq(rs)
	if f == nil {
		return protocol.LastSeqResult{LastSeq: last}, nil
	}
	if stopped == nil {
		stopped = f.failure()
	}
	if stopped == nil {
		stopped = c.drainClosed(ctx, f)
	}
	if stopped != nil {
		return protocol.LastSeqResult{}, forwardFailed(string(id), event.Seq(max(last, 0)), stopped)
	}
	return protocol.LastSeqResult{LastSeq: last}, nil
}

// shutdown is replied first; the launcher unloads the tree after the reply.
func (c *Conn) shutdown(context.Context, protocol.Empty) (protocol.Empty, error) {
	return protocol.Empty{}, nil
}

// ---------------------------------------------------------------------- drive

func (c *Conn) prompt(ctx context.Context, p protocol.SessionPromptParams) (protocol.SessionPromptResult, error) {
	list := agent.ListNextTurn
	switch p.Delivery {
	case "", "follow-up":
	case "steer":
		list = agent.ListNextStep
	default:
		return protocol.SessionPromptResult{}, invalidParams(fmt.Sprintf("delivery: %q is not follow-up or steer", p.Delivery))
	}
	r, err := c.send(ctx, p.SessionID, list, p.MessageID, p.Content)
	if err != nil {
		return protocol.SessionPromptResult{}, err
	}
	return protocol.SessionPromptResult{MessageID: r.MessageID, Seq: int64(r.Seq)}, nil
}

// query queues the content as a prompt: no command registry is mounted yet, so
// initialize advertises no commands and nothing is recognised as one.
func (c *Conn) query(ctx context.Context, p protocol.SessionQueryParams) (protocol.SessionQueryResult, error) {
	r, err := c.send(ctx, p.SessionID, agent.ListNextTurn, "", p.Content)
	if err != nil {
		return protocol.SessionQueryResult{}, err
	}
	return protocol.SessionQueryResult{Kind: "prompt", MessageID: r.MessageID, Seq: int64(r.Seq)}, nil
}

// send queues content on an owned session's list. A repeated message id appends
// nothing and answers the first receipt.
func (c *Conn) send(ctx context.Context, id string, list agent.List, msgID string, content []protocol.ContentBlock) (agent.Receipt, error) {
	text, inline, err := c.s.contentOf(content)
	if err != nil {
		return agent.Receipt{}, err
	}
	a, err := c.driven(id)
	if err != nil {
		return agent.Receipt{}, err
	}
	// Images are admitted and stored only for a session this connection
	// drives, under its model's image budget, before the send; an object a
	// failed send leaves unreferenced is collected by retention.
	images, err := c.admit(ctx, a, inline)
	if err != nil {
		return agent.Receipt{}, err
	}
	r, err := agent.Send(ctx, a, list, agent.InboxMessage{ID: msgID, Source: agent.SourceUser, By: c.by(), Client: c.clientRecord(session.ID(id)), Text: text, Images: images})
	if dup, ok := errors.AsType[*agent.DuplicateError](err); ok {
		// A retry racing the first send is held to the same watermark.
		r, err = dup.First, nil
	}
	if err != nil {
		return agent.Receipt{}, wire(err)
	}
	// The watermark: the receipt's seq is written after its session.event.
	return r, c.reached(ctx, session.ID(id), int64(r.Seq))
}

// wait returns once the root is idle and its live descendants have finished.
func (c *Conn) wait(ctx context.Context, p protocol.SessionRef) (protocol.LastSeqResult, error) {
	a, err := c.driven(p.SessionID)
	if err != nil {
		return protocol.LastSeqResult{}, err
	}
	for settled := false; !settled; {
		settled = true
		for _, x := range c.Tree(a.Ref().Session) {
			if err := agent.WaitIdle(ctx, x); err != nil {
				return protocol.LastSeqResult{}, wire(err)
			}
		}
		// A child may have started or woken its parent meanwhile.
		for _, x := range c.Tree(a.Ref().Session) {
			settled = settled && x.Status() == agent.StatusIdle
		}
	}
	last := lastSeq(a.Session())
	return protocol.LastSeqResult{LastSeq: last}, c.reached(ctx, a.Ref().Session, last)
}

// cancel cancels with cause user; a turn cancel replies after the turn/end.
func (c *Conn) cancel(ctx context.Context, p protocol.SessionCancelParams) (protocol.SessionCancelResult, error) {
	scope := agent.ScopeTurn
	switch p.Scope {
	case "", "turn":
	case "step":
		scope = agent.ScopeStep
	default:
		return protocol.SessionCancelResult{}, invalidParams(fmt.Sprintf("scope: %q is not turn or step", p.Scope))
	}
	inbox := agent.InboxChoice(p.Inbox)
	if inbox != agent.InboxKeep && inbox != agent.InboxDiscard {
		return protocol.SessionCancelResult{}, invalidParams(fmt.Sprintf("inbox: %q is not keep or discard", p.Inbox))
	}
	a, err := c.driven(p.SessionID)
	if err != nil {
		return protocol.SessionCancelResult{}, err
	}
	running := a.Status() == agent.StatusRunning
	if err := agent.Cancel(a, agent.CauseUser, agent.CancelOptions{Scope: scope, Inbox: inbox}); err != nil {
		return protocol.SessionCancelResult{}, wire(err)
	}
	// Before waiting: a pending question would hold the turn until its deadline.
	c.withdrawQuestions(ctx, a.Ref().Session)
	if running && scope == agent.ScopeTurn {
		if err := agent.WaitIdle(ctx, a); err != nil {
			return protocol.SessionCancelResult{}, wire(err)
		}
	}
	last := lastSeq(a.Session())
	return protocol.SessionCancelResult{Cancelled: running, LastSeq: last}, c.reached(ctx, a.Ref().Session, last)
}

// -------------------------------------------------------------------- history

// historyRegistration is session/history with its cursor read from the raw
// params: afterSeq is omitempty, so only the raw params tell an omitted cursor
// (the first page, from seq 0) from an explicit afterSeq of 0 (after seq 0).
func (c *Conn) historyRegistration() protocol.Registration {
	r := protocol.Handle("session/history", func(ctx context.Context, p protocol.SessionHistoryParams) (protocol.SessionHistoryResult, error) {
		return c.history(ctx, p, nil)
	})
	r.Handler = func(ctx context.Context, raw json.RawMessage) (any, error) {
		p, err := protocol.DecodeParams[protocol.SessionHistoryParams](raw)
		if err != nil {
			return nil, err
		}
		var cursor struct {
			AfterSeq *int64 `json:"afterSeq"`
		}
		// DecodeParams has accepted raw, so it decodes.
		_ = json.Unmarshal(raw, &cursor)
		return c.history(ctx, p, cursor.AfterSeq)
	}
	return r
}

// history pages the committed events of any session, live or stored, with no
// lease: from seq 0 when after is nil, else from *after+1. A page is cut before
// its serialized result would exceed half of Limits.MaxFrameBytes, so no page is
// larger; an event that alone would exceed half a frame is refused
// jsonrpc/line-too-long, naming the seq to page past with afterSeq.
func (c *Conn) history(ctx context.Context, p protocol.SessionHistoryParams, after *int64) (protocol.SessionHistoryResult, error) {
	limit := p.Limit
	switch {
	case limit <= 0:
		limit = DefaultHistoryLimit
	case limit > MaxHistoryLimit:
		limit = MaxHistoryLimit
	}
	pos := event.Offset(0)
	if after != nil {
		if *after < -1 {
			return protocol.SessionHistoryResult{}, invalidParams(fmt.Sprintf("afterSeq: %d is below -1", *after))
		}
		pos = event.Offset(*after + 1)
	}
	rs, release, err := c.s.read(ctx, session.ID(p.SessionID))
	if err != nil {
		return protocol.SessionHistoryResult{}, err
	}
	defer release()
	var types map[string]bool
	if len(p.Types) > 0 {
		types = map[string]bool{}
		for _, t := range p.Types {
			types[t] = true
		}
	}
	frame := c.s.o.Limits.MaxFrameBytes
	out := protocol.SessionHistoryResult{Events: []protocol.Event{}, LastSeq: lastSeq(rs)}
	head := rs.Len()
	used, err := resultBytes(out)
	if err != nil {
		return protocol.SessionHistoryResult{}, err
	}
page:
	for pos < head && len(out.Events) < limit {
		evs, err := rs.Read(ctx, pos, limit)
		if err != nil {
			return protocol.SessionHistoryResult{}, wire(err)
		}
		if len(evs) == 0 {
			break
		}
		for _, e := range evs {
			if types != nil && !types[e.Type()] {
				pos = e.Seq() + 1
				continue
			}
			w := wireEvent(e)
			b, err := json.Marshal(w)
			if err != nil {
				return protocol.SessionHistoryResult{}, fmt.Errorf("sdkserver: encode event %d: %w", e.Seq(), err)
			}
			size := int64(len(b)) + 1 // and its comma
			if frame > 0 && used+size > frame/2 {
				if len(out.Events) > 0 {
					break page
				}
				return protocol.SessionHistoryResult{}, fail(jsonrpc.ReasonLineTooLong, fmt.Sprintf(
					"event %d serializes to %d bytes: no history page within half the frame bound of %d bytes carries it; page past it with afterSeq %d",
					e.Seq(), size, frame, e.Seq()))
			}
			used += size
			out.Events = append(out.Events, w)
			pos = e.Seq() + 1
			if len(out.Events) == limit {
				break page
			}
		}
	}
	out.More = pos < head
	return out, nil
}

// resultBytes is the serialized size of r with no events and more false, the
// longest the fields besides the events serialize to.
func resultBytes(r protocol.SessionHistoryResult) (int64, error) {
	r.Events, r.More = []protocol.Event{}, false
	b, err := json.Marshal(r)
	if err != nil {
		return 0, fmt.Errorf("sdkserver: encode the history page: %w", err)
	}
	return int64(len(b)), nil
}

// read is session id for reading: the live session when this process holds it,
// else a lease-free read of the stored one.
func (s *Server) read(ctx context.Context, id session.ID) (session.ReadSession, func(), error) {
	if a, ok := s.o.Agents.Get(id); ok {
		return a.Session(), func() {}, nil
	}
	if live, ok := s.o.Sessions.Get(id); ok {
		return live, func() {}, nil
	}
	rs, release, err := s.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return nil, nil, wire(err)
	}
	return rs, release, nil
}

func wireEvent(e event.Event) protocol.Event {
	data := json.RawMessage(e.Raw())
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	var sources []string
	for _, s := range e.Sources() {
		sources = append(sources, strconv.FormatInt(int64(s), 10))
	}
	return protocol.Event{
		Seq: int64(e.Seq()), Time: time.UnixMilli(e.Time()).UTC().Format(time.RFC3339Nano), Type: e.Type(),
		Version: e.Version(), Ignorable: e.Ignorable(), Sources: sources, Data: data,
	}
}

// ---------------------------------------------------- model, working directory

func (c *Conn) setModel(ctx context.Context, p protocol.ModelSetParams) (protocol.ModelSetResult, error) {
	a, err := c.driven(p.SessionID)
	if err != nil {
		return protocol.ModelSetResult{}, err
	}
	sel, err := c.s.selection(&p.Model)
	if err != nil {
		return protocol.ModelSetResult{}, err
	}
	if _, err := agent.SelectModel(ctx, a, sel); err != nil {
		return protocol.ModelSetResult{}, wire(err)
	}
	c.chose(session.ID(p.SessionID), &p.Model)
	return protocol.ModelSetResult{Model: p.Model}, nil
}

func (c *Conn) getWorkdir(ctx context.Context, p protocol.SessionRef) (protocol.WorkingDirectoryResult, error) {
	a, err := c.driven(p.SessionID)
	if err != nil {
		return protocol.WorkingDirectoryResult{}, err
	}
	cwd, err := c.cwdOf(ctx, a)
	return protocol.WorkingDirectoryResult{Cwd: cwd}, err
}

func (c *Conn) setWorkdir(ctx context.Context, p protocol.WorkingDirectorySetParams) (protocol.WorkingDirectoryResult, error) {
	a, err := c.driven(p.SessionID)
	if err != nil {
		return protocol.WorkingDirectoryResult{}, err
	}
	if c.s.o.Workdir == nil {
		return protocol.WorkingDirectoryResult{}, fail(string(workdir.CodeUnavailable), "this host serves no working-directory service")
	}
	wd, err := c.s.o.Workdir.Change(ctx, a.Ref().Session, p.Path)
	if err != nil {
		return protocol.WorkingDirectoryResult{}, wire(err)
	}
	return protocol.WorkingDirectoryResult{Cwd: wd.Path}, nil
}

// cwdOf is a's working directory: the workdir fold's when served, else the
// header's.
func (c *Conn) cwdOf(ctx context.Context, a agent.Agent) (string, error) {
	if c.s.o.Workdir == nil {
		return a.Session().Header().Cwd, nil
	}
	wd, err := c.s.o.Workdir.Ensure(ctx, a.Ref().Session)
	if err != nil {
		return "", wire(err)
	}
	return wd.Path, nil
}

// -------------------------------------------------------------------- helpers

// selection is route as an agent selection, validated by exact id; nil is none.
// With a catalogue, model.provider is a catalogue id compared byte for byte
// (H-2): an id it does not hold is llm/unknown-route, never a near match or a
// fallback, and a model.model other than the entry's is refused the same way.
// Without one, the id must be one of Routes'.
func (s *Server) selection(route *protocol.ModelRoute) (agent.ModelSelection, error) {
	if route == nil {
		return agent.ModelSelection{}, nil
	}
	id := vocab.RouteID(route.Provider)
	if err := id.Validate(); err != nil {
		return agent.ModelSelection{}, invalidParams("model.provider: " + err.Error())
	}
	controls := vocab.Controls{Effort: route.ReasoningEffort, MaxOutputTokens: route.MaxOutputTokens}
	if cat := s.catalogue(); cat != nil {
		e, err := cat.Lookup(id)
		if err != nil {
			return agent.ModelSelection{}, passed(string(llm.ReasonUnknownRoute), err)
		}
		if route.Model != "" && route.Model != e.Model {
			return agent.ModelSelection{}, fail(string(llm.ReasonUnknownRoute), fmt.Sprintf("model %q is not catalogue entry %q's model %q", route.Model, id, e.Model))
		}
		if s.o.Routes != nil && !slices.Contains(s.o.Routes.Routes(), e.Route) {
			return agent.ModelSelection{}, fail(string(vocab.CodeNoRoute), fmt.Sprintf("catalogue entry %q: no route %q", id, e.Route))
		}
		return agent.ModelSelection{Route: e.Route, Model: e.Model, Controls: controls}, nil
	}
	if s.o.Routes != nil && !slices.Contains(s.o.Routes.Routes(), id) {
		return agent.ModelSelection{}, fail(string(vocab.CodeNoRoute), fmt.Sprintf("no route %q", id))
	}
	return agent.ModelSelection{Route: id, Model: route.Model, Controls: controls}, nil
}

func (s *Server) catalogue() *llm.Catalogue {
	if s.o.Catalogue == nil {
		return nil
	}
	return s.o.Catalogue()
}

func (s *Server) attachments() *attachments.Store {
	if s.o.Attachments == nil {
		return nil
	}
	return s.o.Attachments()
}

// inlineLimit is the largest decoded inline image accepted: Limits'
// MaxInlineBytes when set, never above the admission limit.
func (s *Server) inlineLimit() int64 {
	limit := attachments.DefaultImageLimits.MaxBytes
	if n := s.o.Limits.MaxInlineBytes; n > 0 && n < limit {
		limit = n
	}
	return limit
}

// inlineImage is one decoded image block, not yet admitted.
type inlineImage struct {
	index int
	name  string
	data  []byte
}

// contentOf is the text of a prompt's blocks and its decoded inline images, in
// order. A type outside text, image and reference is jsonrpc/invalid-params;
// an image block on a host with no attachment store, one that is not base64 or
// is over the inline limit, and an attachment reference are
// sdk/invalid-content, as is content with neither text nor an image.
func (s *Server) contentOf(blocks []protocol.ContentBlock) (string, []inlineImage, error) {
	var parts []string
	var images []inlineImage
	for i, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "image":
			img, err := s.decodeImage(i, b)
			if err != nil {
				return "", nil, err
			}
			images = append(images, img)
		case "reference":
			return "", nil, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: %q blocks are not supported by this host", i, b.Type))
		default:
			return "", nil, invalidParams(fmt.Sprintf("content[%d].type: %q is not text, image or reference", i, b.Type))
		}
	}
	text := strings.Join(parts, "\n\n")
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return "", nil, fail(protocol.ReasonInvalidContent, "content has no text")
	}
	return text, images, nil
}

func (s *Server) decodeImage(i int, b protocol.ContentBlock) (inlineImage, error) {
	if s.attachments() == nil {
		return inlineImage{}, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: %q blocks are not supported by this host", i, b.Type))
	}
	if b.MimeType != "" && !slices.Contains(attachments.ImageTypes, b.MimeType) {
		return inlineImage{}, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d].mimeType: %q is not one of %s", i, b.MimeType, strings.Join(attachments.ImageTypes, ", ")))
	}
	limit := s.inlineLimit()
	// The decoded length is known before decoding: refuse an oversized block
	// without allocating it.
	if int64(base64.StdEncoding.DecodedLen(len(b.Data))) > limit+2 {
		return inlineImage{}, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: the image is larger than %d bytes", i, limit))
	}
	data, err := base64.StdEncoding.DecodeString(b.Data)
	if err != nil {
		return inlineImage{}, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d].data: not base64: %v", i, err))
	}
	if int64(len(data)) > limit {
		return inlineImage{}, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: the image is larger than %d bytes", i, limit))
	}
	name := orElse(b.Name, "image")
	return inlineImage{index: i, name: name, data: data}, nil
}

// admit runs each decoded image through image admission (storage/attachments,
// the only decoder of untrusted images) and stores its one admitted form; equal
// admitted bytes are one object. With a catalogue the prompt is first held to
// the image budget of a's model entry (imageBudget): no image for an entry that
// accepts none, at most MaxImages, each downscaled to MaxEdge and at most
// MaxBytes once admitted. Every image is admitted before any is stored, so a
// refused prompt stores nothing. A refused image is sdk/invalid-content naming
// its block and the reason.
func (c *Conn) admit(ctx context.Context, a agent.Agent, images []inlineImage) ([]vocab.Image, error) {
	if len(images) == 0 {
		return nil, nil
	}
	store := c.s.attachments()
	if store == nil {
		return nil, fail(protocol.ReasonInvalidContent, "image blocks are not supported by this host")
	}
	lim := attachments.DefaultImageLimits
	lim.MaxBytes = c.s.inlineLimit()
	budget, entry, err := c.imageBudget(ctx, a)
	if err != nil {
		return nil, err
	}
	if budget != nil {
		if !budget.Accepts() {
			return nil, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: model %q accepts no image", images[0].index, entry))
		}
		if len(images) > budget.MaxImages {
			return nil, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: model %q accepts at most %d images in one prompt, not %d", images[budget.MaxImages].index, entry, budget.MaxImages, len(images)))
		}
		lim.MaxLongEdge = min(lim.MaxLongEdge, budget.MaxEdge)
		lim.TargetBytes = int(min(int64(lim.TargetBytes), budget.MaxBytes))
	}
	admitted := make([]attachments.AdmittedImage, 0, len(images))
	for _, img := range images {
		ad, err := attachments.AdmitImage(ctx, img.data, lim)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			return nil, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: the image is refused: %v", img.index, err))
		}
		if budget != nil && int64(len(ad.Data)) > budget.MaxBytes {
			return nil, fail(protocol.ReasonInvalidContent, fmt.Sprintf("content[%d]: the admitted image is %d bytes, over model %q's %d", img.index, len(ad.Data), entry, budget.MaxBytes))
		}
		admitted = append(admitted, ad)
	}
	out := make([]vocab.Image, 0, len(images))
	for i, img := range images {
		ir, err := store.SaveAdmitted(ctx, img.name, admitted[i])
		if err != nil {
			return nil, fmt.Errorf("sdkserver: store content[%d]'s image: %w", img.index, err)
		}
		out = append(out, vocab.Image{MediaType: ir.MediaType, Ref: ir.Ref.String()})
	}
	return out, nil
}

// imageBudget is the image budget of the catalogue entry a's next step runs on,
// and that entry's id; nil without a catalogue. The selection is folded from
// a's log as the driver captures it (a pending session/model/set, else the
// latest request header, else the selection this connection created or resumed
// a with, else the saved or catalogue default). Entries may share a route and
// model, so the entry is the catalogue id this connection last chose for a,
// else the default's id, when that entry serves the selection; else the one
// budget all entries serving it agree on. A selection no entry serves, or one
// served by entries that disagree, is refused: its budget is unknown.
func (c *Conn) imageBudget(ctx context.Context, a agent.Agent) (*llm.ImageBudget, vocab.RouteID, error) {
	cat := c.s.catalogue()
	if cat == nil {
		return nil, "", nil
	}
	saved := c.s.savedDefault()
	sm := c.modelOf(a.Ref().Session)
	m, err := agent.OpenModel(ctx, readLog{a.Session()}, agent.ModelOptions{
		Initial:  sm.initial,
		Defaults: agent.CatalogueDefaults(cat, saved),
		Scope:    a.ScopeKey(),
	})
	if err != nil {
		return nil, "", wire(err)
	}
	sel, _, err := m.Current(ctx)
	if err != nil {
		return nil, "", wire(err)
	}
	var serving []llm.Entry
	for _, e := range cat.Entries() {
		if e.Route == sel.Route && (sel.Model == "" || e.Model == sel.Model) {
			serving = append(serving, e)
		}
	}
	if len(serving) == 0 {
		return nil, "", fail(protocol.ReasonInvalidContent, fmt.Sprintf("the session's model %q on route %q is not in the model catalogue, so it accepts no image", sel.Model, sel.Route))
	}
	for _, id := range []vocab.RouteID{sm.entry, defaultEntry(cat, saved)} {
		for _, e := range serving {
			if id != "" && e.ID == id {
				return &e.Images, e.ID, nil
			}
		}
	}
	for _, e := range serving[1:] {
		if e.Images != serving[0].Images {
			return nil, "", fail(protocol.ReasonInvalidContent, fmt.Sprintf("the session's model on route %q names no single catalogue entry, so its image budget is unknown", sel.Route))
		}
	}
	return &serving[0].Images, serving[0].ID, nil
}

// defaultEntry is the id of the entry a session with no selection of its own
// runs on: the saved default when the catalogue holds it, else the catalogue's.
func defaultEntry(cat *llm.Catalogue, saved agent.SavedDefault) vocab.RouteID {
	if saved != nil {
		if id, ok, err := saved.Saved(); err == nil && ok {
			if _, err := cat.Lookup(id); err == nil {
				return id
			}
		}
	}
	return cat.Default().ID
}

// readLog is a session's log as agent.Model folds it, read-only: imageBudget
// folds the selection and never selects.
type readLog struct{ session.ReadSession }

func (readLog) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{}, errors.New("sdkserver: the model selection is read-only here")
}

// savedDefault is the user's saved default model when storage.default-model is
// mounted, as agent.driver reads it.
func (s *Server) savedDefault() agent.SavedDefault {
	if d, ok := settings.DefaultModelKey.Lookup(s.o.Owner); ok && d != nil {
		return d
	}
	return nil
}

// sessionModel is what a connection selected for one owned session: initial is
// its creation selection (the rank the driver gives ModelOptions.Initial) and
// entry the catalogue id it last chose, "" for none.
type sessionModel struct {
	initial agent.ModelSelection
	entry   vocab.RouteID
}

// created records the selection id was created or resumed with from route.
func (c *Conn) created(id session.ID, sel agent.ModelSelection, route *protocol.ModelRoute) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.models[id] = sessionModel{initial: sel, entry: c.s.entryOf(route)}
}

// chose records route as the catalogue entry last chosen for id.
func (c *Conn) chose(id session.ID, route *protocol.ModelRoute) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.models[id]
	m.entry = c.s.entryOf(route)
	c.models[id] = m
}

func (c *Conn) modelOf(id session.ID) sessionModel {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.models[id]
}

// entryOf is the catalogue id an accepted route names, "" without a
// catalogue or a route.
func (s *Server) entryOf(route *protocol.ModelRoute) vocab.RouteID {
	if route == nil || s.catalogue() == nil {
		return ""
	}
	return vocab.RouteID(route.Provider)
}

func (c *Conn) defaultsOf() protocol.Defaults {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.defaults
}

// by names the carrier's principal on the messages it queues.
func (c *Conn) by() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return "sdk:" + orElse(c.client.Name, "client")
}

// lastSeq is the seq of rs's last committed event, -1 for none.
func lastSeq(rs session.ReadSession) int64 { return int64(rs.Len()) - 1 }

func newID() session.ID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return session.ID("ses_" + hex.EncodeToString(b[:]))
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func fail(reason, msg string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: jsonrpc.CodeApplication, Message: msg, Reason: reason}
}

func invalidParams(msg string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Reason: jsonrpc.ReasonInvalidParams, Message: msg}
}

// wire is err as the peer sees it: the owner's reason, unchanged. An error that
// names its own reason, or none, is left to the codec.
func wire(err error) error {
	if errors.Is(err, permission.ErrUnknownPreset) {
		return passed(ReasonUnknownPreset, err)
	}
	if owned, ok := errors.AsType[*store.OwnedError](err); ok {
		return passed(string(store.CodeOwned), owned)
	}
	if se, ok := errors.AsType[*store.Error](err); ok {
		return passed(string(se.Code), se)
	}
	if ae, ok := errors.AsType[*agent.Error](err); ok {
		return passed(string(ae.Code), ae)
	}
	return err
}

func passed(reason string, err error) *jsonrpc.Error {
	msg := err.Error()
	if after, ok := strings.CutPrefix(msg, reason+": "); ok {
		msg = after
	}
	return fail(reason, msg)
}
