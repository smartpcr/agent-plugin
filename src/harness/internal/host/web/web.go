// Package web is host.web, the route table of the UI and its one request pipeline
// (DH-D-API-1, DH-D-API-2, docs/harness/areas/api.md §6.1).
//
// Every UI route is a complete declaration (Route): a stable name, a method and a
// pattern, the access rule, the activation, the kind, the form it decodes, its
// limits and the handler. Routes.Handle validates every declaration of a call,
// then, as one effect of the owner's fiber, adds them to a copy of the table and
// swaps the table atomically: a call registers all of its routes or none, and a
// refused call leaves the table as it was. A route with the zero access rule never
// registers (architecture.md §3.4 rule 4). The effect's cleanup removes the routes
// in one more swap, cancels the context of every handler still serving one of them
// and waits for those handlers to return. A path no loaded component registered is
// 404.
//
// A matched request runs one pipeline (pipeline.go): the security headers, the
// forgery check of every Action and Upload, the access decision, the strict form
// decode, the activation, then Handle; web renders the closed Response the handler
// returns. web is the only writer of the security headers (rule 3); the page
// Content-Security-Policy is composed from ui.BasePolicy and the registered page
// scripts and island modules (Scripts) when the table is swapped, never per
// response, together with the import map the page layout draws (ImportMapOf).
//
// Held open in this stage: the access decision is the owner-only host.access
// service over a rule's resolved resources (no policy registered in M3); View
// answers are the fragment alone until the page layout of Stage 3.2.
package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons Routes.Handle refuses a registration with.
const (
	// ReasonUndeclared is a route that does not declare its effect: no access rule
	// (rule 4) or no kind. The code is M2's, kept so its records hold.
	ReasonUndeclared herr.Reason = "web/undeclared-effect"
	// ReasonInvalid is a declaration that breaks one of the rules of Route.
	ReasonInvalid herr.Reason = "web/route-invalid"
	// ReasonTaken is a name, or a method and pattern, that is already registered.
	ReasonTaken herr.Reason = "web/route-taken"
)

// ErrUnloaded is the cause of a handler's context when its owner unloads.
var ErrUnloaded = errors.New("web: the route's owner unloaded")

// Kind is what a route answers. It implies the method rule and the headers.
type Kind string

// The closed set of kinds (api.md §6.1).
const (
	// Page is a GET of a whole page (the fragment alone for htmx).
	Page Kind = "page"
	// Fragment is a GET of one region.
	Fragment Kind = "fragment"
	// List is a GET of a list filtered for the principal.
	List Kind = "list"
	// Action changes state: POST, PUT or DELETE, behind the forgery check.
	Action Kind = "action"
	// Download is a GET of bytes under a sandboxing policy.
	Download Kind = "download"
	// Upload is a streamed multipart POST, PUT or DELETE behind the forgery check.
	Upload Kind = "upload"
	// Stream is a long-lived GET: the listener answers it 503 until boot is ready
	// and it must end when its context does.
	Stream Kind = "stream"
	// Socket is a WebSocket upgrade, answered with Upgrade over host/wsconn: a GET
	// that must be same-origin (api.md §6.2 (c)), gated on Ready like a Stream and
	// without a handler timeout; the handler returns when its context ends.
	Socket Kind = "socket"
	// Frame is the GET of a framed island's document under its frame policy.
	Frame Kind = "frame"
)

var kinds = []Kind{Page, Fragment, List, Action, Download, Upload, Stream, Socket, Frame}

var (
	reads   = []string{http.MethodGet}
	changes = []string{http.MethodPost, http.MethodPut, http.MethodDelete}
)

// methods is each kind's allowed methods.
var methods = map[Kind][]string{
	Page: reads, Fragment: reads, List: reads, Download: reads, Stream: reads, Frame: reads, Socket: reads,
	Action: changes, Upload: changes,
}

// changing reports whether k changes state, so a request must pass the forgery
// check before anything else runs.
func (k Kind) changing() bool { return k == Action || k == Upload }

// longLived reports whether k holds its request open: no handler timeout, gated
// on Ready by the listener.
func (k Kind) longLived() bool { return k == Stream || k == Socket }

// Activation is what a route may do to a stored session's live agent.
type Activation int

const (
	// None never creates or resumes an agent (the default).
	None Activation = iota
	// LiveOnly needs the session's agent to be live; with none it answers 409.
	LiveOnly
	// MayResume resumes the session once before the handler runs.
	MayResume
)

