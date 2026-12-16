package transport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Credentials are a cloud route's credential-chain clients (P-60 (a), (b)): one
// egress client per credential origin the route names, each under the
// model-request permit the sharing gate gave for that origin
// (sharing.kinds.model-request.origins). A vendor SDK sends its credential
// requests (AWS STS or a container endpoint, the Entra authority, a Google token
// endpoint) through Do or its origin's Client; a request to any other origin is
// refused with egress/not-permitted before anything is sent. A nil *Credentials
// names no origin and refuses every request.
type Credentials struct {
	svc     *egress.Service
	ask     func(origin string) (egress.Permit, error)
	label   string
	owner   context.Context
	origins []string
	timeout time.Duration

	mu   sync.Mutex
	held map[string]held
}

// DefaultCredentialTimeout bounds one credential request when Options.Timeout is zero.
const DefaultCredentialTimeout = 30 * time.Second

type held struct {
	permit egress.Permit
	client *http.Client
}

// NewCredentials returns the credential clients of origins. ask is the gate's
// PermitTo(owner, model-request, origin); it is asked again for an origin whose
// permit was withdrawn. o.Label names the clients in egress's Handed and
// o.Owner releases them.
func NewCredentials(svc *egress.Service, ask func(origin string) (egress.Permit, error), origins []string, o Options) (*Credentials, error) {
	if svc == nil || ask == nil {
		return nil, errors.New("transport: credentials need the egress service and the gate")
	}
	c := &Credentials{svc: svc, ask: ask, label: o.Label, owner: o.Owner, timeout: o.Timeout, held: map[string]held{}}
	if c.timeout <= 0 {
		c.timeout = DefaultCredentialTimeout
	}
	for _, raw := range origins {
		org, err := Origin(raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(c.origins, org) {
			c.origins = append(c.origins, org)
		}
	}
	return c, nil
}

// Origin is raw as an origin, scheme://host[:port] in lower case, or an error
// when raw is not an http or https URL with nothing after the host.
func Origin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSuffix(raw, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("transport: credential origin %q is not scheme://host[:port]", raw)
	}
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

// Origins are the route's credential origins.
func (c *Credentials) Origins() []string {
	if c == nil {
		return nil
	}
	return slices.Clone(c.origins)
}

// Ready holds a live permit and client for every origin, asking the gate for
// each one not held, and returns the first refusal: an attempt that calls it
// first fails with the gate's reason before any credential request. The refusal
// is a permanent llm/invalid-request failure whose message starts with the
// gate's reason and which herr still reports under that reason, so the runtime
// ends the turn on it and never retries it as a transport outage.
func (c *Credentials) Ready() error {
	if c == nil {
		return nil
	}
	for _, org := range c.origins {
		if _, err := c.client(org); err != nil {
			return &refusal{f: Fail(vocab.CodeInvalidRequest, "%v", err), cause: err}
		}
	}
	return nil
}

// refusal is a consent refusal as the runtime's failure (errors.As finds f)
// that keeps the gate's error, and its herr reason, as its cause.
type refusal struct {
	f     *vocab.Failure
	cause error
}

func (r *refusal) Error() string   { return r.f.Error() }
func (r *refusal) Unwrap() []error { return []error{r.f, r.cause} }

// Client is the egress client of origin, one of the route's credential origins.
func (c *Credentials) Client(origin string) (*http.Client, error) {
	org, err := Origin(origin)
	if err != nil {
		return nil, herr.Newf(egress.ReasonNotPermitted, "%v", err)
	}
	return c.client(org)
}

func (c *Credentials) client(org string) (*http.Client, error) {
	if c == nil || !slices.Contains(c.origins, org) {
		return nil, herr.Newf(egress.ReasonNotPermitted, "%s is not a credential origin of the route (credentialOrigins)", org)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if h, ok := c.held[org]; ok && h.permit.Context().Err() == nil {
		return h.client, nil
	}
	p, err := c.ask(org)
	if err != nil {
		return nil, err
	}
	cl, err := c.svc.Client(p.Kind(), p, egress.Options{Label: c.label + " credentials", Owner: c.owner})
	if err != nil {
		release(p)
		return nil, err
	}
	if h, ok := c.held[org]; ok {
		release(h.permit)
	}
	// A credential request is small; a stalled endpoint must not hold a refresh,
	// which a provider may keep in flight after the attempt that started it ended.
	cl.Timeout = c.timeout
	c.held[org] = held{permit: p, client: cl}
	return cl, nil
}

// Do sends req with its origin's client: the shape the AWS SDK's HTTP client
// and azcore's Transporter take.
func (c *Credentials) Do(req *http.Request) (*http.Response, error) {
	cl, err := c.Client(req.URL.Scheme + "://" + req.URL.Host)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return cl.Do(req)
}

func release(p egress.Permit) {
	if r, ok := p.(interface{ Release() }); ok {
		r.Release()
	}
}
