//go:build e2e

// Stage 4.10 (DH-S-21) directory chooser and add workspace, end to end: over a
// t.TempDir() tree with proj/ and notes.txt under a configured root and a
// testkit/temphome SQLite store, the owner browses the chooser to proj and adds
// it with workspace.add on a loopback listener; the row is stored, listed and
// still there once storage.db is reopened, while the file is refused with the
// Stage 2.9 mapping (404 to browse, 422 to add) and stores nothing (TC-06s).
// The chooser drawn without script at a three-level path in en and zh equals
// the committed internal/ui/dirpick/testdata/chooser.golden (TC-08g).
package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dirpick"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var dcaBG = context.Background()

// dcaOuterT is the test running the suite; scenario temp dirs come from it.
var dcaOuterT *testing.T

// dcaFatal is the panic a dcaTB.Fatalf raises; dcaGuard turns it into the step's error.
type dcaFatal struct{ msg string }

// dcaTB is a scenario-scoped testing.TB for the test kit: its cleanups run when
// the scenario ends and its errors fail the scenario, not the whole suite.
type dcaTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (t *dcaTB) Helper() {}

func (t *dcaTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *dcaTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *dcaTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *dcaTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(dcaFatal{fmt.Sprintf(format, args...)})
}

func (t *dcaTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *dcaTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// finish runs the cleanups last first and reports every error recorded.
func (t *dcaTB) finish() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(dcaFatal); !ok {
						t.Errorf("cleanup panicked: %v", r)
					}
				}
			}()
			cs[i]()
		}()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) > 0 {
		return errors.New(strings.Join(t.errs, "\n"))
	}
	return nil
}

func dcaGuard(step func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if f, ok := r.(dcaFatal); ok {
				err = errors.New(f.msg)
				return
			}
			panic(r)
		}
	}()
	return step()
}

// dcaOwner is the host owner, the peer of every request.
type dcaOwner struct{}

func (dcaOwner) ID() string                  { return "p1" }
func (dcaOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (dcaOwner) Context() context.Context    { return dcaBG }
func (dcaOwner) FormToken() string           { return "form-p1" }

type dcaState struct {
	t *dcaTB

	// TC-06s
	root    string
	layoutD string
	st      *sqlite.Store
	closed  bool
	reg     *workspace.Registry
	srv     *httptest.Server
	status  int
	body    string
	page    string
	logs    []string
	logMu   sync.Mutex

	// TC-08g
	listing dirbrowse.Listing
	langs   []string
	pages   map[string]string
	out     string
}

func (s *dcaState) path(name string) string { return filepath.Join(s.root, name) }

func (s *dcaState) tempTree(dir, file string) error {
	tree := s.t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, dir), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tree, file), []byte("notes"), 0o644); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return err
	}
	s.root = resolved
	return nil
}

func (s *dcaState) host() error {
	if s.root == "" {
		return errors.New("no temp tree")
	}
	s.layoutD = temphome.New(s.t).DB()
	st, err := sqlite.Open(dcaBG, s.layoutD)
	if err != nil {
		return fmt.Errorf("open storage.db: %w", err)
	}
	s.st = st
	s.t.Cleanup(func() {
		if !s.closed {
			_ = st.Close(dcaBG)
		}
	})
	reg, err := workspace.Open(dcaBG, st)
	if err != nil {
		return err
	}
	s.reg = reg
	b, err := local.New(local.Options{Config: dirbrowse.Config{Roots: []string{s.root}}})
	if err != nil {
		return err
	}
	browser := func() (dirbrowse.Browser, bool) { return b, true }
	logf := func(format string, args ...any) {
		s.logMu.Lock()
		defer s.logMu.Unlock()
		s.logs = append(s.logs, fmt.Sprintf(format, args...))
	}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return s.srv.URL },
		Peer: func(*http.Request) (listen.Peer, bool) { return dcaOwner{}, true }})
	sh := shell.New(shell.WithRoutes(routes))
	f, err := testkit.Tree(s.t).Apply("routes", func(ctx *cordis.Context) error {
		if _, err := routes.Handle(ctx, workspaces.Routes(workspaces.Deps{
			Workspaces: func(context.Context) (*workspace.Registry, error) { return reg, nil },
			Browser:    browser,
			Log:        logf,
		})...); err != nil {
			return err
		}
		if err := sh.AddIsland(ctx, dirpick.Island()); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, dirpick.Routes(browser, sh, logf)...)
		return err
	})
	if err != nil {
		return err
	}
	s.t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		return err
	}
	s.srv = httptest.NewServer(routes)
	s.t.Cleanup(s.srv.Close)
	return nil
}

