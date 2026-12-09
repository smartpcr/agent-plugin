package lsp

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Clock is the time the idle timer and the diagnostics wait read; boot.Clock
// and the test kit's manual clock satisfy it.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Conn is one live server after its handshake, as a transport (lsp/stdio) gives
// it. Call and Notify fail with ReasonServerExited once the server is gone.
type Conn interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
	Notify(ctx context.Context, method string, params any) error
	// OpenClose reports whether the server takes didOpen and didClose; one that
	// does not reads files itself and is sent no document.
	OpenClose() bool
	// Done is closed when the server can carry no more calls: its process
	// ended or its input broke.
	Done() <-chan struct{}
	// Close ends the server: shutdown and exit, then its process tree.
	Close(ctx context.Context) error
}

// Notifications receives a server's notifications.
type Notifications func(method string, params json.RawMessage)

// Dialer starts a server and completes its handshake. ctx bounds the start only:
// the server outlives it, until Conn.Close.
type Dialer func(ctx context.Context, on Notifications) (Conn, error)

// ClientOptions configure a Client.
type ClientOptions struct {
	// Languages maps an extension to the language id didOpen sends.
	Languages map[string]string
	Dial      Dialer
	// MaxConcurrent bounds overlapping queries (default 4).
	MaxConcurrent int
	// IdleTimeout stops the server after that long with no query; zero never.
	IdleTimeout time.Duration
	Clock       Clock // nil is the real clock
}

// Client is the core every provider shares for one server, workspace root and
// world: it starts the server on first use, keeps the open-document table,
// retries an in-flight query once on a fresh server when the server dies, and
// stops the server after IdleTimeout without a query.
type Client struct {
	o   ClientOptions
	sem chan struct{}

	mu       sync.Mutex
	conn     Conn
	gen      int
	starting chan struct{}
	active   int
	idleSeq  int
	closed   bool
	done     chan struct{}
	progress map[string]struct{}
	diags    map[string]diagReport
	diagSeq  int
	diagCh   chan struct{}
	// versionedGen is the generation of the live server once it has sent a
	// versioned diagnostics report; its versionless reports are then the
	// clearing reports of closed documents, never a fresh answer.
	versionedGen int
	closing      sync.WaitGroup // closes of servers taken off conn, which Close awaits

	docMu sync.Mutex // the table and every document notification, in order
	docs  map[string]*document
	// lastVersion is the last document version handed out. Versions rise
	// across the whole client, so a reopened document never reuses the
	// version of its closed copy, whose clearing report may still be in flight.
	lastVersion int
}

// document is one open document. sentGen and sentVersion are the server
// generation and version the server last received; sentSeq is the diagnostics
// sequence at that send, so only a later report of that generation is fresh
// from a server that does not version its reports.
type document struct {
	lang, text                    string
	version, refs                 int
	sentGen, sentVersion, sentSeq int
}

// diagReport is a document's last diagnostics, with the generation of the
// server that reported them and the document version they are for, when the
// server said (versioned).
type diagReport struct {
	list      []Diagnostic
	seq, gen  int
	version   int
	versioned bool
}

// NewClient returns a client with no server running.
func NewClient(o ClientOptions) *Client {
	if o.MaxConcurrent <= 0 {
		o.MaxConcurrent = 4
	}
	if o.Clock == nil {
		o.Clock = realClock{}
	}
	return &Client{
		o: o, sem: make(chan struct{}, o.MaxConcurrent), done: make(chan struct{}),
		progress: map[string]struct{}{}, diags: map[string]diagReport{},
		diagCh: make(chan struct{}), docs: map[string]*document{},
	}
}

// Running reports whether a server process is live.
func (c *Client) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// Query answers q, starting the server when none runs. A query in flight when
// the server dies is retried once on a fresh server, which is sent the whole
// open-document table first; a second death is ReasonServerExited.
func (c *Client) Query(ctx context.Context, q Query) (Result, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	defer func() { <-c.sem }()
	if err := c.begin(); err != nil {
		return Result{}, err
	}
	defer c.end()
	var uri string
	if q.Path != "" {
		uri = FileURI(q.Path)
		c.acquire(uri, q)
		defer c.release(uri)
	}
	res, err := c.attempt(ctx, q, uri)
	if herr.Has(err, ReasonServerExited) && ctx.Err() == nil {
		res, err = c.attempt(ctx, q, uri)
	}
	return res, err
}

