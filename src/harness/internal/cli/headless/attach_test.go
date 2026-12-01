package headless

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color/palette"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

func pngBytes(t *testing.T, gray uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.Pix[0] = gray
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// webpBytes is a whole lossless 1x1 webp: RIFF container, VP8L header and its
// encoded pixel.
func webpBytes() []byte {
	return []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00")
}

// gifFrames is a GIF with an w x h canvas and n frames covering it, each with
// a minimal (clear, end) LZW stream: small on disk however large the frames.
func gifFrames(w, h uint16, n int) []byte {
	b := []byte("GIF89a")
	b = binary.LittleEndian.AppendUint16(b, w)
	b = binary.LittleEndian.AppendUint16(b, h)
	b = append(b, 0x80, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff) // two-colour global table
	for range n {
		b = append(b, 0x2c, 0, 0, 0, 0)
		b = binary.LittleEndian.AppendUint16(b, w)
		b = binary.LittleEndian.AppendUint16(b, h)
		b = append(b, 0, 2, 1, 0x44, 0)
	}
	return append(b, 0x3b)
}

func pngFile(t *testing.T, dir, name string, gray uint8) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pngBytes(t, gray), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// E2E-G7-07: two --attach flags parse into two attachments in order, with a
// task and with --replay; a bare --attach, an empty one, or one with --command
// is a usage error.
func TestParseAttach(t *testing.T) {
	a, err := Parse([]string{"--attach", "a.png", "--attach=b.png", "describe", "them"})
	if err != nil || !slices.Equal(a.Attach, []string{"a.png", "b.png"}) || a.Task != "describe them" {
		t.Fatalf("Parse: %+v, %v", a, err)
	}
	a, err = Parse([]string{"--replay", "dir", "--attach", "pixel.png"})
	if err != nil || !slices.Equal(a.Attach, []string{"pixel.png"}) || a.Replay != "dir" {
		t.Fatalf("Parse with --replay: %+v, %v", a, err)
	}
	for _, words := range [][]string{
		{"--attach"},
		{"--attach="},
		{"--attach", "a.png", "--command", "/echo hi"},
	} {
		if _, err := Parse(words); !output.IsUsage(err) {
			t.Errorf("Parse(%q): %v, want a cli/usage error", words, err)
		}
	}
}

// E2E-G7-07: a missing file, a non-image file, an image signature without a
// whole image (png, jpeg, gif, webp) and a bare --attach end the run
// with status 64 and cli/usage before any route is used (the runner has no
// route runtime, so reaching one would panic); a relative path is against the
// scenario's workspace/ under --replay, else the launch's cwd.
func TestAttachRefusedBeforeAnyRoute(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("not an image\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	whole := pngBytes(t, 0)
	broken := map[string][]byte{
		"signature.png": whole[:8],
		"truncated.png": whole[:len(whole)-16],
		"header.jpg":    {0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F', 0},
		"short.gif":     []byte("GIF89a\x01\x00\x01\x00"),
		"cut.webp":      webpBytes()[:len(webpBytes())-4],
		// Frames that together hold more than MaxPixels, each within it, in under 60 bytes.
		"huge.gif": gifFrames(6000, 6000, 2),
		// One frame more than MaxGIFFrames.
		"frames.gif": gifFrames(1, 1, attachments.DefaultImageLimits.MaxGIFFrames+1),
		// A VP8L header naming a 1x1 picture with no encoded pixels.
		"header.webp": []byte("RIFF\x12\x00\x00\x00WEBPVP8L\x05\x00\x00\x00\x2f\x00\x00\x00\x00\x00"),
		// A VP8X extended header with no image frame.
		"vp8x.webp": []byte("RIFF\x16\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
	}
	words := map[string][]string{
		"missing file": {"--attach", filepath.Join(dir, "absent.png"), "task"},
		"not an image": {"--attach", notes, "task"},
		"a directory":  {"--attach", dir, "task"},
		"no value":     {"task", "--attach"},
	}
	for name, data := range broken {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		words[name] = []string{"--attach", path, "task"}
	}
	for name, words := range words {
		t.Run(name, func(t *testing.T) {
			var diag syncBuf
			r := &runner{diag: &diag, data: launch.Data{Words: words, Cwd: dir}}
			if status := r.once(context.Background()); status != output.Usage {
				t.Fatalf("status %d, want %d; diagnostics %q", status, output.Usage, diag.String())
			}
			if !strings.Contains(diag.String(), "--attach") {
				t.Fatalf("the diagnostic does not name --attach: %q", diag.String())
			}
		})
	}

	pngFile(t, dir, "a.png", 0)
	var g bytes.Buffer
	if err := gif.Encode(&g, image.NewPaletted(image.Rect(0, 0, 1, 1), palette.Plan9), nil); err != nil {
		t.Fatal(err)
	}
	var anim bytes.Buffer
	frame := image.NewPaletted(image.Rect(0, 0, 2, 2), palette.Plan9)
	if err := gif.EncodeAll(&anim, &gif.GIF{Image: []*image.Paletted{frame, frame, frame}, Delay: []int{0, 0, 0}}); err != nil {
		t.Fatal(err)
	}
	// A still image within the limits is kept byte for byte; an animated GIF
	// is stored as its first frame, re-encoded (DH-LIB-SHARP-R7).
	for name, data := range map[string][]byte{"a.gif": g.Bytes(), "anim.gif": anim.Bytes(), "a.webp": webpBytes()} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := admit(context.Background(), Args{Attach: []string{name}}, dir)
		if verbatim := name != "anim.gif"; err != nil || bytes.Equal(got[0].Data, data) != verbatim {
			t.Fatalf("admit %s: %+v, %v; want verbatim %v", name, got, err, verbatim)
		}
		if name == "anim.gif" && (got[0].MediaType == "image/gif" || got[0].Width != 2 || got[0].Height != 2) {
			t.Fatalf("admit %s: %s %dx%d, want the 2x2 first frame re-encoded", name, got[0].MediaType, got[0].Width, got[0].Height)
		}
	}
	got, err := admit(context.Background(), Args{Attach: []string{"a.png"}}, dir)
	if err != nil || len(got) != 1 || got[0].path != filepath.Join(dir, "a.png") || got[0].MediaType != "image/png" {
		t.Fatalf("admit against cwd: %+v, %v", got, err)
	}
	scenario := seed(t, goodManifest)
	pngFile(t, filepath.Join(scenario, "workspace"), "pixel.png", 0)
	got, err = admit(context.Background(), Args{Replay: scenario, Attach: []string{"pixel.png"}}, dir)
	if err != nil || len(got) != 1 || got[0].path != filepath.Join(scenario, "workspace", "pixel.png") {
		t.Fatalf("admit against the scenario's workspace: %+v, %v", got, err)
	}
}

// The admitted files are stored in order, one named link each, and the task
// message carries their images before its text.
func TestAttachmentsStoredInOrder(t *testing.T) {
	dir := t.TempDir()
	pngFile(t, dir, "a.png", 0)
	pngFile(t, dir, "b.png", 0xff)
	files, err := admit(context.Background(), Args{Attach: []string{"a.png", "b.png"}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	l := home.New(filepath.Join(t.TempDir(), "home"))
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
	images, err := saveAttachments(context.Background(), att, files)
	if err != nil || len(images) != 2 || images[0].Ref == images[1].Ref || images[0].MediaType != "image/png" {
		t.Fatalf("saveAttachments: %+v, %v", images, err)
	}
	for i, name := range []string{"a.png", "b.png"} {
		ref, ok := attachments.ParseRef(images[i].Ref)
		if !ok {
			t.Fatalf("image %d ref %q does not parse", i, images[i].Ref)
		}
		if path, ok := att.HostPath(attachments.FileRef{Ref: ref, Name: name}); !ok || filepath.Base(path) != name {
			t.Fatalf("image %d is not linked as %s: %q, %v", i, name, path, ok)
		}
	}
	m, err := agent.InboxMessage{ID: "msg_attach", Source: agent.SourceUser, Text: "describe the images", Images: images}.Message()
	if err != nil {
		t.Fatal(err)
	}
	blocks := m.Blocks()
	if len(blocks) != 3 || blocks[0].Image.Ref != images[0].Ref || blocks[1].Image.Ref != images[1].Ref || blocks[2].Kind != vocab.KindText {
		t.Fatalf("the task message blocks: %+v", blocks)
	}
}
