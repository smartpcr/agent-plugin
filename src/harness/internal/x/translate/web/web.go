// Package web is the web translation providers bing and google (X6,
// DH-D-XMISC-2, DH-ADR-36): one selected paragraph to one chosen endpoint. It is
// the only code in X6 that sends text to a party the user did not configure as a
// model provider, so it is a sender of kind translation: each Send asks the
// sharing gate for a permit and sends through an egress client under it, which
// refuses redirects, carries no cookie and is cancelled in flight when the
// off-switch withdraws the permit. What leaves the machine for one paragraph is
// its text, the two language codes and `User-Agent: dsh`. web.Config.Enabled is
// off by default, and no shipped layer mounts the component: only a layer the
// user adds does.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/text/language"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
)

// Name is the component's catalogue name.
const Name = "translate.web"

// The provider ids and their recipes.
const (
	Bing         = "bing"
	Google       = "google"
	RecipeBing   = "bing/1"
	RecipeGoogle = "google/1"
)

// The default endpoints: upstream's two addresses.
const (
	DefaultBingEndpoint   = "https://api-edge.cognitive.microsofttranslator.com/translate"
	DefaultGoogleEndpoint = "https://translate.googleapis.com/translate_a/single"
)

// CodeBadResponse is a reply that is not a 2xx, is larger than
// Config.MaxResponseBytes, or does not hold a translation.
const CodeBadResponse herr.Reason = "translate/bad-response"

// Config is web.Config (x-recommendations-misc.md §6.2).
type Config struct {
	// Enabled is the sender's own setting; off by default.
	Enabled        bool   `json:"enabled,omitempty"`
	BingEndpoint   string `json:"bingEndpoint,omitempty"`
	GoogleEndpoint string `json:"googleEndpoint,omitempty"`
	// MaxResponseBytes bounds one reply's body.
	MaxResponseBytes int64 `json:"maxResponseBytes,omitempty"`
}

func (c Config) withDefaults() Config {
	if c.BingEndpoint == "" {
		c.BingEndpoint = DefaultBingEndpoint
	}
	if c.GoogleEndpoint == "" {
		c.GoogleEndpoint = DefaultGoogleEndpoint
	}
	if c.MaxResponseBytes <= 0 {
		c.MaxResponseBytes = 1 << 20
	}
	return c
}

// Validate refuses an endpoint that is not HTTPS (plain HTTP only to a loopback
// host), names credentials, or carries a fragment.
func (c Config) Validate() error {
	c = c.withDefaults()
	for _, e := range []string{c.BingEndpoint, c.GoogleEndpoint} {
		if _, err := endpoint(e); err != nil {
			return err
		}
	}
	return nil
}

func endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, herr.Wrap(translate.CodeInvalid, err, "translate.web: endpoint")
	case u.Host == "":
		return nil, herr.Newf(translate.CodeInvalid, "translate.web: endpoint %q names no host", raw)
	case u.User != nil:
		return nil, herr.Newf(translate.CodeInvalid, "translate.web: endpoint %s names credentials", u.Redacted())
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, herr.Newf(translate.CodeInvalid, "translate.web: endpoint %q has a fragment", raw)
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback(u.Hostname()):
	default:
		return nil, herr.Newf(translate.CodeInvalid, "translate.web: endpoint %q is not HTTPS", raw)
	}
	return u, nil
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Provider is one of the two web providers.
type Provider struct {
	id   string
	cfg  Config
	gate *sharing.Gate
	eg   *egress.Service
	// life ends when the component unloads (Enabled cleared, bundle off): it
	// cancels a send in flight.
	life context.Context
}

