package driver_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/deepseekapi"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// mapSource is a writable secret source over a map.
type mapSource struct {
	mu sync.Mutex
	m  map[secret.Ref]string
}

func (*mapSource) Origin() string { return "file" }
func (s *mapSource) Lookup(_ context.Context, r secret.Ref) (secret.Value, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[r]
	return secret.NewValue(v), ok, nil
}
func (s *mapSource) Set(_ context.Context, r secret.Ref, v secret.Value, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[r] = v.Reveal()
	return "1", nil
}
func (s *mapSource) Unset(_ context.Context, r secret.Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, r)
	return nil
}
func (*mapSource) Stat(context.Context, secret.Ref) (secret.Stat, error) {
	return secret.Stat{Revision: secret.RevisionAbsent}, nil
}
func (*mapSource) Stored(context.Context) ([]secret.Ref, error) { return nil, nil }

// DH-D-CONNECT-8 through the driver: a web_search the model calls runs under
// the credential the step's request header logged. With the route's
// registration replaced by another key at another origin, and then removed,
// the vendor search is still billed to the logged key at its origin -- never
// the replacement nor the configured fallback.
func TestStepWebCallsBillTheLoggedCredential(t *testing.T) {
	var mu sync.Mutex
	var auths []string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"results":[{"title":"t","url":"https://a.test/","snippet":"s"}]}`)
	}))
	t.Cleanup(vendor.Close)

	logged := secret.MustParse("secret://deepseek/route-key")
	next := secret.MustParse("secret://deepseek/next-key")
	fallback := secret.MustParse("secret://deepseek/api-key")
	store := secret.NewStore(&mapSource{m: map[secret.Ref]string{
		logged: "sk-logged-FAKE", next: "sk-next-FAKE", fallback: "sk-fallback-FAKE",
	}})
	var regMu sync.Mutex
	reg := map[string]deepseekapi.RouteCredential{string(route): {Kind: account.KindAPIKey, Ref: logged, Origin: vendor.URL}}
	search, fetch, err := deepseekapi.New(deepseekapi.Config{RequestsPerSecond: 1000}, deepseekapi.Options{
		Auth: account.NewAuthorizer(account.Config{APIKey: fallback, InferenceOrigin: vendor.URL}, store, nil),
		Clients: func(_ context.Context, origin string, _ func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			if origin != vendor.URL {
				return nil, nil, errors.New("client refused for " + origin)
			}
			return vendor.Client(), func() {}, nil
		},
		InferenceOrigin: vendor.URL,
		Store:           store,
		Routes: func(_ context.Context, r string) (deepseekapi.RouteCredential, bool) {
			regMu.Lock()
			defer regMu.Unlock()
			rc, ok := reg[r]
			return rc, ok
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := web.New(web.Config{})
	must(svc.RegisterSearch(search))
	must(svc.RegisterFetch(fetch))

	m := &credModels{}
	m.cred.Store(&vocab.Credential{Kind: "api-key", Ref: logged.String(), Origin: vendor.URL})
	l := newLife(t, lifeOptions{
		tools:  webtools.New(svc, nil).Declarations(),
		models: func(d driver.Models) driver.Models { m.Models = d; return m },
		turns: []fakemodel.Turn{
			fakemodel.Calls(fakemodel.Tool("c1", webtools.SearchName, `{"queries":"one"}`)),
			fakemodel.Reply("done"),
			fakemodel.Calls(fakemodel.Tool("c2", webtools.SearchName, `{"queries":"two"}`)),
			fakemodel.Reply("done"),
		},
	})
	_, owner := l.fiber("owner")
	a := must(l.create(owner, "web", nil)).Agent()
	turn := func(change func()) {
		t.Helper()
		regMu.Lock()
		change()
		regMu.Unlock()
		must(agent.Send(bg, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}))
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		must(0, agent.WaitIdle(ctx, a))
	}
	turn(func() {
		reg[string(route)] = deepseekapi.RouteCredential{Kind: account.KindAPIKey, Ref: next, Origin: "https://elsewhere.test"}
	})
	turn(func() { delete(reg, string(route)) })

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"Bearer sk-logged-FAKE", "Bearer sk-logged-FAKE"}; !slices.Equal(auths, want) {
		t.Fatalf("the vendor saw %q, want the logged key on both calls", auths)
	}
}
