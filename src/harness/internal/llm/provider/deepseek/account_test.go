package deepseek

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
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
	// A refused account route still names the account, never the key, so a
	// web request on it is refused rather than falling back to the key.
	acct := vocab.Credential{Kind: "account", Ref: "secret://deepseek/account", Origin: v.srv.URL}
	if got, ok := rt.Credential(ctx, RouteID); !ok || got != acct {
		t.Fatalf("a refused account route names %+v, %v", got, ok)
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

// DH-T-LLM-14: an account attempt holds a lease on the account credential;
// revoking it ends the attempt's context with the revoked cause, which the
// attempt reports as aborted. An api-key attempt holds none.
func TestAccountAttemptEndsWhenRevoked(t *testing.T) {
	v := newVendor(t, vendorListing)
	cfg := v.config()
	dir := filepath.Join(t.TempDir(), "secrets")
	cfg.Secrets = secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	grant := secret.MustParse("secret://deepseek/account")
	if _, err := cfg.Secrets.Set(context.Background(), grant, secret.NewValue("tok-dummy-1"), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	cfg.Account = account.NewAuthorizer(account.Config{APIKey: KeyRef, Grant: grant, InferenceOrigin: v.srv.URL},
		cfg.Secrets, func(string) (account.Kind, bool) { return account.KindAccount, true })
	ctx := context.Background()
	if got, stop, err := (&call{cfg: cfg, kind: account.KindAPIKey}).revocable(ctx); err != nil || got != ctx {
		t.Fatalf("an api-key attempt was bound: %v", err)
	} else {
		stop()
	}

	c := &call{cfg: cfg, kind: account.KindAccount}
	held, stop, err := c.revocable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := revoked(held, errors.New("eof")); err.Error() != "eof" {
		t.Fatalf("a held attempt reported %v", err)
	}
	if err := cfg.Secrets.Unset(ctx, grant); err != nil {
		t.Fatal(err)
	}
	<-held.Done()
	var f *vocab.Failure
	if err := revoked(held, context.Canceled); !errors.As(err, &f) || f.Code != vocab.CodeAborted || !herr.Has(context.Cause(held), secret.ReasonRevoked) {
		t.Fatalf("a revoked attempt reported %v (cause %v)", err, context.Cause(held))
	}

	_, stop2, err := c.revocable(ctx)
	if err == nil {
		stop2()
		t.Fatal("an attempt was bound to an unset account credential")
	}
}
