//go:build e2e

package e2e

// Step definitions of
// dh_s_20_ui_shell_and_design_system_ui_root_contract_and_page_shell.feature:
// Stage 3.2, the view registry and ui.Render (C67, DH-D-UICORE-1), the shell's
// page layout (M3-C-4, TC-08g) and archtest rule 2 (TC-10s). Every proof runs
// in-process; the page goldens are the committed internal/ui/shell/testdata
// files and rule 2 type-checks what `go list -export -deps -json` loads. Nothing
// is skipped: a missing go tool fails the scenario.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// rpsModule is the harness module directory, from this package's directory.
var rpsModule = filepath.Join("..", "..", "..")

// rpsPartial is the markup the halfway view writes before its template fails.
const rpsPartial = "written before the failure"

// rpsHalfway is a registered view whose template fails after writing rpsPartial.
var rpsHalfway = ui.Register[string]("e2e.rps.halfway", template.Must(ui.Template("e2e.rps").Funcs(template.FuncMap{
	"boom": func() (string, error) { return "", errors.New("boom: the template failed halfway") },
}).Parse(`{{define "e2e.rps.halfway"}}<section>` + rpsPartial + ` {{.}} {{boom}}</section>{{end}}`)))

var rpsLandmarks = []string{"notices", "nav", "header", "main", "aside", "dialogs", "announce", "ui-state", "ui-keys"}

// rpsOwner is the owner peer whose form token is "form-p1".
type rpsOwner struct{}

func (rpsOwner) ID() string                  { return "p1" }
func (rpsOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (rpsOwner) Context() context.Context    { return context.Background() }
func (rpsOwner) FormToken() string           { return "form-p1" }

type rpsState struct {
	cleanups []func()

	// Render writes nothing on error
	view      ui.View[string]
	rec       *httptest.ResponseRecorder
	renderErr error

	// page shell
	routes *web.Routes
	lang   string
	body   string

	// rule 2
	module   string
	pkgs     []archtest.Loaded
	found    []string
	seedBase string
}

func (s *rpsState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

func (s *rpsState) tree(name string, apply func(*cordis.Context) error) error {
	root := cordis.New(cordis.WithExporters())
	s.cleanups = append(s.cleanups, root.Dispose)
	f, err := root.Apply(name, apply)
	if err != nil {
		return err
	}
	return f.Wait()
}

// --- Scenario: Render writes nothing on error ---

func (s *rpsState) aFailingView() error {
	s.view = rpsHalfway
	if s.view.Name() != "e2e.rps.halfway" {
		return fmt.Errorf("the view is registered as %q", s.view.Name())
	}
	return ui.Check()
}

func (s *rpsState) renderToRecorder() error {
	s.rec = httptest.NewRecorder()
	s.renderErr = s.view.Render(s.rec, ui.Req{Lang: "en"}, "<data>")
	return nil
}

func (s *rpsState) bodyEmpty() error {
	if n := s.rec.Body.Len(); n != 0 {
		return fmt.Errorf("a view that failed halfway wrote %d bytes: %q", n, s.rec.Body.String())
	}
	if h, err := s.view.HTML(ui.Req{}, "x"); err == nil || !h.IsZero() {
		return fmt.Errorf("HTML of the failing view: %q, %v", h.String(), err)
	}
	return nil
}

func (s *rpsState) errorNamesFailure() error {
	if s.renderErr == nil {
		return errors.New("ui.Render of a failing view returned no error")
	}
	if !strings.Contains(s.renderErr.Error(), "boom") || !strings.Contains(s.renderErr.Error(), "e2e.rps.halfway") {
		return fmt.Errorf("the render error does not name the view and its failure: %v", s.renderErr)
	}
	return nil
}

func (s *rpsState) requestFailingPage() error {
	s.routes = web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return rpsOwner{}, true }})
	bad := web.Route{Name: "e2e.rps.bad", Method: http.MethodGet, Pattern: "/bad", Kind: web.Page, Access: access.Owner(),
		Handle: func(*web.Request) web.Response {
			return web.PageView(s.view, "<data>", ui.Page{Title: "Bad"})
		}}
	if err := s.tree("routes rps", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, bad)
		return err
	}); err != nil {
		return err
	}
	// The shell's layout is installed too, so a full navigation goes through it.
	s.routes.SetLayout(shell.New(shell.WithTabIDs(func() string { return "tab-rps" })).Render)
	req := httptest.NewRequest(http.MethodGet, "/bad", nil)
	req.Header.Set("Accept", "application/json")
	s.rec = httptest.NewRecorder()
	s.routes.ServeHTTP(s.rec, req)
	return nil
}

