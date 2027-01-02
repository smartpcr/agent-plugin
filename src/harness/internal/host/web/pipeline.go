package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// TokenField is the form field, and HeaderToken the header, that carries the
// peer's form token on every Action and Upload.
const (
	TokenField  = "_token"
	HeaderToken = "X-DSH-Token"
)

// Activator gives a request's session a live agent (Activation). host/agent
// installs one (Stage 3.x); until then LiveOnly answers 409 and MayResume 503.
type Activator interface {
	// Live reports whether the session has a live agent.
	Live(ctx context.Context, session string) bool
	// Resume makes the session's agent live, once. An error that is a Refusal
	// answers its Problem; any other is 503.
	Resume(ctx context.Context, session string) error
}

// Refusal is a Resume error that refuses the request with its own Problem (no
// such session, a writer held elsewhere, a broken preset) in place of the 503
// of a failed activation.
type Refusal interface {
	error
	Problem(rq *Request) *Problem
}

// Deferring is an Activator that leaves some requests' activation to their
// handler, whose command checks the request before it resumes the session.
// For a request Defers reports, the pipeline calls neither Live nor Resume.
type Deferring interface {
	Defers(rq *Request) bool
}

// SetActivator installs a; nil removes it.
func (r *Routes) SetActivator(a Activator) {
	if a == nil {
		r.activator.Store(nil)
		return
	}
	r.activator.Store(&a)
}

// SetAccess installs the access service; nil installs the owner-only service.
func (r *Routes) SetAccess(s access.Service) {
	if s == nil {
		s = access.NewService(nil)
	}
	r.access.Store(&s)
}

// SetResolver installs the resolver of On rules' Session and Workspace
// parameters; nil removes it.
func (r *Routes) SetResolver(res access.Resolver) {
	if res == nil {
		r.resolver.Store(nil)
		return
	}
	r.resolver.Store(&res)
}

func (r *Routes) accessService() access.Service { return *r.access.Load() }

// HeaderTab names the browser tab on every htmx request; the page layout puts it
// on <body hx-headers>, and a stream request carries the same id as its tab= query
// (architecture.md §4.3, I-6).
const HeaderTab = "X-Dsh-Tab"

// Tab is a browser tab as a handler reaches it (rq.Tab). A fragment route that
// renders a live region calls Watch; a collapse or close request calls Unwatch. The
// browser never watches. host/stream implements it; this package cannot import
// host/stream, which imports it.
type Tab interface {
	ID() string
	Watch(topic, key string) error
	Unwatch(topic, key string)
}

// Tabs finds a request's tab; host.stream installs it.
type Tabs interface {
	// Tab is the known tab id of p; false for an unknown id or another principal's.
	Tab(id string, p access.Principal) (Tab, bool)
	// NewTab mints a tab for p, at the first render of a page.
	NewTab(p access.Principal) Tab
}

// ErrNoTab is Watch's error on a request whose tab the host does not know.
var ErrNoTab = errors.New("web: the request names no known tab")

// SetTabs installs the tab table; nil removes it.
func (r *Routes) SetTabs(t Tabs) {
	if t == nil {
		r.tabs.Store(nil)
		return
	}
	r.tabs.Store(&t)
}

// Layout writes p as one complete document for env; ui.shell installs it. For
// an htmx request (env.Partial) it writes only what replaces #main. It must
// write nothing when it fails.
type Layout func(ctx context.Context, w io.Writer, env ui.Req, p ui.Page) error

// SetLayout installs the page layout every Page route's full navigation is drawn
// through (M3-C-4); an htmx request gets the layout's #main content. nil
// removes it, and a Page route then answers its fragment alone.
func (r *Routes) SetLayout(l Layout) {
	if l == nil {
		r.layout.Store(nil)
		return
	}
	r.layout.Store(&l)
}

// noTab is the tab of a request whose id is missing or unknown: its Watch fails.
type noTab struct{ id string }

func (t noTab) ID() string               { return t.id }
func (noTab) Watch(string, string) error { return ErrNoTab }
func (noTab) Unwatch(string, string)     {}

// Request is one matched request as a handler sees it.
type Request struct {
	ctx       context.Context
	http      *http.Request
	route     *Route
	peer      listen.Peer
	form      any
	requestID string
	multipart *multipart.Reader
	parts     *formReader // what multipart reads
	body      *bodyReader
	access    access.Service
	decision  access.Decision
	resources []access.Resource
	tabs      *Tabs
	language  *Language
	// endRead ends the connection's read (stopRead).
	endRead func()
	// verdict is what ReadBody found, once bodyRead.
	verdict  *Problem
	bodyRead bool
}

