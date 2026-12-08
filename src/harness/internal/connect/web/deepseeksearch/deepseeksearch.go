// Package deepseeksearch is web.vendor.search (DH-D-CONNECT-11, C170): web
// search answered by the vendor's model through its server-side web_search
// tool, as provider "deepseek-official" behind the web seam (C132).
//
// Each query is one auxiliary model request to the vendor's Messages endpoint.
// The request is appended to the step's session log as search/request before it
// is sent, naming the credential kind and never the credential; a call whose log
// is absent or refuses the record is not sent. Sources come only from the
// structured web_search results and citations; an answer with none is kept,
// with zero sources, labelled unsourced, and no source is parsed from its text
// (UP-DEBT-found.Q3.8). Three unsourced answers in a row raise a warning,
// logged once on the provider's status and carried by each result until a
// sourced answer ends the run. The provider is unusable until the API key is
// stored (D-M5-3).
package deepseeksearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/wire/anthropic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ID is the provider id (a registry value, not a catalogue name).
const ID = "deepseek-official"

// Defaults of web.vendor.search.
const (
	DefaultModel     = "deepseek-chat"
	DefaultMaxTokens = 4096
	DefaultMaxUses   = 5
	// BasePath is appended to the inference origin when no base URL is set.
	BasePath = "/anthropic"
	// MessagesPath is appended to the base URL.
	MessagesPath = "/v1/messages"
	// UnsourcedRun is the run of unsourced answers that raises the warning.
	UnsourcedRun     = 3
	maxResponseBytes = 16 << 20
)

// ReasonNotLogged refuses a request that could not be logged first.
const ReasonNotLogged herr.Reason = "web/not-logged"

// UnsourcedWarning is the warning a run of UnsourcedRun unsourced answers raises.
var UnsourcedWarning = fmt.Sprintf("%s returned %d answers in a row without sources; treat its answers as unverified", ID, UnsourcedRun)

// Config is web.vendor.search's configuration; a zero field is its default.
type Config struct {
	// Credential is the API key's secret reference ("secret://..."); empty is
	// deepseekapi.DefaultCredential. Read by the component; never a literal key.
	Credential string `json:"credential,omitempty"`
	// BaseURL defaults to the inference origin + BasePath.
	BaseURL    string `json:"baseURL,omitempty"`
	Model      string `json:"model,omitempty"`
	APIVersion string `json:"apiVersion,omitempty"`
	MaxTokens  int    `json:"maxTokens,omitempty"`
	MaxUses    int    `json:"maxUses,omitempty"`
	// InferenceOrigin is the vendor origin the credential is released to; empty
	// is deepseekapi.DefaultInferenceOrigin. Read by the component.
	InferenceOrigin string `json:"inferenceOrigin,omitempty"`
}

// Request is search/request, the log-only record of one auxiliary request,
// appended before it is sent. It names the credential kind, never the
// credential.
type Request struct {
	Provider   string `json:"provider"`
	Endpoint   string `json:"endpoint"`
	Model      string `json:"model"`
	Query      string `json:"query"`
	Credential string `json:"credential"`
	MaxUses    int    `json:"max_uses"`
}

func validRequest(r Request) error {
	if r.Provider == "" || r.Endpoint == "" || r.Model == "" || r.Credential == "" {
		return errors.New("search/request: provider, endpoint, model and credential kind are required")
	}
	return nil
}

// RequestType is the durable, log-only search/request event.
var RequestType = event.MustDefine(event.Default(), event.Spec[Request]{Name: "search/request", Version: 1, Validate: validRequest})

// Options are what the provider is built over.
type Options struct {
	Auth    *account.Authorizer
	Clients deepseekapi.Clients
	// InferenceOrigin is the origin the default base URL derives from.
	InferenceOrigin string
	// Status receives the provider's status warning once each time a run of
	// unsourced answers reaches UnsourcedRun; nil drops it.
	Status func(warning string)
	// Mask scrubs failure texts (the secret store's MaskString); nil keeps them.
	Mask func(string) string
}

// Search is the deepseek-official provider.
type Search struct {
	cfg      Config
	endpoint string
	opts     Options

	mu        sync.Mutex
	unsourced int // the current run of unsourced answers
}

var _ web.SearchProvider = (*Search)(nil)

