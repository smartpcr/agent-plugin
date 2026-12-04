// Package httpfetch is the anonymous fetch provider "http" (DH-D-CONNECT-7, C132,
// docs/harness/areas/mcp-lsp-web-connector.md §6.2 "Fetch safety"). Every fetch
// takes its client from util/egress with the web/guard dial guard and a redirect
// function of its own (M4-C-13): the URL rules and the destination class are
// checked before anything is sent, every redirect hop is checked again before it
// is followed, and the dialler checks every address it connects to, so a hostile
// redirect or a DNS answer that changes fails with web/forbidden-address and
// opens no connection to the forbidden address.
//
// A request carries the one header egress adds and nothing else of the
// harness's: no cookie, no Authorization. The body is read under byte bounds,
// decoded from its charset and cut at a character bound; a PDF within the file
// bound is returned as a file body for the tool to keep as an attachment, and
// every other binary type is refused.
package httpfetch

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html/charset"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ProviderID is the provider's registry value.
const ProviderID = "http"

// PermitKind is the egress data kind of a fetch: the sharing gate's per-origin
// web-fetch kind.
const PermitKind = string(sharing.WebFetch)

// Outcome codes of the provider.
const (
	ReasonRedirectBlocked    herr.Reason = "web/redirect-blocked"
	ReasonTooLarge           herr.Reason = "web/too-large"
	ReasonUnsupportedContent herr.Reason = "web/unsupported-content"
)

// Defaults of Config (web.fetch.http).
const (
	DefaultMaxResponseBytes = 5_000_000
	DefaultMaxBodyChars     = 100_000
	DefaultMaxFileBytes     = 20 << 20
	DefaultTimeout          = 30 * time.Second
	DefaultMaxRedirects     = 5
)

// Config is web.fetch.http's configuration; a zero field is its default.
type Config struct {
	MaxResponseBytes int64         `json:"maxResponseBytes,omitempty"`
	MaxBodyChars     int           `json:"maxBodyChars,omitempty"`
	MaxFileBytes     int64         `json:"maxFileBytes,omitempty"`
	Timeout          time.Duration `json:"timeout,omitempty"`
	MaxRedirects     int           `json:"maxRedirects,omitempty"`
	// AllowDestinations are addresses or CIDR ranges the operator exempts from
	// the loopback and private refusals; metadata stays refused.
	AllowDestinations []string `json:"allowDestinations,omitempty"`
}

// Permits hands out the egress permit for one fetch whose first request goes to
// origin ("https://example.com"), and the function that releases it.
type Permits func(ctx context.Context, origin string) (egress.Permit, func(), error)

// GatePermits is the production permit source: a per-origin web-fetch permit from
// the sharing gate, owned by the fetch's context. Only an origin the operator
// opted in (sharing.kinds.web-fetch.origins) gets one; the kind's setting, the
// origin dropped from the list, or the off-switch refuses the fetch, and
// withdraws the permit of a fetch in flight, which ends it.
func GatePermits(g *sharing.Gate) Permits {
	return func(ctx context.Context, origin string) (egress.Permit, func(), error) {
		p, err := g.PermitTo(ctx, sharing.WebFetch, origin)
		if err != nil {
			return nil, nil, err
		}
		return p, p.Release, nil
	}
}

// Options are what the provider is built over.
type Options struct {
	Egress  *egress.Service
	Permits Permits
	// Resolver resolves a host name for the check before sending; nil is the
	// pure-Go resolver. It should be the egress service's, so both see one answer.
	Resolver *net.Resolver
	// Loopback and Private let those classes through (an approved local fetch,
	// a test's own listener); the policy otherwise reaches public addresses only.
	Loopback, Private bool
}

// Provider is the "http" fetch provider.
type Provider struct {
	cfg    Config
	opts   Options
	policy guard.Policy
}

var _ web.FetchProvider = (*Provider)(nil)

// New returns the provider; an unreadable AllowDestinations entry is an error.
func New(cfg Config, o Options) (*Provider, error) {
	if o.Egress == nil || o.Permits == nil {
		return nil, errors.New("httpfetch: an egress service and a permit source are required")
	}
	defaults(&cfg)
	pol := guard.Policy{AllowLoopback: o.Loopback, AllowPrivate: o.Private}
	for _, d := range cfg.AllowDestinations {
		pr, err := netip.ParsePrefix(d)
		if err != nil {
			a, aerr := netip.ParseAddr(d)
			if aerr != nil {
				return nil, fmt.Errorf("httpfetch: allowDestinations entry %q is not an address or CIDR range", d)
			}
			pr = netip.PrefixFrom(a, a.BitLen())
		}
		pol.Allow = append(pol.Allow, pr.Masked())
	}
	return &Provider{cfg: cfg, opts: o, policy: pol}, nil
}

