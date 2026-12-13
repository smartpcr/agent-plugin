// Package uploadsink is the test kit's recording collector (C241, TEC-2
// service:loopback-http): one httptest server on the IPv4 loopback that every
// optional sender of M5 -- session upload, feedback, analytics and telemetry --
// can be pointed at. It answers every request 200 (or the status a test sets)
// and keeps each one whole: method, path, the kind its first path segment
// names, every header, and the body as sent and uncompressed, so a test can
// assert both that nothing arrived and exactly what did.
//
// A test that expects silence points every endpoint at the sink and asserts
// Count is zero; Endpoint(kind) gives each sender kind its own path so a
// request names who sent it.
package uploadsink

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Request is one received request.
type Request struct {
	At     time.Time
	Method string
	Path   string
	// Kind is the first segment of Path: the sender kind Endpoint gave it, or
	// whatever an unexpected caller used.
	Kind   string
	Header http.Header
	// Raw is the body as it arrived; Body is Raw uncompressed when the request
	// was gzip-encoded, else Raw itself.
	Raw  []byte
	Body []byte
	Gzip bool
	Err  string
}

// Sink is the collector. It is safe for concurrent use.
type Sink struct {
	srv *httptest.Server

	mu      sync.Mutex
	status  int
	reqs    []Request
	changed chan struct{}
}

// New starts the sink on the loopback; it is closed at the test's cleanup.
func New(t testing.TB) *Sink {
	t.Helper()
	s := &Sink{status: http.StatusOK, changed: make(chan struct{})}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// Origin is the sink's scheme://host:port, the destination a permit names.
func (s *Sink) Origin() string { return s.srv.URL }

// Endpoint is the URL a sender of kind is pointed at: Origin + "/" + kind.
func (s *Sink) Endpoint(kind string) string { return s.srv.URL + "/" + kind }

// SetStatus makes every later request answer status.
func (s *Sink) SetStatus(status int) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

// Requests returns every request received so far, in arrival order.
func (s *Sink) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Count is the number of requests received so far.
func (s *Sink) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// Of returns the requests whose Kind is kind.
func (s *Sink) Of(kind string) []Request {
	var out []Request
	for _, r := range s.Requests() {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// Kinds returns the distinct kinds received, in order of first arrival.
func (s *Sink) Kinds() []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range s.Requests() {
		if !seen[r.Kind] {
			seen[r.Kind] = true
			out = append(out, r.Kind)
		}
	}
	return out
}

// Wait blocks until done reports true over the requests received, or within
// passes; it reports whether done became true.
func (s *Sink) Wait(within time.Duration, done func([]Request) bool) bool {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		ok := done(append([]Request(nil), s.reqs...))
		ch := s.changed
		s.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-ch:
		case <-deadline.C:
			return false
		}
	}
}

func (s *Sink) serve(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	req := Request{
		At: time.Now(), Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Raw: raw, Body: raw,
		Kind: strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)[0],
		Gzip: strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip"),
	}
	if err != nil {
		req.Err = "read: " + err.Error()
	}
	if req.Gzip && err == nil {
		z, zerr := gzip.NewReader(bytes.NewReader(raw))
		if zerr == nil {
			req.Body, zerr = io.ReadAll(z)
		}
		if zerr != nil {
			req.Err = "gzip: " + zerr.Error()
		}
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	status := s.status
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("{}"))
}