// New is the provider id (Bing or Google) sending through eg under gate's
// translation permits. life is the owner's lifetime; nil never ends.
func New(id string, cfg Config, gate *sharing.Gate, eg *egress.Service, life context.Context) (*Provider, error) {
	if id != Bing && id != Google {
		return nil, herr.Newf(translate.CodeUnknownProvider, "translate.web: no provider %q", id)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if life == nil {
		life = context.Background()
	}
	return &Provider{id: id, cfg: cfg.withDefaults(), gate: gate, eg: eg, life: life}, nil
}

func (p *Provider) ID() string             { return p.id }
func (p *Provider) Class() translate.Class { return translate.ClassWeb }

func (p *Provider) Recipe() string {
	if p.id == Bing {
		return RecipeBing
	}
	return RecipeGoogle
}

func (p *Provider) base() string {
	if p.id == Bing {
		return p.cfg.BingEndpoint
	}
	return p.cfg.GoogleEndpoint
}

// Available is false while Enabled is off, while the gate gives no translation
// permit, or while the translation sender's endpoint is not this provider's.
func (p *Provider) Available(context.Context) (bool, string) {
	if !p.cfg.Enabled {
		return false, "translate.web is not enabled"
	}
	if p.gate == nil {
		return false, string(sharing.ReasonUnregistered)
	}
	for _, st := range p.gate.Senders() {
		if st.Kind != sharing.Translation {
			continue
		}
		if st.State != sharing.StateOn {
			return false, string(st.Reason)
		}
		u, _ := endpoint(p.base())
		if !egress.Allows(st.Endpoint, u) {
			return false, fmt.Sprintf("the translation sender's endpoint %s is not %s's", st.Endpoint, p.id)
		}
		return true, ""
	}
	return false, string(sharing.ReasonUnregistered)
}

// Prepare is the exact request: the address with the language codes. The body
// carries the request's text and nothing else.
func (p *Provider) Prepare(in translate.Input) (translate.Request, error) {
	u, err := endpoint(p.base())
	if err != nil {
		return translate.Request{}, err
	}
	q := u.Query()
	if p.id == Bing {
		q.Set("api-version", "3.0")
		if in.Source != language.Und {
			q.Set("from", bingTag(in.Source))
		}
		q.Set("to", bingTag(in.Target))
	} else {
		q.Set("client", "gtx")
		sl := "auto"
		if in.Source != language.Und {
			sl = googleTag(in.Source)
		}
		q.Set("sl", sl)
		q.Set("tl", googleTag(in.Target))
		q.Set("dt", "t")
	}
	u.RawQuery = q.Encode()
	return translate.Request{Endpoint: u.String()}, nil
}

// body is the one request body of rq: Bing's JSON array holding the text, or
// Google's form holding it.
func (p *Provider) body(rq translate.Request) (string, []byte) {
	if p.id == Bing {
		data, _ := json.Marshal([]struct {
			Text string `json:"Text"`
		}{{rq.Text}})
		return "application/json", data
	}
	return "application/x-www-form-urlencoded", []byte(url.Values{"q": {rq.Text}}.Encode())
}

// Send posts rq once, to its committed address, under a translation permit. It
// sends nothing while Config.Enabled is off, whatever the sharing gate says.
func (p *Provider) Send(ctx context.Context, rq translate.Request) (string, translate.Usage, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(p.life, cancel)()
	if !p.cfg.Enabled {
		return "", translate.Usage{}, herr.New(translate.CodeUnavailable, "translate.web is not enabled")
	}
	if p.gate == nil || p.eg == nil {
		return "", translate.Usage{}, herr.New(translate.CodeUnavailable, "translate.web: no sharing gate or egress service")
	}
	permit, err := p.gate.PermitFor(ctx, sharing.Translation)
	if err != nil {
		return "", translate.Usage{}, err
	}
	defer permit.Release()
	c, err := p.eg.Client(string(sharing.Translation), permit, egress.Options{Label: Name + "." + p.id, Owner: ctx})
	if err != nil {
		return "", translate.Usage{}, err
	}
	defer p.eg.Release(c)
	ctype, data := p.body(rq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rq.Endpoint, bytes.NewReader(data))
	if err != nil {
		return "", translate.Usage{}, herr.Wrap(translate.CodeInvalid, err, "translate.web: request")
	}
	req.Header.Set("Content-Type", ctype)
	text, err := p.do(c, req)
	if err != nil && (permit.Context().Err() != nil || p.life.Err() != nil) {
		// The off-switch or an unload cut it short: cancelled, not failed.
		return "", translate.Usage{}, fmt.Errorf("translate.web: %w: %v", context.Canceled, err)
	}
	return text, translate.Usage{ServedBy: p.id}, err
}

func (p *Provider) do(c *http.Client, req *http.Request) (string, error) {
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", herr.Newf(CodeBadResponse, "translate.web: %s replied %d", p.id, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, p.cfg.MaxResponseBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > p.cfg.MaxResponseBytes {
		return "", herr.Newf(CodeBadResponse, "translate.web: %s replied more than %d bytes", p.id, p.cfg.MaxResponseBytes)
	}
	if p.id == Bing {
		return parseBing(data)
	}
	return parseGoogle(data)
}

