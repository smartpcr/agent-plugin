// Package vendorlog is the test kit's fake vendor session-log endpoint (C241,
// M5 TEC-2 service:loopback-http): one httptest server on the loopback that
// serves DeepSeek's Anthropic-compatible Messages endpoint and reads the
// session-log field (logupload.Field) a model request carries. It keeps every
// request whole and answers a request that carries the field with the status a
// test scripts with Answer (a 4xx once, say) or AnswerInBand (an HTTP 200
// JSON invalid_request_error), 413 when the field is above the limit SetLimit
// sets, and otherwise, like every request without the field, a
// one-text-block event stream (2xx). OnField runs a hook while such a request
// waits for its answer.
package vendorlog

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/logupload"
)

// Path is the Messages endpoint's path under URL.
const Path = "/v1/messages"

// Line is one export line of the field: an event, or an elision record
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

// InBand is the Status of a request answered AnswerInBand's HTTP 200 refusal.
const InBand = -http.StatusBadRequest

// Request is one received model request and the status it was answered.
type Request struct {
	Body []byte
	// Field is the session-log field's bytes, nil when the request carried none.
	Field   []byte
	Session string
	// Raw are the field's lines as sent; Lines are the same, parsed.
	Raw    []json.RawMessage
	Lines  []Line
	Status int
}

// Contributed reports whether the request carried the field.
func (r Request) Contributed() bool { return r.Field != nil }

// Vendor is the fake endpoint. It is safe for concurrent use.
type Vendor struct {
	srv *httptest.Server

	mu      sync.Mutex
	script  []int
	limit   int
	reqs    []Request
	onField func()
}

// New starts the fake; the test's cleanup stops it.
func New(t testing.TB) *Vendor {
	t.Helper()
	v := &Vendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(v.srv.Close)
	return v
}

// URL is the base URL a route's BaseURL takes.
func (v *Vendor) URL() string { return v.srv.URL }

// Answer answers the next len(statuses) requests that carry the field, one
// status each.
func (v *Vendor) Answer(statuses ...int) {
	v.mu.Lock()
	v.script = append(v.script, statuses...)
	v.mu.Unlock()
}

// AnswerInBand answers the next request that carries the field HTTP 200 with
// a JSON invalid_request_error instead of the event stream.
func (v *Vendor) AnswerInBand() { v.Answer(InBand) }

// FieldHold is how long the request OnField's hook ran on waits to be cut
// before it is answered.
const FieldHold = 10 * time.Second

// OnField runs fn, once, when the next request that carries the field has been
// read and before it is answered. That request then stays in flight until the
// client cuts it, or for FieldHold, and only then is answered.
func (v *Vendor) OnField(fn func()) {
	v.mu.Lock()
	v.onField = fn
	v.mu.Unlock()
}

// SetLimit answers 413 to a field above n bytes; 0 sets no limit.
func (v *Vendor) SetLimit(n int) {
	v.mu.Lock()
	v.limit = n
	v.mu.Unlock()
}

// Requests are the received requests, in order.
func (v *Vendor) Requests() []Request {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]Request(nil), v.reqs...)
}

// Contributions are the received requests that carried the field.
func (v *Vendor) Contributions() []Request {
	var out []Request
	for _, r := range v.Requests() {
		if r.Contributed() {
			out = append(out, r)
		}
	}
	return out
}

func (v *Vendor) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q := Request{Body: body, Status: http.StatusOK}
	var top map[string]json.RawMessage
	if r.URL.Path != Path || json.Unmarshal(body, &top) != nil {
		q.Status = http.StatusBadRequest
	} else if f, ok := top[logupload.Field]; ok {
		q.Field = f
		var field struct {
			Session string            `json:"session"`
			Lines   []json.RawMessage `json:"lines"`
		}
		if err := json.Unmarshal(f, &field); err != nil {
			q.Status = http.StatusBadRequest
		}
		q.Session, q.Raw = field.Session, field.Lines
		for _, raw := range field.Lines {
			var l Line
			_ = json.Unmarshal(raw, &l)
			q.Lines = append(q.Lines, l)
		}
	}
	v.mu.Lock()
	if q.Contributed() && q.Status == http.StatusOK {
		switch {
		case len(v.script) > 0:
			q.Status, v.script = v.script[0], v.script[1:]
		case v.limit > 0 && len(q.Field) > v.limit:
			q.Status = http.StatusRequestEntityTooLarge
		}
	}
	v.reqs = append(v.reqs, q)
	hook := v.onField
	if q.Contributed() {
		v.onField = nil
	}
	v.mu.Unlock()
	if hook != nil && q.Contributed() {
		hook()
		// The request is still in flight: a vendor answers it only after the
		// client has had its chance to cut it, so a cut the client makes
		// asynchronously (as transport.Prepared.Bind does, from a
		// context.AfterFunc goroutine) lands before the response begins.
		select {
		case <-r.Context().Done():
			return
		case <-time.After(FieldHold):
		}
	}
	if q.Status == InBand {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"in-band refusal"}}`)
		return
	}
	if q.Status != http.StatusOK {
		typ := "invalid_request_error"
		if q.Status >= 500 {
			typ = "api_error"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(q.Status)
		fmt.Fprintf(w, `{"error":{"type":%q,"message":"status %d"}}`, typ, q.Status)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, stream)
}

// stream is a one-text-block Messages reply.
const stream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_vendorlog","type":"message","role":"assistant","model":"deepseek-chat","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`
