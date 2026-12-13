// Package vendorlog is the test kit's fake vendor session-log endpoint (C241,
// M5 TEC-2 service:loopback-http): one httptest server on the loopback that
// session/logupload contributes to. It keeps every request whole, parses its
// newline-delimited export lines, and answers 2xx by default, the statuses a
// test scripts with Answer (a 4xx once, say), or 413 for a body above the limit
// SetLimit sets.
package vendorlog

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Path is the endpoint's path under Origin.
const Path = "/v1/session-log"

// SessionHeader is the request header naming the contributed session.
const SessionHeader = "Dsh-Session"

// Line is one export line of a contribution: an event, or an elision record
// (Omitted) carrying the event's size and SHA-256 instead of its data.
type Line struct {
	Seq     uint64 `json:"seq"`
	Time    int64  `json:"time"`
	Type    string `json:"type"`
	PV      int    `json:"pv"`
	Data    string `json:"data"`
	Aux     string `json:"aux"`
	Omitted bool   `json:"omitted"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

// Request is one received contribution and the status it was answered.
type Request struct {
	At      time.Time
	Method  string
	Path    string
	Session string
	Header  http.Header
	Body    []byte
	Lines   []Line
	Status  int
	Err     string
}

// Vendor is the fake endpoint. It is safe for concurrent use.
type Vendor struct {
	srv *httptest.Server

	mu      sync.Mutex
	status  int
	script  []int
	limit   int64
	reqs    []Request
	changed chan struct{}
}

// New starts the endpoint on the loopback, answering 202; it is closed at the
// test's cleanup.
func New(t testing.TB) *Vendor {
	t.Helper()
	v := &Vendor{status: http.StatusAccepted, changed: make(chan struct{})}
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(v.srv.Close)
	return v
}

// Origin is the endpoint's scheme://host:port.
func (v *Vendor) Origin() string { return v.srv.URL }

// URL is the endpoint a sharing setting names: Origin + Path.
func (v *Vendor) URL() string { return v.srv.URL + Path }

// SetStatus makes every request no script covers answer status.
func (v *Vendor) SetStatus(status int) {
	v.mu.Lock()
	v.status = status
	v.mu.Unlock()
}

// Answer queues statuses for the next requests, one each, before the default
// applies again: Answer(400) rejects the next request only.
func (v *Vendor) Answer(statuses ...int) {
	v.mu.Lock()
	v.script = append(v.script, statuses...)
	v.mu.Unlock()
}

// SetLimit makes a body above n bytes answer 413 whatever is scripted; 0 is
// no limit.
func (v *Vendor) SetLimit(n int64) {
	v.mu.Lock()
	v.limit = n
	v.mu.Unlock()
}

// Requests returns every request received so far, in arrival order.
func (v *Vendor) Requests() []Request {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]Request(nil), v.reqs...)
}

// Count is the number of requests received so far.
func (v *Vendor) Count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.reqs)
}

// Lines returns the lines of every request answered 2xx, in arrival order.
func (v *Vendor) Lines() []Line {
	var out []Line
	for _, r := range v.Requests() {
		if r.Status/100 == 2 {
			out = append(out, r.Lines...)
		}
	}
	return out
}

// Wait blocks until done reports true over the requests received, or within
// passes; it reports whether done became true.
func (v *Vendor) Wait(within time.Duration, done func([]Request) bool) bool {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		v.mu.Lock()
		ok := done(append([]Request(nil), v.reqs...))
		ch := v.changed
		v.mu.Unlock()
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

func (v *Vendor) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	req := Request{At: time.Now(), Method: r.Method, Path: r.URL.Path, Session: r.Header.Get(SessionHeader),
		Header: r.Header.Clone(), Body: body}
	if err != nil {
		req.Err = "read: " + err.Error()
	}
	for _, raw := range bytes.Split(bytes.TrimSuffix(body, []byte("\n")), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var l Line
		if jerr := json.Unmarshal(raw, &l); jerr != nil && req.Err == "" {
			req.Err = "line: " + jerr.Error()
		}
		req.Lines = append(req.Lines, l)
	}
	v.mu.Lock()
	req.Status = v.status
	if len(v.script) > 0 {
		req.Status, v.script = v.script[0], v.script[1:]
	}
	switch {
	case v.limit > 0 && int64(len(body)) > v.limit:
		req.Status = http.StatusRequestEntityTooLarge
	case r.Method != http.MethodPost || r.URL.Path != Path:
		req.Status = http.StatusNotFound
	}
	v.reqs = append(v.reqs, req)
	close(v.changed)
	v.changed = make(chan struct{})
	v.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(req.Status)
	_, _ = w.Write([]byte("{}"))
}