// tabID is the tab the request names: the tab header, else the tab= query.
func (rq *Request) tabID() string { return tabOf(rq.http) }

// pageTab is the tab a page's document carries: the one the request names when
// the table knows it for the request's peer, else one minted there, so the
// page's first stream finds a known tab rather than a reset (architecture.md,
// stream.Tab: minted into the page layout at first render). Without a table or
// a peer it is the named id, and the layout mints its own.
func (rq *Request) pageTab() string {
	id := rq.tabID()
	if rq.tabs == nil || rq.peer == nil {
		return id
	}
	if _, ok := (*rq.tabs).Tab(id, rq.Principal()); ok && id != "" {
		return id
	}
	return (*rq.tabs).NewTab(rq.Principal()).ID()
}

// Tab is the request's browser tab; never nil. Without a known tab of the
// request's principal its Watch fails with ErrNoTab.
func (rq *Request) Tab() Tab {
	id := rq.tabID()
	if id != "" && rq.tabs != nil {
		if t, ok := (*rq.tabs).Tab(id, rq.Principal()); ok {
			return t
		}
	}
	return noTab{id: id}
}

// Context ends with the client, the listener, the handler timeout or the owner.
func (rq *Request) Context() context.Context { return rq.ctx }

// Route is the matched route's name.
func (rq *Request) Route() string { return rq.route.Name }

// Decision is the access decision that admitted the request; zero on a rule that
// is not decided (Public, Admitted).
func (rq *Request) Decision() access.Decision { return rq.decision }

// Resources are the resources an On rule was decided on; nil on any other rule.
// A stream re-decides them when access changes.
func (rq *Request) Resources() []access.Resource { return slices.Clone(rq.resources) }

// TLS reports whether the request arrived over TLS.
func (rq *Request) TLS() bool { return rq.http.TLS != nil }

// Filter is what of kind the request's principal may see in a list route.
func (rq *Request) Filter(kind string) access.Filter {
	return rq.access.Filter(rq.ctx, rq.Principal(), kind)
}

// Peer is the authenticated peer; nil on a Public route reached without one.
func (rq *Request) Peer() listen.Peer { return rq.peer }

// Principal is who the request acts as; anonymous without a peer.
func (rq *Request) Principal() access.Principal {
	if rq.peer == nil {
		return access.Principal{Kind: "anonymous"}
	}
	return rq.peer.Principal()
}

// RequestID is the id of the request, on its log line and in its Problem.
func (rq *Request) RequestID() string { return rq.requestID }

// Param is the value of a path parameter the rule names as Opaque; any other name
// is "". Session and workspace parameters are read through Session and Workspace.
func (rq *Request) Param(name string) string { return rq.from(access.FromOpaque, name) }

// Session is the session id of the rule's Session parameter name.
func (rq *Request) Session(name string) string { return rq.from(access.FromSession, name) }

// Workspace is the workspace id of the rule's Workspace parameter name.
func (rq *Request) Workspace(name string) string { return rq.from(access.FromWorkspace, name) }

func (rq *Request) from(kind access.FromKind, name string) string {
	for _, f := range rq.route.Access.From() {
		if f.Kind() == kind && f.Param() == name {
			return rq.http.PathValue(name)
		}
	}
	return ""
}

// Form is the decoded form: a pointer of the route's Form type; nil without one.
func (rq *Request) Form() any { return rq.form }

// FormAs is the request's decoded form as T, the pointer type its route
// declared in Route.Form. A route whose declared Form is not a T is a
// programming error; it is answered as the pipeline's internal-error Problem,
// never a panic, whose Detail names the route and both form types.
func FormAs[T any](rq *Request) (T, *Problem) {
	f, ok := rq.form.(T)
	if !ok {
		var zero T
		route := ""
		if rq.route != nil {
			route = rq.route.Name
		}
		return zero, &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID,
			Detail: fmt.Sprintf("route %q: form %T, want %T", route, rq.form, zero)}
	}
	return f, nil
}

// Multipart is an Upload's body after its _token part; nil on other kinds.
func (rq *Request) Multipart() *multipart.Reader { return rq.multipart }

// ReadBody runs read, the handler's reading of the form, then reads the HTTP body
// to its end, and returns why the request is refused, or nil once the whole body
// was accepted. An Upload that starts work which outlives the request calls it
// first: the end of the multipart form is not the end of the body, so without it
// the pipeline may still refuse the request after the handler succeeded. After a
// nil the handler's answer is sent as it is, however late it comes.
//
// The connection's read ends with the request's context, so a stalled client
// fails read; ReadBody never returns before read has. The multipart reader gives
// read a plain io.EOF only for the form's closing boundary, and another error when
// the body ends before it. An error of read means the body could not be read; a reason of the handler's own to refuse is kept by the
// handler, which answers it. A second call gives the first one's answer. The
// refusal is the 413 of a body over the route's limit, a 503 when the handler's
// time has passed or the route is being removed, or the 400 of a broken body, a
// form without its closing boundary among them.
func (rq *Request) ReadBody(read func() error) *Problem {
	if !rq.bodyRead {
		// A panic in read leaves a refusal behind.
		rq.bodyRead, rq.verdict = true, bodyProblem(nil)
		rq.verdict = rq.readBody(read)
	}
	return rq.verdict
}