// Close stops the server and refuses every later query.
func (c *Client) Close(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	close(c.done)
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	var err error
	if conn != nil {
		err = conn.Close(ctx)
	}
	c.closing.Wait()
	return err
}

func (c *Client) begin() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return herr.New(ReasonUnavailable, "the language server provider is closed")
	}
	c.active++
	c.idleSeq++
	return nil
}

func (c *Client) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active--
	if c.active > 0 || c.o.IdleTimeout <= 0 {
		return
	}
	c.idleSeq++
	seq, after := c.idleSeq, c.o.Clock.After(c.o.IdleTimeout)
	go c.idle(seq, after)
}

// idle stops the server when IdleTimeout passed with no query since seq.
func (c *Client) idle(seq int, after <-chan time.Time) {
	select {
	case <-after:
	case <-c.done:
		return
	}
	c.mu.Lock()
	conn := c.conn
	if seq != c.idleSeq || c.active > 0 || conn == nil {
		c.mu.Unlock()
		return
	}
	c.conn = nil
	c.closing.Add(1)
	c.mu.Unlock()
	defer c.closing.Done()
	_ = conn.Close(context.Background())
}

func (c *Client) attempt(ctx context.Context, q Query, uri string) (Result, error) {
	conn, gen, err := c.connect(ctx)
	if err != nil {
		return Result{}, err
	}
	res, err := c.run(ctx, conn, gen, q, uri)
	if herr.Has(err, ReasonServerExited) {
		c.lost(gen)
	}
	return res, err
}

// connect is the live server, started (and sent the open-document table) when
// none is; concurrent callers share one start.
func (c *Client) connect(ctx context.Context) (Conn, int, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil, 0, herr.New(ReasonUnavailable, "the language server provider is closed")
		}
		if c.conn != nil {
			select {
			case <-c.conn.Done():
				gen := c.gen
				c.mu.Unlock()
				c.lost(gen)
				continue
			default:
				conn, gen := c.conn, c.gen
				c.mu.Unlock()
				return conn, gen, nil
			}
		}
		if wait := c.starting; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		}
		started := make(chan struct{})
		c.starting = started
		c.gen++
		gen := c.gen
		c.progress = map[string]struct{}{}
		c.mu.Unlock()

		conn, err := c.o.Dial(ctx, func(method string, params json.RawMessage) {
			c.notification(gen, method, params)
		})
		if err == nil {
			if err = c.replay(ctx, conn, gen); err != nil {
				_ = conn.Close(context.WithoutCancel(ctx))
			}
		}
		c.mu.Lock()
		c.starting = nil
		close(started)
		closed := c.closed
		if err == nil && !closed {
			c.conn = conn
		}
		c.mu.Unlock()
		switch {
		case err != nil:
			return nil, 0, err
		case closed:
			_ = conn.Close(context.WithoutCancel(ctx))
			return nil, 0, herr.New(ReasonUnavailable, "the language server provider is closed")
		}
		return conn, gen, nil
	}
}

// lost drops the server of generation gen, which has died.
func (c *Client) lost(gen int) {
	c.mu.Lock()
	conn := c.conn
	if conn == nil || gen != c.gen {
		c.mu.Unlock()
		return
	}
	c.conn = nil
	c.closing.Add(1)
	c.mu.Unlock()
	defer c.closing.Done()
	_ = conn.Close(context.Background())
}

// replay sends a fresh server every document the table holds.
func (c *Client) replay(ctx context.Context, conn Conn, gen int) error {
	c.docMu.Lock()
	defer c.docMu.Unlock()
	if !conn.OpenClose() {
		return nil
	}
	for uri, d := range c.docs {
		seq := c.reportSeq()
		if err := conn.Notify(ctx, "textDocument/didOpen", didOpen(uri, d)); err != nil {
			return err
		}
		d.sentGen, d.sentVersion, d.sentSeq = gen, d.version, seq
	}
	return nil
}

