package inspect

import (
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
)

// Exchange is one outbound request and its answer, as the ring stores it: every
// credential in it is Masked.
type Exchange struct {
	ID uint64 `json:"id"`
	// Purpose is the kind of the sharing permit the request was sent under.
	Purpose string    `json:"purpose"`
	Method  string    `json:"method"`
	URL     string    `json:"url"`
	Status  int       `json:"status"` // 0 while no answer has come
	Start   time.Time `json:"start"`
	// FirstByte is the time to the answer's headers; Total, to the end of its body.
	FirstByte      time.Duration       `json:"firstByte"`
	Total          time.Duration       `json:"total"`
	RequestHeader  map[string][]string `json:"requestHeader"`
	ResponseHeader map[string][]string `json:"responseHeader,omitempty"`
	// The bodies are empty unless Options.Bodies is set.
	RequestBody   string `json:"requestBody,omitempty"`
	ResponseBody  string `json:"responseBody,omitempty"`
	RequestBytes  int64  `json:"requestBytes"`
	ResponseBytes int64  `json:"responseBytes"`
	// Truncated: a body, or its masked text, was longer than Options.MaxBodyBytes.
	Truncated bool   `json:"truncated,omitempty"`
	Err       string `json:"err,omitempty"`
}

// size is what e counts against Options.MaxTotalBytes.
func (e *Exchange) size() int {
	n := 512 + len(e.Purpose) + len(e.Method) + len(e.URL) + len(e.RequestBody) + len(e.ResponseBody) + len(e.Err)
	for _, h := range []map[string][]string{e.RequestHeader, e.ResponseHeader} {
		for name, values := range h {
			n += len(name)
			for _, v := range values {
				n += len(v)
			}
		}
	}
	return n
}

// clone is e with headers of its own.
func (e *Exchange) clone() Exchange {
	c := *e
	c.RequestHeader, c.ResponseHeader = cloneHeader(e.RequestHeader), cloneHeader(e.ResponseHeader)
	return c
}

func cloneHeader(h map[string][]string) map[string][]string { return http.Header(h).Clone() }

// Options bound a Recorder; a zero bound takes its default.
type Options struct {
	MaxExchanges  int // 2000
	MaxTotalBytes int // 64 MiB
	MaxBodyBytes  int // 64 KiB
	// Bodies keeps a masked prefix of each body.
	Bodies bool
	// Released is every secret value the process has released so far; nil is none.
	Released func() secret.Snapshot
}

// Recorder is the bounded ring of recent outbound exchanges. What it stores is
// masked first; what the caller sends and reads is not touched.
type Recorder struct {
	o Options

	mu      sync.Mutex
	ring    []*Exchange // by ID, oldest first
	last    uint64
	bytes   int
	dropped uint64
}

// NewRecorder is an empty recorder.
func NewRecorder(o Options) *Recorder {
	def := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&o.MaxExchanges, DefaultMaxExchanges)
	def(&o.MaxTotalBytes, DefaultMaxTotalBytes)
	def(&o.MaxBodyBytes, DefaultMaxBodyBytes)
	if o.Released == nil {
		o.Released = func() secret.Snapshot { return secret.Snapshot{} }
	}
	return &Recorder{o: o}
}

// Recent is the last limit exchanges, newest first; a limit below 1 is all. They are
// copies: a change to one reaches neither the ring nor another copy.
func (r *Recorder) Recent(limit int) []Exchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit < 1 || limit > len(r.ring) {
		limit = len(r.ring)
	}
	out := make([]Exchange, 0, limit)
	for _, e := range slices.Backward(r.ring[len(r.ring)-limit:]) {
		out = append(out, e.clone())
	}
	return out
}

// Get is a copy of the exchange id; ok is false for one dropped, cleared or never
// recorded.
func (r *Recorder) Get(id uint64) (Exchange, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i, ok := r.find(id); ok {
		return r.ring[i].clone(), true
	}
	return Exchange{}, false
}

// Clear empties the ring and its count of dropped exchanges.
func (r *Recorder) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ring, r.bytes, r.dropped = nil, 0, 0
}

// Dropped is how many exchanges the bounds have pushed out.
func (r *Recorder) Dropped() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped
}

func (r *Recorder) find(id uint64) (int, bool) {
	return slices.BinarySearchFunc(r.ring, id, func(e *Exchange, id uint64) int {
		switch {
		case e.ID < id:
			return -1
		case e.ID > id:
			return 1
		}
		return 0
	})
}

func (r *Recorder) add(e *Exchange) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last++
	e.ID = r.last
	r.ring = append(r.ring, e)
	r.bytes += e.size()
	r.evict()
}

// update changes the exchange id in place, unless it has left the ring. Every other
// request waits for change, so what it stores is masked before.
func (r *Recorder) update(id uint64, change func(*Exchange)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := r.find(id)
	if !ok {
		return
	}
	e := r.ring[i]
	r.bytes -= e.size()
	change(e)
	r.bytes += e.size()
	r.evict()
}

