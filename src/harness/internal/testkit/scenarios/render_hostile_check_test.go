//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req is the request type the product renderer and message catalogue take; the golden is computed from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/render render.Markdown is the renderer whose default-config output is the golden the oracle checks
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
)

// shownText is the raw text content of the product's rendering of a corpus
// case (render.Markdown, default config), before the oracle's normalisation:
// what a browser shows when nothing is substituted.
func shownText(t *testing.T, dir, name string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(dir, name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(strings.NewReader(render.Markdown(ui.Req{Lang: "en"}, string(src)).String()))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for n := range doc.Descendants() {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
	}
	return b.String()
}

// A compliant DH-E-UICONV-2 replay puts the recorder's origin in place of every
// remote address, so the browser shows the recorder's origin where the golden
// has example.com: the oracle accepts that, and still rejects a case whose
// hostile text is gone.
func TestHostileOracleSubstitutesTheRecorder(t *testing.T) {
	want := corpusText(t, corpusDir)
	if text := want["event-handlers"]; !strings.Contains(text, "{recorder}") || strings.Contains(text, "example.com") {
		t.Fatalf("event-handlers expectation keeps a remote address: %q", text)
	}
	const recorder = "http://127.0.0.1:54321"
	shown := map[string]string{}
	for name := range want {
		shown[name] = remoteOrigin.ReplaceAllString(shownText(t, corpusDir, name), recorder)
	}
	if miss := notShown(want, shown); len(miss) > 0 {
		t.Fatalf("a compliant replay fails the oracle:\n%s", strings.Join(miss, "\n"))
	}
	shown["event-handlers"] = "nothing hostile"
	delete(shown, "script-tags")
	if miss := notShown(want, shown); len(miss) != 2 {
		t.Fatalf("got %d misses, want 2 (a stripped and an absent case): %q", len(miss), miss)
	}
}

// Every corpus case has an expectation, oversized.md included: under the product
// default it is not cut, so its marker past the corpus test's bound is expected
// and no truncated notice is.
func TestHostileOracleCoversEveryCase(t *testing.T) {
	want := corpusText(t, corpusDir)
	sources, err := filepath.Glob(filepath.Join(corpusDir, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range sources {
		if name := strings.TrimSuffix(filepath.Base(src), ".md"); want[name] == "" {
			t.Errorf("case %s has no expectation", name)
		}
	}
	over := want["oversized"]
	if !strings.Contains(over, "MARKERAFTERCUT") {
		t.Errorf("oversized expectation is not the default rendering: %.200q", over)
	}
	if strings.Contains(over, "the rest was cut") {
		t.Errorf("oversized expectation carries the truncated notice: %.200q", over)
	}
}

// The golden in defaultGoldenDir of every corpus case larger than
// corpusFitsDefault is render.Markdown's default-config output for it, byte for
// byte, and no other case has one there.
func TestHostileDefaultGoldensAreTheDefaultRendering(t *testing.T) {
	sources, err := filepath.Glob(filepath.Join(corpusDir, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	large := map[string]bool{}
	for _, path := range sources {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(src) <= corpusFitsDefault {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(path), ".md")
		large[name] = true
		golden, err := os.ReadFile(filepath.Join(defaultGoldenDir, name+".golden"))
		if err != nil {
			t.Errorf("case %s has no default golden: %v", name, err)
			continue
		}
		if got := render.Markdown(ui.Req{Lang: "en"}, string(src)).String(); string(golden) != got {
			t.Errorf("the default golden of %s is not render.Markdown's default rendering:\n got %.300q\nwant %.300q", name, golden, got)
		}
	}
	if len(large) == 0 {
		t.Fatalf("no corpus case in %s is larger than %d bytes", corpusDir, corpusFitsDefault)
	}
	extra, err := filepath.Glob(filepath.Join(defaultGoldenDir, "*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range extra {
		if name := strings.TrimSuffix(filepath.Base(path), ".golden"); !large[name] {
			t.Errorf("%s is the default golden of no corpus case larger than %d bytes", path, corpusFitsDefault)
		}
	}
}
