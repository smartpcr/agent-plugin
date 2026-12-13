package tools_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

type dirs struct{ root string }

func (d dirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d dirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d dirs) Path() (string, error) { return d.root, nil }
func (d dirs) Root() (string, error) { return d.root, nil }

// view is a step view resolved for one model route.
type view struct{ route vocab.RouteID }

func (v view) Target() htools.Target {
	return htools.Target{Model: agent.ModelSelection{Route: v.route}}
}
func (view) Tools() []*htools.Declaration                               { return nil }
func (view) Lookup(string) (*htools.Declaration, bool)                  { return nil, false }
func (view) Release()                                                   {}
func (view) Append(context.Context, event.Draft) (event.Receipt, error) { return event.Receipt{}, nil }
func (view) Flush(context.Context) (event.Offset, error)                { return 0, nil }

func run(route vocab.RouteID) htools.Run {
	r := htools.Run{CallID: "c1", Agent: agent.Ref{Session: "s1"}}
	return r.WithDisclosure(view{route}, view{route})
}

// loaded is a history in which the skill tool loaded name.
func loaded(t *testing.T, name string) []vocab.Message {
	t.Helper()
	use, err := vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock("k1", "skill", json.RawMessage(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	text := `<skill_content name="` + name + `" class="user" provider="embedded" digest="sha256:1">` + "\nbody"
	res, err := vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("k1", false, vocab.Part{Text: &vocab.Text{Text: text}}))
	if err != nil {
		t.Fatal(err)
	}
	return []vocab.Message{use, res}
}

// rig is the tools over a workspace, an attachment store, a catalogue with an
// image model and a text model, and svc as the office service (nil: none).
type rig struct {
	ws  string
	set *officetools.Set
}

func newRig(t *testing.T, svc office.Service) rig {
	t.Helper()
	return newRigWith(t, svc, office.ImageLimits{})
}

// newRigWith is newRig with office_render's configured image limits.
func newRigWith(t *testing.T, svc office.Service, lim office.ImageLimits) rig {
	t.Helper()
	ws := t.TempDir()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	att, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := llm.NewCatalogue("v/eyes",
		llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}},
		llm.Entry{ID: "v/tiny", Route: "v", Model: "tiny", Wire: llm.WireOpenAIChat, DisplayName: "Tiny", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 1, MaxBytes: 1 << 20, MaxEdge: 16}},
		llm.Entry{ID: "v/text", Route: "v", Model: "text", Wire: llm.WireOpenAIChat, DisplayName: "Text", ContextWindow: 1000})
	if err != nil {
		t.Fatal(err)
	}
	wd := dirs{ws}
	o := ops.New(cordis.New(), local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	return rig{ws: ws, set: officetools.New(officetools.Options{
		Ops:       o,
		Service:   func() (office.Service, bool) { return svc, svc != nil },
		Store:     func() (*attachments.Store, bool) { return att, true },
		Catalogue: func() *llm.Catalogue { return cat },
		Limits:    lim,
	})}
}

// service is office.service over an engine at path (the fake, or a path that
// does not exist).
func service(t *testing.T, path string, env []string, publish func(office.Status)) office.Service {
	t.Helper()
	return serviceWith(t, soffice.Config{Path: path}, env, publish)
}

