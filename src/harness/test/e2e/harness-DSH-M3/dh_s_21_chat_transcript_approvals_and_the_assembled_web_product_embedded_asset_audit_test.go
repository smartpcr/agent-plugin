//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit.feature:
// C84, ui/product -- the embedded asset audit (Stage 4.11; TC-14a).
// Proof: in-process. The tree is the real embedded ui/assets embed.FS with its
// real manifest; the pages are drawn by the real web routes with ui.shell,
// ui.theme and ui.brand loaded, a seeded session page, a framed island's frame
// document and every kit icon, in every language. The stray scenario audits a
// committed fixture embed.FS. No service is needed and nothing is skipped.

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/brand"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

//go:embed testdata/embedded_asset_audit/stray
var eaaStray embed.FS

// eaaOuterT is the suite's *testing.T: testkit.Tree needs a testing.TB, which
// godog's step context does not provide.
var eaaOuterT *testing.T

const (
	eaaBudget    = 2_097_152
	eaaSession   = "s1"
	eaaFramedTag = "dsh-e2e-audit"
)

type eaaOwner struct{}

func (eaaOwner) ID() string                  { return "p1" }
func (eaaOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (eaaOwner) Context() context.Context    { return context.Background() }
func (eaaOwner) FormToken() string           { return "form-p1" }

type eaaState struct {
	t     *testing.T
	tree  fs.FS
	rows  []assets.Row
	pages []string
	err   error
	ran   bool
}

func eaaProvided[T any](_ T, err error) error { return err }

func (s *eaaState) embeddedTree() error {
	s.tree, s.rows = assets.Files(), assets.Manifest()
	if len(s.rows) == 0 {
		return errors.New("the embedded manifest has no rows")
	}
	return nil
}

func eaaSeed(root *cordis.Context, st *memstore.Store) error {
	ctx := context.Background()
	cwd, err := os.MkdirTemp("", "dsh-e2e-audit-")
	if err != nil {
		return err
	}
	eaaOuterT.Cleanup(func() { _ = os.RemoveAll(cwd) })
	h, err := session.NewService(root, st, session.Config{}).Create(ctx, nil,
		session.CreateOptions{Header: session.Header{ID: eaaSession, Cwd: cwd}})
	if err != nil {
		return err
	}
	um, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello"))
	if err != nil {
		return err
	}
	ud, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: um})
	if err != nil {
		return err
	}
	am, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock("hi"))
	if err != nil {
		return err
	}
	ad, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: am})
	if err != nil {
		return err
	}
	for _, d := range []event.Draft{ud, ad} {
		if _, err := h.Append(ctx, d); err != nil {
			return err
		}
	}
	return h.Close(ctx)
}

// drawPages draws every page the product serves over the tree: home, a seeded
// session's page with its transcript, a framed island's frame document and
// each kit icon, in every language.
func (s *eaaState) drawPages() error {
	st := memstore.New()
	q := query.New(st)
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return eaaOwner{}, true }})
	root := testkit.Tree(s.t)
	if err := eaaSeed(root, st); err != nil {
		return fmt.Errorf("seed session: %w", err)
	}
	apply := func(name string, fn func(*cordis.Context) error, inject ...string) error {
		f, err := root.Apply(name, fn, inject...)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	use := func(c *cordis.Component, cfg any) error {
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
		}
		return err
	}
	if err := apply("deps", func(ctx *cordis.Context) error {
		for _, err := range []error{
			eaaProvided(web.Key.Provide(ctx, routes)),
			eaaProvided(access.Key.Provide(ctx, access.NewService(ctx))),
			eaaProvided(stream.Key.Provide(ctx, stream.New())),
			eaaProvided(prefs.Key.Provide(ctx, prefs.NewMemory())),
		} {
			if err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	}); err != nil {
		return err
	}
	if err := use(shell.Component, cordis.None{}); err != nil {
		return fmt.Errorf("ui.shell: %w", err)
	}
	if err := use(theme.Component, theme.Config{}); err != nil {
		return fmt.Errorf("ui.theme: %w", err)
	}
	if err := use(brand.Component, brand.Config{}); err != nil {
		return fmt.Errorf("ui.brand: %w", err)
	}
	if err := apply("island", func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		return sh.AddIsland(ctx, shell.Island{Tag: eaaFramedTag, Module: shell.AssetModule(assets.Frame),
			Policy: web.FramePolicy{"worker-src blob:"},
			Fallback: func(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) {
				return ui.SafeHTML{}, nil
			}})
	}, shell.Key.Name()); err != nil {
		return err
	}

	s.pages = nil
	for _, lang := range ui.Langs {
		for _, target := range []string{"/", "/sessions/" + eaaSession, shell.FramePath(eaaFramedTag)} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("Accept-Language", lang)
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				return fmt.Errorf("GET %s (%s) = %d %s", target, lang, rec.Code, rec.Body)
			}
			s.pages = append(s.pages, rec.Body.String())
		}
		for _, icon := range kit.Icons() {
			h, err := kit.Views.Icon.HTML(ui.Req{Lang: lang}, icon)
			if err != nil {
				return err
			}
			s.pages = append(s.pages, h.String())
		}
	}
	return nil
}

