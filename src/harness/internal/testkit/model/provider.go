package model

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Response is one scripted HTTP response of a fake provider.
type Response struct {
	Status int // 0 is 200
	Header http.Header
	Body   string
}

// SSE is a 200 text/event-stream Response sending each payload as one data event,
// the framing every keyed wire streams in.
func SSE(data ...string) Response {
	var b strings.Builder
	for _, d := range data {
		b.WriteString("data: " + d + "\n\n")
	}
	return Response{Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: b.String()}
}

// ErrorReply is a non-2xx JSON Response; retryAfter, when set, is its Retry-After.
func ErrorReply(status int, retryAfter, body string) Response {
	h := http.Header{"Content-Type": {"application/json"}}
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	return Response{Status: status, Header: h, Body: body}
}

// Seen is one request a fake provider received.
type Seen struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

// Provider is a fake model provider on a loopback httptest server
// (service:loopback-http): it answers requests with its replies in order and
// records every request. A request past the last Response is a test error.
type Provider struct {
	URL string

	t       testing.TB
	mu      sync.Mutex
	replies []Response
	seen    []Seen
}

// NewProvider starts a fake provider on 127.0.0.1:0, closed when t ends.
func NewProvider(t testing.TB, replies ...Response) *Provider {
	t.Helper()
	p := &Provider{t: t, replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	p.seen = append(p.seen, Seen{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
	n := len(p.seen)
	var rep Response
	ok := n <= len(p.replies)
	if ok {
		rep = p.replies[n-1]
	}
	p.mu.Unlock()
	if !ok {
		p.t.Errorf("fake provider: request %d has no scripted Response", n)
		http.Error(w, `{"error":{"message":"unscripted"}}`, http.StatusInternalServerError)
		return
	}
	for k, vs := range rep.Header {
		w.Header()[k] = vs
	}
	if rep.Status == 0 {
		rep.Status = http.StatusOK
	}
	w.WriteHeader(rep.Status)
	_, _ = io.WriteString(w, rep.Body)
}

// Seen is a copy of the requests received so far.
func (p *Provider) Seen() []Seen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Seen(nil), p.seen...)
}

// KeyAt names every place any request carried key: a canonical header name,
// "path", "query" or "body", once each.
func (p *Provider) KeyAt(key string) []string {
	var at []string
	add := func(s string) {
		for _, a := range at {
			if a == s {
				return
			}
		}
		at = append(at, s)
	}
	for _, s := range p.Seen() {
		for k, vs := range s.Header {
			for _, v := range vs {
				if strings.Contains(v, key) {
					add(k)
				}
			}
		}
		if strings.Contains(s.Path, key) {
			add("path")
		}
		if strings.Contains(s.Query, key) {
			add("query")
		}
		if strings.Contains(string(s.Body), key) {
			add("body")
		}
	}
	return at
}

// The recorded OpenAI Chat Completions frames (wire openai-chat).

// ChatToolCallTurn is a streamed Chat turn: reasoning, text, then two parallel
// tool calls whose arguments arrive in pieces, the usage and [DONE].
func ChatToolCallTurn() Response {
	return SSE(
		`{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Need the file."}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"content":"Reading it."}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"read","arguments":"{\"path\":"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"list","arguments":"{}"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"c1","choices":[],"usage":{"prompt_tokens":20,"completion_tokens":9,"prompt_tokens_details":{"cached_tokens":5}}}`,
		`[DONE]`,
	)
}

// ChatText is a streamed Chat turn answering text.
func ChatText(text string) Response {
	b, _ := json.Marshal(text)
	return SSE(
		`{"choices":[{"index":0,"delta":{"content":`+string(b)+`},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
		`[DONE]`,
	)
}

// ChatRateLimited is a 429 the route retries.
func ChatRateLimited(retryAfter string) Response {
	return ErrorReply(http.StatusTooManyRequests, retryAfter,
		`{"error":{"message":"Rate limit reached","type":"requests","code":"rate_limit_exceeded"}}`)
}

// ChatBadKey is a 401 whose message echoes what it was sent, the shape of a
// vendor quoting a rejected key.
func ChatBadKey(echo string) Response {
	b, _ := json.Marshal("Incorrect API key provided: " + echo)
	return ErrorReply(http.StatusUnauthorized, "",
		`{"error":{"message":`+string(b)+`,"type":"invalid_request_error","code":"invalid_api_key"}}`)
}

// ChatStreamError is a stream that fails mid-turn with an in-stream error.
func ChatStreamError() Response {
	return SSE(
		`{"choices":[{"index":0,"delta":{"content":"par"}}]}`,
		`{"error":{"message":"The server had an error","type":"server_error","code":null}}`,
	)
}
