//go:build e2e

package e2e

// Step definitions of
// dh_s_20_ui_shell_and_design_system_message_catalogue_in_english_and_chinese.feature:
// C66, the message catalogue (DH-T-UICORE; TC-08a). Proofs are in-process: the
// catalogue ui/msg compiles in through embed.FS, and an in-process host/web
// route table served on httptest recorders. Nothing is skipped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

const mclOrigin = "http://127.0.0.1:8080"

// mclPeer is an owner peer whose form token is "form-<id>".
type mclPeer string

func (p mclPeer) ID() string                { return string(p) }
func (mclPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (mclPeer) Context() context.Context    { return context.Background() }
func (p mclPeer) FormToken() string         { return "form-" + string(p) }

type mclState struct {
	cleanups []func()
	root     *cordis.Context

	// catalogue
	keys   []msg.Key
	tables map[string]map[msg.Key]string

	// route table
	routes  *web.Routes
	envs    []ui.Req
	accept  string
	cookie  string
	env     ui.Req
	problem web.Problem
}

func (s *mclState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// --- Scenario: Every key has both languages ---

func (s *mclState) theCompiledCatalogue() error {
	s.tables = map[string]map[msg.Key]string{}
	for _, lang := range ui.Langs {
		t := msg.Table(lang)
		if t == nil {
			return fmt.Errorf("the compiled catalogue has no %q table", lang)
		}
		s.tables[lang] = t
	}
	for _, lang := range []string{"en", "zh"} {
		if !slices.Contains(ui.Langs, lang) {
			return fmt.Errorf("ui.Langs %v lacks %q", ui.Langs, lang)
		}
	}
	return nil
}

func (s *mclState) enumerateTypedKeys() error {
	s.keys = msg.Keys()
	if len(s.keys) == 0 {
		return errors.New("msg.Keys() is empty")
	}
	seen := map[msg.Key]bool{}
	for _, k := range s.keys {
		if seen[k] {
			return fmt.Errorf("typed key %q is declared twice", k)
		}
		seen[k] = true
	}
	return nil
}

func (s *mclState) eachKeyHasNonEmpty(a, b string) error {
	var missing []string
	for _, lang := range []string{a, b} {
		t, ok := s.tables[lang]
		if !ok {
			return fmt.Errorf("no %q table", lang)
		}
		for _, k := range s.keys {
			if strings.TrimSpace(t[k]) == "" {
				missing = append(missing, lang+":"+string(k))
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%d keys lack text: %v", len(missing), missing)
	}
	differ := 0
	for _, k := range s.keys {
		if s.tables[a][k] != s.tables[b][k] {
			differ++
		}
	}
	if differ == 0 {
		return fmt.Errorf("the %q table is a copy of %q", b, a)
	}
	// T draws the same text the table holds, in each language.
	for _, lang := range []string{a, b} {
		for _, k := range s.keys {
			if got, want := msg.T(ui.Req{Lang: lang}, k), s.tables[lang][k]; !strings.Contains(want, "%") && got != want {
				return fmt.Errorf("msg.T(%s, %s) = %q, table holds %q", lang, k, got, want)
			}
		}
	}
	return nil
}

// mclVerbs is the format verbs of v, in order.
func mclVerbs(v string) string {
	var b strings.Builder
	for i := 0; i < len(v)-1; i++ {
		if v[i] == '%' {
			b.WriteString(v[i : i+2])
			i++
		}
	}
	return b.String()
}

func (s *mclState) formatVerbsAgree(a, b string) error {
	for _, k := range s.keys {
		if va, vb := mclVerbs(s.tables[a][k]), mclVerbs(s.tables[b][k]); va != vb {
			return fmt.Errorf("key %q: %s verbs %q, %s verbs %q", k, a, va, b, vb)
		}
	}
	return nil
}

func (s *mclState) noOrphans() error {
	var orphans []string
	for lang, t := range s.tables {
		for k := range t {
			if !slices.Contains(s.keys, k) {
				orphans = append(orphans, lang+":"+string(k))
			}
		}
		if len(t) != len(s.keys) {
			orphans = append(orphans, fmt.Sprintf("%s holds %d entries for %d keys", lang, len(t), len(s.keys)))
		}
	}
	if len(orphans) > 0 {
		return fmt.Errorf("orphaned catalogue entries: %v", orphans)
	}
	return nil
}

func (s *mclState) hostKeysTyped() error {
	for pkg, ks := range map[string][]ui.MsgKey{"host/web": web.MessageKeys(), "host/stream": stream.MessageKeys()} {
		if len(ks) == 0 {
			return fmt.Errorf("%s names no message keys", pkg)
		}
		for _, k := range ks {
			if !slices.Contains(s.keys, k) {
				return fmt.Errorf("%s draws %q, which is no typed key", pkg, k)
			}
		}
	}
	if !slices.Contains(web.MessageKeys(), msg.WebForgeryToken) || !slices.Contains(web.MessageKeys(), msg.WebForgeryOrigin) {
		return errors.New("host/web does not draw the web/forgery details from the catalogue")
	}
	return nil
}

// --- Scenario: Language chosen per request ---

func (s *mclState) routeTable() error {
	s.routes = web.New(web.Config{}, web.Options{
		Origin: func() string { return mclOrigin },
		Peer:   func(*http.Request) (listen.Peer, bool) { return mclPeer("p1"), true },
	})
	page := web.Route{Name: "mcl.env", Method: http.MethodGet, Pattern: "/env", Kind: web.Page, Access: access.Owner(),
		Handle: func(rq *web.Request) web.Response { s.envs = append(s.envs, rq.Env()); return web.NoContent() }}
	act := web.Route{Name: "mcl.act", Method: http.MethodPost, Pattern: "/act", Kind: web.Action, Access: access.Owner(),
		Handle: func(*web.Request) web.Response { return web.NoContent() }}
	s.root = cordis.New()
	s.root.Loggers().ClearExporters()
	f, err := s.root.Apply("routes mcl", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, page, act)
		return err
	})
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	return f.Wait()
}

func (s *mclState) withLang(req *http.Request) *http.Request {
	if s.accept != "" {
		req.Header.Set("Accept-Language", s.accept)
	}
	if s.cookie != "" {
		req.AddCookie(&http.Cookie{Name: web.CookieLang, Value: s.cookie})
	}
	return req
}

func (s *mclState) serve(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req)
	return rec
}

func (s *mclState) resolve(accept, cookie string) error {
	s.accept, s.cookie, s.envs = accept, cookie, nil
	rec := s.serve(s.withLang(httptest.NewRequest(http.MethodGet, mclOrigin+"/env", nil)))
	if rec.Code != http.StatusNoContent {
		return fmt.Errorf("GET /env answered %d: %s", rec.Code, rec.Body)
	}
	if len(s.envs) != 1 {
		return fmt.Errorf("the page recorded %d ui.Req, want 1", len(s.envs))
	}
	s.env = s.envs[0]
	return nil
}

func (s *mclState) langReads(want string) error {
	if s.env.Lang != want {
		return fmt.Errorf("ui.Req.Lang = %q, want %q (Accept-Language %q, cookie %q)", s.env.Lang, want, s.accept, s.cookie)
	}
	if s.env.Dir != "ltr" {
		return fmt.Errorf("ui.Req.Dir = %q, want ltr", s.env.Dir)
	}
	return nil
}

// forgedPost is a same-origin form POST to /act without the form token, so the
// forgery check refuses it with web.forgery.token.
func (s *mclState) forgedPost() *http.Request {
	req := httptest.NewRequest(http.MethodPost, mclOrigin+"/act", strings.NewReader("a=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", mclOrigin)
	return s.withLang(req)
}

func (s *mclState) problemIn(code, lang string) error {
	req := s.forgedPost()
	req.Header.Set("Accept", "application/json")
	rec := s.serve(req)
	if rec.Code != http.StatusForbidden {
		return fmt.Errorf("forged POST answered %d, want 403: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != web.MediaProblem {
		return fmt.Errorf("content type %q, want %s", ct, web.MediaProblem)
	}
	s.problem = web.Problem{}
	if err := json.Unmarshal(rec.Body.Bytes(), &s.problem); err != nil {
		return fmt.Errorf("decode problem: %w (%s)", err, rec.Body)
	}
	if s.problem.Code != code {
		return fmt.Errorf("problem code %q, want %q", s.problem.Code, code)
	}
	want := s.textOf(lang, msg.WebForgeryToken)
	if want == "" || s.problem.Detail != want {
		return fmt.Errorf("problem detail %q, want the %s catalogue text %q", s.problem.Detail, lang, want)
	}
	other := "zh"
	if lang == "zh" {
		other = "en"
	}
	if s.problem.Detail == s.textOf(other, msg.WebForgeryToken) {
		return fmt.Errorf("problem detail %q is also the %s text", s.problem.Detail, other)
	}
	if id := rec.Header().Get(web.HeaderRequestID); id == "" || s.problem.RequestID != id {
		return fmt.Errorf("problem request id %q, header %q", s.problem.RequestID, id)
	}
	return nil
}

func (s *mclState) problemPage(code, lang, detailLang string) error {
	req := s.forgedPost()
	req.Header.Set("Origin", "http://evil.example")
	rec := s.serve(req)
	if rec.Code != http.StatusForbidden {
		return fmt.Errorf("cross-origin POST answered %d, want 403", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<html lang="` + lang + `">`,
		`data-code="` + code + `"`,
		s.textOf(detailLang, msg.WebForgeryOrigin),
		"403 " + s.textOf(detailLang, msg.WebStatus403),
	} {
		if !strings.Contains(body, want) {
			return fmt.Errorf("problem page lacks %q:\n%s", want, body)
		}
	}
	return nil
}

func (s *mclState) textOf(lang string, k msg.Key) string {
	if t := msg.Table(lang); t != nil {
		return t[k]
	}
	return ""
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_message_catalogue_in_english_and_chinese(ctx *godog.ScenarioContext) {
	s := &mclState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^the compiled catalogue$`, s.theCompiledCatalogue)
	ctx.Step(`^the completeness test enumerates the typed keys$`, s.enumerateTypedKeys)
	ctx.Step(`^each typed key has a non-empty "([^"]*)" and "([^"]*)" value$`, s.eachKeyHasNonEmpty)
	ctx.Step(`^the "([^"]*)" and "([^"]*)" values of each key agree on their format verbs$`, s.formatVerbsAgree)
	ctx.Step(`^no catalogue entry is orphaned$`, s.noOrphans)
	ctx.Step(`^every key host/web and host/stream draw a Problem detail from is a typed key$`, s.hostKeysTyped)

	ctx.Step(`^an in-process route table with a page that records its ui\.Req and a form action$`, s.routeTable)
	ctx.Step(`^a request with Accept-Language "([^"]*)" and lang cookie "([^"]*)" resolves its ui\.Req$`, s.resolve)
	ctx.Step(`^its Lang reads "([^"]*)"$`, s.langReads)
	ctx.Step(`^a Problem for "([^"]*)" renders its detail in "([^"]*)"$`, s.problemIn)
	ctx.Step(`^the Problem page for "([^"]*)" is marked lang "([^"]*)" and carries the "([^"]*)" detail$`, s.problemPage)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_message_catalogue_in_english_and_chinese(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_message_catalogue_in_english_and_chinese,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_message_catalogue_in_english_and_chinese.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