func (rq *Request) readBody(read func() error) *Problem {
	inTime := rq.parts.demand()
	err := rq.readHere(read)
	rest := rq.body.overflow(rq.ctx, rq.endRead)
	if rest != nil && rest.Status == http.StatusRequestEntityTooLarge {
		return rest
	}
	switch cause := context.Cause(rq.ctx); {
	case errors.Is(cause, errHandlerTimeout):
		return handlerTimedOut()
	case errors.Is(cause, ErrUnloaded):
		return &Problem{Status: http.StatusServiceUnavailable, Key: msgRouteChanged, RetryAfter: 1}
	case cause != nil:
		return bodyProblem(cause)
	case err != nil || !inTime:
		return bodyProblem(err)
	}
	return rest
}

// readHere runs read on this goroutine, with the connection's read ended when the
// context ends. It waits for a stop under way, which must not reach the next
// request of the connection.
func (rq *Request) readHere(read func() error) error {
	stopped := make(chan struct{})
	release := context.AfterFunc(rq.ctx, func() {
		defer close(stopped)
		rq.endRead()
	})
	defer func() {
		if !release() {
			<-stopped
		}
	}()
	return read()
}

// URL is a copy of the request URL; a Download subtree route reads the path below
// its pattern from it.
func (rq *Request) URL() url.URL { return *rq.http.URL }

// Header is a request header.
func (rq *Request) Header(name string) string { return rq.http.Header.Get(name) }

// Env is the view environment of the request, resolved on the host
// (DH-ADR-GOUISTACK-8): the language the principal stored, else the lang cookie,
// else Accept-Language, else English; its direction; the zone and theme cookies;
// the tab; the platform
// from the user agent; Partial for an htmx request; and the admitted principal
// and its form token.
func (rq *Request) Env() ui.Req {
	env := envOf(rq.http, rq.lang())
	p := rq.Principal()
	env.Principal = ui.Principal{Kind: string(p.Kind), ID: p.ID}
	if rq.peer != nil {
		env.FormToken = rq.peer.FormToken()
	}
	return env
}

// lang is the language of the request, its problem answers included.
func (rq *Request) lang() string { return langOf(rq.http, rq.peer, rq.language) }

// newRequestID is 16 random hex characters.
func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var errHandlerTimeout = errors.New("web: the handler timeout passed")

// serve is the pipeline of one matched request: forgery, access, form,
// activation, then Handle, and the rendering of its Response.
func (r *Routes) serve(w http.ResponseWriter, req *http.Request, e *entry) {
	rq := &Request{ctx: req.Context(), http: req, route: &e.route, requestID: newRequestID(), access: r.accessService(), tabs: r.tabs.Load(), language: r.language.Load()}
	rq.endRead = r.stopRead(w, rq)
	w.Header().Set(HeaderRequestID, rq.requestID)
	w.Header().Set("Cache-Control", "no-store")
	switch e.route.Kind {
	case Download:
		w.Header().Set(HeaderCSP, downloadPolicy)
	case Frame:
		w.Header().Set(HeaderCSP, framePolicy(w.Header().Get(HeaderCSP), e.route.Policy))
	}
	rq.peer, _ = r.opts.Peer(req)
	if !e.route.Kind.longLived() {
		// The deadline starts before admission: the form and an Upload's token
		// part are read under it, so a client that stalls its body cannot hold
		// the request, or the route's unload, past it.
		timeout := e.route.Limits.HandlerTimeout
		if timeout <= 0 {
			timeout = r.cfg.HandlerTimeout
		}
		ctx, cancel := context.WithTimeoutCause(rq.ctx, timeout, errHandlerTimeout)
		defer cancel()
		rq.ctx = ctx
	}
	if p := r.admit(w, rq, e); p != nil {
		r.reply(w, req, e, p, rq)
		return
	}
	if p := r.activate(rq, e); p != nil {
		r.reply(w, req, e, p, rq)
		return
	}
	resp := r.handle(rq, e)
	if e.route.Kind.changing() {
		// The rest of the body is read under the handler's deadline and the
		// route's lifetime: 413 past the limit replaces any answer; a failed or
		// unfinished body replaces a success, never a refusal the handler chose.
		// A handler that called ReadBody has had the body read and judged.
		p := rq.verdict
		if !rq.bodyRead {
			p = rq.body.overflow(rq.ctx, rq.endRead)
		}
		if p != nil {
			if _, refused := resp.(*Problem); !refused || p.Status == http.StatusRequestEntityTooLarge {
				resp = p
			}
		}
	}
	r.reply(w, req, e, resp, rq)
	r.countShortcut(req, rq, resp)
}

