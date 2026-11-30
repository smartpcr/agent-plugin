package headless

import (
	"bytes"
	"context"
	"image"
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

func pngFile(t *testing.T, dir, name string, gray uint8) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.Pix[0] = gray
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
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

// E2E-G7-07: a missing file, a non-image file and a bare --attach end the run
// with status 64 and cli/usage before any route is used (the runner has no
// route runtime, so reaching one would panic); a relative path is against the
// scenario's workspace/ under --replay, else the launch's cwd.
func TestAttachRefusedBeforeAnyRoute(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("not an image\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, words := range map[string][]string{
		"missing file": {"--attach", filepath.Join(dir, "absent.png"), "task"},
		"not an image": {"--attach", notes, "task"},
		"a directory":  {"--attach", dir, "task"},
		"no value":     {"task", "--attach"},
	} {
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
	got, err := admit(Args{Attach: []string{"a.png"}}, dir)
	if err != nil || len(got) != 1 || got[0].path != filepath.Join(dir, "a.png") || got[0].mediaType != "image/png" {
		t.Fatalf("admit against cwd: %+v, %v", got, err)
	}
	scenario := seed(t, goodManifest)
	pngFile(t, filepath.Join(scenario, "workspace"), "pixel.png", 0)
	got, err = admit(Args{Replay: scenario, Attach: []string{"pixel.png"}}, dir)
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
	files, err := admit(Args{Attach: []string{"a.png", "b.png"}}, dir)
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
