//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_islands_and_import_map.feature:
// islands and the import map (DH-S-20 Stage 3.4; TC-02g, TC-08a; F-5, F8,
// M3-C-3). Proofs are in-process: a cordis tree, the real host/web route table
// answering httptest recorders and the real ui/shell registering islands on it.
// The header proof compares with the committed host/web testdata/csp.golden, the
// same fixture TestHeaderSetGolden asserts, so the islands here are built exactly
// as that test builds them. No service, no browser; nothing is skipped.

import (
	"context"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

const iimModule = "github.com/smartpcr/agent-plugin/src/harness"

var iimFallbackView = ui.Register[string]("e2e.islands.fallback",
	template.Must(ui.Template("e2e.islands").Parse(`{{define "e2e.islands.fallback"}}<p class="fallback">{{.}}</p>{{end}}`)))

// iimIsland is island tag whose module is the bytes "export default class extends
// HTMLElement {} // name" under a hashed /assets/ URL, with a fallback paragraph
// reading "fallback name": the islands csp.golden was generated from.
func iimIsland(tag string) shell.Island {
	name := strings.TrimPrefix(tag, "dsh-")
	return shell.Island{
		Tag: tag,
		Module: shell.Module{URL: "/assets/0123456789abcdef-" + name + ".js",
			Integrity: ui.Integrity([]byte("export default class extends HTMLElement {} // " + name))},
		Fallback: func(_ context.Context, rq ui.Req, _ shell.Scope) (ui.SafeHTML, error) {
			return iimFallbackView.HTML(rq, "fallback "+name)
		},
	}
}

type iimOwner struct{}

func (iimOwner) ID() string                  { return "p1" }
func (iimOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (iimOwner) Context() context.Context    { return context.Background() }
func (iimOwner) FormToken() string           { return "form-p1" }

// iimScriptHashes are the hash sources of csp's script-src, in order.
func iimScriptHashes(csp string) []string {
	var out []string
	for _, d := range strings.Split(csp, "; ") {
		if rest, ok := strings.CutPrefix(d, "script-src "); ok {
			for _, src := range strings.Fields(rest) {
				if strings.HasPrefix(src, "'sha384-") {
					out = append(out, src)
				}
			}
		}
	}
	return out
}

func iimModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
			first, _, _ := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
			if strings.TrimSpace(first) == "module "+iimModule {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod of %s above the working directory", iimModule)
		}
		dir = parent
	}
}

type iimState struct {
	root   *cordis.Context
	routes *web.Routes
	shell  shell.Shell

	// Import map and CSP agree
	islands []shell.Island
	pending func(*cordis.Context) error
	page    *httptest.ResponseRecorder

	// Island unload removes its hash
	placed map[string]shell.Island
	groups map[string]*cordis.Fiber
}

func (s *iimState) dispose() {
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
}

// table is a fresh route table on a fresh tree with the shell as its layout, a
// page /page answering 204 (the csp.golden response) and a page /shell drawn
// through the layout.
func (s *iimState) table() error {
	s.root = cordis.New(cordis.WithExporters())
	s.routes = web.New(web.Config{}, web.Options{
		Origin: func() string { return "http://127.0.0.1:8080" },
		Peer:   func(*http.Request) (listen.Peer, bool) { return iimOwner{}, true },
	})
	s.shell = shell.New(shell.WithRoutes(s.routes), shell.WithTabIDs(func() string { return "tab" }))
	s.routes.SetLayout(s.shell.Render)
	s.placed, s.groups = map[string]shell.Island{}, map[string]*cordis.Fiber{}
	_, err := s.settle("routes", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx,
			web.Route{Name: "test.page", Method: http.MethodGet, Pattern: "/page", Access: access.Owner(), Kind: web.Page,
				Handle: func(*web.Request) web.Response { return web.NoContent() }},
			web.Route{Name: "test.shell", Method: http.MethodGet, Pattern: "/shell", Access: access.Owner(), Kind: web.Page,
				Handle: func(*web.Request) web.Response { return web.View(iimFallbackView, "main") }})
		return err
	})
	return err
}