// admit runs the forgery check, the access decision and the form decode; a non-nil
// Problem refuses the request before its handler. The body is read under rq.ctx.
func (r *Routes) admit(w http.ResponseWriter, rq *Request, e *entry) *Problem {
	req := rq.http
	limit := e.route.Limits.MaxFormBytes
	if limit <= 0 {
		limit = r.cfg.MaxFormBytes
	}
	changing := e.route.Kind.changing()
	if (changing || e.route.Kind == Socket) && !r.sameOrigin(req) {
		return &Problem{Status: http.StatusForbidden, Code: CodeForgery, Key: msgForgeryOrigin}
	}
	if req.ContentLength > limit {
		return tooLarge()
	}
	if req.Body != nil && req.Body != http.NoBody {
		rq.body = &bodyReader{ReadCloser: http.MaxBytesReader(nil, req.Body, limit)}
		req.Body = rq.body
	}
	var values url.Values
	var token string
	switch e.route.Kind {
	case Action:
		var p *Problem
		if values, p = readForm(rq.ctx, r.stopRead(w, rq), req); p != nil {
			return p
		}
		token = values.Get(TokenField)
	case Upload:
		if rq.body != nil {
			rq.parts = newFormReader(rq.body)
			req.Body = rq.parts
		}
		mr, err := req.MultipartReader()
		if err != nil {
			return &Problem{Status: http.StatusBadRequest, Code: CodeBadRequest, Key: msgUploadNotMultipart}
		}
		rq.multipart = mr
		if token = req.Header.Get(HeaderToken); token == "" {
			if token, err = readAside(rq.ctx, r.stopRead(w, rq), func() (string, error) { return firstToken(mr) }); err != nil {
				return bodyProblem(err)
			}
		}
	default:
		values = req.URL.Query()
	}
	if changing {
		if h := req.Header.Get(HeaderToken); h != "" && token == "" {
			token = h
		}
		if !r.tokenValid(rq.peer, token) {
			return &Problem{Status: http.StatusForbidden, Code: CodeForgery, Key: msgForgeryToken}
		}
	}
	if p := r.decide(rq, e); p != nil {
		return p
	}
	return r.decode(rq, e, values)
}

// sameOrigin is the origin half of the forgery check: Sec-Fetch-Site, when sent,
// must be same-origin; otherwise Origin must equal the listener's.
func (r *Routes) sameOrigin(req *http.Request) bool {
	if site := req.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	origin := req.Header.Get("Origin")
	if origin == "" {
		return false
	}
	want := ""
	if r.opts.Origin != nil {
		want = r.opts.Origin()
	}
	if want == "" {
		scheme := "http"
		if req.TLS != nil {
			scheme = "https"
		}
		want = scheme + "://" + req.Host
	}
	return strings.EqualFold(origin, want)
}

// tokenValid is the token half: token equals the peer's non-empty form token.
func (r *Routes) tokenValid(peer listen.Peer, token string) bool {
	if peer == nil || token == "" {
		return false
	}
	want := peer.FormToken()
	return want != "" && subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1
}

// errFormOpen ends a body whose multipart form was not closed.
var errFormOpen = errors.New("the body ended before the form's closing boundary")

// formReader is an Upload's body as its multipart reader reads it. That reader
// gives its plain io.EOF for the form's closing boundary, but also for a body that
// stops after another boundary or inside a part's header. Once ReadBody has made
// it strict, the body's end is therefore errFormOpen, so only a closing boundary
// that the multipart reader itself accepts gives io.EOF. Until then, and on a
// route that does not call ReadBody, it passes on the body's bytes and its end.
//
// The end always comes in a read of its own: the multipart reader keeps the first
// error it is given, and a short form arrives whole, with its io.EOF, while its
// token is read.
type formReader struct {
	io.ReadCloser
	strict bool
	ended  bool   // the body's own io.EOF was passed on
	over   bool   // the body was read to its end
	broke  bool   // the body's first line break was read
	last   byte   // the last byte read before it
	nl     []byte // the form's line break, as its first line has it
}

func newFormReader(body io.ReadCloser) *formReader {
	return &formReader{ReadCloser: body, nl: []byte("\r\n")}
}