func (s *eaaState) runAudit() error {
	s.err, s.ran = product.Audit(s.tree, s.rows, s.pages...), true
	return nil
}

func (s *eaaState) auditPasses() error {
	if !s.ran {
		return errors.New("the audit has not run")
	}
	if s.err != nil {
		return fmt.Errorf("audit failed: %v", s.err)
	}
	return nil
}

func (s *eaaState) files() (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(s.tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		b, err := fs.ReadFile(s.tree, p)
		out[p] = b
		return err
	})
	return out, err
}

func (s *eaaState) oneRowEach() error {
	files, err := s.files()
	if err != nil {
		return err
	}
	byPath := map[string][]assets.Row{}
	for _, r := range s.rows {
		byPath[r.Path] = append(byPath[r.Path], r)
	}
	for p, b := range files {
		rs := byPath[p]
		if len(rs) != 1 {
			return fmt.Errorf("%s has %d manifest rows, want 1", p, len(rs))
		}
		r := rs[0]
		if r.Hash != assets.Sum(b) || r.Bytes != int64(len(b)) {
			return fmt.Errorf("%s: row hash %s/%d bytes, file %s/%d bytes", p, r.Hash, r.Bytes, assets.Sum(b), len(b))
		}
		if r.Licence == "" || r.Source == "" || r.Version == "" {
			return fmt.Errorf("%s's row names no licence, source or version", p)
		}
	}
	for p := range byPath {
		if _, ok := files[p]; !ok {
			return fmt.Errorf("manifest row %s names no embedded file", p)
		}
	}
	return nil
}

func eaaIsLicence(p string) bool { return strings.HasPrefix(strings.ToUpper(path.Base(p)), "LICENSE") }

func (s *eaaState) everyFileReferenced() error {
	files, err := s.files()
	if err != nil {
		return err
	}
	byURL := map[string]string{}
	for _, r := range s.rows {
		byURL[r.URL()] = r.Path
	}
	referenced := map[string]bool{}
	for _, page := range s.pages {
		loads, err := product.Loads(page)
		if err != nil {
			return err
		}
		for _, u := range loads {
			key, _, _ := strings.Cut(u, "#")
			key, _, _ = strings.Cut(key, "?")
			if p, ok := byURL[key]; ok {
				referenced[p] = true
			}
		}
	}
	vendoredDirs := map[string]bool{}
	for _, r := range s.rows {
		if r.Source != "dsh" && !strings.HasPrefix(r.Source, "dsh:") && !eaaIsLicence(r.Path) {
			vendoredDirs[path.Dir(r.Path)] = true
		}
	}
	if len(referenced) == 0 {
		return errors.New("no drawn page loads any embedded file")
	}
	for p := range files {
		if !referenced[p] && !(eaaIsLicence(p) && vendoredDirs[path.Dir(p)]) {
			return fmt.Errorf("%s is embedded but neither loaded by a drawn page nor a vendored licence", p)
		}
	}
	return nil
}

var eaaNamespace = regexp.MustCompile(`xmlns(?::[A-Za-z][\w.-]*)?="http://www\.w3\.org/[0-9]{4}/[\w/]+"`)

func (s *eaaState) noExternalURL(a, b string) error {
	files, err := s.files()
	if err != nil {
		return err
	}
	for p, body := range files {
		rest := eaaNamespace.ReplaceAllString(string(body), "")
		if strings.Contains(rest, a) || strings.Contains(rest, b) {
			return fmt.Errorf("%s names an external URL", p)
		}
	}
	return nil
}

func (s *eaaState) sizeAtMost(limit int64) error {
	if product.MaxEmbeddedBytes != limit {
		return fmt.Errorf("product.MaxEmbeddedBytes = %d, want %d", product.MaxEmbeddedBytes, limit)
	}
	files, err := s.files()
	if err != nil {
		return err
	}
	var sum int64
	for _, b := range files {
		sum += int64(len(b))
	}
	got, err := product.Size(s.tree)
	if err != nil {
		return err
	}
	if got != sum {
		return fmt.Errorf("product.Size = %d, summed file bytes = %d", got, sum)
	}
	if sum > limit {
		return fmt.Errorf("embedded tree is %d bytes, over %d", sum, limit)
	}
	s.t.Logf("embedded tree: %d bytes of %d", sum, limit)
	return nil
}

