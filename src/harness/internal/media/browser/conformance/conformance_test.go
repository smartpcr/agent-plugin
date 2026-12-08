package conformance_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
)

var sites = map[string]fake.Site{
	"https://a.example/":      {Title: "A", Refs: []string{"e1"}},
	"https://a.example/login": {Title: "Sign in", Refs: []string{"user", "pw"}, Credential: []string{"pw"}, Form: "https://b.example/"},
	"https://b.example/":      {Title: "B"},
	"https://c.example/":      {Redirect: "http://169.254.169.254/latest/meta-data"},
	// Reached only by a provider that skips the guard.
	"http://169.254.169.254/latest/meta-data": {Title: "metadata"},
}

func suite(skipGuard bool) conformance.Suite {
	return conformance.Suite{
		New: func() browser.Provider { return &fake.Provider{Sites: sites, SkipGuard: skipGuard} },
		Fixture: conformance.Fixture{
			Public:           "https://a.example/",
			Login:            "https://a.example/login",
			MetadataRedirect: "https://c.example/",
		},
	}
}

// The fake provider passes every case.
func TestFakeProviderConforms(t *testing.T) {
	conformance.Run(t, suite(false))
}

// A provider that skips the navigation guard fails the redirect and the
// submission cases, and only those.
//
//dsh:test DH-T-MEDIA-12
func TestSkippingTheGuardFails(t *testing.T) {
	failed := conformance.Check(context.Background(), suite(true))
	if len(failed) != 2 || failed["guard-redirect"] == nil || failed["guard-submission"] == nil {
		t.Fatalf("failures %v, want guard-redirect and guard-submission", failed)
	}
}
