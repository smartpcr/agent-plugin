package web_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// envRoute registers a page that records the ui.Req of each request it serves.
func envRoute(t *testing.T) (*web.Routes, *[]ui.Req) {
	t.Helper()
	routes, r, _ := table(t, web.Config{})
	var got []ui.Req
	page := route("test.env", http.MethodGet, "/env", web.Page)
	page.Handle = func(rq *web.Request) web.Response { got = append(got, rq.Env()); return web.NoContent() }
	act := route("test.act", http.MethodPost, "/act", web.Action)
	act.Handle = func(*web.Request) web.Response { return web.NoContent() }
	register(t, r, routes, page, act)
	return routes, &got
}

func withLang(req *http.Request, accept, cookie string) *http.Request {
	if accept != "" {
		req.Header.Set("Accept-Language", accept)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: web.CookieLang, Value: cookie})
	}
	return req
}

// The language is the lang cookie, else Accept-Language, else English; a Problem
// for web/forgery carries its detail in that language (TC-08a).
func TestLanguageChosenPerRequest(t *testing.T) {
	routes, got := envRoute(t)
	cases := []struct {
		name, accept, cookie, want string
	}{
		{"accept zh-CN", "zh-CN", "", "zh"},
		{"lang=en cookie over accept zh-CN", "zh-CN", "en", "en"},
		{"neither", "", "", "en"},
		{"lang=zh cookie", "en-US", "zh", "zh"},
		{"unknown cookie falls to accept", "zh-TW", "ru", "zh"},
		{"weights", "ru, en;q=0.4, zh-Hans;q=0.8", "", "zh"},
		{"refused range", "zh;q=0, en;q=0.1", "", "en"},
		{"wildcard", "*", "", "en"},
		{"unsupported only", "ru-RU, it", "", "en"},
		{"further language by accept", "pt-BR, en;q=0.5", "", "pt"},
		{"further language by cookie", "zh-CN", "ja", "ja"},
	}
	for _, c := range cases {
		*got = nil
		serve(routes, withLang(httptest.NewRequest(http.MethodGet, "/env", nil), c.accept, c.cookie))
		if len(*got) != 1 || (*got)[0].Lang != c.want || (*got)[0].Dir != "ltr" {
			t.Errorf("%s: env %+v, want Lang %q", c.name, *got, c.want)
			continue
		}
		rec := serve(routes, jsonReq(withLang(post("/act", nil), c.accept, c.cookie)))
		p := problem(t, rec)
		want := msg.T(ui.Req{Lang: c.want}, msg.WebForgeryToken)
		if p.Code != web.CodeForgery || p.Detail != want {
			t.Errorf("%s: problem %+v, want web/forgery with %q", c.name, p, want)
		}
	}
	if en, zh := msg.T(ui.Req{Lang: "en"}, msg.WebForgeryToken), msg.T(ui.Req{Lang: "zh"}, msg.WebForgeryToken); en == zh {
		t.Fatalf("forgery detail is %q in both languages", en)
	}

	page := withLang(post("/act", nil), "zh-CN", "")
	page.Header.Set("Origin", "http://evil.example")
	rec := serve(routes, page)
	body := rec.Body.String()
	if !strings.Contains(body, `<html lang="zh">`) || !strings.Contains(body, msg.T(ui.Req{Lang: "zh"}, msg.WebForgeryOrigin)) {
		t.Errorf("zh problem page: %s", body)
	}
}

