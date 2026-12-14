package transport_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// TestCredentialsGoThroughGatePermits: each credential origin of a route gets one
// egress client under a model-request permit the gate gave for it (P-60 (a),
// (b)); an origin the gate does not list fails Ready with the gate's reason, a
// request to an origin the route does not name is refused, and neither is sent.
func TestCredentialsGoThroughGatePermits(t *testing.T) {
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served.Add(1) }))
	t.Cleanup(srv.Close)
	var observed atomic.Int32
	svc := egress.New(egress.Config{Observe: func(*http.Request) error { observed.Add(1); return nil }})
	const other = "https://sts.us-east-1.amazonaws.com"
	set := sharing.Setting{Enabled: true, Endpoint: "https://model.example", Origins: []string{srv.URL}}
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: set}}, nil)
	owner, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ask := func(origin string) (egress.Permit, error) {
		p, err := gate.PermitTo(owner, sharing.ModelRequest, origin)
		if err != nil {
			return nil, err
		}
		return p, nil
	}

	refused, err := transport.NewCredentials(svc, ask, []string{srv.URL, other}, transport.Options{Label: "llm.refused", Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := refused.Ready(); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
		t.Fatalf("Ready with an unlisted origin = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}

	creds, err := transport.NewCredentials(svc, ask, []string{srv.URL + "/"}, transport.Options{Label: "llm.test", Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := creds.Ready(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/token", nil)
	resp, err := creds.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	req, _ = http.NewRequest(http.MethodPost, other+"/", nil)
	if _, err := creds.Do(req); herr.Kind(err) != egress.ReasonNotPermitted {
		t.Fatalf("Do to an origin the route does not name = %v, want %s", err, egress.ReasonNotPermitted)
	}
	if served.Load() != 1 || observed.Load() != 1 {
		t.Fatalf("served %d, observed %d; want the one listed request", served.Load(), observed.Load())
	}
	var mine []egress.ClientInfo
	for _, c := range svc.Handed() {
		if c.Label == "llm.test credentials" {
			mine = append(mine, c)
		}
	}
	if len(mine) != 1 || mine[0].Kind != string(sharing.ModelRequest) || mine[0].Destination != srv.URL {
		t.Fatalf("Handed = %+v, want one model-request client to %s", mine, srv.URL)
	}

	// Dropping the origin withdraws its permit and client; Ready then refuses.
	set.Origins = nil
	gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: set}})
	if err := creds.Ready(); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
		t.Fatalf("Ready after the origin was dropped = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}
	if served.Load() != 1 {
		t.Fatalf("served %d after the withdrawal, want 1", served.Load())
	}
}