// FramePolicy is what a Frame route adds to the page policy: entries of the
// closed list of DH-ADR-API-9 only.
type FramePolicy []string

// frameAdditions is the closed list a FramePolicy may draw from.
var frameAdditions = []string{"style-src 'unsafe-inline'", "worker-src blob:", "script-src 'wasm-unsafe-eval'"}

// Limits bounds one route's request; a zero field takes Config's default.
type Limits struct {
	// MaxFormBytes bounds the request body; a larger one is 413.
	MaxFormBytes int64
	// HandlerTimeout bounds Handle; a Stream route has no handler timeout.
	HandlerTimeout time.Duration
}

// Route is one UI route's declaration (api.md §6.1, DH-D-API-2).
type Route struct {
	// Name is the stable name and access action of the route: dot-separated
	// lower-case words ("session.prompt"). It is unique in the table.
	Name string
	// Method is GET, POST, PUT or DELETE, as Kind allows. A GET route answers
	// HEAD too.
	Method string
	// Pattern is a net/http path pattern without method or host
	// ("/sessions/{sid}/prompt"). It matches itself only: no trailing slash,
	// except "/", which is the root alone, and a Download's subtree ("/assets/"),
	// which matches every path below it. Every wildcard is named by Access.
	Pattern string
	// Access is the rule; required: the zero Rule fails registration (rule 4).
	Access access.Rule
	// Activation is None unless the route needs the session's agent; LiveOnly and
	// MayResume need an On rule with a Session parameter.
	Activation Activation
	// Kind is required; it implies the method.
	Kind Kind
	// Policy is a Frame route's additions to the page policy; empty otherwise.
	Policy FramePolicy
	// Form is nil or a pointer to the struct the request decodes into, strictly:
	// the query of a GET, the body of a change. An Upload streams its body and
	// declares none.
	Form any
	// Limits overrides Config's body and handler-time limits.
	Limits Limits
	// Absent, when set and true, makes the route as if it were not registered: List
	// omits it and a request answers 404. It is asked on each call, so a route can
	// follow a service that becomes ready after its owner loaded.
	Absent func() bool
	// Handle is the handler; required. Its request's context ends with the client,
	// the listener, the handler timeout or the owner's effect.
	Handle func(rq *Request) Response
}

// Info is the catalog view of one registered route.
type Info struct {
	Name       string
	Method     string
	Pattern    string
	Kind       Kind
	Access     access.Rule
	Activation Activation
	// Params are the path parameters Access names, in pattern order.
	Params []string
	// Owner is the fiber whose effect registered the route (host.inventory).
	Owner *cordis.Fiber
}

