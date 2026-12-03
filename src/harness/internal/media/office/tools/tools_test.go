package tools_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	})}
}

// service is office.service over an engine at path (the fake, or a path that
// does not exist).
func service(t *testing.T, path string, env []string, publish func(office.Status)) office.Service {
	t.Helper()
	e, err := soffice.New(soffice.Options{Config: soffice.Config{Path: path}, Env: subprocess.Env(env), Home: t.TempDir(), Locations: []string{}, Publish: publish,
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
	var history []vocab.Message
	set := officetools.New(officetools.Options{History: func(session.ID) ([]vocab.Message, bool) { return history, true }})
	ds := set.Declarations()
	if len(ds) != 3 || ds[0].Name() != officetools.RenderName || ds[1].Name() != officetools.ConvertName || ds[2].Name() != officetools.RecalculateName {
		t.Fatalf("declarations = %v", ds)
	}
	target := htools.Target{Agent: agent.Ref{Session: "s1"}}
	for _, c := range []struct {
		h    []vocab.Message
		want bool
	}{{nil, false}, {loaded(t, "pdf"), false}, {loaded(t, "office-xlsx"), true}} {
		history = c.h
		for _, d := range ds {
			if ok, err := d.Active(target); err != nil || ok != c.want {
				t.Errorf("%s active = %v, %v; want %v", d.Name(), ok, err, c.want)
			}
		}
	}
	if ok, _ := officetools.New(officetools.Options{}).Active(target); ok {
		t.Error("with no session history the tools are active")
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
		"text model": {officetools.RenderIn{Input: "doc.pdf"}, "v/text", office.ReasonNoImageInput},
		"range":      {officetools.RenderIn{Input: "doc.pdf", Range: "A1:B2"}, "v/eyes", office.ReasonInvalidRequest},
		"dpi":        {officetools.RenderIn{Input: "doc.pdf", DPI: 601}, "v/eyes", office.ReasonInvalidRequest},
		"pages":      {officetools.RenderIn{Input: "doc.pdf", Pages: "2-1"}, "v/eyes", office.ReasonInvalidRequest},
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
}