// reportSeq is the sequence number of the last diagnostics report. It is read
// before a document is sent, so a report the send draws is always later.
func (c *Client) reportSeq() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.diagSeq
}

func didOpen(uri string, d *document) any {
	return map[string]any{"textDocument": map[string]any{
		"uri": uri, "languageId": d.lang, "version": d.version, "text": d.text,
	}}
}

// acquire takes a reference on the document; a text that differs from the
// table's is a new version, which sync sends as a change.
func (c *Client) acquire(uri string, q Query) {
	c.docMu.Lock()
	defer c.docMu.Unlock()
	d := c.docs[uri]
	switch {
	case d == nil:
		c.lastVersion++
		d = &document{lang: c.o.Languages[Ext(q.Path)], text: q.Text, version: c.lastVersion}
		c.docs[uri] = d
	case d.text != q.Text:
		c.lastVersion++
		d.text = q.Text
		d.version = c.lastVersion
	}
	d.refs++
}

// release drops a reference; the last one closes the document in the server.
func (c *Client) release(uri string) {
	c.docMu.Lock()
	defer c.docMu.Unlock()
	d := c.docs[uri]
	if d == nil {
		return
	}
	if d.refs--; d.refs > 0 {
		return
	}
	delete(c.docs, uri)
	c.mu.Lock()
	conn, gen := c.conn, c.gen
	c.mu.Unlock()
	if conn != nil && d.sentGen == gen && conn.OpenClose() {
		ctx, cancel := context.WithTimeout(context.Background(), didCloseWait)
		err := conn.Notify(ctx, "textDocument/didClose", map[string]any{"textDocument": textDocument{uri}})
		cancel()
		if err != nil {
			// The server still holds the document: a later didOpen of it would
			// be a second open, so this server is done.
			go c.lost(gen)
		}
	}
}

// didCloseWait bounds a didClose; a server that takes none within it has
// stopped reading its input.
const didCloseWait = 5 * time.Second

// sync brings the server's copy of the document to the table's version.
func (c *Client) sync(ctx context.Context, conn Conn, gen int, uri string) error {
	c.docMu.Lock()
	defer c.docMu.Unlock()
	d := c.docs[uri]
	if d == nil || !conn.OpenClose() {
		return nil
	}
	seq := c.reportSeq()
	var err error
	switch {
	case d.sentGen != gen:
		err = conn.Notify(ctx, "textDocument/didOpen", didOpen(uri, d))
	case d.sentVersion != d.version:
		err = conn.Notify(ctx, "textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": d.version},
			"contentChanges": []map[string]string{{"text": d.text}},
		})
	default:
		return nil
	}
	if err != nil {
		return err
	}
	d.sentGen, d.sentVersion, d.sentSeq = gen, d.version, seq
	return nil
}

func (c *Client) run(ctx context.Context, conn Conn, gen int, q Query, uri string) (Result, error) {
	if err := c.sync(ctx, conn, gen, uri); err != nil {
		return Result{}, err
	}
	if q.Operation == OpDiagnostics {
		return c.diagnostics(ctx, conn, gen, q, uri)
	}
	method, params, ok := request(q, uri)
	if !ok {
		return Result{}, herr.Newf(ReasonUnsupportedOperation, "unknown operation %q", q.Operation)
	}
	raw, err := conn.Call(ctx, method, params)
	if err != nil {
		return Result{}, err
	}
	res := Result{Indexing: c.indexing()}
	switch q.Operation {
	case OpHover:
		res.Hover, err = decodeHover(raw)
	case OpDocumentSymbols, OpWorkspaceSymbols:
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "null" && trimmed != "" {
			res.Symbols, err = decodeSymbols(method, q.Path, raw)
		}
	default:
		res.Locations, err = decodeLocations(method, raw)
	}
	return res, err
}

