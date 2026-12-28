package builtin_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Scenario "Stock installation sends nothing" (C234, INV-M5-1): a release
// headless run stacks both optional bundles from their shipped files, as they
// ship (off), with translate.web added to the translation bundle's group and
// pointed at a loopback canary, and runs one scripted turn. It exits 0 and the
// canary records no request. The egress census (archtest) holds translate/web
// to sending through egress under the translation permit and no client of its
// own, so the canary is the one place a translation could go.
func TestReleaseStockInstallationSendsNothing(t *testing.T) {
	var hits atomic.Int64
	canary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(canary.Close)
	census, err := os.ReadFile(filepath.Join("..", "..", "archtest", "testdata", "egress", "census.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(census), "internal/x/translate/web\tsupplied by egress:") || !strings.Contains(string(census), "permit:translation") {
		t.Fatal("the egress census no longer holds translate/web to egress under permit:translation")
	}

	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, ".keep"), "")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	layer := replayLayer(t, root, replayScenario(t, root), req)
	text, err := os.ReadFile(layer)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"x.reasoning-translation", "x.feature-guide"} {
		b, err := os.ReadFile(filepath.Join("..", "profile", "bundles", name+".yml"))
		if err != nil {
			t.Fatal(err)
		}
		text = append(text, b...)
	}
	text = append(text, `- id: x.reasoning-translation
  insert:
    - id: web
      name: translate.web
      config:
        enabled: true
        bingEndpoint: `+jsonQuote(t, canary.URL+"/translate")+`
        googleEndpoint: `+jsonQuote(t, canary.URL+"/translate_a/single")+`
`...)
	writeFile(t, layer, string(text))
	code, out := headlessRun(t, workdir, layer, releaseHome(root), "hello")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	// The boot names each composed entry it does not load, so the canary's
	// sender and the guide are in the tree, off.
	for _, want := range []string{"x.reasoning-translation:web (translate.web)", "x.feature-guide:feature-guide (x.feature-guide)"} {
		if !strings.Contains(strings.Join(strings.Fields(out), " "), want) {
			t.Errorf("the run does not report %s composed and inactive:\n%s", want, out)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the translation canary received %d requests from a stock installation:\n%s", n, out)
	}
}
