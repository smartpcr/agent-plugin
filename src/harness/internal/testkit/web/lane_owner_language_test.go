//go:build scenario

package web

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneOwnerChoosesTheLanguage is P-273 (3): the language the owner chooses
// in Settings is the one of every browser the owner signs in, also after the
// host started again. A browser without a sign-in keeps its own language, a tag
// that is not offered changes nothing, and the browser's language as the choice
// gives each browser its own again.
func TestLaneOwnerChoosesTheLanguage(t *testing.T) {
	root := scenario.Home(shortT{t})
	start := func() (*Instance, *laneProxy) {
		in := Start(t, Options{Home: root})
		t.Cleanup(func() { in.Stop() })
		return in, newLaneProxy(t, in.URL)
	}
	in, proxy := start()
	// The profiles outlive the restart; the instance's own browser is not used.
	first := &laneRun{in: in, b: openAsking(t, "en", 2*scenario.BrowserLife), proxy: proxy}
	second := &laneRun{in: in, b: openAsking(t, "de", 2*scenario.BrowserLife), proxy: proxy}

	const card = `document.querySelector('#general-language-title')?.textContent`
	goTo := func(r *laneRun, path string) {
		t.Helper()
		if err := r.b.Navigate(r.proxy.URL() + path); err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
	}
	shown := func(r *laneRun, who, lang, title string) {
		t.Helper()
		r.waitFor(t, who+" in "+lang, `document.readyState === 'complete' && document.documentElement.lang === '`+lang+`' && `+card+` === '`+title+`'`)
	}
	general := func(r *laneRun, who, lang, title string) {
		t.Helper()
		goTo(r, "/settings?section=general")
		shown(r, who, lang, title)
	}
	choose := func(tag string) {
		t.Helper()
		if _, err := scenario.Eval[bool](first.b, `(() => { document.querySelector('#general-language-choice').value = '`+tag+`'; return true; })()`); err != nil {
			t.Fatal(err)
		}
		if err := first.b.Click("#general-language-apply"); err != nil {
			t.Fatalf("apply the language %q: %v", tag, err)
		}
	}

	first.signIn(t)
	general(first, "the first browser before the choice", "en", "Language")
	choose("zh")
	shown(first, "the first browser after the choice", "zh", "语言")

	goTo(second, "/settings?section=general")
	second.waitFor(t, "the second browser in its own language without a sign-in",
		`document.readyState === 'complete' && document.documentElement.lang === 'de' && !document.querySelector('#general-language')`)
	second.signIn(t)
	general(second, "the second browser", "zh", "语言")

	for _, r := range []*laneRun{first, second} {
		if err := r.b.Navigate("about:blank"); err != nil {
			t.Fatal(err)
		}
	}
	if w := in.Stop(); !w.Empty() {
		t.Errorf("tripwires before the restart %+v", w)
	}
	in, proxy = start()
	for who, r := range map[string]*laneRun{"the first browser after the restart": first, "the second browser after the restart": second} {
		r.in, r.proxy = in, proxy
		r.signIn(t)
		general(r, who, "zh", "语言")
	}

	refused, err := scenario.Eval[[]string](first.b, `fetch('/ui/language', { method: 'POST',
  body: new URLSearchParams({ _token: document.querySelector('#general-language-form [name="_token"]').value, language: 'tlh' }) })
  .then(async (r) => [String(r.status), await r.text()])`)
	if err != nil {
		t.Fatal(err)
	}
	if refused[0] != "422" || !strings.Contains(refused[1], "此主机不提供该语言。") {
		t.Errorf("a language that is not offered answers %q, want 422 and the reason in Chinese", refused)
	}
	general(first, "the first browser after the refusal", "zh", "语言")
	if got, err := scenario.Eval[string](first.b, `document.querySelector('#general-language-choice').value`); err != nil || got != "zh" {
		t.Errorf("the choice after the refusal is %q (%v), want zh", got, err)
	}

	choose("")
	shown(first, "the first browser with its own language again", "en", "Language")
	goTo(second, "/settings?section=general")
	second.waitFor(t, "the second browser with its own language again",
		`document.readyState === 'complete' && document.documentElement.lang === 'de' && !!document.querySelector('#general-language')`)
	if w := in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