// diagnostics answers from the server's pushed reports. A report is fresh only
// when the live server (generation gen) made it for the document it last
// received; otherwise it waits for one up to q.Wait and then answers the last
// report, whichever server made it, marked Stale.
func (c *Client) diagnostics(ctx context.Context, conn Conn, gen int, q Query, uri string) (Result, error) {
	wait := q.Wait
	if wait <= 0 {
		wait = DefaultDiagnosticsWait
	}
	since, sent := 0, 0
	c.docMu.Lock()
	if d := c.docs[uri]; d != nil && d.sentGen == gen {
		since, sent = d.sentSeq, d.sentVersion
	}
	c.docMu.Unlock()
	key := docKey(q.Path)
	var deadline <-chan time.Time
	for {
		c.mu.Lock()
		r, known := c.diags[key]
		versioned := c.versionedGen == gen
		ch := c.diagCh
		c.mu.Unlock()
		if known && fresh(r, gen, since, sent, versioned) {
			return Result{Diagnostics: r.list, Indexing: c.indexing()}, nil
		}
		if deadline == nil {
			deadline = c.o.Clock.After(wait)
		}
		select {
		case <-ch:
		case <-deadline:
			return Result{Diagnostics: r.list, Stale: true, Indexing: c.indexing()}, nil
		case <-conn.Done():
			return Result{}, herr.New(ReasonServerExited, "the language server exited while diagnostics were awaited")
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
}

// fresh reports whether r, the last report on a document, answers the copy that
// the server of generation gen last received: version sent, sent when the
// diagnostics sequence was since. A versioned report is fresh for that version
// or a later one (a concurrent query's newer text, which the table now holds);
// a closed copy's clearing report carries an older version or none. The
// arrival order decides only for a server that versions no report, or when no
// document was sent (a server that reads files itself).
func fresh(r diagReport, gen, since, sent int, versioned bool) bool {
	switch {
	case r.gen != gen:
		return false
	case sent == 0:
		return r.seq > since
	case r.versioned:
		return r.version >= sent
	default:
		return !versioned && r.seq > since
	}
}

func (c *Client) indexing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.progress) > 0
}

// notification takes the diagnostics reports and progress (indexing) of the
// server of generation gen.
func (c *Client) notification(gen int, method string, params json.RawMessage) {
	switch method {
	case "textDocument/publishDiagnostics":
		var p publishDiagnostics
		if json.Unmarshal(params, &p) != nil {
			return
		}
		path, ok := PathOf(p.URI)
		if !ok {
			return
		}
		list := make([]Diagnostic, 0, len(p.Diagnostics))
		for _, w := range p.Diagnostics {
			if d, ok := w.diagnostic(); ok {
				list = append(list, d)
			}
		}
		key := docKey(path)
		c.mu.Lock()
		if p.Version != nil && gen == c.gen {
			c.versionedGen = gen
		}
		// An older report never displaces a newer one of the same server: a
		// closed copy's clearing report reaching us after the reopened copy's
		// report would otherwise turn it stale.
		if old, ok := c.diags[key]; ok && old.gen == gen && old.versioned && (p.Version == nil || *p.Version < old.version) {
			c.mu.Unlock()
			return
		}
		c.diagSeq++
		r := diagReport{list: list, seq: c.diagSeq, gen: gen}
		if p.Version != nil {
			r.version, r.versioned = *p.Version, true
		}
		c.diags[key] = r
		close(c.diagCh)
		c.diagCh = make(chan struct{})
		c.mu.Unlock()
	case "$/progress":
		var p struct {
			Token json.RawMessage `json:"token"`
			Value struct {
				Kind string `json:"kind"`
			} `json:"value"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		c.mu.Lock()
		if gen != c.gen {
			c.mu.Unlock()
			return
		}
		switch p.Value.Kind {
		case "begin":
			c.progress[string(p.Token)] = struct{}{}
		case "end":
			delete(c.progress, string(p.Token))
		}
		c.mu.Unlock()
	}
}

// docKey identifies a document across the URI spellings servers echo back.
func docKey(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}