// New returns the provider.
func New(cfg Config, o Options) (*Search, error) {
	if o.Auth == nil || o.Clients == nil {
		return nil, errors.New("deepseeksearch: an authorizer and a client source are required")
	}
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}
	if cfg.APIVersion == "" {
		cfg.APIVersion = anthropic.Version
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = DefaultMaxTokens
	}
	if cfg.MaxUses <= 0 {
		cfg.MaxUses = DefaultMaxUses
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = strings.TrimSuffix(o.InferenceOrigin, "/") + BasePath
	}
	endpoint := strings.TrimSuffix(cfg.BaseURL, "/") + MessagesPath
	if u, err := url.Parse(endpoint); err != nil || u.Host == "" {
		return nil, fmt.Errorf("deepseeksearch: base URL %q is not an absolute URL", cfg.BaseURL)
	}
	if o.Mask == nil {
		o.Mask = func(s string) string { return s }
	}
	return &Search{cfg: cfg, endpoint: endpoint, opts: o}, nil
}

// Info describes the provider.
func (s *Search) Info() web.ProviderInfo {
	return web.ProviderInfo{ID: ID, Label: "DeepSeek model-backed search (charged to the billing credential)"}
}

// Check answers whether the provider is usable on route: the API key is stored.
// A usable provider in a run of unsourced answers carries the warning.
func (s *Search) Check(ctx context.Context, route string) web.Availability {
	if _, err := s.kind(ctx, route); err != nil {
		return web.Availability{Provider: ID, Reason: herr.Kind(err), Detail: s.opts.Mask(err.Error())}
	}
	a := web.Availability{Usable: true, Provider: ID}
	s.mu.Lock()
	if s.unsourced >= UnsourcedRun {
		a.Warning = UnsourcedWarning
	}
	s.mu.Unlock()
	return a
}

func (s *Search) kind(ctx context.Context, route string) (account.Kind, error) {
	k, err := s.opts.Auth.Kind(route, account.KindAPIKey)
	if err != nil {
		return "", err
	}
	if _, err := s.opts.Auth.Identity(ctx, k); err != nil {
		return "", err
	}
	return k, nil
}