func defaults(c *Config) {
	if c.MaxResponseBytes <= 0 {
		c.MaxResponseBytes = DefaultMaxResponseBytes
	}
	if c.MaxBodyChars <= 0 {
		c.MaxBodyChars = DefaultMaxBodyChars
	}
	if c.MaxFileBytes <= 0 {
		c.MaxFileBytes = DefaultMaxFileBytes
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	if c.MaxRedirects <= 0 {
		c.MaxRedirects = DefaultMaxRedirects
	}
}

// Info describes the provider.
func (p *Provider) Info() web.ProviderInfo {
	return web.ProviderInfo{ID: ProviderID, Label: "Direct HTTP fetch"}
}

// Check reports the provider usable: it needs no credential.
func (p *Provider) Check(context.Context, string) web.Availability {
	return web.Availability{Usable: true, Provider: ProviderID}
}

var _ web.Exempter = (*Provider)(nil)

// Exempt is the operator's allowDestinations ranges, which web_fetch's policy
// does not ask about.
func (p *Provider) Exempt() []netip.Prefix { return slices.Clone(p.policy.Allow) }

// Fetch retrieves r.URL.
func (p *Provider) Fetch(ctx context.Context, r web.FetchRequest) (web.FetchResult, error) {
	u, err := guard.CheckURL(r.URL)
	if err != nil {
		return web.FetchResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	pol := p.approve(r.Approved)
	// A literal address is checked locally before the permit; a name is resolved
	// only once the sharing gate has granted the origin, so a refused origin or
	// the off-switch sends nothing, not even a DNS question.
	_, literalErr := netip.ParseAddr(u.Hostname())
	literal := literalErr == nil
	if literal {
		if err := pol.CheckHost(ctx, p.opts.Resolver, u); err != nil {
			return web.FetchResult{}, err
		}
	}
	first := origin(u)
	permit, release, err := p.opts.Permits(ctx, first)
	if err != nil {
		return web.FetchResult{}, err
	}
	defer release()
	if !literal {
		if err := pol.CheckHost(ctx, p.opts.Resolver, u); err != nil {
			return web.FetchResult{}, err
		}
	}
	client, err := p.opts.Egress.Client(PermitKind, permit, egress.Options{
		Label: "web_fetch", Guard: pol.Guard(), Redirect: p.redirect(pol, first), Owner: ctx,
	})
	if err != nil {
		return web.FetchResult{}, err
	}
	defer p.opts.Egress.Release(client)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return web.FetchResult{}, herr.Wrap(guard.ReasonInvalidURL, err, "")
	}
	resp, err := client.Do(req)
	if err != nil {
		return web.FetchResult{}, err
	}
	defer resp.Body.Close()
	body, ctype, err := p.read(resp)
	if err != nil {
		return web.FetchResult{}, err
	}
	return web.FetchResult{Provider: ProviderID, URL: r.URL, FinalURL: resp.Request.URL.String(),
		Status: resp.StatusCode, ContentType: ctype, Body: body}, nil
}

// redirect re-checks every hop before it is followed: the URL rules, a literal
// address's class (so a hop to a forbidden address fails as such, whatever its
// origin), then same origin and the hop limit, and only then the resolved
// destination class. A name is never resolved for a hop that is refused anyway,
// so a cross-origin redirect causes no DNS lookup of a host the operator did not
// opt in; it ends the call naming its target, so that a new call passes every
// check for the new host. A same-origin hop's host was already approved, and the
// dial guard still checks every address at connection.
func (p *Provider) redirect(pol guard.Policy, first string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if _, err := guard.CheckURL(req.URL.String()); err != nil {
			return err
		}
		if a, err := netip.ParseAddr(req.URL.Hostname()); err == nil {
			if err := pol.Check(a); err != nil {
				return fmt.Errorf("redirect hop %s: %w", req.URL.Redacted(), err)
			}
		}
		if o := origin(req.URL); o != first {
			return herr.Newf(ReasonRedirectBlocked, "a redirect to another origin, %s: fetch it with a new call", req.URL.Redacted())
		}
		if len(via) > p.cfg.MaxRedirects {
			return herr.Newf(ReasonRedirectBlocked, "more than %d redirects", p.cfg.MaxRedirects)
		}
		if err := pol.CheckHost(req.Context(), p.opts.Resolver, req.URL); err != nil {
			return fmt.Errorf("redirect hop %s: %w", req.URL.Redacted(), err)
		}
		return nil
	}
}