func (s *dcaState) get(path string) error {
	resp, err := http.Get(s.srv.URL + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	s.status, s.body = resp.StatusCode, string(b)
	if s.status == http.StatusOK {
		s.page = s.body
	}
	return nil
}

// post sends form with the owner's token, as a browser on the host's origin
// would, asking for JSON so the answer is the route's own, not a redirect.
func (s *dcaState) post(path string, form url.Values) error {
	form.Set(web.TokenField, dcaOwner{}.FormToken())
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	s.status, s.body = resp.StatusCode, string(b)
	return nil
}

func (s *dcaState) openRoot() error {
	return s.get(dirpick.ViewPath + "?path=" + url.QueryEscape(s.root))
}

func (s *dcaState) listsOnly(dir, file string) error {
	if s.status != http.StatusOK {
		return fmt.Errorf("chooser = %d %s, want 200", s.status, s.body)
	}
	if !strings.Contains(s.body, "<"+dirpick.Tag) {
		return fmt.Errorf("chooser not drawn inside <%s>: %s", dirpick.Tag, s.body)
	}
	if !strings.Contains(s.body, `href="`+html.EscapeString(dirpick.Chooser{}.Href(s.path(dir)))+`"`) {
		return fmt.Errorf("chooser at the root has no link to %s: %s", dir, s.body)
	}
	if strings.Contains(s.body, file) {
		return fmt.Errorf("chooser lists the file %s: %s", file, s.body)
	}
	return nil
}

func (s *dcaState) follow(dir string) error {
	href := dirpick.Chooser{}.Href(s.path(dir))
	if !strings.Contains(s.page, `href="`+html.EscapeString(href)+`"`) {
		return fmt.Errorf("current page has no link %s", href)
	}
	return s.get(href)
}

// formFields reads the hidden fields of the form with id in page.
func dcaFormFields(page, id string) (url.Values, string, error) {
	at := strings.Index(page, `id="`+id+`"`)
	if at < 0 {
		return nil, "", fmt.Errorf("no form #%s in %s", id, page)
	}
	start := strings.LastIndex(page[:at], "<form")
	form := page[start:]
	end := strings.Index(form, "</form>")
	if end < 0 {
		return nil, "", fmt.Errorf("form #%s unterminated", id)
	}
	form = form[:end]
	v := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(form, -1) {
		if m[1] != web.TokenField {
			v.Set(m[1], html.UnescapeString(m[2]))
		}
	}
	return v, form, nil
}

func (s *dcaState) addFormFor(dir string) error {
	if s.status != http.StatusOK {
		return fmt.Errorf("chooser at %s = %d %s", dir, s.status, s.body)
	}
	v, form, err := dcaFormFields(s.page, "dirpick-add")
	if err != nil {
		return err
	}
	if !strings.Contains(form, `method="post" action="/workspaces" data-route="workspace.add"`) {
		return fmt.Errorf("add form is not a POST to workspace.add: %s", form)
	}
	if got := v.Get("path"); got != s.path(dir) {
		return fmt.Errorf("add form path = %q, want %q", got, s.path(dir))
	}
	return nil
}

func (s *dcaState) submitAdd() error {
	v, _, err := dcaFormFields(s.page, "dirpick-add")
	if err != nil {
		return err
	}
	return s.post("/workspaces", v)
}

func (s *dcaState) addAnswered(dir string) error {
	if s.status != http.StatusOK {
		return fmt.Errorf("workspace.add = %d %s, want 200", s.status, s.body)
	}
	var w struct {
		ID, Path string
	}
	if err := json.Unmarshal([]byte(s.body), &w); err != nil {
		return fmt.Errorf("workspace.add answer %q: %w", s.body, err)
	}
	if w.ID == "" || w.Path != s.path(dir) {
		return fmt.Errorf("workspace.add answered %+v, want an id at %s", w, s.path(dir))
	}
	return nil
}

func (s *dcaState) listExactly(dir string) error {
	if err := s.get("/workspaces"); err != nil {
		return err
	}
	if s.status != http.StatusOK {
		return fmt.Errorf("workspace.list = %d %s", s.status, s.body)
	}
	var list []struct{ Path string }
	if err := json.Unmarshal([]byte(s.body), &list); err != nil {
		return fmt.Errorf("workspace.list %q: %w", s.body, err)
	}
	if len(list) != 1 || list[0].Path != s.path(dir) {
		return fmt.Errorf("workspace.list = %s, want exactly %s", s.body, s.path(dir))
	}
	return nil
}

func (s *dcaState) openAt(name string) error {
	return s.get(dirpick.ViewPath + "?path=" + url.QueryEscape(s.path(name)))
}

func (s *dcaState) postAdd(name string) error {
	return s.post("/workspaces", url.Values{"path": {s.path(name)}})
}

// refused checks the answer is status with key's catalogued English text and no
// path leaked into it.
func (s *dcaState) refused(status int, key string) error {
	if s.status != status {
		return fmt.Errorf("answer = %d %s, want %d", s.status, s.body, status)
	}
	text := ui.Req{Lang: "en"}.T(ui.MsgKey(key))
	if text == "" || text == key {
		return fmt.Errorf("%s is not catalogued", key)
	}
	if !strings.Contains(s.body, text) && !strings.Contains(s.body, html.EscapeString(text)) {
		return fmt.Errorf("answer %s does not explain %q", s.body, text)
	}
	if strings.Contains(s.body, "notes.txt") {
		return fmt.Errorf("refusal leaks the path: %s", s.body)
	}
	return nil
}

func (s *dcaState) reopenHolds(dir string) error {
	s.srv.Close()
	if err := s.st.Close(dcaBG); err != nil {
		return fmt.Errorf("close storage.db: %w", err)
	}
	s.closed = true
	st, err := sqlite.Open(dcaBG, s.layoutD)
	if err != nil {
		return fmt.Errorf("reopen storage.db: %w", err)
	}
	defer st.Close(dcaBG)
	reg, err := workspace.Open(dcaBG, st)
	if err != nil {
		return err
	}
	list, err := reg.List(dcaBG)
	if err != nil {
		return err
	}
	if len(list) != 1 || list[0].Path != s.path(dir) {
		return fmt.Errorf("reopened registry holds %+v, want exactly %s", list, s.path(dir))
	}
	return nil
}

func (s *dcaState) threeLevels(path, hidden, shown string) error {
	parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(path)))
	grand := filepath.ToSlash(filepath.Dir(filepath.FromSlash(parent)))
	s.listing = dirbrowse.Listing{
		Path:      path,
		Parent:    parent,
		Ancestors: []string{grand, parent},
		Entries: []dirbrowse.Entry{
			{Name: hidden, Path: path + "/" + hidden, Hidden: true},
			{Name: shown, Path: path + "/" + shown},
		},
		Window: dirbrowse.Window{Limit: 2},
		More:   true,
	}
	return nil
}