func (s *iimState) settle(name string, body func(*cordis.Context) error) (*cordis.Fiber, error) {
	f, err := s.root.Apply(name, body)
	if err != nil {
		return nil, fmt.Errorf("apply %s: %w", name, err)
	}
	if err := f.Wait(); err != nil {
		return nil, fmt.Errorf("load %s: %w", name, err)
	}
	return f, nil
}

func (s *iimState) serve(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// --- Scenario: Import map and CSP agree ---

func (s *iimState) givenTwoIslands(a, b string) error {
	if err := s.table(); err != nil {
		return err
	}
	s.islands = []shell.Island{iimIsland(a), iimIsland(b)}
	s.pending = func(ctx *cordis.Context) error {
		if _, err := s.routes.Scripts(ctx, shell.PageScripts()...); err != nil {
			return err
		}
		for _, is := range s.islands {
			if err := s.shell.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

func (s *iimState) whenSwapped() error {
	if s.routes.Policy() != ui.BasePolicy || !s.routes.ImportMap().Empty() {
		return fmt.Errorf("the table holds scripts before the swap: %s", s.routes.Policy())
	}
	if _, err := s.settle("islands", s.pending); err != nil {
		return err
	}
	s.page = s.serve("/page")
	if s.page.Code != http.StatusNoContent {
		return fmt.Errorf("GET /page = %d %s, want 204", s.page.Code, s.page.Body)
	}
	return nil
}

func (s *iimState) thenImportMapListsBoth() error {
	m := s.routes.ImportMap()
	if len(m.Imports()) != len(s.islands) || len(m.Integrity()) != len(s.islands) {
		return fmt.Errorf("import map %s lists %d modules, want %d", m.Text(), len(m.Imports()), len(s.islands))
	}
	for _, is := range s.islands {
		if m.Imports()[is.Tag] != is.Module.URL {
			return fmt.Errorf("import map %s does not map %s to %s", m.Text(), is.Tag, is.Module.URL)
		}
		got := m.Integrity()[is.Module.URL]
		if got != is.Module.Integrity || !strings.HasPrefix(got, "sha384-") {
			return fmt.Errorf("import map %s: integrity of %s = %q, want sha384 %q", m.Text(), is.Module.URL, got, is.Module.Integrity)
		}
	}
	return nil
}

func (s *iimState) thenScriptSrcExact() error {
	csp := s.page.Header().Get(web.HeaderCSP)
	if csp == "" || csp != s.routes.Policy() {
		return fmt.Errorf("page CSP %q is not the table's policy %q", csp, s.routes.Policy())
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "nonce-") {
		return fmt.Errorf("page CSP admits inline script: %q", csp)
	}
	want := []string{"'" + s.routes.ImportMap().Hash() + "'"}
	for _, is := range s.islands {
		want = append(want, "'"+is.Module.Integrity+"'")
	}
	for _, p := range shell.PageScripts() {
		want = append(want, "'"+p.Integrity+"'")
	}
	slices.Sort(want)
	if got := iimScriptHashes(csp); !slices.Equal(got, want) {
		return fmt.Errorf("script-src hashes %q, want exactly %q", got, want)
	}
	return nil
}

func (s *iimState) thenHeadersGolden(rel string) error {
	root, err := iimModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("golden fixture: %w", err)
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	var lines []string
	for name, values := range s.page.Header() {
		if name == web.HeaderRequestID {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s", name, strings.Join(values, ", ")))
	}
	slices.Sort(lines)
	if got := strings.Join(lines, "\n") + "\n"; got != want {
		return fmt.Errorf("page headers differ from %s:\n--- want\n%s+++ got\n%s", rel, want, got)
	}
	return nil
}

func (s *iimState) thenShellPageCarriesMap() error {
	rec := s.serve("/shell")
	if rec.Code != http.StatusOK {
		return fmt.Errorf("GET /shell = %d %s", rec.Code, rec.Body)
	}
	body, m := rec.Body.String(), s.routes.ImportMap()
	if !strings.Contains(body, `<script type="importmap">`+m.Text()+`</script>`) {
		return fmt.Errorf("the page does not carry its generation's import map %s:\n%s", m.Text(), body)
	}
	if !strings.Contains(rec.Header().Get(web.HeaderCSP), "'"+ui.Integrity([]byte(m.Text()))+"'") {
		return fmt.Errorf("the page's CSP does not admit the import map it draws: %s", rec.Header().Get(web.HeaderCSP))
	}
	unescaped := html.UnescapeString(body)
	for _, p := range shell.PageScripts() {
		if !strings.Contains(unescaped, `<script src="`+p.URL+`" integrity="`+p.Integrity+`" defer></script>`) {
			return fmt.Errorf("the page does not load %s with integrity %s:\n%s", p.URL, p.Integrity, body)
		}
	}
	return nil
}

// --- Scenario: Island unload removes its hash ---

func (s *iimState) givenIslandByGroup(tag, group string) error {
	if s.root == nil {
		if err := s.table(); err != nil {
			return err
		}
	}
	is := iimIsland(tag)
	f, err := s.settle(group, func(ctx *cordis.Context) error { return s.shell.AddIsland(ctx, is) })
	if err != nil {
		return err
	}
	s.placed[tag], s.groups[group] = is, f
	return nil
}

func (s *iimState) hash(tag string) (shell.Island, string, error) {
	is, ok := s.placed[tag]
	if !ok {
		return shell.Island{}, "", fmt.Errorf("no island %q was registered", tag)
	}
	return is, "'" + is.Module.Integrity + "'", nil
}

func (s *iimState) drawn(tag string) string {
	return s.shell.RenderIsland(context.Background(), ui.Req{Lang: "en"}, tag, shell.Scope{}).String()
}

func (s *iimState) givenHeldAndDrawn(tag string) error {
	is, hash, err := s.hash(tag)
	if err != nil {
		return err
	}
	m := s.routes.ImportMap()
	if m.Imports()[tag] != is.Module.URL || m.Integrity()[is.Module.URL] != is.Module.Integrity {
		return fmt.Errorf("import map %s lacks the registered %s", m.Text(), tag)
	}
	if !strings.Contains(s.routes.Policy(), hash) || !strings.Contains(s.routes.Policy(), "'"+m.Hash()+"'") {
		return fmt.Errorf("policy %s lacks %s's hash or the import map's", s.routes.Policy(), tag)
	}
	name := strings.TrimPrefix(tag, "dsh-")
	if got, want := s.drawn(tag), `<`+tag+` data-island=""><p class="fallback">fallback `+name+`</p></`+tag+`>`; got != want {
		return fmt.Errorf("island drawn as %q, want %q", got, want)
	}
	if body := s.serve("/shell").Body.String(); !strings.Contains(body, `<script type="importmap">`+m.Text()+`</script>`) {
		return fmt.Errorf("the page does not carry the import map holding %s:\n%s", tag, body)
	}
	return nil
}

func (s *iimState) whenGroupUnloads(group string) error {
	f, ok := s.groups[group]
	if !ok {
		return fmt.Errorf("no group %q is loaded", group)
	}
	f.Dispose()
	delete(s.groups, group)
	return nil
}

func (s *iimState) thenMapLacks(tag string) error {
	is, _, err := s.hash(tag)
	if err != nil {
		return err
	}
	m := s.routes.ImportMap()
	if _, ok := m.Imports()[tag]; ok {
		return fmt.Errorf("import map still imports the unloaded %s: %s", tag, m.Text())
	}
	if _, ok := m.Integrity()[is.Module.URL]; ok || strings.Contains(m.Text(), is.Module.Integrity) {
		return fmt.Errorf("import map still holds %s's integrity: %s", tag, m.Text())
	}
	return nil
}

func (s *iimState) thenCSPLacks(tag string) error {
	_, hash, err := s.hash(tag)
	if err != nil {
		return err
	}
	if strings.Contains(s.routes.Policy(), hash) {
		return fmt.Errorf("policy still holds %s's hash %s: %s", tag, hash, s.routes.Policy())
	}
	if got := s.serve("/page").Header().Get(web.HeaderCSP); strings.Contains(got, hash) {
		return fmt.Errorf("the next response's CSP still holds %s's hash: %s", tag, got)
	}
	return nil
}

func (s *iimState) thenFallbackNotRendered(tag string) error {
	if got := s.drawn(tag); got != "" {
		return fmt.Errorf("the unloaded %s is still drawn: %q", tag, got)
	}
	for _, p := range s.shell.Islands() {
		if p.Tag == tag {
			return fmt.Errorf("the unloaded %s is still registered", tag)
		}
	}
	return nil
}

func (s *iimState) thenPageNamesNone(tag string) error {
	is, _, err := s.hash(tag)
	if err != nil {
		return err
	}
	rec := s.serve("/shell")
	if rec.Code != http.StatusOK {
		return fmt.Errorf("GET /shell = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if strings.Contains(body, tag) || strings.Contains(body, is.Module.Integrity) || strings.Contains(body, "fallback "+strings.TrimPrefix(tag, "dsh-")) {
		return fmt.Errorf("the page after the unload still names %s:\n%s", tag, body)
	}
	if got := rec.Header().Get(web.HeaderCSP); got != s.routes.Policy() {
		return fmt.Errorf("page CSP %q is not the table's policy %q", got, s.routes.Policy())
	}
	return nil
}

func (s *iimState) thenStays(tag string) error {
	is, hash, err := s.hash(tag)
	if err != nil {
		return err
	}
	m := s.routes.ImportMap()
	if m.Imports()[tag] != is.Module.URL || m.Integrity()[is.Module.URL] != is.Module.Integrity {
		return fmt.Errorf("the staying %s left the import map: %s", tag, m.Text())
	}
	policy := s.routes.Policy()
	if !strings.Contains(policy, hash) || !strings.Contains(policy, "'"+m.Hash()+"'") {
		return fmt.Errorf("policy %s lacks the staying %s's hash or the new import map's", policy, tag)
	}
	if got := iimScriptHashes(policy); len(got) != 2 {
		return errors.New("policy should hold exactly the staying island's and the import map's hashes: " + policy)
	}
	if s.drawn(tag) == "" {
		return fmt.Errorf("the staying %s is no longer drawn", tag)
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_islands_and_import_map(ctx *godog.ScenarioContext) {
	s := &iimState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^the page scripts and two registered islands "([^"]+)" and "([^"]+)"$`, s.givenTwoIslands)
	ctx.Step(`^the table is swapped$`, s.whenSwapped)
	ctx.Step(`^the import map lists both modules with sha384 integrity$`, s.thenImportMapListsBoth)
	ctx.Step(`^the CSP script-src contains exactly those hashes plus the stream script's, htmx's and the import map's$`, s.thenScriptSrcExact)
	ctx.Step(`^the page headers equal the committed "([^"]+)"$`, s.thenHeadersGolden)
	ctx.Step(`^the page drawn through the shell carries that import map and admits each script by its integrity$`, s.thenShellPageCarriesMap)

	ctx.Step(`^an island "([^"]+)" registered by group "([^"]+)"$`, s.givenIslandByGroup)
	ctx.Step(`^an island "([^"]+)" registered by feature group "([^"]+)"$`, s.givenIslandByGroup)
	ctx.Step(`^the import map and the CSP hold "([^"]+)" and its fallback is drawn$`, s.givenHeldAndDrawn)
	ctx.Step(`^the group "([^"]+)" unloads$`, s.whenGroupUnloads)
	ctx.Step(`^the next swap's import map no longer contains "([^"]+)" or its hash$`, s.thenMapLacks)
	ctx.Step(`^the next swap's CSP no longer contains the hash of "([^"]+)"$`, s.thenCSPLacks)
	ctx.Step(`^the fallback of "([^"]+)" is not rendered$`, s.thenFallbackNotRendered)
	ctx.Step(`^a page drawn after the unload names no "([^"]+)" and carries the table's CSP$`, s.thenPageNamesNone)
	ctx.Step(`^"([^"]+)" keeps its place in the import map and the CSP$`, s.thenStays)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_islands_and_import_map(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "dh_s_20_ui_shell_and_design_system_islands_and_import_map",
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_islands_and_import_map,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_islands_and_import_map.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("dh_s_20_ui_shell_and_design_system_islands_and_import_map: a scenario failed or is undefined")
	}
}