// serviceWith is service with the engine's configuration.
func serviceWith(t *testing.T, cfg soffice.Config, env []string, publish func(office.Status)) office.Service {
	t.Helper()
	e, err := soffice.New(soffice.Options{Config: cfg, Env: subprocess.Env(env), Home: t.TempDir(), Locations: []string{}, Publish: publish,
		LookPath: func(string, subprocess.Env) (string, error) { return "", errors.New("not on PATH") },
		Plan:     soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff)})
	if err != nil {
		t.Fatal(err)
	}
	r, err := raster.New(raster.Options{Exporter: e})
	if err != nil {
		t.Fatal(err)
	}
	s, err := core.New(core.Options{Engine: e, Dir: t.TempDir(), Rasterizer: r})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func docx(t *testing.T, path string) {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("word/document.xml")
	w.Write([]byte("<w:document/>"))
	zw.Close()
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// office.active: the tools are declared once the session loaded an Office skill.
func TestToolsActivateAfterAnOfficeSkillLoads(t *testing.T) {
	var names []string
	set := officetools.New(officetools.Options{Loaded: func(context.Context, session.ID) ([]string, error) { return names, nil }})
	ds := set.Declarations()
	if len(ds) != 3 || ds[0].Name() != officetools.RenderName || ds[1].Name() != officetools.ConvertName || ds[2].Name() != officetools.RecalculateName {
		t.Fatalf("declarations = %v", ds)
	}
	target := htools.Target{Agent: agent.Ref{Session: "s1"}}
	for _, c := range []struct {
		names []string
		want  bool
	}{{nil, false}, {[]string{"pdf"}, false}, {[]string{"pdf", "office-xlsx"}, true}} {
		names = c.names
		for _, d := range ds {
			if ok, err := d.Active(target); err != nil || ok != c.want {
				t.Errorf("%s active = %v, %v; want %v", d.Name(), ok, err, c.want)
			}
		}
	}
	if ok, _ := officetools.New(officetools.Options{}).Active(target); ok {
		t.Error("with no office.active fold the tools are active")
	}
}

// Scenario: missing LibreOffice through a tool (M4-C-17, DH-T-LIBREOFFICEKIT-3).
func TestToolsWithoutLibreOffice(t *testing.T) {
	var published []office.Status
	for name, svc := range map[string]office.Service{
		"no office.service": nil,
		"not installed":     service(t, filepath.Join(t.TempDir(), "soffice"), nil, func(s office.Status) { published = append(published, s) }),
	} {
		r := newRig(t, svc)
		docx(t, filepath.Join(r.ws, "a.docx"))
		_, err := r.set.Convert(t.Context(), officetools.ConvertIn{Input: "a.docx", Format: "pdf", Output: "a.pdf"}, run("v/eyes"))
		if herr.Kind(err) != office.ReasonUnavailable || !strings.Contains(err.Error(), "do not substitute another converter") {
			t.Errorf("%s: office_convert = %v, want %s", name, err, office.ReasonUnavailable)
		}
		_, err = r.set.Render(t.Context(), officetools.RenderIn{Input: "a.docx"}, run("v/eyes"))
		if herr.Kind(err) != office.ReasonUnavailable {
			t.Errorf("%s: office_render = %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(r.ws, "a.pdf")); !os.IsNotExist(err) {
			t.Errorf("%s: an output was written: %v", name, err)
		}
	}
	if len(published) == 0 || published[len(published)-1].State != office.StateMissing {
		t.Fatalf("published %+v, want state missing", published)
	}
}

// Known limit 47.13 (DH-S-47): with PATH injected as a directory holding no
// soffice, and no configured path or install location, every document tool
// reports office/unavailable naming the missing program.
func TestDocumentToolsNameTheMissingProgram(t *testing.T) {
	env := []string{"PATH=" + t.TempDir()}
	e, err := soffice.New(soffice.Options{Env: subprocess.Env(env), Home: t.TempDir(), Locations: []string{},
		Plan: soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff)})
	if err != nil {
		t.Fatal(err)
	}
	rz, err := raster.New(raster.Options{Exporter: e})
	if err != nil {
		t.Fatal(err)
	}
	s, err := core.New(core.Options{Engine: e, Dir: t.TempDir(), Rasterizer: rz})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r := newRig(t, s)
	docx(t, filepath.Join(r.ws, "a.docx"))
	docx(t, filepath.Join(r.ws, "a.xlsx"))
	for tool, call := range map[string]func() error{
		officetools.RenderName: func() error {
			_, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "a.docx"}, run("v/eyes"))
			return err
		},
		officetools.ConvertName: func() error {
			_, err := r.set.Convert(t.Context(), officetools.ConvertIn{Input: "a.docx", Format: "pdf", Output: "a.pdf"}, run("v/eyes"))
			return err
		},
		officetools.RecalculateName: func() error {
			_, err := r.set.Recalculate(t.Context(), officetools.RecalculateIn{Input: "a.xlsx", Format: "xlsx", Output: "b.xlsx"}, run("v/eyes"))
			return err
		},
	} {
		err := call()
		if herr.Kind(err) != office.ReasonUnavailable || !strings.Contains(err.Error(), "searched "+soffice.Program+" on PATH") {
			t.Errorf("%s = %v, want %s naming %s", tool, err, office.ReasonUnavailable, soffice.Program)
		}
	}
}

