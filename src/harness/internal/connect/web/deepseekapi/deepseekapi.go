// Package deepseekapi is web.vendor.api (DH-D-CONNECT-8, C139): the vendor's
// Search and Fetch APIs as providers "deepseek-search-api" and
// "deepseek-fetch-api" behind the web seam (C132).
//
// One request per operation, through a rate limiter the two providers share
// (requestsPerSecond), with one retry on a rate limit when it fits the call's
// deadline. The credential, an API key, is chosen per operation by
// account.Authorizer from the route, never a second kind, and is released only to
// the route's inference origin; a request carrying it follows no redirect. The
// request is recorded, without the credential, before it is sent. A credential
// the vendor rejected (401) withholds the provider until it changes. The user's
// question is sent only when sendOriginalQuestion is on.
package deepseekapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The provider ids (registry values, not catalogue names).
const (
	SearchID = "deepseek-search-api"
	FetchID  = "deepseek-fetch-api"
)

// Defaults of web.vendor.api.
const (
	DefaultCount             = 10
	DefaultRequestsPerSecond = 5
	// DefaultRetryAfter is the wait before the one retry when a 429 names none.
	DefaultRetryAfter = time.Second
	// BasePath is appended to the inference origin when no base URL is set.
	BasePath = "/v1/tools"
	// maxQuestionChars bounds ori_question, as the vendor does.
	maxQuestionChars = 128
	maxResponseBytes = 16 << 20
)

// Reasons owned here.
const (
	ReasonCredentialRejected herr.Reason = "web/credential-rejected"
	ReasonRateLimited        herr.Reason = "web/rate-limited"
	// ReasonCredentialUnavailable refuses a call whose step logged a credential
	// that cannot be named again.
	ReasonCredentialUnavailable herr.Reason = "web/credential-unavailable"
)

// Billing chooses which credential kinds an operation accepts. Both values
// accept the API key, the only kind; the "account" billing went with the
// vendor-account kind (DH-ADR-41) and is refused.
type Billing string

const (
	BillingAuto   Billing = "auto"
	BillingAPIKey Billing = "api-key"
)

// Config is web.vendor.api's configuration; a zero field is its default.
type Config struct {
	Count                int     `json:"count,omitempty"`
	RequestsPerSecond    int     `json:"requestsPerSecond,omitempty"`
	SendOriginalQuestion bool    `json:"sendOriginalQuestion,omitempty"`
	SearchBilling        Billing `json:"searchBilling,omitempty"`
	FetchBilling         Billing `json:"fetchBilling,omitempty"`
	// SearchBaseURL and FetchBaseURL default to the inference origin + BasePath.
	SearchBaseURL string `json:"searchBaseURL,omitempty"`
	FetchBaseURL  string `json:"fetchBaseURL,omitempty"`
	// SearchCredential and FetchCredential are the API keys' secret references
	// ("secret://..."); empty is DefaultCredential. Read by the component.
	SearchCredential string `json:"searchCredential,omitempty"`
	FetchCredential  string `json:"fetchCredential,omitempty"`
	// InferenceOrigin is the vendor origin a credential is released to; empty is
	// DefaultInferenceOrigin. Read by the component.
	InferenceOrigin string `json:"inferenceOrigin,omitempty"`
}

// Clients hands out the client for one request to origin, whose redirects go
// through redirect, and the function that releases it. Production builds it over
// the egress service.
type Clients func(ctx context.Context, origin string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error)

// Request is the record of one request, written before it is sent. It names the
// credential kind, never the credential.
type Request struct {
	Provider string
	Endpoint string
	Kind     account.Kind
	Attempt  int
}

// RouteCredential is the credential a conversation route sends: its kind, the
// secret it reads and the one origin it is released to.
type RouteCredential struct {
	Kind   account.Kind
	Ref    secret.Ref
	Origin string
}

