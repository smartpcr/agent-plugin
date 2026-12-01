package keyed_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

const key = "sk-keyed-test-000000"

var ref = secret.MustParse("secret://keyed-test/api-key")

func store() *secret.Store {
	return secret.NewStore(secret.EnvSource(func(name string) (string, bool) { return key, name == ref.EnvName() }))
}

// echoRT fails every request with an error quoting the request's auth header,
// the shape of a proxy that echoes what it was sent.
type echoRT struct{}

func (echoRT) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("proxy refused " + r.Header.Get("X-Key"))
}

func wire(diag []string) keyed.Wire {
	return keyed.Wire{
		Name: "test", Protocol: llm.WireOpenAIChat,
		Endpoint: func(base, model string) string { return base + "/" + model },
		Auth:     func(h http.Header, k string) { h.Set("X-Key", k) },
		Encode: func(session.Request, string, vocab.CallConfig) ([]byte, []string, error) {
			return []byte("{}"), diag, nil
		},
		Decode: func(io.Reader, transport.Classifier) iter.Seq2[vocab.Chunk, error] {
			return func(func(vocab.Chunk, error) bool) {}
		},
		Classify: transport.StatusFailure,
	}
}

func config() keyed.Config {
	return keyed.Config{ID: "test-route", BaseURL: "http://127.0.0.1:1/", Key: ref, Secrets: store(),
		Transport: transport.Over(echoRT{}, transport.Options{}), Models: []llm.Model{{Name: "m"}}}
}

func TestRouteRefusesIncompleteConfig(t *testing.T) {
	for name, edit := range map[string]func(*keyed.Config){
		"no store":     func(c *keyed.Config) { c.Secrets = nil },
		"no transport": func(c *keyed.Config) { c.Transport = nil },
		"no key":       func(c *keyed.Config) { c.Key = secret.Ref{} },
		"no base":      func(c *keyed.Config) { c.BaseURL = "" },
		"no models":    func(c *keyed.Config) { c.Models = nil },
	} {
		c := config()
		edit(&c)
		if _, err := keyed.Route(wire(nil), c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	r, err := keyed.Route(wire(nil), config())
	if err != nil || r.Wire != llm.WireOpenAIChat || r.Retry != llm.DefaultRetry() {
		t.Fatalf("route = %+v, %v", r, err)
	}
	if _, err := r.Adapter.Prepare(context.Background(), "other", "m", vocab.CallConfig{}); err == nil {
		t.Fatal("prepared a route it does not serve")
	}
}

// A transport error that quotes the key is masked, and the encoder's
// diagnostics reach Diagnose.
func TestAttemptMasksTransportErrors(t *testing.T) {
	var diags []string
	c := config()
	c.Diagnose = func(d string) { diags = append(diags, d) }
	r, err := keyed.Route(wire([]string{"lossy"}), c)
	if err != nil {
		t.Fatal(err)
	}
	call, err := r.Adapter.Prepare(context.Background(), "test-route", "m", vocab.CallConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var got error
	for _, err := range call.Attempt(context.Background(), session.Request{}) {
		got = err
	}
	var f *vocab.Failure
	if !errors.As(got, &f) || strings.Contains(f.Error(), key) || !strings.Contains(f.Error(), secret.Redacted) {
		t.Fatalf("failure = %v, want the key masked", got)
	}
	if len(diags) != 1 || diags[0] != "lossy" {
		t.Fatalf("diagnostics = %v", diags)
	}
}
