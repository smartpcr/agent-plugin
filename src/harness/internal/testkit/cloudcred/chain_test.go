package cloudcred_test

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
)

// TestChainSendsCredentialRequestsThroughObservedPermits: a chain's credential
// requests reach the Entra authority over TLS through the gate's permits, and
// what egress observed matches what the authority received; the chain's model
// client shares the observed service but is not handed as a credential client.
func TestChainSendsCredentialRequestsThroughObservedPermits(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{})
	entra, plain := s.EntraURL(), s.URL()
	c := s.Chain(t, "llm.azure", []string{entra, plain}, entra)
	if got := c.Creds.Origins(); !slices.Equal(got, []string{entra}) {
		t.Fatalf("credential origins = %v, want [%s]", got, entra)
	}
	if err := c.Creds.Ready(); err != nil {
		t.Fatal(err)
	}

	send := func(method, u string, body io.Reader, ctype string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, u, body)
		if err != nil {
			t.Fatal(err)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := c.Creds.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := send(http.MethodGet, entra+"/tenant-1/v2.0/.well-known/openid-configuration", nil, ""); code != http.StatusOK ||
		!strings.Contains(body, entra+"/tenant-1/oauth2/v2.0/token") {
		t.Fatalf("tenant discovery = %d %s", code, body)
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"app"}, "scope": {"s/.default"}, "client_secret": {"x"}}
	if code, body := send(http.MethodPost, entra+"/tenant-1/oauth2/v2.0/token", strings.NewReader(form.Encode()),
		"application/x-www-form-urlencoded"); code != http.StatusOK || !strings.Contains(body, s.EntraTokens()[0]) {
		t.Fatalf("token = %d %s", code, body)
	}

	want := []string{"GET /tenant-1/v2.0/.well-known/openid-configuration", "POST /tenant-1/oauth2/v2.0/token"}
	if got := s.AuthorityRequests(); !slices.Equal(got, want) {
		t.Fatalf("authority requests = %v, want %v", got, want)
	}
	if got := c.ObservedRequests(entra); !slices.Equal(got, s.AuthorityRequests()) {
		t.Fatalf("observed at the authority = %v, want what it received: %v", got, s.AuthorityRequests())
	}

	model := &http.Client{Transport: c.Model(t, "llm.azure", plain)}
	req, _ := http.NewRequest(http.MethodGet, plain+"/computeMetadata/v1/project/project-id", nil)
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := model.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "cloudcred-project" {
		t.Fatalf("model request = %d %s", resp.StatusCode, b)
	}

	if got := c.Observed(); !slices.Equal(got, []string{entra, entra, plain}) {
		t.Fatalf("observed origins = %v", got)
	}
	if got := c.ObservedRequests(plain); !slices.Equal(got, []string{"GET /computeMetadata/v1/project/project-id"}) {
		t.Fatalf("observed at %s = %v", plain, got)
	}
	handed := c.Handed("llm.azure")
	if len(handed) != 1 || handed[0].Kind != string(sharing.ModelRequest) || handed[0].Destination != entra {
		t.Fatalf("handed credential clients = %+v, want one model-request client to %s", handed, entra)
	}
}

// TestChainWithoutTheCertificateTrustsNoLoopbackAuthority: NewChain with no CA
// file trusts the system's authorities only, so the fake's certificate is
// refused before the authority receives a request.
func TestChainWithoutTheCertificateTrustsNoLoopbackAuthority(t *testing.T) {
	s := cloudcred.New(t, cloudcred.Options{})
	c := cloudcred.NewChain(t, "llm.azure", "", []string{s.EntraURL()}, s.EntraURL())
	req, _ := http.NewRequest(http.MethodGet, s.EntraURL()+"/tenant-1/v2.0/.well-known/openid-configuration", nil)
	if resp, err := c.Creds.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("an untrusted authority was reached")
	}
	if got := s.AuthorityRequests(); len(got) != 0 {
		t.Fatalf("authority requests = %v, want none", got)
	}
}
