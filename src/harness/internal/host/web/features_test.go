package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Every answer denies the microphone until a component allows it; the
// allowance is the page's own origin only and goes with its owner. A feature
// outside AllowableFeatures is refused (DH-D-API-2, DH-D-XCUA-5).
func TestAllowFeatureIsAnEffect(t *testing.T) {
	r := root(t)
	routes := web.New(web.Config{}, web.Options{})
	header := func() string {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nothing", nil))
		return rec.Header().Get(web.HeaderPermissionsPolicy)
	}
	if h := header(); !strings.Contains(h, "microphone=()") {
		t.Fatalf("before any allowance: %q", h)
	}
	f, err := load(t, r, "voice", func(ctx *cordis.Context) error {
		if _, err := routes.AllowFeature(ctx, "camera"); err == nil {
			t.Error("camera was allowed")
		}
		_, err := routes.AllowFeature(ctx, "microphone")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if h := header(); !strings.Contains(h, "microphone=(self)") || !strings.Contains(h, "camera=()") {
		t.Fatalf("with the allowance: %q", h)
	}
	f.Dispose()
	if h := header(); !strings.Contains(h, "microphone=()") {
		t.Fatalf("after its owner unloaded: %q", h)
	}
}