var (
	namePattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)*$`)
	wildcardExpr = regexp.MustCompile(`\{([^{}]*)\}`)
)

// wildcards are the named wildcards of pattern, in order.
func wildcards(pattern string) []string {
	var wild []string
	for _, m := range wildcardExpr.FindAllStringSubmatch(pattern, -1) {
		if name := strings.TrimSuffix(m[1], "..."); name != "$" {
			wild = append(wild, name)
		}
	}
	return wild
}

// check is the static validation of one declaration; it returns every issue.
func (r Route) check() (reason herr.Reason, issues []string) {
	reason = ReasonInvalid
	if r.Access.IsZero() {
		return ReasonUndeclared, []string{"the route declares no access rule"}
	}
	if r.Kind == "" {
		return ReasonUndeclared, []string{"the route declares no kind"}
	}
	switch {
	case !slices.Contains(kinds, r.Kind):
		issues = append(issues, fmt.Sprintf("kind %q is not one of %v", r.Kind, kinds))
	case !slices.Contains(methods[r.Kind], r.Method):
		issues = append(issues, fmt.Sprintf("method %q is not one of %v, the methods of kind %q", r.Method, methods[r.Kind], r.Kind))
	}
	if !namePattern.MatchString(r.Name) {
		issues = append(issues, fmt.Sprintf("name %q is not dot-separated lower-case words", r.Name))
	}
	if r.Handle == nil {
		issues = append(issues, "the route has no handler")
	}
	issues = append(issues, r.checkExtras()...)
	if !strings.HasPrefix(r.Pattern, "/") || strings.ContainsAny(r.Pattern, " \t") {
		issues = append(issues, fmt.Sprintf("pattern %q is not a path starting with /", r.Pattern))
		return reason, issues
	}
	if r.Pattern != "/" && strings.HasSuffix(r.Pattern, "/") && r.Kind != Download {
		issues = append(issues, fmt.Sprintf("pattern %q ends with /", r.Pattern))
	}
	wild := wildcards(r.Pattern)
	var named []string
	for _, f := range r.Access.From() {
		named = append(named, f.Param())
	}
	for _, w := range wild {
		if !slices.Contains(named, w) {
			issues = append(issues, fmt.Sprintf("path parameter %q is not named by Access", w))
		}
	}
	seen := map[string]bool{}
	for _, p := range named {
		if seen[p] {
			issues = append(issues, fmt.Sprintf("parameter %q is named twice", p))
		}
		seen[p] = true
		if !slices.Contains(wild, p) {
			issues = append(issues, fmt.Sprintf("parameter %q is not in the pattern", p))
		}
	}
	return reason, issues
}

// checkExtras validates Activation, Policy, Form and Limits.
func (r Route) checkExtras() (issues []string) {
	switch r.Activation {
	case None:
	case LiveOnly, MayResume:
		if r.sessionParam() == "" {
			issues = append(issues, "an activation other than None needs an On rule with a Session parameter")
		}
	default:
		issues = append(issues, fmt.Sprintf("activation %d is not None, LiveOnly or MayResume", r.Activation))
	}
	if len(r.Policy) > 0 && r.Kind != Frame {
		issues = append(issues, "only a Frame route has a frame policy")
	}
	for _, p := range r.Policy {
		if !slices.Contains(frameAdditions, p) {
			issues = append(issues, fmt.Sprintf("frame policy entry %q is not one of %q", p, frameAdditions))
		}
	}
	if r.Form != nil {
		if r.Kind == Upload {
			issues = append(issues, "an Upload streams its body and declares no Form")
		} else if _, err := formType(r.Form); err != nil {
			issues = append(issues, err.Error())
		}
	}
	if r.Limits.MaxFormBytes < 0 || r.Limits.HandlerTimeout < 0 {
		issues = append(issues, "a limit is negative")
	}
	return issues
}

// sessionParam is the path parameter of the rule's first Session From, if any.
func (r Route) sessionParam() string {
	if r.Access.Kind() != access.RuleOn {
		return ""
	}
	for _, f := range r.Access.From() {
		if f.Kind() == access.FromSession {
			return f.Param()
		}
	}
	return ""
}

// formType is the shape of a Form: a non-nil pointer to a struct.
func formType(form any) (*schema.Type, error) {
	t := reflect.TypeOf(form)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() != reflect.Struct {
		return nil, fmt.Errorf("form %T is not a pointer to a struct", form)
	}
	typ, err := schema.ForType(t.Elem())
	if err != nil {
		return nil, fmt.Errorf("form %T: %v", form, err)
	}
	return typ, nil
}

// key is the net/http pattern the route registers under.
func (r Route) key() string {
	if r.Pattern == "/" {
		return r.Method + " /{$}"
	}
	return r.Method + " " + r.Pattern
}

// Config is host.web's entry config (architecture.md §4.1). Zero fields take the
// defaults below. The stream fields are read by host/stream (Stage 2.4).
type Config struct {
	// UnloadGrace bounds how long a route's cleanup waits for its cancelled
	// handlers to return; one still running then is logged and left behind.
	UnloadGrace     time.Duration `json:"unloadGrace,omitempty"`
	Heartbeat       time.Duration `json:"heartbeat,omitempty"`
	WriteTimeout    time.Duration `json:"writeTimeout,omitempty"`
	MaxAge          time.Duration `json:"maxAge,omitempty"`
	ReplayLimit     int           `json:"replayLimit,omitempty"`
	PageEvents      int           `json:"pageEvents,omitempty"`
	StreamsPerPeer  int           `json:"streamsPerPeer,omitempty"`
	InterestsPerTab int           `json:"interestsPerTab,omitempty"`
	TabGrace        time.Duration `json:"tabGrace,omitempty"`
	// ReconnectBurst reconnects are allowed per ReconnectWindow.
	ReconnectBurst  int           `json:"reconnectBurst,omitempty"`
	ReconnectWindow time.Duration `json:"reconnectWindow,omitempty"`
	ReconnectGiveUp int           `json:"reconnectGiveUp,omitempty"`
	LiveMinInterval time.Duration `json:"liveMinInterval,omitempty"`
	// MaxFormBytes bounds a request body; a larger one is 413.
	MaxFormBytes int64 `json:"maxFormBytes,omitempty"`
	// HandlerTimeout bounds a non-stream handler; past it the request is 503.
	HandlerTimeout time.Duration `json:"handlerTimeout,omitempty"`
}

// The defaults of Config (architecture.md §4.1).
const (
	DefaultUnloadGrace     = 5 * time.Second
	DefaultHeartbeat       = 15 * time.Second
	DefaultWriteTimeout    = 10 * time.Second
	DefaultMaxAge          = 30 * time.Minute
	DefaultReplayLimit     = 2000
	DefaultPageEvents      = 100
	DefaultStreamsPerPeer  = 4
	DefaultInterestsPerTab = 128
	DefaultTabGrace        = 2 * time.Minute
	DefaultReconnectBurst  = 10
	DefaultReconnectWindow = 10 * time.Second
	DefaultReconnectGiveUp = 8
	DefaultLiveMinInterval = 50 * time.Millisecond
	DefaultMaxFormBytes    = 1 << 20
	DefaultHandlerTimeout  = 60 * time.Second
)

// WithDefaults is c with every zero or negative field set to its default.
func (c Config) WithDefaults() Config {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	defInt := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.UnloadGrace, DefaultUnloadGrace)
	def(&c.Heartbeat, DefaultHeartbeat)
	def(&c.WriteTimeout, DefaultWriteTimeout)
	def(&c.MaxAge, DefaultMaxAge)
	defInt(&c.ReplayLimit, DefaultReplayLimit)
	defInt(&c.PageEvents, DefaultPageEvents)
	defInt(&c.StreamsPerPeer, DefaultStreamsPerPeer)
	defInt(&c.InterestsPerTab, DefaultInterestsPerTab)
	def(&c.TabGrace, DefaultTabGrace)
	defInt(&c.ReconnectBurst, DefaultReconnectBurst)
	def(&c.ReconnectWindow, DefaultReconnectWindow)
	defInt(&c.ReconnectGiveUp, DefaultReconnectGiveUp)
	def(&c.LiveMinInterval, DefaultLiveMinInterval)
	if c.MaxFormBytes <= 0 {
		c.MaxFormBytes = DefaultMaxFormBytes
	}
	def(&c.HandlerTimeout, DefaultHandlerTimeout)
	return c
}

// Options are the table's collaborators. Every field is optional.
type Options struct {
	// Log reports a handler that outlives its cleanup's grace and a handler panic;
	// nil discards them.
	Log func(format string, args ...any)
	// Origin is the listener's origin ("http://127.0.0.1:8080") a changing
	// request's Origin must equal; nil takes the request's own scheme and Host.
	Origin func() string
	// Peer is the authenticated peer of a request; nil takes listen.PeerFrom.
	Peer func(*http.Request) (listen.Peer, bool)
	// Access decides each request; nil is the owner-only service.
	Access access.Service
	// Resolver resolves an On rule's Session and Workspace parameters; without one
	// such a route answers 500.
	Resolver access.Resolver
}

// Routes is the route table. Its zero value is not usable; build one with New.
type Routes struct {
	cfg  Config
	opts Options

	activator atomic.Pointer[Activator]
	access    atomic.Pointer[access.Service]
	resolver  atomic.Pointer[access.Resolver]
	tabs      atomic.Pointer[Tabs]
	layout    atomic.Pointer[Layout]
	usage     atomic.Pointer[Usage]
	signedOut atomic.Pointer[SignedOut]
	language  atomic.Pointer[Language]

	mu    sync.Mutex // serialises swaps
	table atomic.Pointer[table]
	// features is the Permissions-Policy with the allowances AllowFeature holds.
	features features
}

// New returns an empty table.
func New(cfg Config, opts Options) *Routes {
	if opts.Log == nil {
		opts.Log = func(string, ...any) {}
	}
	if opts.Peer == nil {
		opts.Peer = func(req *http.Request) (listen.Peer, bool) { return listen.PeerFrom(req.Context()) }
	}
	r := &Routes{cfg: cfg.WithDefaults(), opts: opts}
	r.SetAccess(opts.Access)
	r.SetResolver(opts.Resolver)
	empty, _ := build(nil, nil)
	r.table.Store(empty)
	return r
}

// Config is the table's config with its defaults.
func (r *Routes) Config() Config { return r.cfg }

// table is one immutable generation of the routes, the page scripts, and the page
// policy and import map composed for them.
type table struct {
	mux       *http.ServeMux
	entries   []*entry
	byKey     map[string]*entry
	scripts   []*script
	policy    string
	importMap ui.ImportMap
}

// entry is one registered route and the group of the Handle call that added it.
type entry struct {
	route  Route
	key    string
	group  *group
	owner  *cordis.Fiber
	form   *schema.Type
	routes *Routes
}

// build compiles entries into a new table and composes its page policy and import
// map from scripts. A pattern the standard library refuses, or one that conflicts
// with another, is an error and no table is built.
func build(entries []*entry, scripts []*script) (*table, error) {
	t := &table{mux: http.NewServeMux(), entries: entries, byKey: make(map[string]*entry, len(entries)), scripts: scripts}
	t.policy, t.importMap = composePolicy(scripts)
	for _, e := range entries {
		if err := register(t.mux, e); err != nil {
			return nil, err
		}
		t.byKey[e.key] = e
	}
	return t, nil
}

// register adds e to mux; ServeMux panics on a bad or conflicting pattern.
func register(mux *http.ServeMux, e *entry) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = herr.Newf(ReasonInvalid, "route %q: %v", e.route.Name, v)
		}
	}()
	mux.Handle(e.key, e)
	return nil
}

// Handle registers decls as one effect of owner's fiber and returns the effect.
// Every declaration is validated first: a call with any refused declaration, a name
// or a method and pattern already registered (by this call or an earlier one), or a
// pattern that conflicts with a registered one, returns an error and the table is
// unchanged. Disposing the effect, directly or by unloading owner, removes the
// routes, cancels their in-flight handlers and waits for them to return.
func (r *Routes) Handle(owner *cordis.Context, decls ...Route) (*cordis.EffectHandle, error) {
	if owner == nil {
		return nil, herr.New(ReasonInvalid, "routes are registered as the effect of an owner")
	}
	if len(decls) == 0 {
		return nil, herr.New(ReasonInvalid, "no route to register")
	}
	names, keys := map[string]bool{}, map[string]bool{}
	label := make([]string, 0, len(decls))
	for _, d := range decls {
		if reason, issues := d.check(); len(issues) > 0 {
			return nil, herr.Newf(reason, "route %q: %s", d.Name, strings.Join(issues, "; "))
		}
		if names[d.Name] {
			return nil, herr.Newf(ReasonTaken, "route name %q is declared twice", d.Name)
		}
		if keys[d.key()] {
			return nil, herr.Newf(ReasonTaken, "route %q: %s %s is declared twice", d.Name, d.Method, d.Pattern)
		}
		names[d.Name], keys[d.key()] = true, true
		label = append(label, d.Name)
	}
	return owner.Effect("web routes "+strings.Join(label, ","), func() (cordis.Disposer, error) {
		g := newGroup()
		if err := r.add(g, owner.Fiber(), decls); err != nil {
			return nil, err
		}
		return func() error { r.remove(g); return nil }, nil
	})
}

// add swaps in a table holding the current routes and decls, or leaves it as it is.
func (r *Routes) add(g *group, owner *cordis.Fiber, decls []Route) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.table.Load()
	next := slices.Clone(cur.entries)
	for _, d := range decls {
		e := &entry{route: d, key: d.key(), group: g, owner: owner, routes: r}
		e.route.Policy = slices.Clone(d.Policy)
		if d.Form != nil {
			// check has accepted the form, so its shape is known.
			e.form, _ = formType(d.Form)
		}
		for _, have := range cur.entries {
			if have.route.Name == d.Name {
				return herr.Newf(ReasonTaken, "route name %q is already registered", d.Name)
			}
			if have.key == e.key {
				return herr.Newf(ReasonTaken, "route %q: %s %s is already registered by %q", d.Name, d.Method, d.Pattern, have.route.Name)
			}
		}
		next = append(next, e)
	}
	t, err := build(next, cur.scripts)
	if err != nil {
		return err
	}
	r.table.Store(t)
	return nil
}

// remove takes g's routes out of the table, then cancels and waits for their
// handlers.
func (r *Routes) remove(g *group) {
	r.mu.Lock()
	cur := r.table.Load()
	kept := slices.DeleteFunc(slices.Clone(cur.entries), func(e *entry) bool { return e.group == g })
	t, err := build(kept, cur.scripts)
	if err == nil {
		r.table.Store(t)
	}
	r.mu.Unlock()
	if err != nil {
		// Unreachable: a subset of a conflict-free table always builds.
		r.opts.Log("web: rebuilding the route table: %v", err)
	}
	if !g.close(r.cfg.UnloadGrace) {
		r.opts.Log("web: handlers still running when the %s unload grace ended", r.cfg.UnloadGrace)
	}
}

// List is every registered route that is not Absent now, sorted by name.
func (r *Routes) List() []Info {
	t := r.table.Load()
	out := make([]Info, 0, len(t.entries))
	for _, e := range t.entries {
		if e.absent() {
			continue
		}
		out = append(out, Info{Name: e.route.Name, Method: e.route.Method, Pattern: e.route.Pattern,
			Kind: e.route.Kind, Access: e.route.Access, Activation: e.route.Activation, Params: wildcards(e.route.Pattern),
			Owner: e.owner})
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Policy is the page Content-Security-Policy of the current table.
func (r *Routes) Policy() string { return r.table.Load().policy }

// ServeHTTP dispatches req over the current table, loaded once: the match, the
// handler and the page policy come from one generation. The security headers are
// set before dispatch, so a 404 or 405 carries them too.
//
// A path that is not clean (a dot segment, a doubled slash) is 404 rather than
// ServeMux's redirect, so no route, a Download subtree included, is reached by a
// path naming something else.
func (r *Routes) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	t := r.table.Load()
	setSecurityHeaders(w.Header(), t.policy, referrerPage, r.features.policy())
	req = req.WithContext(context.WithValue(req.Context(), generationKey{}, t))
	if !cleanPath(req.URL.Path) {
		r.unmatched(w, req, http.StatusNotFound)
		return
	}
	h, pattern := t.mux.Handler(req)
	if pattern != "" {
		t.mux.ServeHTTP(w, req) // sets the path values Handler does not
		return
	}
	// No route: ServeMux's own answer is a plain-text 404 or 405 (or a redirect to
	// the slash form). A 404 or 405 is rendered as a Problem instead.
	c := &captured{header: http.Header{}}
	h.ServeHTTP(c, req)
	switch c.code {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		if allow := c.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		r.unmatched(w, req, c.code)
	default:
		for k, v := range c.header {
			w.Header()[k] = v
		}
		w.WriteHeader(c.code)
		w.Write(c.body.Bytes())
	}
}

// unmatched answers a request no route takes as a Problem with a request id.
func (r *Routes) unmatched(w http.ResponseWriter, req *http.Request, status int) {
	id := newRequestID()
	w.Header().Set(HeaderRequestID, id)
	peer, _ := r.opts.Peer(req)
	writeProblem(w, req, langOf(req, peer, r.language.Load()), &Problem{Status: status, RequestID: id})
}

// captured holds ServeMux's answer to an unmatched request.
type captured struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (c *captured) Header() http.Header { return c.header }
func (c *captured) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
}
func (c *captured) Write(b []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	return c.body.Write(b)
}

// cleanPath reports whether p is its own path.Clean, its trailing slash kept.
func cleanPath(p string) bool {
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c == p
}

// Streams reports whether req matches a Stream or Socket route of the current
// table: the listener mount's Stream function, so both wait for Ready and are
// never compressed.
func (r *Routes) Streams(req *http.Request) bool {
	e := r.match(req)
	return e != nil && e.route.Kind.longLived()
}

// match is the entry of the current table req matches, or nil.
func (r *Routes) match(req *http.Request) *entry {
	t := r.table.Load()
	_, pattern := t.mux.Handler(req)
	return t.byKey[pattern]
}

// Classify is the listener mount's admission class of req: the class of a matched
// Public route's rule (A18), Required for every other request, matched or not.
func (r *Routes) Classify(req *http.Request) listen.Class {
	e := r.match(req)
	if e == nil || e.route.Access.Kind() != access.RulePublic {
		return listen.Required
	}
	if e.route.Access.Class() == access.ClassCallback {
		return listen.Callback
	}
	return listen.Anonymous
}

// Uncompressed reports whether req matches a Download route, whose bytes carry
// their own caching and range semantics and are never compressed on the fly
// (DH-T-HOST-7).
func (r *Routes) Uncompressed(req *http.Request) bool {
	e := r.match(req)
	return e != nil && e.route.Kind == Download
}

// Headers writes the security headers of the current table on an answer the
// listener writes itself: the launch exchange.
func (r *Routes) Headers(h http.Header) {
	setSecurityHeaders(h, r.table.Load().policy, referrerExchange, r.features.policy())
}

// SignedOut is the message that tells a browser the listener does not admit why its
// session ended, when the owner of that session knows; false keeps the listener's
// own. It changes the words of a 401 only, never the refusal.
type SignedOut func(req *http.Request) (ui.MsgKey, bool)

// SetSignedOut installs the explanation of ended sessions; nil removes it.
func (r *Routes) SetSignedOut(f SignedOut) {
	if f == nil {
		r.signedOut.Store(nil)
		return
	}
	r.signedOut.Store(&f)
}

// Refuse renders a refusal the listener decides as a Problem, with the security
// headers and a request id; the Detail says the listener's reason in the
// request's language and carries the reason itself. A foreign origin
// is web/forgery, a denied class access/denied, a fault web/internal, and a 503
// (the host still starting) carries Retry-After.
func (r *Routes) Refuse(w http.ResponseWriter, req *http.Request, status int, reason herr.Reason) {
	setSecurityHeaders(w.Header(), r.table.Load().policy, referrerPage, r.features.policy())
	p := &Problem{Status: status, Key: refuseKey(reason), Args: []any{string(reason)}, Reason: string(reason),
		RequestID: newRequestID()}
	if f := r.signedOut.Load(); f != nil && reason == listen.ReasonUnauthorized {
		if key, ok := (*f)(req); ok {
			p.Key, p.Args = key, nil
		}
	}
	switch {
	case reason == listen.ReasonOrigin:
		p.Code = CodeForgery
	case reason == listen.ReasonDenied:
		p.Code = CodeDenied
	case status == http.StatusInternalServerError:
		p.Code = CodeInternal
	case status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests:
		p.RetryAfter = 1
	}
	w.Header().Set(HeaderRequestID, p.RequestID)
	writeProblem(w, req, resolveLang(req), p)
}

// ServeHTTP runs the route's pipeline with a context that also ends when the
// route's owner unloads. A request dispatched over a table its route has just left
// is 404. The listener decides whether a request streams (gated on Ready, never
// compressed) over the table generation it saw before admission; the table may be
// swapped while the request is admitted. A Stream route reached by a request the
// listener did not treat as a stream is refused 503 before its handler runs, so no
// stream handler runs ungated or compressed. The opposite mismatch only gates a
// non-stream route more strictly and is served.
func (e *entry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if e.absent() {
		e.routes.reply(w, req, e, &Problem{Status: http.StatusNotFound})
		return
	}
	if e.route.Kind.longLived() {
		if stream, ok := listen.Streaming(req.Context()); ok && !stream {
			e.routes.reply(w, req, e, &Problem{Status: http.StatusServiceUnavailable, Key: msgRouteChanged, RetryAfter: 1})
			return
		}
	}
	g := e.group
	if !g.enter() {
		e.routes.reply(w, req, e, &Problem{Status: http.StatusNotFound})
		return
	}
	defer g.leave()
	ctx, cancel := context.WithCancelCause(req.Context())
	defer cancel(nil)
	stop := context.AfterFunc(g.ctx, func() { cancel(context.Cause(g.ctx)) })
	defer stop()
	e.routes.serve(w, req.WithContext(ctx), e)
}

func (e *entry) absent() bool { return e.route.Absent != nil && e.route.Absent() }

// group is the lifetime of the routes of one Handle call and their handlers.
type group struct {
	ctx    context.Context
	cancel context.CancelCauseFunc

	mu      sync.Mutex
	closed  bool
	open    int
	drained chan struct{}
}

func newGroup() *group {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &group{ctx: ctx, cancel: cancel}
}

func (g *group) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.open++
	return true
}

func (g *group) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open--
	if g.open == 0 && g.drained != nil {
		close(g.drained)
		g.drained = nil
	}
}

// close refuses new handlers, cancels the running ones and waits up to grace for
// them to return; it reports whether they did.
func (g *group) close(grace time.Duration) bool {
	g.mu.Lock()
	g.closed = true
	done := make(chan struct{})
	if g.open == 0 {
		close(done)
	} else {
		g.drained = done
	}
	g.mu.Unlock()
	g.cancel(ErrUnloaded)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}