func (s *rpsState) problemReturned(code string, status int) error {
	if s.rec.Code != status {
		return fmt.Errorf("GET /bad answered %d, want %d: %s", s.rec.Code, status, s.rec.Body)
	}
	if ct := s.rec.Header().Get("Content-Type"); ct != web.MediaProblem {
		return fmt.Errorf("content type %q, want %s", ct, web.MediaProblem)
	}
	var p web.Problem
	if err := json.Unmarshal(s.rec.Body.Bytes(), &p); err != nil {
		return fmt.Errorf("decode problem: %w (%s)", err, s.rec.Body)
	}
	if p.Code != code || code != web.CodeInternal {
		return fmt.Errorf("problem code %q, want %q", p.Code, code)
	}
	if id := s.rec.Header().Get(web.HeaderRequestID); id == "" || p.RequestID != id {
		return fmt.Errorf("problem request id %q, header %q", p.RequestID, id)
	}
	return nil
}

func (s *rpsState) noPartialMarkup() error {
	body := s.rec.Body.String()
	for _, bad := range []string{rpsPartial, "<section>", "&lt;data&gt;", "<!doctype html>"} {
		if strings.Contains(body, bad) {
			return fmt.Errorf("the failed page leaked %q: %s", bad, body)
		}
	}
	return nil
}

// --- Scenario: No-script page is one complete document ---

func (s *rpsState) sessionRoutesBehindShell() error {
	q := query.New(memstore.New())
	s.routes = web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return rpsOwner{}, true }})
	if err := s.tree("routes sessions", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	}); err != nil {
		return err
	}
	s.routes.SetLayout(shell.New(shell.WithTabIDs(func() string { return "tab-golden" })).Render)
	return nil
}

func (s *rpsState) ownerGetsRoot(lang string) error {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Language", lang)
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("GET / (%s) answered %d: %s", lang, rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		return fmt.Errorf("GET / (%s) content type %q", lang, ct)
	}
	s.lang, s.body = lang, rec.Body.String()
	return nil
}

func (s *rpsState) equalsGolden(name string) error {
	path := filepath.Join(rpsModule, "internal", "ui", "shell", "testdata", name+".golden")
	want, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the committed golden %s: %w", path, err)
	}
	// A checkout may turn the golden's line endings into CRLF.
	w := strings.ReplaceAll(string(want), "\r\n", "\n")
	if s.body != w {
		return fmt.Errorf("GET / (%s) differs from %s:\n%s", s.lang, path, golden.Diff(w, s.body))
	}
	if !strings.HasPrefix(s.body, "<!doctype html>") || !strings.HasSuffix(strings.TrimSpace(s.body), "</html>") ||
		strings.Count(s.body, "<html") != 1 || strings.Count(s.body, "<body") != 1 {
		return fmt.Errorf("GET / (%s) is not one complete document", s.lang)
	}
	if !strings.Contains(s.body, `<html lang="`+s.lang+`"`) {
		return fmt.Errorf("GET / (%s) is not marked lang %q", s.lang, s.lang)
	}
	return nil
}

func (s *rpsState) everyLandmarkOnce() error {
	for _, id := range rpsLandmarks {
		if n := strings.Count(s.body, `id="`+id+`"`); n != 1 {
			return fmt.Errorf("GET / (%s): landmark #%s appears %d times, want 1", s.lang, id, n)
		}
	}
	return nil
}

// rpsLoaded is a script element that loads a ui/assets file by src, with its
// sha384 integrity (Stage 3.4), and no body of its own (Stage 3.3); any other
// script element is inline. It matches the lower-cased body.
var rpsLoaded = regexp.MustCompile(`<script src="/assets/[0-9a-f]{16}-[a-z.]+" integrity="sha384-(?:[a-z0-9/=]|&#43;)+" defer></script>`)

func (s *rpsState) noInlineScript() error {
	lower := rpsLoaded.ReplaceAllString(strings.ToLower(s.body), "")
	for _, bad := range []string{"<script", "<style", " onclick=", " onload=", "javascript:", " style="} {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("GET / (%s) holds inline %q", s.lang, bad)
		}
	}
	return nil
}

func (s *rpsState) carriesTabHeader() error {
	want := `hx-headers="{&#34;X-DSH-Token&#34;:&#34;form-p1&#34;,&#34;X-Dsh-Tab&#34;:&#34;tab-golden&#34;}"`
	if strings.Count(s.body, want) != 1 {
		return fmt.Errorf("GET / (%s) does not carry X-Dsh-Tab and its form token in hx-headers once:\n%s", s.lang, s.body)
	}
	return nil
}

// --- Scenario: SafeHTML cannot be forged ---

func (s *rpsState) goLoad(patterns ...string) ([]archtest.Loaded, error) {
	tool, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("the go tool is required: %w", err)
	}
	cmd := exec.Command(tool, append([]string{"list", "-export", "-deps", "-json"}, patterns...)...)
	cmd.Dir = s.module
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %v in %s: %w\n%s", patterns, s.module, err, stderr.String())
	}
	return archtest.ParseLoaded(bytes.NewReader(out))
}

func (s *rpsState) goToolLoadsModule() error {
	dir, err := filepath.Abs(rpsModule)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return fmt.Errorf("the harness module is not at %s: %w", dir, err)
	}
	s.module = dir
	s.pkgs, err = s.goLoad("./...")
	if err != nil {
		return err
	}
	for _, p := range s.pkgs {
		if !p.DepOnly && filepath.ToSlash(p.Dir) == filepath.ToSlash(filepath.Join(dir, "internal", "ui")) {
			return nil
		}
	}
	return errors.New("the load holds no internal/ui package")
}