// approve is the provider's policy for one fetch whose call a person approved
// for the loopback or private addresses addrs: those addresses exactly, so a DNS
// answer that changes to another one of their class is still refused.
func (p *Provider) approve(addrs []netip.Addr) guard.Policy {
	if len(addrs) == 0 {
		return p.policy
	}
	out := p.policy
	out.Allow = slices.Clone(p.policy.Allow)
	for _, a := range addrs {
		a = a.WithZone("").Unmap()
		out.Allow = append(out.Allow, netip.PrefixFrom(a, a.BitLen()))
	}
	return out
}

// read classifies the content type (sniffing when the header names none) and
// reads the body under its bound.
func (p *Provider) read(resp *http.Response) (web.Body, string, error) {
	br := bufio.NewReaderSize(resp.Body, 512)
	header := resp.Header.Get("Content-Type")
	media, _, _ := mime.ParseMediaType(header)
	if media == "" {
		peek, _ := br.Peek(512)
		header = http.DetectContentType(peek)
		media, _, _ = mime.ParseMediaType(header)
	}
	kind, ok := classify(media)
	if !ok {
		return web.Body{}, media, herr.Newf(ReasonUnsupportedContent, "content type %q is not text, HTML or PDF", media)
	}
	if kind == web.BodyFile {
		if resp.ContentLength > p.cfg.MaxFileBytes {
			return web.Body{}, media, tooLarge(resp.ContentLength, p.cfg.MaxFileBytes)
		}
		data, cut, err := readUpTo(br, p.cfg.MaxFileBytes)
		if err != nil {
			return web.Body{}, media, err
		}
		if cut {
			return web.Body{}, media, tooLarge(-1, p.cfg.MaxFileBytes)
		}
		return web.Body{Kind: kind, Data: data}, media, nil
	}
	if resp.ContentLength > p.cfg.MaxResponseBytes {
		return web.Body{}, media, tooLarge(resp.ContentLength, p.cfg.MaxResponseBytes)
	}
	data, cut, err := readUpTo(br, p.cfg.MaxResponseBytes)
	if err != nil {
		return web.Body{}, media, err
	}
	text, err := decode(data, header)
	if err != nil {
		return web.Body{}, media, err
	}
	if n := p.cfg.MaxBodyChars; utf8.RuneCountInString(text) > n {
		text, cut = string([]rune(text)[:n]), true
	}
	return web.Body{Kind: kind, Text: text, Truncated: cut}, media, nil
}

func classify(media string) (web.BodyKind, bool) {
	switch {
	case media == "application/pdf":
		return web.BodyFile, true
	case media == "text/html", media == "application/xhtml+xml":
		return web.BodyHTML, true
	case strings.HasPrefix(media, "text/"), media == "application/json", media == "application/xml",
		media == "application/javascript", strings.HasSuffix(media, "+json"), strings.HasSuffix(media, "+xml"):
		return web.BodyText, true
	}
	return "", false
}

// readUpTo reads at most limit bytes and says whether more followed.
func readUpTo(r io.Reader, limit int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

// decode decodes data by the header's charset, then a byte-order mark, then an
// HTML <meta> prescan; what is left invalid becomes U+FFFD.
func decode(data []byte, contentType string) (string, error) {
	r, err := charset.NewReader(bytes.NewReader(data), contentType)
	if err != nil {
		return "", herr.Wrap(ReasonUnsupportedContent, err, "the body's charset cannot be decoded")
	}
	out, err := io.ReadAll(r)
	if err != nil {
		return "", herr.Wrap(ReasonUnsupportedContent, err, "the body's charset cannot be decoded")
	}
	return strings.ToValidUTF8(string(out), "\uFFFD"), nil
}

func tooLarge(n, limit int64) error {
	if n < 0 {
		return herr.Newf(ReasonTooLarge, "the body is larger than %d bytes", limit)
	}
	return herr.Newf(ReasonTooLarge, "the body declares %d bytes, more than %d", n, limit)
}

// Origin is u's origin as the sharing gate's web-fetch origins name it.
func Origin(u *url.URL) string { return origin(u) }

// origin is u's scheme and host in one canonical form, so the permit asked for
// and the same-origin redirect check agree however the URL spelled them: lower
// case, no trailing dot on the host, and no port that is the scheme's default
// (:80 for http, :443 for https).
func origin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}