func TestConvertAndRecalculateWriteThroughTheWorkspace(t *testing.T) {
	bin := fakesoffice.Build(t)
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	r := newRig(t, service(t, bin, fo.Env(), nil))
	docx(t, filepath.Join(r.ws, "a.docx"))
	in := officetools.ConvertIn{Input: "a.docx", Format: "PDF", Output: filepath.Join("out", "a.pdf")}
	text, err := r.set.Convert(t.Context(), in, run("v/text"))
	if err != nil || !strings.Contains(text, "pdf") || !strings.Contains(text, "Engine: LibreOffice") {
		t.Fatalf("office_convert = %q, %v", text, err)
	}
	if b, err := os.ReadFile(filepath.Join(r.ws, "out", "a.pdf")); err != nil || !bytes.HasPrefix(b, []byte("%PDF")) {
		t.Fatalf("output: %v", err)
	}
	if _, err := r.set.Convert(t.Context(), in, run("v/text")); err == nil {
		t.Fatal("an existing output was replaced without overwrite")
	}
	in.Overwrite = true
	if _, err := r.set.Convert(t.Context(), in, run("v/text")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	for _, bad := range []officetools.ConvertIn{
		{Input: "a.docx", Format: "exe", Output: "x"},
		{Input: "a.docx", Format: "pdf", Sheet: "1", Output: "x"},
		{Input: "missing.docx", Format: "pdf", Output: "x"},
	} {
		if _, err := r.set.Convert(t.Context(), bad, run("v/text")); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	if _, err := r.set.Recalculate(t.Context(), officetools.RecalculateIn{Input: "a.docx", Format: "pdf", Output: "b.pdf"}, run("v/text")); herr.Kind(err) != office.ReasonUnsupportedFormat {
		t.Errorf("office_recalculate to pdf = %v", err)
	}
}

func TestRenderReturnsPageImages(t *testing.T) {
	bin := fakesoffice.Build(t)
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	r := newRig(t, service(t, bin, fo.Env(), nil))
	b, err := os.ReadFile(filepath.Join("..", "raster", "testdata", "three-pages.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.ws, "doc.pdf"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "doc.pdf", Pages: "3,1", DPI: 24, SaveDir: "pages"}, run("v/eyes"))
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	images := 0
	for _, p := range c.Parts {
		switch {
		case p.Image != nil:
			images++
		case p.Text != nil:
			labels = append(labels, p.Text.Text)
		}
	}
	if images != 2 || len(labels) != 3 || !strings.HasPrefix(labels[0], "Rendered 2 of 3 page(s)") || !strings.HasPrefix(labels[1], "Page 3 ") {
		t.Fatalf("parts: %d images, labels %q", images, labels)
	}
	if _, err := os.Stat(filepath.Join(r.ws, "pages", "doc-page-1.png")); err != nil {
		t.Fatalf("save_dir: %v", err)
	}

	for name, c := range map[string]struct {
		in    officetools.RenderIn
		route vocab.RouteID
		want  herr.Reason
	}{
		"text model":      {officetools.RenderIn{Input: "doc.pdf"}, "v/text", office.ReasonNoImageInput},
		"range of a pdf":  {officetools.RenderIn{Input: "doc.pdf", Range: "A1:B2"}, "v/eyes", office.ReasonUnsupportedFormat},
		"range and pages": {officetools.RenderIn{Input: "doc.pdf", Range: "A1:B2", Pages: "1"}, "v/eyes", office.ReasonInvalidRequest},
		"range no cell":   {officetools.RenderIn{Input: "doc.pdf", Range: "Data!B0"}, "v/eyes", office.ReasonRange},
		"dpi":             {officetools.RenderIn{Input: "doc.pdf", DPI: 601}, "v/eyes", office.ReasonInvalidRequest},
		"pages":           {officetools.RenderIn{Input: "doc.pdf", Pages: "2-1"}, "v/eyes", office.ReasonInvalidRequest},
	} {
		if _, err := r.set.Render(t.Context(), c.in, run(c.route)); herr.Kind(err) != c.want {
			t.Errorf("%s: office_render = %v, want %s", name, err, c.want)
		}
	}
}

func TestParsePages(t *testing.T) {
	got, err := officetools.ParsePages(" 1-3, 7 ")
	if err != nil || len(got) != 4 || got[2] != 3 || got[3] != 7 {
		t.Fatalf("ParsePages = %v, %v", got, err)
	}
	for _, bad := range []string{"0", "a", "3-1", "1-", "1-5000"} {
		if _, err := officetools.ParsePages(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	// The largest int neither overflows the count nor the expansion.
	maxInt := strconv.Itoa(math.MaxInt)
	if got, err := officetools.ParsePages(maxInt); err != nil || len(got) != 1 || got[0] != math.MaxInt {
		t.Errorf("%s = %v, %v", maxInt, got, err)
	}
	if got, err := officetools.ParsePages(strconv.Itoa(math.MaxInt-1) + "-" + maxInt); err != nil || len(got) != 2 || got[1] != math.MaxInt {
		t.Errorf("the last two ints = %v, %v", got, err)
	}
	for _, big := range []string{"1-" + maxInt, "1-999," + strconv.Itoa(math.MaxInt-1) + "-" + maxInt} {
		if _, err := officetools.ParsePages(big); herr.Kind(err) != office.ReasonOutputTooLarge {
			t.Errorf("%q = %v, want %s", big, err, office.ReasonOutputTooLarge)
		}
	}
}

// pdfRig is a rig over the fake LibreOffice with the three-page PDF as
// doc.pdf, and the fake's record.
func pdfRig(t *testing.T, lim office.ImageLimits) (rig, string) {
	t.Helper()
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	r := newRigWith(t, service(t, fakesoffice.Build(t), fo.Env(), nil), lim)
	b, err := os.ReadFile(filepath.Join("..", "raster", "testdata", "three-pages.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.ws, "doc.pdf"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return r, fo.Record
}

// exports is the page exports the fake recorded.
func exports(t *testing.T, record string) int {
	t.Helper()
	b, _ := os.ReadFile(record)
	n := 0
	for l := range strings.Lines(string(b)) {
		if strings.HasPrefix(l, "page ") {
			n++
		}
	}
	return n
}

// The configured limits and the model's image budget bound office_render: a
// count or size over either is refused before any page is exported, and the
// model's edge downscales each admitted image.
func TestRenderKeepsToTheImageBudgets(t *testing.T) {
	r, record := pdfRig(t, office.ImageLimits{MaxImageDimension: 100})
	if _, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "doc.pdf", Pages: "1", DPI: 24}, run("v/eyes")); herr.Kind(err) != office.ReasonOutputTooLarge {
		t.Fatalf("over maxImageDimension = %v", err)
	}
	r2, record2 := pdfRig(t, office.ImageLimits{MaxImages: 1})
	if _, err := r2.set.Render(t.Context(), officetools.RenderIn{Input: "doc.pdf", Pages: "1,2", DPI: 24}, run("v/eyes")); herr.Kind(err) != office.ReasonOutputTooLarge {
		t.Fatalf("over maxImages = %v", err)
	}
	if n := exports(t, record) + exports(t, record2); n != 0 {
		t.Fatalf("%d pages were exported over the configured limits", n)
	}

	r3, record3 := pdfRig(t, office.ImageLimits{})
	if _, err := r3.set.Render(t.Context(), officetools.RenderIn{Input: "doc.pdf", Pages: "1,2", DPI: 24}, run("v/tiny")); herr.Kind(err) != office.ReasonOutputTooLarge {
		t.Fatalf("over the model's image count = %v", err)
	}
	if n := exports(t, record3); n != 0 {
		t.Fatalf("%d pages were exported over the model's image count", n)
	}
	c, err := r3.set.Render(t.Context(), officetools.RenderIn{Input: "doc.pdf", Pages: "2", DPI: 24}, run("v/tiny"))
	if err != nil {
		t.Fatal(err)
	}
	var w, h int
	if len(c.Parts) != 3 || c.Parts[1].Text == nil {
		t.Fatalf("parts = %+v", c.Parts)
	}
	if _, err := fmt.Sscanf(c.Parts[1].Text.Text, "Page 2 (%dx%d)", &w, &h); err != nil || max(w, h) > 16 || w < 1 {
		t.Fatalf("label %q: the image is not within the model's 16-pixel edge (%v)", c.Parts[1].Text.Text, err)
	}
}

// A save_dir write that fails after earlier pages were written names them.
func TestRenderReportsPagesSavedBeforeAFailure(t *testing.T) {
	r, _ := pdfRig(t, office.ImageLimits{})
	if err := os.MkdirAll(filepath.Join(r.ws, "pages"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.ws, "pages", "doc-page-2.png"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "doc.pdf", Pages: "1,2", DPI: 24, SaveDir: "pages"}, run("v/eyes"))
	if err == nil || !strings.Contains(err.Error(), "saving page 2 failed") || !strings.Contains(err.Error(), "doc-page-1.png") {
		t.Fatalf("office_render = %v, want the failure naming doc-page-1.png", err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.ws, "pages", "doc-page-2.png")); string(b) != "mine" {
		t.Fatal("an existing file was replaced")
	}
	if _, err := os.Stat(filepath.Join(r.ws, "pages", "doc-page-1.png")); err != nil {
		t.Fatalf("the first page: %v", err)
	}
}

// workbook writes an xlsx with sheets Summary and Data at path.
func workbook(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, fakesoffice.Workbook("", fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "Data"}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// rangeRig is a rig over the fake LibreOffice, reprobed on every operation,
// with office_render's limits lim and the workbook book.xlsx, and the fake's
// record.
func rangeRig(t *testing.T, lim office.ImageLimits) (rig, string) {
	t.Helper()
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	r := newRigWith(t, serviceWith(t, soffice.Config{Path: fakesoffice.Build(t), ReprobeInterval: time.Nanosecond}, fo.Env(), nil), lim)
	workbook(t, filepath.Join(r.ws, "book.xlsx"))
	return r, fo.Record
}

// DH-T-MEDIA-16 through office_render: a range is one image attachment, the
// one page of a PDF printed from a copy fit to one page, saved as rasterised,
// and the workbook is unchanged. A missing sheet is office/range and starts no
// soffice, not even the version probe: first, on an engine never probed, and
// again once the last probe has expired.
func TestRenderRangeIsOneImage(t *testing.T) {
	r, record := rangeRig(t, office.ImageLimits{})
	book := filepath.Join(r.ws, "book.xlsx")
	before, _ := os.ReadFile(book)
	missing := officetools.RenderIn{Input: "book.xlsx", Sheet: "Missing", Range: "A1:B2"}
	if _, err := r.set.Render(t.Context(), missing, run("v/eyes")); herr.Kind(err) != office.ReasonRange {
		t.Fatalf("missing sheet = %v, want %s", err, office.ReasonRange)
	}
	if recs := fakesoffice.Records(t, record); len(recs) != 0 {
		t.Fatalf("a missing sheet started soffice: %q", recs)
	}

	c, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:Z200", SaveDir: "out"}, run("v/eyes"))
	if err != nil {
		t.Fatalf("office_render range = %v", err)
	}
	area := fakesoffice.RangeArea(1224, 1584)
	label := fmt.Sprintf("Range Data!A1:Z200 (%dx%d)", area.Dx(), area.Dy())
	if len(c.Parts) != 3 || c.Parts[2].Image == nil || !strings.HasPrefix(c.Parts[0].Text.Text, "Rendered range Data!A1:Z200 of ") ||
		!strings.Contains(c.Parts[0].Text.Text, "book.xlsx as one image.") || !strings.HasPrefix(c.Parts[1].Text.Text, label) {
		t.Fatalf("parts = %d: %q / %q, want %q", len(c.Parts), c.Parts[0].Text.Text, c.Parts[1].Text.Text, label)
	}
	saved, err := os.ReadFile(filepath.Join(r.ws, "out", "book-range-A1-Z200.png"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(saved)); err != nil || cfg.Width != area.Dx() || cfg.Height != area.Dy() {
		t.Fatalf("saved image is %dx%d (%v), want the range alone, %v", cfg.Width, cfg.Height, err, area.Size())
	}
	recs := fakesoffice.Records(t, record)
	if !slices.ContainsFunc(recs, func(l string) bool {
		return strings.HasSuffix(l, " Data!$A$1:$Z$200 tab=1 sheet=1 visible=1 fit=1 pages=1")
	}) ||
		!slices.ContainsFunc(recs, func(l string) bool { return strings.HasPrefix(l, "page ") && strings.HasSuffix(l, " 1224x1584 range") }) {
		t.Fatalf("records %q: the range was not printed alone on one page and rasterised", recs)
	}
	if after, _ := os.ReadFile(book); !bytes.Equal(after, before) {
		t.Fatal("office_render changed the workbook")
	}

	// ReprobeInterval is a nanosecond: the probe of the render above has expired.
	if _, err := r.set.Render(t.Context(), missing, run("v/eyes")); herr.Kind(err) != office.ReasonRange {
		t.Fatalf("missing sheet after the probe expired = %v, want %s", err, office.ReasonRange)
	}
	if now := fakesoffice.Records(t, record); len(now) != len(recs) {
		t.Fatalf("a missing sheet started soffice after the probe expired: %q", now[len(recs):])
	}
	if _, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "book.xlsx", Range: "A1", Pages: "1"}, run("v/eyes")); herr.Kind(err) != office.ReasonInvalidRequest {
		t.Fatalf("range and pages = %v, want %s", err, office.ReasonInvalidRequest)
	}
}

// A range image is bounded like a page image, before it is drawn: over the
// configured pixels, or over the byte limit as decoded RGBA even though its PNG
// is small (a blank range compresses to a few kilobytes), is refused and no
// page is exported.
func TestRenderRangeKeepsToTheImageLimits(t *testing.T) {
	for name, lim := range map[string]office.ImageLimits{
		"pixels":        {MaxImagePixels: 1000},
		"decoded bytes": {MaxImageBytes: 1 << 20},
		"side":          {MaxImageDimension: 100},
	} {
		t.Run(name, func(t *testing.T) {
			r, record := rangeRig(t, lim)
			if _, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:Z200"}, run("v/eyes")); herr.Kind(err) != office.ReasonOutputTooLarge {
				t.Fatalf("office_render range over %+v = %v, want %s", lim, err, office.ReasonOutputTooLarge)
			}
			if n := exports(t, record); n != 0 {
				t.Fatalf("%d range pages were exported over the limits", n)
			}
		})
	}
	if n := len(fakesoffice.RangeImage(1224, 1584)); n >= 1<<20 {
		t.Fatalf("the range image is %d bytes as a PNG; the decoded-bytes case needs it under the limit", n)
	}
}

// A range request that cannot be served is refused before LibreOffice starts:
// a dpi out of bounds, a model without image input, a missing workbook, or no
// office service.
func TestRenderRangeRefusalsStartNoSoffice(t *testing.T) {
	r, record := rangeRig(t, office.ImageLimits{})
	for name, c := range map[string]struct {
		in    officetools.RenderIn
		route vocab.RouteID
		want  herr.Reason
	}{
		"dpi":            {officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:B2", DPI: MaxDPIPlusOne}, "v/eyes", office.ReasonInvalidRequest},
		"text model":     {officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:B2"}, "v/text", office.ReasonNoImageInput},
		"missing source": {officetools.RenderIn{Input: "absent.xlsx", Range: "Data!A1:B2"}, "v/eyes", ""},
	} {
		_, err := r.set.Render(t.Context(), c.in, run(c.route))
		if err == nil || (c.want != "" && herr.Kind(err) != c.want) {
			t.Errorf("%s: err = %v, want %s", name, err, c.want)
		}
	}
	if recs := fakesoffice.Records(t, record); len(recs) != 0 {
		t.Fatalf("a refused range started soffice: %q", recs)
	}
	none := newRig(t, nil)
	workbook(t, filepath.Join(none.ws, "book.xlsx"))
	if _, err := none.set.Render(t.Context(), officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:B2"}, run("v/eyes")); err == nil {
		t.Fatal("a range rendered with no office service")
	}
	if _, err := r.set.Render(t.Context(), officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:B2"}, htools.Run{}); herr.Kind(err) != office.ReasonNoImageInput {
		t.Errorf("a range for a call with no step target = %v, want %s", err, office.ReasonNoImageInput)
	}
	cat, err := llm.NewCatalogue("v/eyes", llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes",
		ContextWindow: 1000, Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}})
	if err != nil {
		t.Fatal(err)
	}
	storeless := officetools.New(officetools.Options{Catalogue: func() *llm.Catalogue { return cat }})
	if _, err := storeless.Render(t.Context(), officetools.RenderIn{Input: "book.xlsx", Range: "Data!A1:B2"}, run("v/eyes")); herr.Kind(err) != office.ReasonNoImageInput {
		t.Errorf("a range with no attachment store = %v, want %s", err, office.ReasonNoImageInput)
	}
	if it := officetools.Item(); it.Name != officetools.Name || it.Component == nil {
		t.Errorf("catalogue item = %+v", it)
	}
	for _, d := range r.set.Declarations() {
		if d.Name() != officetools.RenderName {
			continue
		}
		if o := d.Classify(json.RawMessage(`{"input":"book.xlsx","range":"A1:B2"}`)); !o.IsFree() {
			t.Errorf("a range render without save_dir is %+v, want free", o)
		}
		if o := d.Classify(json.RawMessage(`{"input":"book.xlsx","range":"A1:B2","save_dir":"out"}`)); !slices.Equal(o.WriteKeys(), htools.Writes("out").WriteKeys()) {
			t.Errorf("a range render saving to out writes %q", o.WriteKeys())
		}
	}
}

// MaxDPIPlusOne is just over office_render's dpi bound.
const MaxDPIPlusOne = officetools.MaxDPI + 1
