// Package vendorsearch is the test kit's fake vendor search endpoint (C241,
// service:loopback-http): a loopback Messages endpoint that answers a
// web_search request the way the vendor's model does, sourced (structured
// web_search results and citations), unsourced (text only) or with a 5xx. It
// records every request, so a test can compare when it arrived with when the
// request was logged. Standard library only; no vendor is contacted.
package vendorsearch

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Mode is how the fake answers.
type Mode string

// The modes.
const (
	Sourced     Mode = "sourced"
	Unsourced   Mode = "unsourced"
	ServerError Mode = "5xx"
)

// Path is the Messages path the fake serves under its URL.
const Path = "/anthropic/v1/messages"

// Source is one structured result of a sourced answer.
type Source struct{ Title, URL, Snippet string }

// DefaultSources are a sourced answer's results unless Options names others.
var DefaultSources = []Source{
	{Title: "Example A", URL: "https://a.example/page", Snippet: "a cited sentence"},
	{Title: "Example B", URL: "https://b.example/page", Snippet: "b cited sentence"},
}

// Options configure a Server. Zero values take the defaults.
type Options struct {
	Mode Mode // default Sourced
	// Key, when set, is the only API key accepted ("Authorization: Bearer
	// <Key>" or "x-api-key"); any other answers 401.
	Key     string
	Sources []Source // default DefaultSources
	Answer  string   // the answer's text; default "The answer."
	// Tick, when set, stamps each request as it arrives, so a test can order it
	// against its own events.
	Tick func() int64
}

// Request is one request the fake received.
type Request struct {
	Tick          int64
	Path          string
	Authorization string
	APIKey        string
	Version       string
	Body          string
	Query         string
	MaxUses       int
}

// Server is a running fake.
type Server struct {
	srv  *httptest.Server
	mu   sync.Mutex
	opts Options
	reqs []Request
}

// New starts a fake on loopback, closed at the end of t.
func New(t testing.TB, o Options) *Server {
	t.Helper()
	if o.Mode == "" {
		o.Mode = Sourced
	}
	if o.Sources == nil {
		o.Sources = DefaultSources
	}
	if o.Answer == "" {
		o.Answer = "The answer."
	}
	s := &Server{opts: o}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the fake's origin.
func (s *Server) URL() string { return s.srv.URL }

// BaseURL is the base URL a client appends "/v1/messages" to.
func (s *Server) BaseURL() string { return s.srv.URL + strings.TrimSuffix(Path, "/v1/messages") }

// SetMode changes how later requests are answered.
func (s *Server) SetMode(m Mode) { s.mu.Lock(); s.opts.Mode = m; s.mu.Unlock() }

// Requests are the requests received so far, oldest first.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	o := s.opts
	s.mu.Unlock()
	rec := Request{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), APIKey: r.Header.Get("x-api-key"), Version: r.Header.Get("anthropic-version")}
	if o.Tick != nil {
		rec.Tick = o.Tick()
	}
	data, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	rec.Body = string(data)
	var body struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Type    string `json:"type"`
			MaxUses int    `json:"max_uses"`
		} `json:"tools"`
	}
	bad := json.Unmarshal(data, &body) != nil || len(body.Messages) == 0
	if !bad {
		rec.Query = body.Messages[len(body.Messages)-1].Content
		for _, tl := range body.Tools {
			if strings.HasPrefix(tl.Type, "web_search") {
				rec.MaxUses = tl.MaxUses
			}
		}
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, rec)
	s.mu.Unlock()

	switch {
	case r.Method != http.MethodPost || r.URL.Path != Path:
		http.NotFound(w, r)
		return
	case o.Key != "" && rec.Authorization != "Bearer "+o.Key && rec.APIKey != o.Key:
		writeError(w, http.StatusUnauthorized, "authentication_error", "invalid api key")
		return
	case bad:
		writeError(w, http.StatusBadRequest, "invalid_request_error", "messages are required")
		return
	case o.Mode == ServerError:
		writeError(w, http.StatusServiceUnavailable, "overloaded_error", "the fake is unavailable")
		return
	}
	content := []map[string]any{}
	if o.Mode == Sourced {
		results := make([]map[string]any, 0, len(o.Sources))
		citations := make([]map[string]any, 0, len(o.Sources))
		for _, src := range o.Sources {
			results = append(results, map[string]any{"type": "web_search_result", "url": src.URL, "title": src.Title, "encrypted_content": "x"})
			citations = append(citations, map[string]any{"type": "web_search_result_location", "url": src.URL, "title": src.Title, "cited_text": src.Snippet})
		}
		content = append(content,
			map[string]any{"type": "server_tool_use", "id": "srvtoolu_1", "name": "web_search", "input": map[string]any{"query": rec.Query}},
			map[string]any{"type": "web_search_tool_result", "tool_use_id": "srvtoolu_1", "content": results},
			map[string]any{"type": "text", "text": o.Answer, "citations": citations})
	} else {
		content = append(content, map[string]any{"type": "text", "text": fmt.Sprintf("%s (about %s)", o.Answer, rec.Query)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "msg_fake", "type": "message", "role": "assistant", "model": "fake",
		"content": content, "stop_reason": "end_turn",
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
	})
}

func writeError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": msg}})
}
