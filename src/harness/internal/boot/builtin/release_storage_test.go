package builtin_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// storage6Seed is the committed DH-E-STORAGE-6 seed directory.
var storage6Seed = filepath.Join("..", "..", "..", "test", "replay", "testdata", "storage6-seed")

// K16 (E2E-G7-08): the seed command, a release dsh with the seed's layer
// replaying the seed and attaching its pixel.png, exits 0 with a usable
// standard preset (read is in the agent's tool list), spills the oversized
// big.txt read to exactly one file the durable tool result cites, stores the
// one attachment and copies the request's image to one private file below
// cache/request-images/.
func TestReleaseStorage6Seed(t *testing.T) {
	seed, err := filepath.Abs(storage6Seed)
	if err != nil {
		t.Fatal(err)
	}
	checkSeedPNG(t, filepath.Join(seed, "workspace", "pixel.png"))
	root := t.TempDir()
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	code, out := headlessRun(t, root, filepath.Join(seed, "layer.yml"), releaseHome(root),
		"--replay", seed, "--replay-requests", req, "--attach", "pixel.png")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	checkNoInactiveContext(t, out)
	r := readRequest(t, req)
	if !strings.Contains(r, `"name":"read"`) {
		t.Errorf("the first request's tools lack read:\n%s", r)
	}
	if n := strings.Count(r, `"media_type":"image/png"`); n != 1 {
		t.Errorf("the first request carries %d png images, want 1:\n%s", n, r)
	}

	h := home.New(filepath.Join(root, "dsh_home"))
	spills := regularFiles(t, filepath.Join(h.Root(), "spill"))
	if len(spills) != 1 {
		t.Fatalf("spill/ holds %v, want exactly one file:\n%s", spills, out)
	}
	results := 0
	for _, line := range sessionLog(t, h, resultSession(t, out)) {
		if strings.Contains(line, `"type":"tool/result"`) {
			results++
			if !strings.Contains(line, "was saved to spill") || !strings.Contains(line, filepath.Base(spills[0])) {
				t.Errorf("the tool result does not cite %s:\n%s", spills[0], line)
			}
		}
	}
	if results != 1 {
		t.Errorf("the session has %d tool results, want 1", results)
	}
	if got := regularFiles(t, filepath.Join(h.Root(), "blobs", "v1", "names")); len(got) != 1 || filepath.Base(got[0]) != "pixel.png" {
		t.Errorf("the attachment names are %v, want one pixel.png", got)
	}
	checkRequestImages(t, h, 1)
}

