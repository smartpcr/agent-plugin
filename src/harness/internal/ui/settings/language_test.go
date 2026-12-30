package settings_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

// The language card as ui.settings mounts it (P-273): the owner's choice is
// stored, the next page of any browser is drawn in it, a tag that is not offered
// is refused, and the browser's choice gives each browser its own back.
func TestOwnerChoosesTheLanguage(t *testing.T) {
	store := prefs.NewMemory()
	srv := mounted(t, func(root *cordis.Context) error {
		_, err := prefs.Key.Provide(root, store)
		return err
	})
	general := func(accept string) string {
		t.Helper()
		code, body := send(t, srv, http.MethodGet, settings.Href(settings.General), nil, map[string]string{"Accept-Language": accept})
		if code != http.StatusOK {
			t.Fatalf("GET general = %d: %s", code, body)
		}
		return body
	}
	title := func(lang string) string {
		return `<h2 id="general-language-title">` + msg.T(ui.Req{Lang: lang}, msg.SettingsLanguage) + `</h2>`
	}
	body := general("en")
	for _, tag := range ui.Offered() {
		if !strings.Contains(body, `<option value="`+tag+`" lang="`+tag+`">`) {
			t.Errorf("the card does not offer %s unchosen", tag)
		}
	}
	token := formTokenRE.FindStringSubmatch(body)
	if token == nil {
		t.Fatalf("no form token on the page:\n%s", body)
	}
	choose := func(tag string) (int, string) {
		return send(t, srv, http.MethodPost, settings.LanguageRoutePath, url.Values{web.TokenField: {token[1]}, "language": {tag}}, map[string]string{"Accept-Language": "en"})
	}
	if code, body := choose("zh"); code != http.StatusNoContent {
		t.Fatalf("choosing zh = %d: %s", code, body)
	}
	for _, accept := range []string{"en", "fr"} {
		if body := general(accept); !strings.Contains(body, title("zh")) || !strings.Contains(body, `value="zh" lang="zh" selected>`) {
			t.Errorf("a browser of %s does not follow the stored zh:\n%s", accept, body)
		}
	}
	if code, body := choose("ru"); code != http.StatusUnprocessableEntity || !strings.Contains(body, msg.T(ui.Req{Lang: "zh"}, msg.SettingsLanguageRefused)) {
		t.Errorf("choosing ru = %d, want 422 in the stored language: %s", code, body)
	}
	if body := general("en"); !strings.Contains(body, title("zh")) {
		t.Error("a refused choice changed the language")
	}
	if code, body := choose(""); code != http.StatusNoContent {
		t.Fatalf("choosing the browser's = %d: %s", code, body)
	}
	for _, lang := range []string{"en", "zh"} {
		if body := general(lang); !strings.Contains(body, title(lang)) || strings.Contains(body, " selected>中文") {
			t.Errorf("a browser of %s does not get its own language back:\n%s", lang, body)
		}
	}
}

// The language route is the owner's, and a stored tag that is no longer offered
// draws the card as the browser's choice.
func TestLanguageCardOfAnUnofferedTag(t *testing.T) {
	l, err := settings.DefineLanguage(prefs.NewMemory())
	if err != nil {
		t.Fatal(err)
	}
	owner := access.OwnerPrincipal()
	if err := l.Pref.Set(context.Background(), owner, "ru"); err != nil {
		t.Fatal(err)
	}
	card, err := l.Section(context.Background(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: owner.Kind, ID: owner.ID}})
	if err != nil || strings.Contains(card.String(), "selected") || strings.Contains(card.String(), `"ru"`) {
		t.Errorf("the card of a stored ru (%v): %s", err, card)
	}
	srv := serveAs(t, peer{access.Principal{Kind: "guest", ID: "g1"}}, l.Route())
	if code, _ := send(t, srv, http.MethodPost, settings.LanguageRoutePath, url.Values{web.TokenField: {"form-owner"}, "language": {"zh"}}, nil); code != http.StatusForbidden {
		t.Errorf("a guest's choice = %d, want 403", code)
	}
}
