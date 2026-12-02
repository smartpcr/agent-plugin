package tools_test

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
)

// imageRig is fs.tools mounted as a component over an attachment store and a
// catalogue with one image route and one text route.
func imageRig(t *testing.T) (*rig, *attachments.Store) {
	t.Helper()
	return imageRigWith(t, fstools.Config{})
}

// imageRigWith is imageRig with fs.tools configured as cfg.
func imageRigWith(t *testing.T, cfg fstools.Config) (*rig, *attachments.Store) {
	t.Helper()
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
			Images: llm.ImageBudget{MaxImages: 4, MaxBytes: 1 << 20, MaxEdge: 2048}},
		llm.Entry{ID: "v/text", Route: "v", Model: "text", Wire: llm.WireOpenAIChat, DisplayName: "Text", ContextWindow: 1000})
	if err != nil {
		t.Fatal(err)
	}
	r := newRigWith(t, rigOptions{component: true, cfg: cfg, provide: func(root *cordis.Context) {
		if _, err := attachments.Key.Provide(root, att); err != nil {
			t.Fatal(err)
		}
		if _, err := llm.CatalogueKey.Provide(root, cat); err != nil {
			t.Fatal(err)
		}
	}})
	return r, att
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func imagePart(t *testing.T, res htools.Result) (mediaType, ref string) {
	t.Helper()
	if res.IsError {
		t.Fatalf("read_image failed: %s", res.Text)
	}
	for _, p := range res.Parts {
		if p.Image != nil {
			return p.Image.MediaType, p.Image.Ref
		}
	}
	t.Fatalf("no image part in %q", res.Text)
	return "", ""
}

// DH-T-FS-21: a PNG named .jpg is admitted as PNG; the store object, read again
// by its reference or its host path, is returned as it is, not stored twice; a
// text route cannot call read_image; a file that is no image is refused.
func TestReadImageAdmitsThroughTheAttachmentStore(t *testing.T) {
	r, att := imageRig(t)
	r.route = "v/eyes"
	data := pngBytes(t)
	if err := os.WriteFile(r.path("shot.jpg"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	res, logged := r.run(fstools.ReadImageName, map[string]any{"file_path": "shot.jpg"})
	mt, ref := imagePart(t, res)
	if mt != "image/png" || !strings.Contains(res.Text, "image/png, 3x2") {
		t.Fatalf("media type %q, text %q; want image/png", mt, res.Text)
	}
	if !strings.Contains(logged, ref) {
		t.Fatalf("the tool/result does not log the reference %s: %s", ref, logged)
	}
	br, ok := attachments.ParseRef(ref)
	if !ok {
		t.Fatalf("%q is not an attachment reference", ref)
	}
	host, ok := att.HostPath(attachments.FileRef{Ref: br, Name: "shot.png"})
	if !ok {
		t.Fatalf("the store holds no object for %s", ref)
	}
	stored, err := os.ReadFile(host)
	if err != nil || !bytes.Equal(stored, data) {
		t.Fatalf("stored bytes differ (err %v)", err)
	}

	for _, again := range []string{ref, host} {
		res, _ := r.run(fstools.ReadImageName, map[string]any{"file_path": again})
		if mt2, ref2 := imagePart(t, res); ref2 != ref || mt2 != "image/png" || !strings.Contains(res.Text, "already stored") {
			t.Fatalf("read_image %s = %s %s (%q); want the existing %s", again, mt2, ref2, res.Text, ref)
		}
	}

	r.put("notes.png", "plain text\n")
	if res, _ := r.run(fstools.ReadImageName, map[string]any{"file_path": "notes.png"}); !res.IsError || !strings.Contains(res.Text, string(attachments.ReasonUnsupportedType)) {
		t.Fatalf("a text file named .png: %+v", res)
	}

	r.route = "v/text"
	if res, _ := r.run(fstools.ReadImageName, map[string]any{"file_path": "shot.jpg"}); !res.IsError || len(res.Parts) != 0 {
		t.Fatalf("a text route ran read_image: %+v", res)
	}
}

// Without an attachment store read_image is not registered at all.
func TestReadImageNeedsTheAttachmentStore(t *testing.T) {
	r := newRigWith(t, rigOptions{component: true})
	for _, e := range r.svc.Catalogue() {
		if e.Name == fstools.ReadImageName {
			t.Fatal("read_image is registered without an attachment store")
		}
	}
}

// tools limits the registered tools to those it names (the minimal preset's
// read_image only); a name fs.tools has no tool for refuses the load.
func TestToolsAllowlist(t *testing.T) {
	r, _ := imageRigWith(t, fstools.Config{Tools: []string{fstools.ReadImageName}})
	var names []string
	for _, e := range r.svc.Catalogue() {
		names = append(names, e.Name)
	}
	if len(names) != 1 || names[0] != fstools.ReadImageName {
		t.Fatalf("registered tools = %v; want only %s", names, fstools.ReadImageName)
	}
	if _, err := fstools.Declarations(nil, nil, fstools.Config{Tools: []string{"bash"}}); err == nil || !strings.Contains(err.Error(), `"bash"`) {
		t.Fatalf("tools naming bash = %v; want an unknown-name error", err)
	}
}

// An animated GIF stored as a plain file is not a model-ready image: read by
// its reference, its admitted first frame is stored and returned under its own
// reference, and the type and size shown describe the referenced bytes.
func TestReadImageOfAPlainFileAttachmentDescribesTheReferencedBytes(t *testing.T) {
	r, att := imageRig(t)
	r.route = "v/eyes"
	pal := color.Palette{color.Black, color.White}
	frame := func(c uint8) *image.Paletted {
		f := image.NewPaletted(image.Rect(0, 0, 4, 3), pal)
		f.SetColorIndex(1, 1, c)
		return f
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{frame(0), frame(1)}, Delay: []int{10, 10}}); err != nil {
		t.Fatal(err)
	}
	fr, err := att.SaveFile(t.Context(), "anim.gif", bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	res, _ := r.run(fstools.ReadImageName, map[string]any{"file_path": fr.Ref.String()})
	mt, ref := imagePart(t, res)
	if ref == fr.Ref.String() {
		t.Fatalf("read_image returned the animated GIF's own reference %s as %s", ref, mt)
	}
	br, ok := attachments.ParseRef(ref)
	if !ok {
		t.Fatalf("%q is not an attachment reference", ref)
	}
	host, ok := att.HostPath(attachments.FileRef{Ref: br})
	if !ok {
		t.Fatalf("the store holds no object for %s", ref)
	}
	stored, err := os.ReadFile(host)
	if err != nil {
		t.Fatal(err)
	}
	a, err := attachments.AdmitImage(t.Context(), stored, attachments.DefaultImageLimits)
	if err != nil || a.MediaType != mt || !bytes.Equal(a.Data, stored) || !strings.Contains(res.Text, fmt.Sprintf("%dx%d", a.Width, a.Height)) {
		t.Fatalf("returned %s (%q) for stored bytes admitted as %s %dx%d (err %v, unchanged %v)", mt, res.Text, a.MediaType, a.Width, a.Height, err, bytes.Equal(a.Data, stored))
	}
}