// K15 (E2E-G7-07b): without --replay, two --attach images reach the model
// request as image parts in their order, before the text, and each is stored
// once and copied to cache/request-images/.
func TestReleaseAttachTwoImages(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	// Encoded here rather than read from the seed, so this test does not
	// depend on the seed fixture's bytes; the two pixels differ, so a.png and
	// b.png are different objects.
	writeFile(t, filepath.Join(work, "a.png"), pixelPNG(t, color.RGBA{R: 255, A: 255}))
	writeFile(t, filepath.Join(work, "b.png"), pixelPNG(t, color.RGBA{B: 255, A: 255}))
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	layer := replayLayer(t, root, replayScenario(t, root), req)
	f, err := os.OpenFile(layer, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("- insert:\n    - id: attach\n      name: storage.attachments\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	code, out := headlessRun(t, work, layer, releaseHome(root), "--attach", "a.png", "--attach", "b.png", "describe the images")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r := readRequest(t, req)
	h := home.New(filepath.Join(root, "dsh_home"))
	names := regularFiles(t, filepath.Join(h.Root(), "blobs", "v1", "names"))
	if len(names) != 2 {
		t.Fatalf("the attachment names are %v, want a.png and b.png", names)
	}
	digest := map[string]string{}
	for _, n := range names {
		digest[filepath.Base(n)] = filepath.Base(filepath.Dir(n))
	}
	a, b, text := strings.Index(r, digest["a.png"]), strings.Index(r, digest["b.png"]), strings.Index(r, "describe the images")
	if a < 0 || b < 0 || text < 0 || !(a < b && b < text) {
		t.Errorf("the request's parts are out of order (a %d, b %d, text %d):\n%s", a, b, text, r)
	}
	checkRequestImages(t, h, 2)
	checkNoInactiveContext(t, out)
}

// DH-T-STORAGE-22 through the installed request path (49.7): a session whose
// attached image's stored object was deleted continues. The resumed run's
// first attempt cannot copy the image (llm/attachment-unreadable), the
// session gets one attachment/quarantined, and the retried request, the only
// one the model sees, carries the placeholder in the image's place.
func TestReleaseDeletedAttachmentIsQuarantined(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	writeFile(t, filepath.Join(work, "gone.png"), pixelPNG(t, color.RGBA{G: 255, A: 255}))
	run := func(name string, args ...string) (int, string, string) {
		dir := filepath.Join(root, name)
		req := filepath.Join(dir, "requests")
		writeFile(t, filepath.Join(req, ".keep"), "")
		layer := replayLayer(t, dir, replayScenario(t, dir), req)
		text, err := os.ReadFile(layer)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, layer, string(text)+"- insert:\n    - id: attach\n      name: storage.attachments\n")
		code, out := headlessRun(t, work, layer, releaseHome(root), args...)
		return code, out, req
	}
	code, out, _ := run("first", "--attach", "gone.png", "describe the image")
	if code != 0 {
		t.Fatalf("first run: exit %d:\n%s", code, out)
	}
	sid := resultSession(t, out)
	h := home.New(filepath.Join(root, "dsh_home"))
	objects := regularFiles(t, filepath.Join(h.Root(), "blobs", "v1", "file"))
	if len(objects) != 1 {
		t.Fatalf("stored objects %v, want one", objects)
	}
	digest := filepath.Base(objects[0])
	if err := os.Chmod(objects[0], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(objects[0]); err != nil {
		t.Fatal(err)
	}

	code, out, req := run("second", "--session", sid, "and now?")
	if code != 0 {
		t.Fatalf("resumed run: exit %d:\n%s", code, out)
	}
	r := readRequest(t, req)
	if strings.Contains(r, digest) || !strings.Contains(r, "[image unavailable: gone.png") || !strings.Contains(r, "not-found") {
		t.Fatalf("the retried request does not carry the placeholder in the image's place:\n%s", r)
	}
	if _, err := os.Stat(filepath.Join(req, "001.json")); err == nil {
		t.Fatal("the model saw more than one request")
	}
	n := 0
	for _, line := range sessionLog(t, h, sid) {
		if strings.Contains(line, `"type":"attachment/quarantined"`) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the session has %d attachment/quarantined events, want 1", n)
	}
}

// pixelPNG is a valid 1x1 PNG of c.
func pixelPNG(t *testing.T, c color.Color) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, c)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// checkSeedPNG fails unless p decodes as a PNG, so a seed fixture mangled by a
// text-mode write fails here and not as a cli/usage refusal of the run.
func checkSeedPNG(t *testing.T, p string) {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := png.DecodeConfig(f); err != nil {
		t.Fatalf("the seed fixture %s is not a valid PNG: %v", p, err)
	}
}

// checkNoInactiveContext fails if a run's output shows a plugin doing work on
// a disposed context.
func checkNoInactiveContext(t *testing.T, out string) {
	t.Helper()
	if strings.Contains(out, "inactive context") {
		t.Errorf("the run reports work on an inactive context:\n%s", out)
	}
}

// checkRequestImages fails unless cache/request-images/ of h holds want
// files and the cache is private.
func checkRequestImages(t *testing.T, h home.Layout, want int) {
	t.Helper()
	if got := regularFiles(t, h.CacheRequestImages()); len(got) != want {
		t.Errorf("cache/request-images/ holds %v, want %d files", got, want)
	}
	if err := home.CheckPrivate(h.Cache()); err != nil {
		t.Errorf("cache/ is not private: %v", err)
	}
}

// regularFiles is every regular file below dir.
func regularFiles(t *testing.T, dir string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			got = append(got, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// sessionLog is the export lines of session in h's database.
func sessionLog(t *testing.T, h home.Layout, session string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := sqlite.Open(ctx, h.DB())
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(log.String()), "\n")
}
