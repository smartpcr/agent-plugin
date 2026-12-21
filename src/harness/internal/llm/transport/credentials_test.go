package transport_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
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
	var f *vocab.Failure
	if err := creds.Ready(); !errors.As(err, &f) || f.Code != vocab.CodeInvalidRequest ||
		err.Error() != f.Error() || !strings.Contains(err.Error(), string(sharing.ReasonOriginNotAllowed)) {
		t.Fatalf("refusal = %v, want an llm/invalid-request failure naming the gate's reason", err)
	}

	// Listing the origin again replaces the withdrawn permit with a fresh one.
	set.Origins = []string{srv.URL}
	gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: set}})
	if err := creds.Ready(); err != nil {
		t.Fatalf("Ready after the origin was listed again = %v", err)
	}
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/token", nil)
	if resp, err := creds.Do(req); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	if served.Load() != 2 {
		t.Fatalf("served %d, want the request under the fresh permit", served.Load())
	}
}

func TestCredentialsRefuseMalformedOrigins(t *testing.T) {
	svc := egress.New(egress.Config{})
	ask := func(string) (egress.Permit, error) { return nil, errors.New("not asked") }
	if _, err := transport.NewCredentials(nil, ask, nil, transport.Options{}); err == nil {
		t.Error("credentials without an egress service were built")
	}
	if _, err := transport.NewCredentials(svc, nil, nil, transport.Options{}); err == nil {
		t.Error("credentials without a gate were built")
	}
	for _, raw := range []string{"ftp://sts.example", "https://sts.example/path", "https://u@sts.example", "https://sts.example?q=1", "sts.example"} {
		if _, err := transport.Origin(raw); err == nil {
			t.Errorf("Origin(%q) accepted", raw)
		}
		if _, err := transport.NewCredentials(svc, ask, []string{raw}, transport.Options{}); err == nil {
			t.Errorf("NewCredentials accepted the origin %q", raw)
		}
	}
	creds, err := transport.NewCredentials(svc, ask, []string{"HTTPS://STS.Example/", "https://sts.example"}, transport.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := creds.Origins(); len(got) != 1 || got[0] != "https://sts.example" {
		t.Fatalf("Origins = %v, want the one origin in lower case", got)
	}
	if _, err := creds.Client("https://sts.example/token"); herr.Kind(err) != egress.ReasonNotPermitted {
		t.Fatalf("Client of a URL with a path = %v, want %s", err, egress.ReasonNotPermitted)
	}

	var none *transport.Credentials
	if none.Origins() != nil || none.Ready() != nil {
		t.Fatal("a nil Credentials names an origin or refuses Ready")
	}
	req, _ := http.NewRequest(http.MethodPost, "https://sts.example/", strings.NewReader("body"))
	if _, err := none.Do(req); herr.Kind(err) != egress.ReasonNotPermitted {
		t.Fatalf("nil Credentials Do = %v, want %s", err, egress.ReasonNotPermitted)
	}
}
