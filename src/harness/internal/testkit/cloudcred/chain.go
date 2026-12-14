package cloudcred

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Chain is a route's credential clients to the server as production builds them
// (P-60 (b)): an egress service that trusts the server's Entra certificate and
// observes every request, a sharing gate with model-request on and listed
// origins, and transport.Credentials asking that gate for each route origin.
type Chain struct {
	Creds  *transport.Credentials
	Egress *egress.Service
	Gate   *sharing.Gate

	mu       sync.Mutex
	observed []string
}

// Chain builds the credential clients of routeOrigins labelled label, with the
// gate listing listed under sharing.kinds.model-request.origins.
func (s *Server) Chain(t testing.TB, label string, listed []string, routeOrigins ...string) *Chain {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "cloudcred-ca.pem")
	if err := os.WriteFile(ca, s.EntraCertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewChain(t, label, ca, listed, routeOrigins...)
}

// NewChain is Server.Chain with the Entra certificate in the PEM file ca: the
// shape a process that did not start the server (a test's child) builds; an\n// empty ca trusts the system's authorities only.
func NewChain(t testing.TB, label, ca string, listed []string, routeOrigins ...string) *Chain {
	t.Helper()
	c := &Chain{}
	var cas []string
	if ca != "" {
		cas = []string{ca}
	}
	svc, _, err := egress.Resolve(nil, egress.Config{ExtraCACerts: cas, Observe: func(r *http.Request) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.observed = append(c.observed, r.URL.Scheme+"://"+r.URL.Host)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	c.Egress = svc
	set := sharing.Setting{Enabled: true, Endpoint: "https://model.invalid", Origins: listed}
	c.Gate = sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: set}}, nil)
	owner, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ask := func(origin string) (egress.Permit, error) {
		p, err := c.Gate.PermitTo(owner, sharing.ModelRequest, origin)
		if err != nil {
			return nil, err
		}
		return p, nil
	}
	c.Creds, err = transport.NewCredentials(svc, ask, routeOrigins, transport.Options{Label: label, Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Observed are the origins of the requests egress observed, in order.
func (c *Chain) Observed() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.observed...)
}

// Handed are the egress clients handed under label + " credentials".
func (c *Chain) Handed(label string) []egress.ClientInfo {
	var out []egress.ClientInfo
	for _, h := range c.Egress.Handed() {
		if h.Label == label+" credentials" {
			out = append(out, h)
		}
	}
	return out
}
