package hosted_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A configured credential is a secret:// reference used as given; one that
// is not a reference is refused.
func TestCredentialOverride(t *testing.T) {
	e, err := hosted.Resolve("notion", hosted.Config{Preset: "notion", Credential: "secret://mcp/custom"})
	if err != nil {
		t.Fatal(err)
	}
	if e.OAuth.Credential.String() != "secret://mcp/custom" {
		t.Fatalf("credential = %s, want secret://mcp/custom", e.OAuth.Credential)
	}
	if _, err := hosted.Resolve("notion", hosted.Config{Preset: "notion", Credential: "https://x/y"}); !herr.Has(err, hosted.ReasonBadConfig) {
		t.Fatalf("a non-reference credential = %v, want %s", err, hosted.ReasonBadConfig)
	}
}

// A preset registers one OAuth server entry and one sentence, and twice under
// two names gives two entries with their own credentials; the account shows
// as needing authorization until linked.
func TestPresetTwiceUnderTwoNames(t *testing.T) {
	work, err := hosted.Resolve("linear", hosted.Config{Preset: "linear"})
	if err != nil {
		t.Fatal(err)
	}
	home, err := hosted.Resolve("linear-home", hosted.Config{Preset: "linear", DisplayName: "Linear (home)"})
	if err != nil {
		t.Fatal(err)
	}
	if work.URL != hosted.Presets["linear"].URL || work.OAuth.Resource != work.URL || work.OAuth.Issuer != "https://mcp.linear.app" || work.Disclosure != "summary" {
		t.Fatalf("entry = %+v", work)
	}
	if work.OAuth.Credential.String() != "secret://mcp/linear" || home.OAuth.Credential.String() != "secret://mcp/linear-home" {
		t.Fatalf("credentials = %s, %s", work.OAuth.Credential, home.OAuth.Credential)
	}
	if !strings.Contains(work.Sentence, "Linear") || !strings.Contains(home.Sentence, "mcp__linear-home__") {
		t.Fatalf("sentences = %q, %q", work.Sentence, home.Sentence)
	}
	dir := filepath.Join(t.TempDir(), "secrets")
	m, err := oauth.New(oauth.Options{Secrets: secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})),
		Client: http.DefaultClient, Origin: func() string { return "http://127.0.0.1:1" }}, work.OAuth, home.OAuth)
	if err != nil {
		t.Fatal(err)
	}
	views := connector.Accounts(context.Background(), hosted.Accounts{M: m})
	if len(views) != 2 || views[0].Connector != "linear" || views[0].Phase != connector.NeedsAuthorization || views[1].Kind != connector.Hosted {
		t.Fatalf("views = %+v", views)
	}
	for _, bad := range []struct {
		name string
		c    hosted.Config
	}{{"x", hosted.Config{Preset: "jira"}}, {"x", hosted.Config{URL: "http://mcp.example.com"}}, {"X", hosted.Config{Preset: "notion"}}, {"x", hosted.Config{}}} {
		if _, err := hosted.Resolve(bad.name, bad.c); !herr.Has(err, hosted.ReasonBadConfig) {
			t.Errorf("%s %+v = %v, want %s", bad.name, bad.c, err, hosted.ReasonBadConfig)
		}
	}
}