// A Problem's page and htmx fragment carry the status text and the request label
// in the request's language, with the numeric status and the request id.
func TestProblemPageInRequestLanguage(t *testing.T) {
	routes, _ := envRoute(t)
	for _, lang := range []string{"en", "zh"} {
		status := msg.T(ui.Req{Lang: lang}, msg.WebStatus403)
		label := msg.T(ui.Req{Lang: lang}, msg.WebProblemRequest)
		for _, htmx := range []bool{false, true} {
			req := withLang(post("/act", nil), lang, "")
			req.Header.Set("Origin", "http://evil.example")
			if htmx {
				req.Header.Set("HX-Request", "true")
			}
			rec := serve(routes, req)
			body, id := rec.Body.String(), rec.Header().Get(web.HeaderRequestID)
			heading := "<strong>403 " + status + "</strong>"
			if rec.Code != http.StatusForbidden || id == "" || !strings.Contains(body, heading) ||
				!strings.Contains(body, "<small>"+label+" "+id+"</small>") ||
				!strings.Contains(body, msg.T(ui.Req{Lang: lang}, msg.WebForgeryOrigin)) {
				t.Errorf("%s (htmx %v): %d %s", lang, htmx, rec.Code, body)
			}
			if title := "<title>403 " + status + "</title>"; htmx == strings.Contains(body, title) {
				t.Errorf("%s (htmx %v): title %q present %v", lang, htmx, title, !htmx)
			}
		}
	}
	if msg.T(ui.Req{Lang: "zh"}, msg.WebStatus403) == http.StatusText(http.StatusForbidden) {
		t.Fatal("the zh status text is the English one")
	}
}

// The English status texts are net/http's.
func TestEnglishStatusTexts(t *testing.T) {
	for _, k := range web.MessageKeys() {
		code, ok := strings.CutPrefix(string(k), "web.status.")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(code)
		if err != nil || msg.T(ui.Req{Lang: "en"}, k) != http.StatusText(n) {
			t.Errorf("%s: %q, want %q", k, msg.T(ui.Req{Lang: "en"}, k), http.StatusText(n))
		}
	}
}

// Env resolves direction, zone, theme, tab, platform, Partial and the principal
// on the host (DH-ADR-GOUISTACK-8).
func TestEnvResolvedOnHost(t *testing.T) {
	routes, got := envRoute(t)
	req := httptest.NewRequest(http.MethodGet, "/env?tab=q1", nil)
	req.AddCookie(&http.Cookie{Name: web.CookieTheme, Value: "dark"})
	req.AddCookie(&http.Cookie{Name: web.CookieZone, Value: "Asia/Shanghai"})
	req.Header.Set("Sec-CH-UA-Platform", `"Windows"`)
	req.Header.Set("HX-Request", "true")
	req.Header.Set(web.HeaderTab, "t1")
	serve(routes, req)
	owner := access.OwnerPrincipal()
	want := ui.Req{Lang: "en", Dir: "ltr", Zone: "Asia/Shanghai", Theme: "dark", Tab: "t1", Platform: "windows", Partial: true,
		Principal: ui.Principal{Kind: string(owner.Kind), ID: owner.ID}, FormToken: "form-p1"}
	if len(*got) != 1 || (*got)[0] != want {
		t.Fatalf("env %+v, want %+v", *got, want)
	}

	*got = nil
	bad := httptest.NewRequest(http.MethodGet, "/env?tab=q1", nil)
	bad.AddCookie(&http.Cookie{Name: web.CookieTheme, Value: "neon"})
	bad.AddCookie(&http.Cookie{Name: web.CookieZone, Value: "Mars/Olympus"})
	bad.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15")
	serve(routes, bad)
	if e := (*got)[0]; e.Theme != ui.DefaultTheme || e.Zone != ui.DefaultZone || e.Platform != "macos" || e.Partial || e.Tab != "q1" {
		t.Errorf("fallbacks: %+v", e)
	}

	for ua, want := range map[string]string{
		"Mozilla/5.0 (X11; Linux x86_64) Chrome/126.0":                  "linux",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/126.0":        "windows",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) Mobile": "",
		"curl/8.7.1": "",
	} {
		*got = nil
		q := httptest.NewRequest(http.MethodGet, "/env", nil)
		q.Header.Set("User-Agent", ua)
		serve(routes, q)
		if p := (*got)[0].Platform; p != want {
			t.Errorf("%q: platform %q, want %q", ua, p, want)
		}
	}
}