// Options are what the providers are built over.
type Options struct {
	// Routes names the credential a conversation route's registration sends
	// now; a call carrying the credential its step logged (web.CredentialOf)
	// uses that one instead. A request on a route that names one takes the kind, the credential and the origin from
	// that route, and its endpoint from that origin unless a base URL is
	// configured; a route naming none keeps Auth. nil names none.
	Routes func(ctx context.Context, route string) (RouteCredential, bool)
	// Store is the secret store a route's credential is read from; required
	// with Routes.
	Store *secret.Store
	Auth  *account.Authorizer
	// FetchAuth authorizes fetches; nil is Auth.
	FetchAuth *account.Authorizer
	Clients   Clients
	// InferenceOrigin is the route's origin the default base URLs derive from.
	InferenceOrigin string
	// Record receives each request before it is sent; nil drops it.
	Record func(Request)
	// Question is the user question behind a search; read only when
	// SendOriginalQuestion is on.
	Question func(ctx context.Context) string
	// Mask scrubs failure texts (the secret store's MaskString); nil keeps them.
	Mask func(string) string
	// Now and Sleep are the clock; nil is the real one.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// New returns the search and fetch providers over one limiter.
func New(cfg Config, o Options) (*Search, *Fetch, error) {
	if o.Auth == nil || o.Clients == nil {
		return nil, nil, fmt.Errorf("deepseekapi: an authorizer and a client source are required")
	}
	if o.Routes != nil && o.Store == nil {
		return nil, nil, fmt.Errorf("deepseekapi: route credentials need the secret store")
	}
	for field, b := range map[string]Billing{"searchBilling": cfg.SearchBilling, "fetchBilling": cfg.FetchBilling} {
		if err := checkBilling(b); err != nil {
			return nil, nil, fmt.Errorf("deepseekapi: %s: %w", field, err)
		}
	}
	if cfg.Count <= 0 {
		cfg.Count = DefaultCount
	}
	if cfg.RequestsPerSecond <= 0 {
		cfg.RequestsPerSecond = DefaultRequestsPerSecond
	}
	fixed := map[string]bool{SearchID: cfg.SearchBaseURL != "", FetchID: cfg.FetchBaseURL != ""}
	base := strings.TrimSuffix(o.InferenceOrigin, "/") + BasePath
	if cfg.SearchBaseURL == "" {
		cfg.SearchBaseURL = base
	}
	if cfg.FetchBaseURL == "" {
		cfg.FetchBaseURL = base
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = sleep
	}
	if o.Mask == nil {
		o.Mask = func(s string) string { return s }
	}
	lim := &limiter{per: cfg.RequestsPerSecond, now: o.Now, sleep: o.Sleep}
	fo := o
	if o.FetchAuth != nil {
		fo.Auth = o.FetchAuth
	}
	mk := func(id, base string, o Options) *core {
		return &core{id: id, endpoint: strings.TrimSuffix(base, "/"), fixed: fixed[id], accepts: []account.Kind{account.KindAPIKey}, opts: o, lim: lim}
	}
	return &Search{core: mk(SearchID, cfg.SearchBaseURL, o), cfg: cfg},
		&Fetch{core: mk(FetchID, cfg.FetchBaseURL, fo)}, nil
}

// checkBilling admits auto and api-key; the withdrawn account billing is
// refused by name.
func checkBilling(b Billing) error {
	switch b {
	case "", BillingAuto, BillingAPIKey:
		return nil
	case Billing(account.WithdrawnAccount):
		return account.CheckKind(account.WithdrawnAccount)
	}
	return fmt.Errorf("%q is not one of auto, api-key", b)
}

// Search is the deepseek-search-api provider.
type Search struct {
	*core
	cfg Config
}

// Fetch is the deepseek-fetch-api provider.
type Fetch struct{ *core }

var (
	_ web.SearchProvider = (*Search)(nil)
	_ web.FetchProvider  = (*Fetch)(nil)
)

// Info describes the provider.
func (s *Search) Info() web.ProviderInfo {
	return web.ProviderInfo{ID: SearchID, Label: "DeepSeek Search API (charged to the billing credential)", Controls: []web.Control{web.ControlRegion}}
}

// Info describes the provider.
func (f *Fetch) Info() web.ProviderInfo {
	return web.ProviderInfo{ID: FetchID, Label: "DeepSeek Fetch API (public pages only; charged to the billing credential)"}
}

// Search sends one query.
func (s *Search) Search(ctx context.Context, r web.SearchRequest) (web.SearchResult, error) {
	count := s.cfg.Count
	if r.MaxResults > 0 && r.MaxResults < count {
		count = r.MaxResults
	}
	body := map[string]any{"query": r.Query, "count": count, "need_content": false}
	if r.Region != "" {
		body["localization"] = r.Region
	}
	if s.cfg.SendOriginalQuestion && s.opts.Question != nil {
		if q := bounded(s.opts.Question(ctx)); q != "" {
			body["ori_question"] = q
		}
	}
	var out struct {
		Results []struct {
			Title   *string `json:"title"`
			URL     string  `json:"url"`
			Snippet *string `json:"snippet"`
			Summary string  `json:"summary"`
		} `json:"results"`
	}
	if err := s.do(ctx, r.Route, "/search", body, &out); err != nil {
		return web.SearchResult{}, err
	}
	if out.Results == nil {
		return web.SearchResult{}, invalid()
	}
	res := web.SearchResult{Provider: SearchID, Query: r.Query, Sources: make([]web.Source, 0, len(out.Results))}
	for _, it := range out.Results {
		if it.URL == "" || it.Title == nil || it.Snippet == nil {
			return web.SearchResult{}, invalid()
		}
		snip := *it.Snippet
		if snip == "" {
			snip = it.Summary
		}
		res.Sources = append(res.Sources, web.Source{Title: *it.Title, URL: it.URL, Snippet: snip})
	}
	return res, nil
}

// Fetch retrieves one public page as text. The vendor reports neither the page's
// status nor a final URL, so the result has neither.
func (f *Fetch) Fetch(ctx context.Context, r web.FetchRequest) (web.FetchResult, error) {
	if _, err := guard.CheckURL(r.URL); err != nil {
		return web.FetchResult{}, err
	}
	var out struct {
		Content *string `json:"content"`
	}
	if err := f.do(ctx, r.Route, "/fetch", map[string]any{"url": r.URL}, &out); err != nil {
		return web.FetchResult{}, err
	}
	if out.Content == nil {
		return web.FetchResult{}, invalid()
	}
	return web.FetchResult{Provider: FetchID, URL: r.URL, Body: web.Body{Kind: web.BodyText, Text: *out.Content}}, nil
}

type core struct {
	id       string
	endpoint string
	fixed    bool // the endpoint was configured, not derived from an origin
	accepts  []account.Kind
	opts     Options
	lim      *limiter

	mu       sync.Mutex
	rejected map[account.Kind][]string // Identities of credentials a 401 rejected, oldest first
	bound    map[RouteCredential]*account.Authorizer
}

// bind is the authorizer and endpoint of a request on route. The credential the
// call's step logged (web.CredentialOf) comes first: the request bills that
// kind, credential and origin whatever the route's registration now names, and
// is refused, never moved to another credential, when it can no longer be
// used. Without one, the route's own credential and origin serve when it
// names one, else the configured ones. A credential's authorizer is kept, so
// its identities (and rejections) are stable.
func (c *core) bind(ctx context.Context, route string) (*account.Authorizer, string, error) {
	if c.opts.Routes == nil {
		return c.opts.Auth, c.endpoint, nil
	}
	var rc RouteCredential
	if lc, ok := web.CredentialOf(ctx); ok {
		ref, err := secret.Parse(lc.Ref)
		k := account.Kind(lc.Kind)
		if k == account.WithdrawnAccount {
			// An older log's step named the withdrawn account kind (DH-ADR-41).
			return nil, "", account.CheckKind(k)
		}
		if err != nil || lc.Origin == "" || k != account.KindAPIKey {
			return nil, "", herr.Newf(ReasonCredentialUnavailable, "the step's logged %s credential cannot be used again; it is not replaced by another", lc.Kind)
		}
		rc = RouteCredential{Kind: k, Ref: ref, Origin: lc.Origin}
	} else if rc, ok = c.opts.Routes(ctx, route); !ok {
		return c.opts.Auth, c.endpoint, nil
	}
	c.mu.Lock()
	a := c.bound[rc]
	if a == nil {
		a = account.NewAuthorizer(account.Config{Default: rc.Kind, InferenceOrigin: rc.Origin, APIKey: rc.Ref}, c.opts.Store, nil)
		if c.bound == nil {
			c.bound = map[RouteCredential]*account.Authorizer{}
		}
		c.bound[rc] = a
	}
	c.mu.Unlock()
	if c.fixed {
		return a, c.endpoint, nil
	}
	return a, strings.TrimSuffix(rc.Origin, "/") + BasePath, nil
}

// Check answers whether the provider is usable on route: its kind is accepted and
// available, its credential is stored, and it is not the one the vendor rejected.
func (c *core) Check(ctx context.Context, route string) web.Availability {
	if err := c.check(ctx, route); err != nil {
		return web.Availability{Provider: c.id, Reason: herr.Kind(err), Detail: c.opts.Mask(err.Error())}
	}
	return web.Availability{Usable: true, Provider: c.id}
}

func (c *core) check(ctx context.Context, route string) error {
	auth, _, err := c.bind(ctx, route)
	if err != nil {
		return err
	}
	return c.checkWith(ctx, auth, route)
}

func (c *core) checkWith(ctx context.Context, auth *account.Authorizer, route string) error {
	k, err := auth.Kind(route, c.accepts...)
	if err != nil {
		return err
	}
	id, err := auth.Identity(ctx, k)
	if err != nil {
		return err
	}
	if c.wasRejected(k, id) {
		return herr.Newf(ReasonCredentialRejected, "the vendor rejected this %s credential; it is withheld until it changes", k)
	}
	return nil
}

func (c *core) wasRejected(k account.Kind, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.rejected[k], id)
}