// demand makes f strict. It reports whether that came in time: a form that ends in
// the middle of its token part has already given its reader the io.EOF.
func (f *formReader) demand() bool {
	if f == nil {
		return true
	}
	f.strict = true
	return !f.ended
}

func (f *formReader) Read(p []byte) (int, error) {
	if !f.over {
		n, err := f.ReadCloser.Read(p)
		f.note(p[:n])
		if err != io.EOF {
			return n, err
		}
		f.over = true
		if n > 0 {
			return n, nil
		}
	}
	if !f.strict {
		f.ended = true
		return 0, io.EOF
	}
	// A closing boundary may be the body's last bytes, without a line break, which
	// the multipart reader takes only right before an io.EOF. So one is added.
	if len(f.nl) == 0 {
		return 0, errFormOpen
	}
	n := copy(p, f.nl)
	f.nl = f.nl[n:]
	return n, nil
}

// note learns from b, the body's next bytes, which line break the form uses.
func (f *formReader) note(b []byte) {
	if f.broke || len(b) == 0 {
		return
	}
	i := bytes.IndexByte(b, '\n')
	if i > 0 {
		f.last = b[i-1]
	}
	if i < 0 {
		f.last = b[len(b)-1]
		return
	}
	f.broke = true
	if f.last != '\r' {
		f.nl = []byte("\n")
	}
}

// firstToken reads an Upload's first part, which must be the _token field.
func firstToken(mr *multipart.Reader) (string, error) {
	part, err := mr.NextPart()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		return "", err
	}
	defer part.Close()
	if part.FormName() != TokenField {
		return "", nil
	}
	b, err := io.ReadAll(io.LimitReader(part, 256))
	return string(b), err
}

// bodyProblem is the answer to a body that could not be read: 413 past the limit,
// 400 otherwise.
func bodyProblem(err error) *Problem {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return tooLarge()
	}
	return &Problem{Status: http.StatusBadRequest, Code: CodeBadRequest, Key: msgBodyUnreadable}
}

func tooLarge() *Problem {
	return &Problem{Status: http.StatusRequestEntityTooLarge, Code: CodeBadRequest, Key: msgBodyTooLarge}
}

// readForm reads an Action's whole body, for every method (Request.ParseForm reads
// none for DELETE): an empty body, an application/x-www-form-urlencoded form, or a
// multipart/form-data form of fields only (files go to an Upload route). The body
// is read until ctx ends, as readAside does.
func readForm(ctx context.Context, stop func(), req *http.Request) (url.Values, *Problem) {
	if req.Body == nil || req.Body == http.NoBody {
		return url.Values{}, nil
	}
	b, err := readAside(ctx, stop, func() ([]byte, error) { return io.ReadAll(req.Body) })
	if err != nil {
		return nil, bodyProblem(err)
	}
	if len(b) == 0 {
		return url.Values{}, nil
	}
	media, params, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	switch media {
	case "application/x-www-form-urlencoded":
	case "multipart/form-data":
		return multipartFields(b, params["boundary"])
	default:
		return nil, &Problem{Status: http.StatusBadRequest, Code: CodeBadRequest, Key: msgFormNotURLEncoded}
	}
	values, err := url.ParseQuery(string(b))
	if err != nil {
		return nil, &Problem{Status: http.StatusBadRequest, Code: CodeBadRequest, Key: msgFormUnparsable}
	}
	return values, nil
}

// multipartFields are the fields of the multipart form b, already read under the
// size limit; a file part is refused.
func multipartFields(b []byte, boundary string) (url.Values, *Problem) {
	bad := func(detail string) (url.Values, *Problem) {
		return nil, &Problem{Status: http.StatusBadRequest, Code: CodeBadRequest, Detail: detail}
	}
	if boundary == "" {
		return bad("the multipart form names no boundary")
	}
	values := url.Values{}
	mr := multipart.NewReader(bytes.NewReader(b), boundary)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return values, nil
		}
		if err != nil {
			return bad("the form could not be parsed")
		}
		if part.FileName() != "" || part.FormName() == "" {
			_ = part.Close()
			return bad("an action's multipart form carries named fields only; files go to an upload")
		}
		v, err := io.ReadAll(part)
		_ = part.Close()
		if err != nil {
			return bad("the form could not be parsed")
		}
		values.Add(part.FormName(), string(v))
	}
}