func (s *dcaState) renderAll() error {
	s.pages = map[string]string{}
	s.langs = nil
	var b strings.Builder
	for _, lang := range ui.Langs {
		h, err := dirpick.HTML(ui.Req{Lang: lang, Principal: ui.Principal{Kind: "owner", ID: "p1"}, FormToken: "form-p1"},
			dirpick.Chooser{Token: "form-p1", Listing: s.listing})
		if err != nil {
			return fmt.Errorf("%s: %w", lang, err)
		}
		out := string(h.HTML())
		if err := kit.Lint(out); err != nil {
			return fmt.Errorf("%s: %w", lang, err)
		}
		s.langs = append(s.langs, string(lang))
		s.pages[string(lang)] = out
		fmt.Fprintf(&b, "-- %s --\n%s\n", lang, out)
	}
	s.out = b.String()
	return nil
}

func (s *dcaState) langsAre(a, b string) error {
	if strings.Join(s.langs, ",") != a+","+b {
		return fmt.Errorf("languages rendered = %v, want [%s %s]", s.langs, a, b)
	}
	return nil
}

func (s *dcaState) equalsGolden(rel string) error {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("read committed golden: %w", err)
	}
	want := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if s.out != want {
		return fmt.Errorf("rendered chooser differs from %s:\n%s", rel, golden.Diff(want, s.out))
	}
	return nil
}

func (s *dcaState) crumbLinks(first, last string) error {
	c := dirpick.Chooser{Listing: s.listing}
	crumbs := c.Crumbs()
	if len(crumbs) != 3 || crumbs[0].Name != first || crumbs[2].Name != last || !crumbs[2].Current {
		return fmt.Errorf("crumbs = %+v, want %s .. %s (current)", crumbs, first, last)
	}
	for _, lang := range s.langs {
		page := s.pages[lang]
		start := strings.Index(page, `<nav class="dirpick-crumbs"`)
		if start < 0 {
			return fmt.Errorf("%s: no breadcrumb <nav class=\"dirpick-crumbs\"> in page: %s", lang, page)
		}
		nav := page[start:]
		end := strings.Index(nav, "</nav>")
		if end < 0 {
			return fmt.Errorf("%s: breadcrumb <nav> is not closed: %s", lang, nav)
		}
		nav = nav[:end]
		for _, cr := range crumbs {
			link := `<a href="` + html.EscapeString(c.Href(cr.Path)) + `"`
			if cr.Current {
				link += ` aria-current="location"`
			}
			link += ">" + cr.Name + "</a>"
			if !strings.Contains(nav, link) {
				return fmt.Errorf("%s: breadcrumbs %s lack %s", lang, nav, link)
			}
		}
	}
	return nil
}