func (s *eaaState) paddedAudited(want int64) error {
	files, err := s.files()
	if err != nil {
		return err
	}
	padded := fstest.MapFS{}
	var size int64
	for p, b := range files {
		padded[p] = &fstest.MapFile{Data: b}
		size += int64(len(b))
	}
	if want <= size {
		return fmt.Errorf("tree is already %d bytes, cannot pad to %d", size, want)
	}
	pad := make([]byte, want-size)
	padded["pad.bin"] = &fstest.MapFile{Data: pad}
	row := assets.Row{Path: "pad.bin", Hash: assets.Sum(pad), Bytes: int64(len(pad)), Source: "dsh", Version: "1", Licence: "MIT"}
	if got, err := product.Size(padded); err != nil || got != want {
		return fmt.Errorf("padded size = %d, %v; want %d", got, err, want)
	}
	rows := append(append([]assets.Row(nil), s.rows...), row)
	pages := append(append([]string(nil), s.pages...), `<link rel="preload" href="`+row.URL()+`">`)
	s.err, s.ran = product.Audit(padded, rows, pages...), true
	return nil
}

func (s *eaaState) failsOverBudgetAlone() error {
	if !errors.Is(s.err, product.ErrOverBudget) {
		return fmt.Errorf("padded audit = %v, want %v", s.err, product.ErrOverBudget)
	}
	if strings.Contains(s.err.Error(), "\n") {
		return fmt.Errorf("padded audit reported more than the budget: %v", s.err)
	}
	return nil
}

func (s *eaaState) strayFixture(a, b string) error {
	tree, err := fs.Sub(eaaStray, "testdata/embedded_asset_audit/stray")
	if err != nil {
		return err
	}
	s.tree, s.rows = tree, nil
	files, err := s.files()
	if err != nil {
		return err
	}
	for _, name := range []string{a, b} {
		if _, ok := files[name]; !ok {
			return fmt.Errorf("fixture has no %s", name)
		}
	}
	for p, body := range files {
		s.rows = append(s.rows, assets.Row{Path: p, Hash: assets.Sum(body), Bytes: int64(len(body)), Source: "dsh", Version: "1", Licence: "MIT"})
	}
	return nil
}

func (s *eaaState) scriptFor(name string) (string, error) {
	for _, r := range s.rows {
		if r.Path == name {
			return `<script src="` + r.URL() + `"></script>`, nil
		}
	}
	return "", fmt.Errorf("no row for %s", name)
}

func (s *eaaState) pageLoadsOnly(name string) error {
	p, err := s.scriptFor(name)
	s.pages = []string{p}
	return err
}

func (s *eaaState) failsNaming(name string) error {
	if s.err == nil {
		return fmt.Errorf("audit passed, want a failure naming %s", name)
	}
	if !strings.Contains(s.err.Error(), name) {
		return fmt.Errorf("audit = %v, want it to name %s", s.err, name)
	}
	return nil
}

func (s *eaaState) failureOmits(name string) error {
	if s.err != nil && strings.Contains(s.err.Error(), name) {
		return fmt.Errorf("audit = %v, should not name %s", s.err, name)
	}
	return nil
}

func (s *eaaState) alsoLoadsAndReruns(name string) error {
	p, err := s.scriptFor(name)
	if err != nil {
		return err
	}
	s.pages = append(s.pages, p)
	return s.runAudit()
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit(ctx *godog.ScenarioContext) {
	s := &eaaState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if eaaOuterT == nil {
			return c, errors.New("run through TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit")
		}
		*s = eaaState{t: eaaOuterT}
		return c, nil
	})

	ctx.Step(`^the embedded ui/assets tree and its manifest$`, s.embeddedTree)
	ctx.Step(`^the pages the product draws over it in every language$`, s.drawPages)
	ctx.Step(`^the audit runs$`, s.runAudit)
	ctx.Step(`^the audit passes$`, s.auditPasses)
	ctx.Step(`^every embedded file has exactly one manifest row with a matching hash and a licence$`, s.oneRowEach)
	ctx.Step(`^every embedded file is loaded by a drawn page or is a vendored file's licence$`, s.everyFileReferenced)
	ctx.Step(`^no embedded file body contains "([^"]*)" or "([^"]*)" outside an XML namespace$`, s.noExternalURL)
	ctx.Step(`^the summed uncompressed size of every embedded regular file is at most (\d+) bytes$`, s.sizeAtMost)
	ctx.Step(`^a test-only fstest\.MapFS copy of the tree padded to (\d+) bytes is audited$`, s.paddedAudited)
	ctx.Step(`^the audit fails with the over-budget error alone$`, s.failsOverBudgetAlone)

	ctx.Step(`^a fixture embed\.FS holding "([^"]*)" and an unreferenced "([^"]*)", each with a manifest row$`, s.strayFixture)
	ctx.Step(`^a page that loads only "([^"]*)"$`, s.pageLoadsOnly)
	ctx.Step(`^the audit fails naming "([^"]*)"$`, s.failsNaming)
	ctx.Step(`^the failure does not name "([^"]*)"$`, s.failureOmits)
	ctx.Step(`^a page that also loads "([^"]*)" is drawn and the audit runs again$`, s.alsoLoadsAndReruns)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit(t *testing.T) {
	eaaOuterT = t
	t.Cleanup(func() { eaaOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("embedded asset audit scenarios failed")
	}
}