// stopRead returns the stop of readAside and overflow for rq: it sets the
// connection's read deadline to now, which ends a pending body read on a real
// connection. When the writer cannot set it (http.ErrNotSupported, a wrapped
// writer without Unwrap, some HTTP/2 streams) or setting it fails, the failure is
// logged and the body is closed instead, so the reading goroutine is released.
// The close runs aside: an HTTP/1 body's Close waits for a pending Read.
func (r *Routes) stopRead(w http.ResponseWriter, rq *Request) func() {
	return func() {
		err := http.NewResponseController(w).SetReadDeadline(time.Now())
		if err == nil {
			return
		}
		r.opts.Log("web: route %q (request %s): ending the body read: %v; closing the body", rq.route.Name, rq.requestID, err)
		if body := rq.http.Body; body != nil {
			go func() { _ = body.Close() }()
		}
	}
}

// readAside runs read, a read of the request body, aside until ctx ends (the
// handler deadline, or the route unloading). When ctx ends first, stop ends the
// read (see stopRead) and the error wraps the cause; the server closes the body
// once the answer is written.
func readAside[T any](ctx context.Context, stop func(), read func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := read()
		done <- result{v, err}
	}()
	select {
	case res := <-done:
		return res.v, res.err
	case <-ctx.Done():
		stop()
		var zero T
		return zero, fmt.Errorf("the request body did not arrive in time: %w", context.Cause(ctx))
	}
}

// bodyReader is a request body under the size limit that remembers it was passed:
// a handler may read an Upload lazily, or stop early, and still the request is 413.
type bodyReader struct {
	io.ReadCloser
	over atomic.Bool
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		b.over.Store(true)
	}
	return n, err
}

// overflow reads what the handler left of the body, up to the limit, until ctx
// ends (the handler deadline, or the route unloading). It is the 413 when the body
// passed the limit; the 400 of bodyProblem when the rest could not be read or did
// not arrive before ctx ended; nil otherwise. b may be nil.
//
// The read runs aside so a stalled client cannot hold the answer: when ctx ends
// first, stop ends the read (see stopRead); the server closes the body once the
// answer is written.
func (b *bodyReader) overflow(ctx context.Context, stop func()) *Problem {
	if b == nil {
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, b)
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		stop()
		err = fmt.Errorf("the request body did not arrive in time: %w", context.Cause(ctx))
	}
	if b.over.Load() {
		return tooLarge()
	}
	if err != nil {
		return bodyProblem(err)
	}
	return nil
}

// decide is the access decision of the request (DH-D-API-3): a Public route
// admits anyone; any other needs a peer; Admitted admits every peer that is not
// RoleOnly and Owner the owner only. An On rule resolves its From to resources first, so an unknown
// resource is 404 before any decision, then host.access decides; a denial is 403
// access/denied with the decision's reason.
func (r *Routes) decide(rq *Request, e *entry) *Problem {
	rule := e.route.Access
	if rule.Kind() == access.RulePublic {
		return nil
	}
	if rq.peer == nil {
		return &Problem{Status: http.StatusForbidden, Code: CodeDenied}
	}
	switch rule.Kind() {
	case access.RuleAdmitted:
		if rq.peer.Principal().RoleOnly() {
			return &Problem{Status: http.StatusForbidden, Code: CodeDenied}
		}
		return nil
	case access.RuleOwner:
		if rq.peer.Principal().IsOwner() {
			return nil
		}
		return &Problem{Status: http.StatusForbidden, Code: CodeDenied}
	}
	var res access.Resolver
	if p := r.resolver.Load(); p != nil {
		res = *p
	}
	rs, err := access.Resolve(rq.ctx, res, rule, rq.http.PathValue)
	if errors.Is(err, access.ErrUnknown) {
		return &Problem{Status: http.StatusNotFound, Key: msgResourceNotFound}
	}
	if err != nil {
		r.opts.Log("web: %s: resolving its resources: %v", e.route.Name, err)
		return &Problem{Status: http.StatusInternalServerError, Code: CodeInternal}
	}
	d := rq.access.Decide(rq.ctx, rq.peer.Principal(), e.route.Name, rs)
	if !d.Allowed {
		return &Problem{Status: http.StatusForbidden, Code: CodeDenied, Key: accessKey(d.Reason), Args: []any{d.Reason}, Reason: d.Reason}
	}
	rq.decision, rq.resources = d, rs
	return nil
}

// decode strictly decodes values into a new value of the route's Form: an unknown,
// missing or malformed field is 422. A route without a Form refuses a changing
// request that carries fields other than _token; a GET's query is then ignored.
func (r *Routes) decode(rq *Request, e *entry, values url.Values) *Problem {
	fields := url.Values{}
	for k, v := range values {
		if k != TokenField {
			fields[k] = v
		}
	}
	if e.form == nil {
		if e.route.Kind.changing() && len(fields) > 0 {
			return &Problem{Status: http.StatusUnprocessableEntity, Code: CodeBadRequest, Key: msgFormNoFields}
		}
		return nil
	}
	dst := reflect.New(reflect.TypeOf(e.route.Form).Elem()).Interface()
	if issues := e.form.DecodeForm(fields, dst); len(issues) > 0 {
		return &Problem{Status: http.StatusUnprocessableEntity, Code: CodeBadRequest, Key: msgFormInvalid, Issues: issues}
	}
	rq.form = dst
	return nil
}