// maxRejected bounds the rejected identities kept per kind; the oldest goes first.
const maxRejected = 16

// reject withholds the credential a 401 answered: the one released for that
// request, not whatever is stored once the answer arrives. It adds to the
// rejected set, so a late 401 for an older credential cannot lift a newer
// credential's rejection.
func (c *core) reject(rel account.Released) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rejected == nil {
		c.rejected = map[account.Kind][]string{}
	}
	ids := c.rejected[rel.Kind]
	if slices.Contains(ids, rel.Identity) {
		return
	}
	if len(ids) == maxRejected {
		ids = ids[1:]
	}
	c.rejected[rel.Kind] = append(ids, rel.Identity)
}

// do posts body to the endpoint + path and decodes the answer into out.
func (c *core) do(ctx context.Context, route, path string, body any, out any) error {
	auth, base, err := c.bind(ctx, route)
	if err != nil {
		return err
	}
	if err := c.checkWith(ctx, auth, route); err != nil {
		return err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return herr.Wrap(web.ReasonProviderError, err, "encode the request")
	}
	endpoint := base + path
	u, err := url.Parse(endpoint)
	if err != nil {
		return herr.Wrap(web.ReasonProviderError, err, "the endpoint is not a URL")
	}
	for attempt := 1; ; attempt++ {
		if err := c.lim.wait(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return herr.Wrap(web.ReasonProviderError, err, "build the request")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		rel, err := auth.Release(ctx, req, route, c.accepts...)
		if err != nil {
			return err
		}
		k := rel.Kind
		if c.opts.Record != nil {
			c.opts.Record(Request{Provider: c.id, Endpoint: endpoint, Kind: k, Attempt: attempt})
		}
		status, data, retryAfter, err := c.send(ctx, u, req)
		if err != nil {
			return err
		}
		switch {
		case status == http.StatusOK:
			if err := json.Unmarshal(data, out); err != nil {
				return invalid()
			}
			return nil
		case status == http.StatusUnauthorized:
			c.reject(rel)
			return herr.Newf(ReasonCredentialRejected, "%s: the vendor rejected the %s credential (HTTP 401); it is withheld until it changes", c.id, k)
		case status == http.StatusTooManyRequests && attempt == 1 && c.fits(ctx, retryAfter):
			if err := c.opts.Sleep(ctx, retryAfter); err != nil {
				return err
			}
		case status == http.StatusTooManyRequests:
			return herr.Newf(ReasonRateLimited, "%s: the vendor's rate limit was reached (HTTP 429)", c.id)
		default:
			return herr.New(web.ReasonProviderError, c.opts.Mask(fmt.Sprintf("%s: HTTP %d from %s%s", c.id, status, endpoint, detail(data))))
		}
	}
}

func (c *core) send(ctx context.Context, u *url.URL, req *http.Request) (int, []byte, time.Duration, error) {
	client, release, err := c.opts.Clients(ctx, u.Scheme+"://"+u.Host, account.CheckRedirect)
	if err != nil {
		return 0, nil, 0, err
	}
	defer release()
	resp, err := client.Do(req)
	if err != nil {
		if herr.Has(err, account.ReasonRedirectRefused) || ctx.Err() != nil {
			return 0, nil, 0, err
		}
		return 0, nil, 0, herr.New(web.ReasonProviderError, c.opts.Mask(fmt.Sprintf("%s: %v", c.id, err)))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return 0, nil, 0, herr.Newf(account.ReasonRedirectRefused, "%s: the vendor answered with a redirect (HTTP %d), which is not followed", c.id, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, 0, herr.New(web.ReasonProviderError, c.opts.Mask(fmt.Sprintf("%s: read the answer: %v", c.id, err)))
	}
	wait := DefaultRetryAfter
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	return resp.StatusCode, data, wait, nil
}

// fits says a retry after d still ends before ctx's deadline.
func (c *core) fits(ctx context.Context, d time.Duration) bool {
	dl, ok := ctx.Deadline()
	return !ok || c.opts.Now().Add(d).Before(dl)
}

func detail(data []byte) string {
	var e struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(data, &e) != nil {
		return ""
	}
	var s string
	var obj struct {
		Message string `json:"message"`
	}
	switch {
	case json.Unmarshal(e.Error, &s) == nil && s != "":
	case json.Unmarshal(e.Error, &obj) == nil && obj.Message != "":
		s = obj.Message
	default:
		s = e.Message
	}
	if s == "" {
		return ""
	}
	return ": " + s
}

func invalid() error {
	return herr.New(web.ReasonProviderError, "the vendor returned an invalid response body")
}

// bounded collapses whitespace and keeps the first maxQuestionChars characters.
func bounded(q string) string {
	r := []rune(strings.Join(strings.Fields(q), " "))
	if len(r) > maxQuestionChars {
		r = r[:maxQuestionChars]
	}
	return string(r)
}

// limiter lets at most per requests start in any one-second window; search and
// fetch share it.
type limiter struct {
	mu     sync.Mutex
	per    int
	starts []time.Time
	now    func() time.Time
	sleep  func(context.Context, time.Duration) error
}

func (l *limiter) wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		now := l.now()
		for len(l.starts) > 0 && l.starts[0].Before(now.Add(-time.Second)) {
			l.starts = l.starts[1:]
		}
		if len(l.starts) < l.per {
			l.starts = append(l.starts, now)
			l.mu.Unlock()
			return nil
		}
		d := l.starts[0].Add(time.Second + time.Millisecond).Sub(now)
		l.mu.Unlock()
		if err := l.sleep(ctx, d); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
