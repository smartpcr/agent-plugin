// Package web is the web seam (DH-D-CONNECT-6, C132,
// docs/harness/areas/mcp-lsp-web-connector.md §6.1): two provider registries,
// one for search and one for fetch, and the selection between them. The model's
// two tools (web/tools) program against Service only, so web_search and web_fetch
// keep one argument schema and one result shape whatever backend answers.
//
// Providers never register tools. Search and fetch are selected independently;
// a configured provider is never replaced by another at run time, so a query or
// a credential never reaches a service the user did not choose
// (DH-ADR-CONNECT-8).
package web

import (
	"context"
	"net/netip"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Log is the session log of the step a call serves: a provider that sends an
// auxiliary request appends its log-only record there before sending
// (DH-D-CONNECT-11).
type Log interface {
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
}

type logKey struct{}

// WithLog is ctx carrying the step's session log l.
func WithLog(ctx context.Context, l Log) context.Context {
	return context.WithValue(ctx, logKey{}, l)
}

// LogOf is the session log ctx carries; false for none.
func LogOf(ctx context.Context) (Log, bool) {
	l, ok := ctx.Value(logKey{}).(Log)
	return l, ok && l != nil
}

// Credential is the credential the step a call serves ran under, as its logged
// request header names it: the kind, the secret reference and the origin, never
// the value. A provider that bills a route's credential bills this one, also
// when the route's registration has since changed or gone.
type Credential struct {
	Kind, Ref, Origin string
}

type credentialKey struct{}

// WithCredential is ctx carrying c to the providers Check and the request
// methods consult.
func WithCredential(ctx context.Context, c Credential) context.Context {
	return context.WithValue(ctx, credentialKey{}, c)
}

// CredentialOf is the credential ctx carries; false for none.
func CredentialOf(ctx context.Context) (Credential, bool) {
	c, ok := ctx.Value(credentialKey{}).(Credential)
	return c, ok
}

// Kind is the operation a provider serves.
type Kind string

const (
	KindSearch Kind = "search"
	KindFetch  Kind = "fetch"
)

// Outcome codes of the seam (§6.2 "Outcome codes owned here"). The address and
// URL codes are web/guard's; the redirect and body codes are web/httpfetch's.
const (
	ReasonProviderMissing     herr.Reason = "web/provider-missing"
	ReasonProviderUnavailable herr.Reason = "web/provider-unavailable"
	ReasonProviderAmbiguous   herr.Reason = "web/provider-ambiguous"
	ReasonProviderDuplicate   herr.Reason = "web/provider-duplicate"
	ReasonProviderError       herr.Reason = "web/provider-error"
)

// Control is a search control a provider may honour.
type Control string

// ControlRegion is the optional country code of a search (U-K1-8).
const ControlRegion Control = "region"

// ProviderInfo describes one provider.
type ProviderInfo struct {
	// ID is the provider's registry value ("http", "deepseek-search-api").
	ID string `json:"id"`
	// Label is the name shown in menus.
	Label string `json:"label,omitempty"`
	// Controls are the search controls the provider applies; any other control
	// of a request is reported ignored.
	Controls []Control `json:"controls,omitempty"`
}

// Availability is one provider's answer to Check: usable or not, and why.
type Availability struct {
	Usable   bool        `json:"usable"`
	Provider string      `json:"provider,omitempty"`
	Reason   herr.Reason `json:"reason,omitempty"`
	Detail   string      `json:"detail,omitempty"`
	// Warning is a usable provider's standing warning, such as a run of
	// answers without sources.
	Warning string `json:"warning,omitempty"`
}

// SearchRequest is one query of a web_search call.
type SearchRequest struct {
	// Route is the step's model provider route; some backends answer only on it.
	Route string `json:"route,omitempty"`
	Query string `json:"query"`
	// MaxResults bounds the sources; 0 is the provider's default.
	MaxResults int `json:"maxResults,omitempty"`
	// Region is an optional country code (ControlRegion).
	Region string `json:"region,omitempty"`
}

// Source is one search hit.
type Source struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// ControlState reports whether a provider applied a control of a request.
type ControlState string

const (
	ControlApplied ControlState = "applied"
	ControlIgnored ControlState = "ignored"
)

// SearchResult is one query's answer. Every provider returns this shape.
type SearchResult struct {
	Provider string   `json:"provider"`
	Query    string   `json:"query"`
	Sources  []Source `json:"sources"`
	// Controls lists each control the request set, applied or ignored.
	Controls map[Control]ControlState `json:"controls,omitempty"`
	// Unsourced marks an answer that arrived with no structured source: Sources
	// is empty and Answer holds its text, which must not be cited
	// (UP-DEBT-found.Q3.8). No source is ever parsed from that text.
	Unsourced bool   `json:"unsourced,omitempty"`
	Answer    string `json:"answer,omitempty"`
	// Warning is set while the provider is in a run of unsourced answers.
	Warning string `json:"warning,omitempty"`
}

// FetchRequest is one web_fetch call.
type FetchRequest struct {
	Route string `json:"route,omitempty"`
	URL   string `json:"url"`
	// Approved are the loopback or private addresses a person approved for this
	// one call (web_fetch's destination Ask); a provider that guards addresses
	// reaches them and no other address of their class.
	Approved []netip.Addr `json:"-"`
}

// BodyKind is the closed set of fetch bodies.
type BodyKind string

const (
	BodyText BodyKind = "text"
	BodyHTML BodyKind = "html"
	// BodyFile is a PDF within the file bound: its bytes, for the tool to keep as
	// a session attachment (DH-ADR-CONNECT-8).
	BodyFile BodyKind = "file"
)

// Body is a fetched body.
type Body struct {
	Kind BodyKind `json:"kind"`
	// Text is the decoded text of a text or HTML body, cut at the provider's bound.
	Text string `json:"text,omitempty"`
	// Truncated says Text, or the bytes read, were cut at a bound.
	Truncated bool `json:"truncated,omitempty"`
	// Data is the bytes of a file body.
	Data []byte `json:"-"`
}

// FetchResult is one fetched page. Status and FinalURL are set only when the
// provider observed them.
type FetchResult struct {
	Provider    string `json:"provider"`
	URL         string `json:"url"`
	FinalURL    string `json:"finalUrl,omitempty"`
	Status      int    `json:"status,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Body        Body   `json:"body"`
}

// SearchProvider answers queries.
type SearchProvider interface {
	Info() ProviderInfo
	Check(ctx context.Context, route string) Availability
	Search(ctx context.Context, r SearchRequest) (SearchResult, error)
}

// FetchProvider retrieves one URL.
type FetchProvider interface {
	Info() ProviderInfo
	Check(ctx context.Context, route string) Availability
	Fetch(ctx context.Context, r FetchRequest) (FetchResult, error)
}

// Exempter is a fetch provider with operator-exempted destinations: ranges it
// reaches without the loopback and private refusals (metadata stays refused).
type Exempter interface {
	Exempt() []netip.Prefix
}

// Service is the seam the tools program against.
type Service interface {
	RegisterSearch(p SearchProvider) (unregister func(), err error)
	RegisterFetch(p FetchProvider) (unregister func(), err error)
	Search(ctx context.Context, r SearchRequest) (SearchResult, error)
	Fetch(ctx context.Context, r FetchRequest) (FetchResult, error)
	// Check answers whether kind is usable on route, naming the provider.
	Check(ctx context.Context, kind Kind, route string) Availability
}

// ProviderStatus is one registered provider and its availability.
type ProviderStatus struct {
	Info         ProviderInfo `json:"info"`
	Availability Availability `json:"availability"`
}

// Lister is a Service that lists its providers (Registry does): a status
// surface shows each with the reason it is unusable.
type Lister interface {
	Providers(ctx context.Context, kind Kind, route string) []ProviderStatus
}

var _ Lister = (*Registry)(nil)