func (r *Recorder) evict() {
	for len(r.ring) > r.o.MaxExchanges || r.bytes > r.o.MaxTotalBytes && len(r.ring) > 0 {
		r.bytes -= r.ring[0].size()
		r.ring[0] = nil
		r.ring = r.ring[1:]
		r.dropped++
	}
}

// Observe is the recorder's egress.Observer: attached to the egress service
// (Service.Attach), it makes each of its clients a capturing one. The exchange is
// listed as soon as the request is sent.
func (r *Recorder) Observe(kind string, req *http.Request) func(*http.Response, error) {
	m := masker{released: r.o.Released()}
	start := time.Now()
	e := &Exchange{Purpose: kind, Method: req.Method, URL: m.url(req.URL), Start: start, RequestHeader: m.header(req.Header)}
	r.add(e)
	id := e.ID

	var sent *tap
	if req.Body != nil && req.Body != http.NoBody {
		sent = r.tap()
		req.Body = sent.over(req.Body, nil)
		if again := req.GetBody; again != nil {
			// A replay on a new connection sends the body from its start.
			req.GetBody = func() (io.ReadCloser, error) {
				b, err := again()
				if err != nil {
					return nil, err
				}
				return sent.over(b, nil), nil
			}
		}
	}
	request := func(m masker) func(*Exchange) {
		if sent == nil {
			return func(*Exchange) {}
		}
		n, body, cut := sent.read(m)
		return func(e *Exchange) {
			e.RequestBytes, e.RequestBody, e.Truncated = n, body, e.Truncated || cut
		}
	}
	return func(resp *http.Response, err error) {
		took, m := time.Since(start), masker{released: r.o.Released()}
		if err != nil {
			text, setRequest := m.text(err.Error()), request(m)
			r.update(id, func(e *Exchange) { setRequest(e); e.Total, e.Err = took, text })
			return
		}
		header, setRequest := m.header(resp.Header), request(m)
		r.update(id, func(e *Exchange) {
			setRequest(e)
			e.Status, e.FirstByte, e.ResponseHeader = resp.StatusCode, took, header
		})
		got := r.tap()
		resp.Body = got.over(resp.Body, func(err error) {
			took, m := time.Since(start), masker{released: r.o.Released()}
			n, body, cut := got.read(m)
			setRequest, text := request(m), ""
			if err != nil {
				text = m.text(err.Error())
			}
			r.update(id, func(e *Exchange) {
				setRequest(e)
				e.Total, e.ResponseBytes, e.ResponseBody, e.Truncated = took, n, body, e.Truncated || cut
				if err != nil {
					e.Err = text
				}
			})
		})
	}
}

// overlap is how far past MaxBodyBytes a prefix is held until it is masked, so that
// what stands across the limit is mostly seen whole. A released value may be longer;
// masker.body masks the part of one that is held.
const overlap = 16 << 10

// tap counts the bytes of one body as they pass and holds its prefix, raw, until
// read masks it.
type tap struct {
	keep  int // of the prefix; 0 without Options.Bodies
	limit int

	mu     sync.Mutex
	n      int64
	prefix []byte
	eof    bool // n is the whole body
}

func (r *Recorder) tap() *tap {
	t := &tap{limit: r.o.MaxBodyBytes}
	if r.o.Bodies {
		t.keep = r.o.MaxBodyBytes + overlap
	}
	return t
}

// over is body with its bytes counted from zero; ended, when not nil, is called
// once, at the body's end, its failure or its close.
func (t *tap) over(body io.ReadCloser, ended func(error)) io.ReadCloser {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n, t.prefix, t.eof = 0, nil, false
	return &tapped{ReadCloser: body, tap: t, ended: ended}
}

func (t *tap) read(m masker) (n int64, body string, cut bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.keep == 0 {
		return t.n, "", false
	}
	body, cut = m.body(t.prefix, t.limit, t.eof && t.n == int64(len(t.prefix)))
	return t.n, body, cut || t.n > int64(t.limit)
}

type tapped struct {
	io.ReadCloser
	tap   *tap
	once  sync.Once
	ended func(error)
}

func (b *tapped) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.tap.mu.Lock()
	b.tap.n += int64(n)
	if room := b.tap.keep - len(b.tap.prefix); room > 0 {
		b.tap.prefix = append(b.tap.prefix, p[:min(n, room)]...)
	}
	b.tap.eof = b.tap.eof || err == io.EOF
	b.tap.mu.Unlock()
	if err == io.EOF {
		b.end(nil)
	} else if err != nil {
		b.end(err)
	}
	return n, err
}

func (b *tapped) Close() error {
	err := b.ReadCloser.Close()
	b.end(nil)
	return err
}

func (b *tapped) end(err error) {
	if b.ended != nil {
		b.once.Do(func() { b.ended(err) })
	}
}
