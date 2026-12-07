package account_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var (
	bg     = context.Background()
	apiKey = secret.MustParse("secret://deepseek/api-key")
)

const (
	origin   = "https://api.deepseek.invalid"
	keyValue = "sk-account-dummy"
)

func authorizer(t *testing.T, cfg account.Config, routes account.RouteKind) *account.Authorizer {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "secrets")
	st := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	if _, err := st.Set(bg, apiKey, secret.NewValue(keyValue+"-"+apiKey.String()), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	cfg.APIKey, cfg.InferenceOrigin = apiKey, origin+"/"
	return account.NewAuthorizer(cfg, st, routes)
}

func request(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// DH-T-HUMAN-15: the authoriser gives the route's kind or the default and never
// tries a second kind; the credential is released only for the configured origin
// and never after a redirect; the account kind withdrawn by DH-ADR-41 is refused.
//
//dsh:test DH-T-HUMAN-15
func TestAuthorizerReleasesOneKindToOneOrigin(t *testing.T) {
	routes := map[string]account.Kind{"signed": account.WithdrawnAccount, "odd": "cookie"}
	a := authorizer(t, account.Config{}, func(r string) (account.Kind, bool) {
		k, ok := routes[r]
		return k, ok
	})

	req := request(t, origin+"/chat/completions")
	k, err := a.Authorize(bg, req, "plain", account.KindAPIKey)
	if err != nil || k != account.KindAPIKey || req.Header.Get("Authorization") != "Bearer "+keyValue+"-"+apiKey.String() {
		t.Fatalf("default route = %s, %v, %q", k, err, req.Header.Get("Authorization"))
	}

	// A route naming the withdrawn account kind (an older log's request
	// header) is refused by name, and no API key is tried in its place.
	req = request(t, origin+"/chat/completions")
	_, err = a.Authorize(bg, req, "signed", account.KindAPIKey, account.WithdrawnAccount)
	if !herr.Has(err, account.ReasonKindWithdrawn) || !strings.Contains(err.Error(), `"account"`) {
		t.Fatalf("account route = %v, want %s", err, account.ReasonKindWithdrawn)
	}
	if req.Header.Get("Authorization") != "" {
		t.Fatal("a refused kind released a second kind's credential")
	}

	// A kind the request does not accept is refused, not replaced.
	if _, err := a.Kind("plain"); !herr.Has(err, account.ReasonNotAccepted) {
		t.Fatalf("api-key route on an API accepting nothing = %v", err)
	}
	if _, err := a.Kind("odd", account.KindAPIKey); !herr.Has(err, account.ReasonUnknownKind) {
		t.Fatalf("unknown kind = %v", err)
	}

	// Another origin gets nothing.
	for _, u := range []string{"https://evil.invalid/chat", "http://api.deepseek.invalid/chat"} {
		req = request(t, u)
		if _, err := a.Authorize(bg, req, "plain", account.KindAPIKey); !herr.Has(err, account.ReasonOriginRefused) || req.Header.Get("Authorization") != "" {
			t.Fatalf("Authorize to %s = %v, header %q", u, err, req.Header.Get("Authorization"))
		}
	}

	// A client carrying the credential follows no redirect.
	if err := account.CheckRedirect(request(t, "https://elsewhere.invalid/"), nil); !herr.Has(err, account.ReasonRedirectRefused) {
		t.Fatalf("CheckRedirect = %v", err)
	}
}

// A configured default of account is refused as withdrawn, and an API without
// an origin configured releases nothing.
func TestAuthorizerDefaultsAndMissingOrigin(t *testing.T) {
	a := authorizer(t, account.Config{Default: account.WithdrawnAccount}, nil)
	if _, err := a.Kind("any", account.WithdrawnAccount, account.KindAPIKey); !herr.Has(err, account.ReasonKindWithdrawn) {
		t.Fatalf("default account = %v", err)
	}
	none := account.NewAuthorizer(account.Config{APIKey: apiKey}, nil, nil)
	if _, err := none.Authorize(bg, request(t, origin+"/chat"), "any", account.KindAPIKey); !herr.Has(err, account.ReasonOriginRefused) {
		t.Fatalf("no origin = %v", err)
	}
}

// Identity names a credential without its value, follows a change, matches the
// identity Release reports for the value it sent, and fails for a missing one.
func TestAuthorizerIdentity(t *testing.T) {
	a := authorizer(t, account.Config{}, nil)
	req := request(t, origin+"/chat")
	rel, err := a.Release(bg, req, "plain", account.KindAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.Identity(bg, account.KindAPIKey)
	if err != nil || id == "" || id != rel.Identity || strings.Contains(id, keyValue) {
		t.Fatalf("identity %q (release %q), %v", id, rel.Identity, err)
	}
	if _, err := a.Identity(bg, account.WithdrawnAccount); !herr.Has(err, account.ReasonKindWithdrawn) {
		t.Errorf("identity of the withdrawn kind = %v", err)
	}
	b := authorizer(t, account.Config{}, nil)
	if theirs, _ := b.Identity(bg, account.KindAPIKey); theirs == id {
		t.Error("an identity is comparable across authorizers")
	}
	none := account.NewAuthorizer(account.Config{APIKey: secret.MustParse("secret://deepseek/none")}, secret.NewStore(), nil)
	if _, err := none.Identity(bg, account.KindAPIKey); !herr.Has(err, secret.ReasonNotConfigured) {
		t.Errorf("missing = %v", err)
	}
}