// Search sends one query as an auxiliary model request.
func (s *Search) Search(ctx context.Context, r web.SearchRequest) (web.SearchResult, error) {
	k, err := s.kind(ctx, r.Route)
	if err != nil {
		return web.SearchResult{}, err
	}
	payload, err := json.Marshal(s.body(r.Query))
	if err != nil {
		return web.SearchResult{}, herr.Wrap(web.ReasonProviderError, err, "encode the request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
	if err != nil {
		return web.SearchResult{}, herr.Wrap(web.ReasonProviderError, err, "build the request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", s.cfg.APIVersion)
	if err := s.log(ctx, Request{Provider: ID, Endpoint: s.endpoint, Model: s.cfg.Model, Query: r.Query, Credential: string(k), MaxUses: s.cfg.MaxUses}); err != nil {
		return web.SearchResult{}, err
	}
	if _, err := s.opts.Auth.Release(ctx, req, r.Route, account.KindAPIKey); err != nil {
		return web.SearchResult{}, err
	}
	status, data, err := s.send(ctx, req)
	if err != nil {
		return web.SearchResult{}, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return web.SearchResult{}, herr.Newf(deepseekapi.ReasonCredentialRejected, "%s: the vendor rejected the %s credential (HTTP 401)", ID, k)
	case http.StatusTooManyRequests:
		return web.SearchResult{}, herr.Newf(deepseekapi.ReasonRateLimited, "%s: the vendor's rate limit was reached (HTTP 429)", ID)
	default:
		return web.SearchResult{}, herr.New(web.ReasonProviderError, s.opts.Mask(fmt.Sprintf("%s: HTTP %d from %s", ID, status, s.endpoint)))
	}
	res, err := parse(data)
	if err != nil {
		return web.SearchResult{}, err
	}
	res.Provider, res.Query = ID, r.Query
	// The vendor returns as many sources as its searches found; the bound is
	// applied afterwards (UP-DEBT-limit.packages.web.web-search-deepseek.5).
	if r.MaxResults > 0 && len(res.Sources) > r.MaxResults {
		res.Sources = res.Sources[:r.MaxResults]
	}
	s.tally(&res)
	return res, nil
}

// body is the Messages request: the query and the web_search server tool.
func (s *Search) body(query string) map[string]any {
	return map[string]any{
		"model":      s.cfg.Model,
		"max_tokens": s.cfg.MaxTokens,
		"system":     "Use the web_search tool for the user's query and answer briefly from its results, citing them.",
		"messages":   []map[string]any{{"role": "user", "content": query}},
		"tools":      []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": s.cfg.MaxUses}},
	}
}

// log appends rec to the step's session log; without one the request is not
// sent.
func (s *Search) log(ctx context.Context, rec Request) error {
	l, ok := web.LogOf(ctx)
	if !ok {
		return herr.Newf(ReasonNotLogged, "%s: no session log to record the request in; it is not sent", ID)
	}
	d, err := RequestType.Draft(rec)
	if err != nil {
		return herr.Wrap(ReasonNotLogged, err, "record the request")
	}
	if _, err := l.Append(ctx, d); err != nil {
		return herr.Wrap(ReasonNotLogged, err, "record the request; it is not sent")
	}
	return nil
}

func (s *Search) send(ctx context.Context, req *http.Request) (int, []byte, error) {
	client, release, err := s.opts.Clients(ctx, req.URL.Scheme+"://"+req.URL.Host, account.CheckRedirect)
	if err != nil {
		return 0, nil, err
	}
	defer release()
	resp, err := client.Do(req)
	if err != nil {
		if herr.Has(err, account.ReasonRedirectRefused) || ctx.Err() != nil {
			return 0, nil, err
		}
		return 0, nil, herr.New(web.ReasonProviderError, s.opts.Mask(fmt.Sprintf("%s: %v", ID, err)))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 0, nil, herr.Newf(account.ReasonRedirectRefused, "%s: the vendor answered with a redirect (HTTP %d), which is not followed", ID, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, herr.New(web.ReasonProviderError, s.opts.Mask(fmt.Sprintf("%s: read the answer: %v", ID, err)))
	}
	return resp.StatusCode, data, nil
}

// tally counts the run of unsourced answers: a sourced answer ends it, the
// UnsourcedRun-th raises the warning on the status once, and each result in the
// run from then on carries it.
func (s *Search) tally(res *web.SearchResult) {
	s.mu.Lock()
	switch {
	case res.Unsourced:
		s.unsourced++
	case len(res.Sources) > 0:
		s.unsourced = 0
	}
	n := s.unsourced
	s.mu.Unlock()
	if !res.Unsourced || n < UnsourcedRun {
		return
	}
	res.Warning = UnsourcedWarning
	if n == UnsourcedRun && s.opts.Status != nil {
		s.opts.Status(UnsourcedWarning)
	}
}

// block is one content block of a Messages answer, the fields read here.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Content   json.RawMessage `json:"content"`
	Citations []struct {
		Type      string `json:"type"`
		URL       string `json:"url"`
		Title     string `json:"title"`
		CitedText string `json:"cited_text"`
	} `json:"citations"`
}

// parse reads the answer's sources from its web_search results and citations
// only. An answer with text and no source is unsourced and keeps its text.
func parse(data []byte) (web.SearchResult, error) {
	var out struct {
		Content []block `json:"content"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Content == nil {
		return web.SearchResult{}, herr.New(web.ReasonProviderError, "the vendor returned an invalid response body")
	}
	var (
		res      web.SearchResult
		text     strings.Builder
		at       = map[string]int{}
		toolFail string
	)
	add := func(u, title, snippet string) {
		if u == "" {
			return
		}
		if i, ok := at[u]; ok {
			if res.Sources[i].Snippet == "" {
				res.Sources[i].Snippet = snippet
			}
			if res.Sources[i].Title == "" {
				res.Sources[i].Title = title
			}
			return
		}
		at[u] = len(res.Sources)
		res.Sources = append(res.Sources, web.Source{Title: title, URL: u, Snippet: snippet})
	}
	for _, b := range out.Content {
		switch b.Type {
		case "web_search_tool_result":
			var results []struct {
				Type  string `json:"type"`
				URL   string `json:"url"`
				Title string `json:"title"`
			}
			if json.Unmarshal(b.Content, &results) == nil {
				for _, it := range results {
					if it.Type == "web_search_result" {
						add(it.URL, it.Title, "")
					}
				}
				continue
			}
			var fail struct {
				ErrorCode string `json:"error_code"`
			}
			if json.Unmarshal(b.Content, &fail) == nil && fail.ErrorCode != "" {
				toolFail = fail.ErrorCode
			}
		case "text":
			text.WriteString(b.Text)
			for _, c := range b.Citations {
				if c.Type == "web_search_result_location" {
					add(c.URL, c.Title, c.CitedText)
				}
			}
		}
	}
	answer := strings.TrimSpace(text.String())
	switch {
	case len(res.Sources) > 0:
	case toolFail != "":
		return web.SearchResult{}, herr.Newf(web.ReasonProviderError, "%s: the vendor's web search failed (%s)", ID, toolFail)
	case answer != "":
		res.Unsourced, res.Answer = true, answer
	}
	return res, nil
}