// parseBing reads [{"translations":[{"text":...}]}].
func parseBing(data []byte) (string, error) {
	var out []struct {
		Translations []struct {
			Text string `json:"text"`
		} `json:"translations"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out) == 0 || len(out[0].Translations) == 0 {
		return "", herr.New(CodeBadResponse, "translate.web: bing reply holds no translation")
	}
	return out[0].Translations[0].Text, nil
}

// parseGoogle reads [[["segment","original",...],...],...]: the segments joined.
// A segment whose first element is not a string makes the whole reply bad, so
// a partial translation is never taken for the paragraph's.
func parseGoogle(data []byte) (string, error) {
	var out []json.RawMessage
	var segs [][]json.RawMessage
	if err := json.Unmarshal(data, &out); err != nil || len(out) == 0 || json.Unmarshal(out[0], &segs) != nil {
		return "", herr.New(CodeBadResponse, "translate.web: google reply holds no translation")
	}
	var sb strings.Builder
	for i, seg := range segs {
		var s *string
		if len(seg) == 0 || json.Unmarshal(seg[0], &s) != nil || s == nil {
			return "", herr.Newf(CodeBadResponse, "translate.web: google reply segment %d holds no text", i)
		}
		sb.WriteString(*s)
	}
	if sb.Len() == 0 {
		return "", herr.New(CodeBadResponse, "translate.web: google reply holds no translation")
	}
	return sb.String(), nil
}

// bingTag is t as Bing names it: Chinese by script.
func bingTag(t language.Tag) string {
	if b, _ := t.Base(); b.String() == "zh" {
		if s, _ := t.Script(); s.String() == "Hant" {
			return "zh-Hant"
		}
		return "zh-Hans"
	}
	return t.String()
}

// googleTag is t as Google names it: Chinese by region.
func googleTag(t language.Tag) string {
	if b, _ := t.Base(); b.String() == "zh" {
		if s, _ := t.Script(); s.String() == "Hant" {
			return "zh-TW"
		}
		return "zh-CN"
	}
	return t.String()
}

// Component is translate.web: it registers bing and google in the translate
// service while it is loaded. Unloading it cancels their sends in flight.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	s, err := translate.Key.Get(ctx)
	if err != nil {
		return err
	}
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	gate, err := sharing.Key.Get(ctx)
	if err != nil {
		return err
	}
	var ps []translate.Provider
	for _, id := range []string{Bing, Google} {
		p, err := New(id, cfg, gate, eg, ctx.Lifetime())
		if err != nil {
			return err
		}
		ps = append(ps, p)
	}
	_, err = ctx.Effect("translate.web.providers", func() (cordis.Disposer, error) {
		var releases []func()
		release := func() {
			for _, r := range releases {
				r()
			}
		}
		for _, p := range ps {
			r, err := s.Registry().Register(p)
			if err != nil {
				release()
				return nil, err
			}
			releases = append(releases, r)
		}
		return func() error { release(); return nil }, nil
	})
	return err
}, cordis.WithInject(translate.Key.Name(), egress.Key.Name(), sharing.Key.Name()))
