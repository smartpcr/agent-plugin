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

// The recorded Gemini API frames (wire gemini, streamGenerateContent alt=sse).

// GeminiToolCallTurn is a streamed Gemini turn: a thought, text, then two
// function calls (one with the API's id, one without), and the final usage.
func GeminiToolCallTurn() Response {
	return SSE(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Need the file.","thought":true}]},"index":0}],"responseId":"r1"}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Reading "},{"text":"it."}]},"index":0}],"responseId":"r1"}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_a","name":"read","args":{"path":"a.go"}}},{"functionCall":{"name":"list","args":{}}}]},"index":0}],"responseId":"r1"}`,
		`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":7,"thoughtsTokenCount":2,"cachedContentTokenCount":5},"responseId":"r1"}`,
	)
}

// GeminiText is a streamed Gemini turn answering text.
func GeminiText(text string) Response {
	b, _ := json.Marshal(text)
	return SSE(`{"candidates":[{"content":{"role":"model","parts":[{"text":` + string(b) + `}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2}}`)
}

// GeminiRateLimited is a 429 RESOURCE_EXHAUSTED the route retries.
func GeminiRateLimited(retryAfter string) Response {
	return ErrorReply(http.StatusTooManyRequests, retryAfter,
		`{"error":{"code":429,"message":"Resource has been exhausted","status":"RESOURCE_EXHAUSTED"}}`)
}

// GeminiBadKey is the API's 400 for a rejected key, echoing what it was sent.
func GeminiBadKey(echo string) Response {
	b, _ := json.Marshal("API key not valid: " + echo)
	return ErrorReply(http.StatusBadRequest, "",
		`{"error":{"code":400,"message":`+string(b)+`,"status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`)
}

// GeminiStreamError is a stream that fails mid-turn with an in-stream error.
func GeminiStreamError() Response {
	return SSE(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"par"}]},"index":0}]}`,
		`{"error":{"code":500,"message":"An internal error has occurred","status":"INTERNAL"}}`,
	)
}

// The recorded OpenAI Responses frames (wire openai-responses, stream true).

// RespToolCallTurn is a streamed Responses turn: a reasoning summary, text, then
// two function calls, and the completed response with usage.
func RespToolCallTurn() Response {
	return SSE(
		`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"item_id":"rs_1","delta":"Need the file."}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant"}}`,
		`{"type":"response.output_text.delta","output_index":1,"item_id":"msg_1","delta":"Reading "}`,
		`{"type":"response.output_text.delta","output_index":1,"item_id":"msg_1","delta":"it."}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1"}}`,
		`{"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_a","name":"read","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"item_id":"fc_1","delta":"{\"path\":"}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"item_id":"fc_1","delta":"\"a.go\"}"}`,
		`{"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_a","name":"read","arguments":"{\"path\":\"a.go\"}"}}`,
		`{"type":"response.output_item.added","output_index":3,"item":{"type":"function_call","id":"fc_2","call_id":"call_b","name":"list","arguments":""}}`,
		`{"type":"response.output_item.done","output_index":3,"item":{"type":"function_call","id":"fc_2","call_id":"call_b","name":"list","arguments":"{}"}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":5},"output_tokens":9}}}`,
	)
}

// RespText is a streamed Responses turn answering text.
func RespText(text string) Response {
	b, _ := json.Marshal(text)
	return SSE(
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant"}}`,
		`{"type":"response.output_text.delta","output_index":0,"item_id":"msg_1","delta":`+string(b)+`}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_1"}}`,
		`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":3,"output_tokens":2}}}`,
	)
}

// RespRateLimited is a 429 the route retries.
func RespRateLimited(retryAfter string) Response {
	return ErrorReply(http.StatusTooManyRequests, retryAfter,
		`{"error":{"message":"Rate limit reached","type":"requests","code":"rate_limit_exceeded"}}`)
}

// RespBadKey is the API's 401 for a rejected key, echoing what it was sent.
func RespBadKey(echo string) Response {
	b, _ := json.Marshal("Incorrect API key provided: " + echo)
	return ErrorReply(http.StatusUnauthorized, "",
		`{"error":{"message":`+string(b)+`,"type":"invalid_request_error","code":"invalid_api_key"}}`)
}

// RespStreamError is a stream that fails mid-turn with response.failed.
func RespStreamError() Response {
	return SSE(
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant"}}`,
		`{"type":"response.output_text.delta","output_index":0,"item_id":"msg_1","delta":"par"}`,
		`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"The server had an error"}}}`,
	)
}

// The recorded Anthropic Messages frames (wire anthropic-messages; DeepSeek's
// Anthropic-compatible endpoint is the keyed route on this wire).

func msgEvent(data string) string {
	var e struct{ Type string }
	_ = json.Unmarshal([]byte(data), &e)
	return "event: " + e.Type + "\ndata: " + data + "\n\n"
}

func messages(events ...string) Response {
	var b strings.Builder
	for _, e := range events {
		b.WriteString(msgEvent(e))
	}
	return Response{Status: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: b.String()}
}

// MsgToolCallTurn is a streamed Messages turn: thinking, text, then two tool
// calls, with usage on message_start and message_delta.
func MsgToolCallTurn() Response {
	return messages(
		`{"type":"message_start","message":{"usage":{"input_tokens":15,"cache_read_input_tokens":5,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Need the file."}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Reading "}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"it."}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_a","name":"read","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a.go\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_b","name":"list","input":{}}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
		`{"type":"message_stop"}`,
	)
}

// MsgText is a streamed Messages turn answering text.
func MsgText(text string) Response {
	b, _ := json.Marshal(text)
	return messages(
		`{"type":"message_start","message":{"usage":{"input_tokens":3,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+string(b)+`}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	)
}

// MsgRateLimited is a 429 the route retries.
func MsgRateLimited(retryAfter string) Response {
	return ErrorReply(http.StatusTooManyRequests, retryAfter,
		`{"type":"error","error":{"type":"rate_limit_error","message":"Rate limited"}}`)
}

// MsgBadKey is the API's 401 for a rejected key, echoing what it was sent.
func MsgBadKey(echo string) Response {
	b, _ := json.Marshal("invalid x-api-key: " + echo)
	return ErrorReply(http.StatusUnauthorized, "",
		`{"type":"error","error":{"type":"authentication_error","message":`+string(b)+`}}`)
}

// MsgStreamError is a stream that fails mid-turn with an error event.
func MsgStreamError() Response {
	return messages(
		`{"type":"message_start","message":{"usage":{"input_tokens":3,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"par"}}`,
		`{"type":"error","error":{"type":"api_error","message":"Internal server error"}}`,
	)
}
