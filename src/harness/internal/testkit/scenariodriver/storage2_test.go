//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// --sent reports the digest of the stored bytes the requests a verb caused
// carried, and nothing for a capture that did not change.
func TestSentImageReadsOnlyTheNewRequests(t *testing.T) {
	ctx := t.Context()
	root := newHome(t)
	blobs, err := blob.New(home.New(root))
	if err != nil {
		t.Fatal(err)
	}
	att, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	fr, err := att.SaveFile(ctx, "a.png", bytes.NewReader(pngPixel(0x10)))
	if err != nil {
		t.Fatal(err)
	}
	dir := requestsDir(root, "p1")
	for _, d := range []string{StateDir(root), filepath.Dir(dir), dir} {
		if err := home.EnsurePrivateDir(d); err != nil {
			t.Fatal(err)
		}
	}
	req := `{"messages":[{"blocks":[{"kind":"image","image":{"media_type":"image/png","ref":"` + fr.Ref.String() + `"}}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "000.json"), []byte(req), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := SentImage(root, "p1", map[string]string{})
	if err != nil || !slices.Equal(got, []string{"image_seen=true", "image_sha256=" + fr.Ref.Digest}) {
		t.Fatalf("SentImage = %q, %v; want the stored image's digest", got, err)
	}
	if got, err := SentImage(root, "p1", captureFiles(root, "p1")); err != nil || !slices.Equal(got, []string{"image_seen=false"}) {
		t.Fatalf("SentImage over an unchanged capture = %q, %v; want image_seen=false", got, err)
	}
}

// maintain collects an object nothing references once the grace period is
// past, and keeps the objects a session's log cites.
func TestMaintainCollectsOnlyTheUnreferenced(t *testing.T) {
	ctx := t.Context()
	root := newHome(t)
	id := emptySession(t, root)
	if err := Seed(ctx, root, id); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.New(home.New(root))
	if err != nil {
		t.Fatal(err)
	}
	att, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := att.SaveFile(ctx, "orphan.png", bytes.NewReader(pngPixel(0x42)))
	if err != nil {
		t.Fatal(err)
	}
	orphanPath, _ := blobs.Path(orphan.Ref)
	lines, err := Maintain(ctx, root)
	if err != nil || !slices.Contains(lines, "collected=1") {
		t.Fatalf("Maintain = %q, %v; want the one orphan collected", lines, err)
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Fatalf("the orphan %s is still there: %v", orphanPath, err)
	}
	kept, err := Images(ctx, root, id)
	if err != nil || len(kept) != 2 {
		t.Fatalf("Images = %v, %v; want the two seeded images", kept, err)
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a referenced image was collected: %v", err)
		}
	}
}

// --gen-jpeg writes a 20 MP JPEG with an EXIF block, once per seed.
func TestGenJPEGIsATwentyMegapixelPhoto(t *testing.T) {
	root := newHome(t)
	path, err := GenJPEG(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width*cfg.Height < 19_000_000 {
		t.Fatalf("the JPEG is %dx%d (%v), want about 20 MP", cfg.Width, cfg.Height, err)
	}
	if !bytes.HasPrefix(data[2:], []byte{0xFF, 0xE1}) || !strings.Contains(string(data[:64]), "Exif\x00\x00") {
		t.Fatal("the JPEG carries no EXIF APP1 segment after SOI")
	}
	if again, err := GenJPEG(root, 1); err != nil || again != path {
		t.Fatalf("a second GenJPEG = %q, %v; want %q", again, err, path)
	}
}
