package deepseek

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The route's credential kind comes from the account Authorizer: an api-key
// route names its key for the request header; an account route is refused
// before I/O while sign-in is disabled and never falls back to the key.
func TestAccountRouteKinds(t *testing.T) {
	v := newVendor(t, vendorListing)
	cfg := v.config()
	kind := account.KindAPIKey
	cfg.Account = account.NewAuthorizer(account.Config{APIKey: KeyRef, Grant: secret.MustParse("secret://deepseek/account"), InferenceOrigin: v.srv.URL},
		cfg.Secrets, func(string) (account.Kind, bool) { return kind, true })
	route, err := Route(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rt := llm.New()
	if _, err := rt.Register("deepseek", route); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := vocab.Credential{Kind: "api-key", Ref: "secret://deepseek/api-key", Origin: v.srv.URL}
	if got, ok := rt.Credential(ctx, RouteID); !ok || got != want {
		t.Fatalf("api-key route names %+v, %v", got, ok)
	}
	if _, err := rt.Prepare(ctx, RouteID, "deepseek-chat", vocab.Controls{}); err != nil {
		t.Fatalf("api-key route: %v", err)
	}

	kind = account.KindAccount
	if got, ok := rt.Credential(ctx, RouteID); ok {
		t.Fatalf("a refused account route names %+v", got)
	}
	reads := v.reads.Load()
	_, err = rt.Prepare(ctx, RouteID, "deepseek-chat", vocab.Controls{})
	var f *vocab.Failure
	if !errors.As(err, &f) || f.Code != vocab.CodeInvalidCredential {
		t.Fatalf("account route: %v", err)
	}
	h, err := (&call{cfg: route.Adapter.(*adapter).cfg, kind: account.KindAccount}).headers(ctx)
	if !herr.Has(err, account.ReasonSignInDisabled) || h.Get("x-api-key") != "" {
		t.Fatalf("account headers: %v, %v", h, err)
	}
	if v.reads.Load() != reads {
		t.Fatal("a refused account route reached the vendor")
	}
}