func (s *rpsState) rule2OverTree() error {
	var err error
	s.found, err = archtest.SafeHTMLForgeries(s.module, s.pkgs)
	return err
}

func (s *rpsState) noForgeryInTree() error {
	if len(s.found) != 0 {
		return fmt.Errorf("rule 2 reports %d forgeries in the tree:\n%s", len(s.found), strings.Join(s.found, "\n"))
	}
	return nil
}

func (s *rpsState) rule2OverSeeded() error {
	s.seedBase = filepath.Join(s.module, "internal", "archtest", "testdata", "safehtml")
	pkgs, err := s.goLoad("./internal/archtest/testdata/safehtml/...")
	if err != nil {
		return err
	}
	s.found, err = archtest.SafeHTMLForgeries(s.seedBase, pkgs)
	if err != nil {
		return err
	}
	if _, err := archtest.SafeHTMLForgeries(s.seedBase, nil); err == nil {
		return errors.New("rule 2 passed a load with no package")
	}
	return nil
}

func (s *rpsState) navFails() error {
	for _, f := range s.found {
		if strings.HasPrefix(f, "internal/ui/nav/nav.go:") && strings.Contains(f, "html/template.HTML") {
			return nil
		}
	}
	return fmt.Errorf("the internal/ui/nav conversion is not reported:\n%s", strings.Join(s.found, "\n"))
}

func (s *rpsState) seededExactly() error {
	want := map[string]bool{}
	err := fs.WalkDir(os.DirFS(s.seedBase), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		b, err := os.ReadFile(filepath.Join(s.seedBase, filepath.FromSlash(p)))
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "// seeded:") {
				want[fmt.Sprintf("%s:%d", p, i+1)] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(want) == 0 {
		return errors.New("the seeded fixture marks no line")
	}
	got := map[string]bool{}
	for _, f := range s.found {
		parts := strings.SplitN(f, ":", 3)
		if len(parts) < 3 {
			return fmt.Errorf("finding %q has no position", f)
		}
		got[parts[0]+":"+parts[1]] = true
	}
	var errs []error
	for line := range want {
		if !got[line] {
			errs = append(errs, fmt.Errorf("%s is seeded but not reported", line))
		}
	}
	for line := range got {
		if !want[line] {
			errs = append(errs, fmt.Errorf("%s is reported but not seeded", line))
		}
	}
	return errors.Join(errs...)
}

func (s *rpsState) ownerNotReported() error {
	for _, f := range s.found {
		if strings.HasPrefix(f, "internal/ui/ui.go:") || strings.Contains(f, "_test.go:") {
			return fmt.Errorf("rule 2 reports the owner or a test file: %s", f)
		}
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_ui_root_contract_and_page_shell(ctx *godog.ScenarioContext) {
	s := &rpsState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^a view whose template fails halfway$`, s.aFailingView)
	ctx.Step(`^ui\.Render writes the view to a recorder$`, s.renderToRecorder)
	ctx.Step(`^the recorder body is empty$`, s.bodyEmpty)
	ctx.Step(`^the render error names the failure$`, s.errorNamesFailure)
	ctx.Step(`^a Page route answering that view is requested as JSON$`, s.requestFailingPage)
	ctx.Step(`^a Problem "([^"]*)" with status (\d+) is returned instead$`, s.problemReturned)
	ctx.Step(`^the response holds none of the view's partial markup$`, s.noPartialMarkup)

	ctx.Step(`^the session routes behind the page shell for the owner$`, s.sessionRoutesBehindShell)
	ctx.Step(`^the owner requests GET / in "([^"]*)"$`, s.ownerGetsRoot)
	ctx.Step(`^the page equals the committed golden "([^"]*)"$`, s.equalsGolden)
	ctx.Step(`^the page contains every landmark exactly once$`, s.everyLandmarkOnce)
	ctx.Step(`^the page has no inline script or style$`, s.noInlineScript)
	ctx.Step(`^the page carries its form token and X-Dsh-Tab in hx-headers$`, s.carriesTabHeader)

	ctx.Step(`^the go tool loads the harness module with export data$`, s.goToolLoadsModule)
	ctx.Step(`^archtest rule 2 runs over the tree$`, s.rule2OverTree)
	ctx.Step(`^no package outside internal/ui converts a string to SafeHTML or template\.HTML$`, s.noForgeryInTree)
	ctx.Step(`^archtest rule 2 runs over the seeded fixture tree$`, s.rule2OverSeeded)
	ctx.Step(`^the seeded conversion in internal/ui/nav fails rule 2$`, s.navFails)
	ctx.Step(`^every seeded line is reported and nothing else$`, s.seededExactly)
	ctx.Step(`^nothing in internal/ui itself is reported$`, s.ownerNotReported)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_ui_root_contract_and_page_shell(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_ui_root_contract_and_page_shell,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_ui_root_contract_and_page_shell.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
