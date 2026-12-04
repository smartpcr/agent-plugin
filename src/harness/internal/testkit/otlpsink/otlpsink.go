// Package otlpsink is the test kit's service:otlp-sink (TC-22): an httptest
// OTLP/HTTP JSON logs receiver. It records every request it receives (arrival
// time, headers, uncompressed body size, decoded records) and answers each with
// the next scripted Reply, then 200 with an empty body. A Hang reply holds the
// request until the client cancels it or the test ends.
package otlpsink

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Path is the OTLP/HTTP logs path the sink serves.
const Path = "/v1/logs"

// Reply scripts the answer to one request.
type Reply struct {
	Status     int    // 0 is 200
	RetryAfter string // the Retry-After header, if any
	Body       string // the response body, if any
	Hang       bool   // hold the request until the client cancels it
	// Hold, when set, delays the reply until it is closed (or the client
	// cancels the request).
	Hold <-chan struct{}
	// Short declares Short more body bytes than are sent, so the connection
	// ends mid-body (a truncated acknowledgement).
	Short int
	// StallBody sends the status, headers and Body, then holds the rest of
	// the body until the client cancels the request.
	StallBody bool
}

// Partial is a success reply reporting n rejected records.
func Partial(n int) Reply {
	return Reply{Body: fmt.Sprintf(`{"partialSuccess":{"rejectedLogRecords":"%d","errorMessage":"rejected"}}`, n)}
}

// Record is one received log record.
type Record struct {
	EventName  string
	Body       string
	Severity   int
	Attributes map[string]json.RawMessage
}

// Request is one received request.
type Request struct {
	At        time.Time
	Header    http.Header
	Bytes     int // the uncompressed body
	Gzip      bool
	Records   []Record
	Cancelled bool // a Hang reply ended by the client
	Err       string
}

// Sink is the receiver.
type Sink struct {
	srv  *httptest.Server
	stop chan struct{}

	mu      sync.Mutex
	replies []Reply
	reqs    []Request
	changed chan struct{}
}

// New starts the sink with replies scripted in order; it is closed at cleanup.
func New(t testing.TB, replies ...Reply) *Sink {
	t.Helper()
	s := &Sink{replies: replies, stop: make(chan struct{}), changed: make(chan struct{})}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		close(s.stop)
		s.srv.Close()
	})
	return s
}

// Endpoint is the full logs URL to configure a channel with.
func (s *Sink) Endpoint() string { return s.srv.URL + Path }

// Origin is the sink's scheme://host:port, the destination a permit names.
func (s *Sink) Origin() string { return s.srv.URL }

// Script appends replies to the script.
func (s *Sink) Script(replies ...Reply) {
	s.mu.Lock()
	s.replies = append(s.replies, replies...)
	s.mu.Unlock()
}

// Requests returns every request received so far.
func (s *Sink) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Records returns every record of every request, in arrival order.
func (s *Sink) Records() []Record {
	var out []Record
	for _, r := range s.Requests() {
		out = append(out, r.Records...)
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
	req := Request{At: time.Now(), Header: r.Header.Clone(), Gzip: r.Header.Get("Content-Encoding") == "gzip"}
	var body io.Reader = r.Body
	if req.Gzip {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			req.Err = "gzip: " + err.Error()
		} else {
			body = z
		}
	}
	data, err := io.ReadAll(body)
	if err != nil && req.Err == "" {
		req.Err = "read: " + err.Error()
	}
	req.Bytes = len(data)
	if r.Method != http.MethodPost || r.URL.Path != Path {
		req.Err = "unexpected " + r.Method + " " + r.URL.Path
	} else if req.Err == "" {
		req.Records, err = decode(data)
		if err != nil {
			req.Err = "decode: " + err.Error()
		}
	}
	s.mu.Lock()
	var reply Reply
	if len(s.replies) > 0 {
		reply, s.replies = s.replies[0], s.replies[1:]
	}
	i := len(s.reqs)
	s.reqs = append(s.reqs, req)
	s.notifyLocked()
	s.mu.Unlock()
	if reply.Hold != nil {
		select {
		case <-reply.Hold:
		case <-r.Context().Done():
			reply.Hang = true
		case <-s.stop:
			return
		}
	}
	if reply.Hang {
		select {
		case <-r.Context().Done():
			s.mu.Lock()
			s.reqs[i].Cancelled = true
			s.notifyLocked()
			s.mu.Unlock()
		case <-s.stop:
		}
		return
	}
	if reply.RetryAfter != "" {
		w.Header().Set("Retry-After", reply.RetryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	if reply.StallBody && reply.Short == 0 {
		reply.Short = 1
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(reply.Body)+reply.Short))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, reply.Body)
	if reply.StallBody {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
			s.mu.Lock()
			s.reqs[i].Cancelled = true
			s.notifyLocked()
			s.mu.Unlock()
		case <-s.stop:
		}
	}
}

func (s *Sink) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func decode(data []byte) ([]Record, error) {
	var req struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					EventName      string `json:"eventName"`
					SeverityNumber int    `json:"severityNumber"`
					Body           struct {
						StringValue string `json:"stringValue"`
					} `json:"body"`
					Attributes []struct {
						Key   string          `json:"key"`
						Value json.RawMessage `json:"value"`
					} `json:"attributes"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, err
	}
	var out []Record
	for _, rl := range req.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, lr := range sl.LogRecords {
				rec := Record{EventName: lr.EventName, Body: lr.Body.StringValue, Severity: lr.SeverityNumber}
				if len(lr.Attributes) > 0 {
					rec.Attributes = map[string]json.RawMessage{}
					for _, a := range lr.Attributes {
						rec.Attributes[a.Key] = a.Value
					}
				}
				out = append(out, rec)
			}
		}
	}
	return out, nil
}