func (s *dcaState) plainPathForm() error {
	for _, lang := range s.langs {
		page := s.pages[lang]
		if strings.Contains(strings.ToLower(page), "<script") || regexp.MustCompile(`\son[a-z]+=`).MatchString(page) {
			return fmt.Errorf("%s: chooser carries script: %s", lang, page)
		}
		form := `<form class="dirpick-path" method="get" action="` + dirpick.ViewPath + `" data-route="dirpick.view">`
		if !strings.Contains(page, form) {
			return fmt.Errorf("%s: no plain path form %s", lang, form)
		}
		if !strings.Contains(page, `name="path" value="`+s.listing.Path+`"`) {
			return fmt.Errorf("%s: path form does not hold %s", lang, s.listing.Path)
		}
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_directory_chooser_and_add_workspace(ctx *godog.ScenarioContext) {
	s := &dcaState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = dcaState{t: &dcaTB{TB: dcaOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := s.t.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})
	g0 := func(f func() error) func() error { return func() error { return dcaGuard(f) } }
	g1 := func(f func(string) error) func(string) error {
		return func(a string) error { return dcaGuard(func() error { return f(a) }) }
	}
	g2 := func(f func(string, string) error) func(string, string) error {
		return func(a, b string) error { return dcaGuard(func() error { return f(a, b) }) }
	}
	g3 := func(f func(string, string, string) error) func(string, string, string) error {
		return func(a, b, c string) error { return dcaGuard(func() error { return f(a, b, c) }) }
	}
	refused := func(code int, key string) error { return dcaGuard(func() error { return s.refused(code, key) }) }

	ctx.Step(`^a temp tree with a folder "([^"]+)" and a file "([^"]+)" under a configured root$`, g2(s.tempTree))
	ctx.Step(`^a host serving the chooser and the workspace routes over a temp home store$`, g0(s.host))
	ctx.Step(`^the owner opens the chooser at the root$`, g0(s.openRoot))
	ctx.Step(`^the chooser answers 200 inside its island listing "([^"]+)" and not "([^"]+)"$`, g2(s.listsOnly))
	ctx.Step(`^the owner follows the chooser's link to "([^"]+)"$`, g1(s.follow))
	ctx.Step(`^the chooser's add form posts to workspace\.add with the path of "([^"]+)"$`, g1(s.addFormFor))
	ctx.Step(`^the owner submits the chooser's add form$`, g0(s.submitAdd))
	ctx.Step(`^workspace\.add answers 200 with a workspace at "([^"]+)"$`, g1(s.addAnswered))
	ctx.Step(`^workspace\.list lists exactly "([^"]+)"$`, g1(s.listExactly))
	ctx.Step(`^the owner opens the chooser at "([^"]+)"$`, g1(s.openAt))
	ctx.Step(`^the chooser answers (\d+) explaining "([^"]+)"$`, refused)
	ctx.Step(`^the owner posts workspace\.add for "([^"]+)"$`, g1(s.postAdd))
	ctx.Step(`^workspace\.add answers (\d+) explaining "([^"]+)"$`, refused)
	ctx.Step(`^after storage\.db is reopened the workspace registry holds exactly "([^"]+)"$`, g1(s.reopenHolds))

	ctx.Step(`^the chooser at the three-level path "([^"]+)" with folders "([^"]+)" \(hidden\) and "([^"]+)" and more past them$`, g3(s.threeLevels))
	ctx.Step(`^it is rendered without script in every language$`, g0(s.renderAll))
	ctx.Step(`^the languages rendered are "([^"]+)" and "([^"]+)"$`, g2(s.langsAre))
	ctx.Step(`^the rendering equals the committed golden "([^"]+)"$`, g1(s.equalsGolden))
	ctx.Step(`^in each language every breadcrumb from "([^"]+)" down to "([^"]+)" is a link to the chooser at its folder$`, g2(s.crumbLinks))
	ctx.Step(`^in each language the path is a plain GET form to the chooser with no script$`, g0(s.plainPathForm))
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_directory_chooser_and_add_workspace(t *testing.T) {
	dcaOuterT = t
	suite := godog.TestSuite{
		Name:                "dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_directory_chooser_and_add_workspace",
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_directory_chooser_and_add_workspace,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_directory_chooser_and_add_workspace.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("directory chooser and add workspace scenarios failed")
	}
}
