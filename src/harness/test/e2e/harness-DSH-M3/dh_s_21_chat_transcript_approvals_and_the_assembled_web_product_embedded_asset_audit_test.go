//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_embedded_asset_audit.feature:
// C84, ui/product -- the embedded asset audit (Stage 4.11; TC-14a).
// Proof: in-process. The tree is the real embedded ui/assets embed.FS with its
// real manifest; the pages are drawn by the real web routes with ui.shell,
// ui.theme and ui.brand loaded, a seeded session page, a framed island's frame
// document and every kit icon, in every language. The manifest, a Go value
// beside the embed.FS, is counted in the budget by product.Audit itself
// (product.ManifestBytes, cross-checked against an independent JSON encoding),
// and the budget boundary is driven through product.Audit at 2,097,152 and
// 2,097,153 bytes. No body may contain https://, nor an http:// other than an
// xmlns declaration of the SVG, XLink or XHTML namespace; edited copies of the
// tree prove product.Audit accepts those three and rejects any other. The stray
// scenario audits a committed fixture embed.FS. Nothing is skipped.

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"slices"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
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
	if err := use(keys.Component, cordis.None{}); err != nil {
		return fmt.Errorf("ui.keys: %w", err)
	}
	if err := use(menu.Component, cordis.None{}); err != nil {
		return fmt.Errorf("ui.menu: %w", err)
	}
	if err := apply("island", func(ctx *cordis.Context) error {
		sh, err := shell.Key.Get(ctx)
		if err != nil {
			return err
		}
		// The dictation island, which x.voice-input registers.
		if err := sh.AddIsland(ctx, voiceinput.Island()); err != nil {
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
	// A web app manifest a drawn page links (<link rel="manifest">) makes the
	// browser load its icons, by addresses relative to the manifest's own; an
	// icon no row names fails here rather than passing unreferenced.
	for _, r := range s.rows {
		if !referenced[r.Path] || path.Ext(r.Path) != ".webmanifest" {
			continue
		}
		var m struct {
			Icons []struct {
				Src string `json:"src"`
			} `json:"icons"`
		}
		if err := json.Unmarshal(files[r.Path], &m); err != nil {
			return fmt.Errorf("web app manifest %s: %w", r.Path, err)
		}
		if len(m.Icons) == 0 {
			return fmt.Errorf("web app manifest %s names no icons", r.Path)
		}
		for _, icon := range m.Icons {
			p, ok := byURL[path.Join(path.Dir(r.URL()), icon.Src)]
			if !ok {
				return fmt.Errorf("web app manifest %s loads %s, which no manifest row names", r.Path, icon.Src)
			}
			referenced[p] = true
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

// noExternalURL tokenizes each embedded body: an .svg as XML, where only the
// value of a real namespace attribute (xmlns, or xmlns:prefix) that is one of
// the table's namespaces may hold plain; any other attribute, text, comment,
// processing instruction or directive, and every non-XML body, may hold
// neither secure nor plain. The table must be exactly product.NamespaceURIs.
// Every .svg is tokenized, never pre-screened on its raw bytes: the decoder
// resolves character references (https&#58;//...) in attributes and text, as
// browsers do, so a URL spelled only with references is still found.
func (s *eaaState) noExternalURL(secure, plain string, tbl *godog.Table) error {
	var uris []string
	for _, r := range tbl.Rows[1:] {
		uris = append(uris, r.Cells[0].Value)
	}
	if !slices.Equal(uris, product.NamespaceURIs) {
		return fmt.Errorf("product.NamespaceURIs = %q, want %q", product.NamespaceURIs, uris)
	}
	holds := func(v string) bool { return strings.Contains(v, secure) || strings.Contains(v, plain) }
	files, err := s.files()
	if err != nil {
		return err
	}
	declared := 0
	for p, body := range files {
		if !strings.HasSuffix(p, ".svg") {
			if holds(string(body)) {
				return fmt.Errorf("%s, not an XML body, holds %q or %q", p, secure, plain)
			}
			continue
		}
		dec := xml.NewDecoder(bytes.NewReader(body))
		for {
			tok, err := dec.RawToken()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("%s: %v", p, err)
			}
			var where string
			switch t := tok.(type) {
			case xml.StartElement:
				for _, a := range t.Attr {
					isNS := (a.Name.Space == "" && a.Name.Local == "xmlns") || a.Name.Space == "xmlns"
					switch {
					case !holds(a.Value):
					case isNS && slices.Contains(uris, a.Value):
						declared++
					default:
						return fmt.Errorf("%s: attribute %s:%s=%q is not an allowed namespace declaration", p, a.Name.Space, a.Name.Local, a.Value)
					}
				}
			case xml.CharData:
				where = string(t)
			case xml.Comment:
				where = string(t)
			case xml.ProcInst:
				where = string(t.Inst)
			case xml.Directive:
				where = string(t)
			}
			if holds(where) {
				return fmt.Errorf("%s: %q holds an external URL outside a namespace declaration", p, where)
			}
		}
	}
	if declared == 0 {
		return errors.New("no namespace declaration was found, so the allowance is unexercised")
	}
	return nil
}

// auditEdited copies the tree with attrs added to name's root element, after
// its "<svg", recomputes name's manifest row, points the pages at its new
// address and runs product.Audit over the copy.
func (s *eaaState) auditEdited(name, attrs string) error { return s.auditCopy(name, attrs, false) }

// auditInside is auditEdited with markup added just inside name's root, after
// its start tag's ">".
func (s *eaaState) auditInside(name, markup string) error { return s.auditCopy(name, markup, true) }

func (s *eaaState) auditCopy(name, attrs string, inside bool) error {
	files, err := s.files()
	if err != nil {
		return err
	}
	body, ok := files[name]
	if !ok || !bytes.HasPrefix(body, []byte("<svg")) {
		return fmt.Errorf("%s is not an embedded file whose body starts with <svg", name)
	}
	at := len("<svg")
	if inside {
		at = bytes.IndexByte(body, '>') + 1
	}
	edited := append(append(append([]byte(nil), body[:at]...), attrs...), body[at:]...)
	copied := fstest.MapFS{}
	for p, b := range files {
		copied[p] = &fstest.MapFile{Data: b}
	}
	copied[name] = &fstest.MapFile{Data: edited}
	rows := append([]assets.Row(nil), s.rows...)
	var from, to string
	for i, r := range rows {
		if r.Path == name {
			from = r.URL()
			rows[i].Hash, rows[i].Bytes = assets.Sum(edited), int64(len(edited))
			to = rows[i].URL()
		}
	}
	if from == "" {
		return fmt.Errorf("%s has no manifest row", name)
	}
	pages := make([]string, len(s.pages))
	moved := false
	for i, p := range s.pages {
		pages[i] = strings.ReplaceAll(p, from, to)
		moved = moved || pages[i] != p
	}
	if !moved {
		return fmt.Errorf("no drawn page loads %s", from)
	}
	s.err, s.ran = product.Audit(copied, rows, pages...), true
	return nil
}

func (s *eaaState) failsNamingAlone(msg string) error {
	if err := s.failsNaming(msg); err != nil {
		return err
	}
	if strings.Contains(s.err.Error(), "\n") {
		return fmt.Errorf("audit reported more than %q: %v", msg, s.err)
	}
	return nil
}

// svgStillNamespaced decodes every embedded .svg as XML and requires its root
// to be in the SVG namespace: the declaration the audit allows is the one
// each file needs to stay a standalone SVG document.
func (s *eaaState) svgStillNamespaced(ns string) error {
	files, err := s.files()
	if err != nil {
		return err
	}
	n := 0
	for p, body := range files {
		if !strings.HasSuffix(p, ".svg") {
			continue
		}
		n++
		dec := xml.NewDecoder(bytes.NewReader(body))
		for {
			tok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%s: no root element: %v", p, err)
			}
			if el, ok := tok.(xml.StartElement); ok {
				if el.Name.Local != "svg" || el.Name.Space != ns {
					return fmt.Errorf("%s: root is {%s}%s, want {%s}svg", p, el.Name.Space, el.Name.Local, ns)
				}
				break
			}
		}
	}
	if n == 0 {
		return errors.New("no .svg file is embedded")
	}
	return nil
}

// manifestBytes is the manifest as shipped data, encoded here independently
// of the product: the JSON of its rows. It must agree with
// product.ManifestBytes, which product.Audit adds to the tree's size.
func (s *eaaState) manifestBytes(rows []assets.Row) (int64, error) {
	b, err := json.Marshal(rows)
	if err != nil {
		return 0, err
	}
	m, err := product.ManifestBytes(rows)
	if err != nil {
		return 0, err
	}
	if m != int64(len(b)) {
		return 0, fmt.Errorf("product.ManifestBytes = %d, JSON of the rows = %d", m, len(b))
	}
	return m, nil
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
	licences := 0
	for p, b := range files {
		sum += int64(len(b))
		if eaaIsLicence(p) {
			licences++
		}
	}
	if licences == 0 {
		return errors.New("no licence file is embedded, so licences are not counted")
	}
	got, err := product.Size(s.tree)
	if err != nil {
		return err
	}
	if got != sum {
		return fmt.Errorf("product.Size = %d, summed file bytes = %d", got, sum)
	}
	m, err := s.manifestBytes(s.rows)
	if err != nil {
		return err
	}
	if sum+m > limit {
		return fmt.Errorf("files %d + manifest %d = %d bytes, over %d", sum, m, sum+m, limit)
	}
	s.t.Logf("embedded tree: files %d (%d licence) + manifest %d = %d bytes of %d", sum, licences, m, sum+m, limit)
	return nil
}

// auditPadded copies the tree with pad.bin, adds pad.bin's row and a page that
// loads it, sized so the files and the manifest total want bytes, and runs
// product.Audit over the copy. The pad's row holds its length, so its length
// and the manifest's settle together.
func (s *eaaState) auditPadded(want int64) error {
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
	var n int64
	for range 8 {
		pad := make([]byte, n)
		row := assets.Row{Path: "pad.bin", Hash: assets.Sum(pad), Bytes: n, Source: "dsh", Version: "1", Licence: "MIT"}
		rows := append(append([]assets.Row(nil), s.rows...), row)
		m, err := s.manifestBytes(rows)
		if err != nil {
			return err
		}
		if size+n+m == want {
			padded["pad.bin"] = &fstest.MapFile{Data: pad}
			if got, err := product.Size(padded); err != nil || got+m != want {
				return fmt.Errorf("padded copy = %d + %d manifest, %v; want %d", got, m, err, want)
			}
			pages := append(append([]string(nil), s.pages...), `<link rel="preload" href="`+row.URL()+`">`)
			s.err, s.ran = product.Audit(padded, rows, pages...), true
			return nil
		}
		n = want - size - m
		if n < 0 {
			return fmt.Errorf("tree and manifest are already over %d bytes", want)
		}
	}
	return fmt.Errorf("no pad reaches %d bytes", want)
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
	ctx.Step(`^no embedded file body contains "([^"]*)", nor "([^"]*)" outside an xmlns declaration of one of these namespaces:$`, s.noExternalURL)
	ctx.Step(`^every embedded \.svg still decodes with its root in the namespace "([^"]*)"$`, s.svgStillNamespaced)
	ctx.Step(`^the summed uncompressed size of every embedded regular file, licences included, plus the manifest is at most (\d+) bytes$`, s.sizeAtMost)
	ctx.Step(`^a test-only fstest\.MapFS copy whose files and manifest total (\d+) bytes is audited$`, s.auditPadded)
	ctx.Step(`^the audit fails with the over-budget error alone$`, s.failsOverBudgetAlone)
	ctx.Step("^a copy of the tree whose \"([^\"]*)\" root also declares `([^`]*)` is audited$", s.auditEdited)
	ctx.Step(`^the audit fails naming "([^"]*)" alone$`, s.failsNamingAlone)
	ctx.Step("^a copy of the tree whose \"([^\"]*)\" root also holds `([^`]*)` is audited$", s.auditInside)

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