// activate gives the session its live agent as the route's Activation says. It
// runs under the handler timeout serve set on rq.ctx; a Stream route has none, so
// its activation alone is bounded by the configured HandlerTimeout. Activation cut
// short by that deadline is the same 503 as a slow handler.
func (r *Routes) activate(rq *Request, e *entry) *Problem {
	if e.route.Activation == None {
		return nil
	}
	ctx := rq.ctx
	if e.route.Kind.longLived() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, r.cfg.HandlerTimeout, errHandlerTimeout)
		defer cancel()
	}
	tooLong := func() *Problem {
		if errors.Is(context.Cause(ctx), errHandlerTimeout) {
			return handlerTimedOut()
		}
		return nil
	}
	sid := rq.Session(e.route.sessionParam())
	var act Activator
	if p := r.activator.Load(); p != nil {
		act = *p
	}
	if d, ok := act.(Deferring); ok && e.route.Activation == MayResume && d.Defers(rq) {
		return nil
	}
	if act != nil && act.Live(ctx, sid) {
		return nil
	}
	if p := tooLong(); p != nil {
		return p
	}
	if e.route.Activation == LiveOnly {
		return &Problem{Status: http.StatusConflict, Key: msgSessionNotLive}
	}
	if act == nil {
		return &Problem{Status: http.StatusServiceUnavailable, Key: msgSessionNoResume, RetryAfter: 5}
	}
	if err := act.Resume(ctx, sid); err != nil {
		if p := tooLong(); p != nil {
			return p
		}
		if ref, ok := errors.AsType[Refusal](err); ok {
			if p := ref.Problem(rq); p != nil {
				return p
			}
		}
		return &Problem{Status: http.StatusServiceUnavailable, Key: msgSessionResumeFailed, RetryAfter: 5}
	}
	return nil
}

func handlerTimedOut() *Problem {
	return &Problem{Status: http.StatusServiceUnavailable, Key: msgHandlerTimeout, RetryAfter: 1}
}

// handle runs Handle under the handler timeout serve set on rq.ctx and recovers a
// panic as 500. An answer after the timeout is a 503, unless ReadBody accepted
// the body: what the handler then started must not be answered as refused.
func (r *Routes) handle(rq *Request, e *entry) (resp Response) {
	defer func() {
		if v := recover(); v != nil {
			r.opts.Log("web: route %q (request %s) panicked: %v", e.route.Name, rq.requestID, v)
			resp = &Problem{Status: http.StatusInternalServerError, Code: CodeInternal}
		}
	}()
	resp = e.route.Handle(rq)
	accepted := rq.bodyRead && rq.verdict == nil
	if !accepted && errors.Is(context.Cause(rq.ctx), errHandlerTimeout) {
		switch resp.(type) {
		case hijackResponse, upgradeResponse:
		default:
			return handlerTimedOut()
		}
	}
	if resp == nil {
		r.opts.Log("web: route %q returned no response", e.route.Name)
		return &Problem{Status: http.StatusInternalServerError, Code: CodeInternal}
	}
	return resp
}

// contentWriter holds back the refusals http.ServeContent writes itself (412 on
// a failed If-Match or If-Unmodified-Since, 416 on an unsatisfiable range, 500
// on a seek failure) so reply renders them as a Problem; its headers, such as
// the 416's Content-Range, stay. Any other answer passes through.
type contentWriter struct {
	http.ResponseWriter
	refused int
}

func (c *contentWriter) WriteHeader(status int) {
	if status >= http.StatusBadRequest {
		c.refused = status
		return
	}
	c.ResponseWriter.WriteHeader(status)
}

func (c *contentWriter) Write(b []byte) (int, error) {
	if c.refused != 0 {
		return len(b), nil
	}
	return c.ResponseWriter.Write(b)
}

func (c *contentWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// contentProblem is the Problem of a status http.ServeContent refused with.
func contentProblem(status int, requestID string) *Problem {
	switch status {
	case http.StatusPreconditionFailed:
		return &Problem{Status: status, Key: msgDownloadPrecondition, RequestID: requestID}
	case http.StatusRequestedRangeNotSatisfiable:
		return &Problem{Status: status, Key: msgDownloadRange, RequestID: requestID}
	}
	return &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: requestID}
}

// reply writes resp. rqs carries the Request when the pipeline built one.
func (r *Routes) reply(w http.ResponseWriter, req *http.Request, e *entry, resp Response, rqs ...*Request) {
	var rq *Request
	if len(rqs) > 0 {
		rq = rqs[0]
	} else {
		rq = &Request{ctx: req.Context(), http: req, route: &e.route, requestID: newRequestID()}
		w.Header().Set(HeaderRequestID, rq.requestID)
	}
	h := w.Header()
	switch v := resp.(type) {
	case *Problem:
		p := *v
		p.RequestID = rq.requestID
		writeProblem(w, req, rq.lang(), &p)
	case viewResponse:
		env := rq.Env()
		html, err := v.render(env)
		body := html.String()
		var d *delivery
		if l := r.layout.Load(); err == nil && l != nil && e.route.Kind == Page {
			p := v.page
			p.Main = html
			if !env.Partial {
				env.Tab = rq.pageTab()
			}
			var b bytes.Buffer
			var lctx context.Context
			lctx, d = withDelivery(rq.ctx)
			if err = (*l)(lctx, &b, env, p); err == nil {
				body = b.String()
			}
		}
		if err != nil {
			r.opts.Log("web: route %q (request %s): view: %v", e.route.Name, rq.requestID, err)
			writeProblem(w, req, rq.lang(), &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID})
			if v.then != nil {
				v.then(false)
			}
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Add("Vary", "HX-Request")
		if v.then != nil {
			// The length ends the answer at its last byte, so the flush below
			// hands the browser all of it before then runs.
			h.Set("Content-Length", strconv.Itoa(len(body)))
		}
		w.WriteHeader(http.StatusOK)
		delivered := true
		if d == nil && v.then == nil {
			_, err := io.WriteString(w, body)
			delivered = err == nil
		} else {
			delivered = deliver(w, body)
			if delivered {
				d.run()
			}
			if v.then != nil {
				v.then(delivered)
			}
		}
		if delivered {
			r.countPage(rq, e)
		}
	case noContent:
		for _, c := range v.cookies {
			http.SetCookie(w, c)
		}
		w.WriteHeader(http.StatusNoContent)
	case goResponse:
		if !localPath(v.url) {
			r.opts.Log("web: route %q (request %s): Go to %q, not a local path", e.route.Name, rq.requestID, v.url)
			writeProblem(w, req, rq.lang(), &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID})
			return
		}
		for _, c := range v.cookies {
			http.SetCookie(w, c)
		}
		if v.exchange {
			h.Set(HeaderReferrerPolicy, referrerExchange)
		}
		if isHTMX(req) {
			// A full navigation: a page's stream and its tab are bound to the
			// document, so an in-page swap (HX-Location) would leave them on the
			// page the action came from.
			h.Set("HX-Redirect", v.url)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if v.exchange {
			writeOnward(w, rq.lang(), v.url)
			return
		}
		h.Set("Location", v.url)
		w.WriteHeader(http.StatusSeeOther)
	case bytesResponse:
		h.Set(HeaderCSP, downloadPolicy)
		h.Set("Content-Type", v.contentType)
		if v.cache != "" {
			h.Set("Cache-Control", v.cache)
		}
		if v.etag != "" {
			h.Set("ETag", v.etag)
		}
		if v.disposition != "" {
			h.Set("Content-Disposition", v.disposition)
		}
		if rs, ok := v.body.(io.ReadSeeker); ok {
			cw := &contentWriter{ResponseWriter: w}
			http.ServeContent(cw, req, "", time.Time{}, rs)
			if c, ok := v.body.(io.Closer); ok {
				_ = c.Close()
			}
			if cw.refused != 0 {
				h.Del("Content-Length")
				writeProblem(w, req, rq.lang(), contentProblem(cw.refused, rq.requestID))
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		var err error
		if v.body != nil && req.Method != http.MethodHead {
			_, err = io.Copy(w, v.body)
		}
		if c, ok := v.body.(io.Closer); ok {
			_ = c.Close()
		}
		if err != nil {
			// The 200 is sent: only a dropped connection still tells the client
			// that these are not all of the bytes.
			panic(http.ErrAbortHandler)
		}
	case upgradeResponse:
		if e.route.Kind != Socket || v.serve == nil {
			writeProblem(w, req, rq.lang(), &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID})
			return
		}
		v.serve(w, req)
	case hijackResponse:
		if e.route.Kind != Stream || v.serve == nil {
			writeProblem(w, req, rq.lang(), &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID})
			return
		}
		// An event stream is never stored, and a proxy must pass each event on as
		// it is written (architecture.md R-05).
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Accel-Buffering", "no")
		v.serve(w)
	default:
		writeProblem(w, req, rq.lang(), &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID,
			Detail: fmt.Sprintf("unknown response %T", resp)})
	}
}
