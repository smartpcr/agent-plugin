package attachments_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/widen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

func newStore(t *testing.T, cfg attachments.Config) *attachments.Store {
	t.Helper()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	b, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	s, err := attachments.New(b, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSaveFileStoredAndReadBackVerified(t *testing.T) {
	s := newStore(t, attachments.Config{})
	fr, err := s.SaveFile(bg, "../report.csv", strings.NewReader("a,b\n1,2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if fr.Kind != blob.KindFile || strings.ContainsAny(fr.Name, `/\`) || fr.Name == ".." {
		t.Fatalf("file ref %+v", fr)
	}
	r, err := s.Open(bg, fr.Ref)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(got) != "a,b\n1,2\n" {
		t.Fatalf("read back %q, %v", got, err)
	}

	path, ok := s.HostPath(fr)
	if !ok || filepath.Base(path) != fr.Name {
		t.Fatalf("host path %q %v, want one named %q", path, ok, fr.Name)
	}
	if ref, ok := s.LookupPath(path); !ok || ref != fr.Ref {
		t.Fatalf("LookupPath(named link) = %+v %v", ref, ok)
	}
	// Saving the same bytes again under the same name is one object, one link.
	again, err := s.SaveFile(bg, "../report.csv", strings.NewReader("a,b\n1,2\n"))
	if err != nil || again != fr {
		t.Fatalf("second save %+v, %v", again, err)
	}
}

// Scenario: Corrupted attachment detected (DH-D-STORAGE-3, TC-08), through the
// attachment store.
func TestCorruptedAttachmentDetected(t *testing.T) {
	s := newStore(t, attachments.Config{})
	fr, err := s.SaveFile(bg, "notes.txt", strings.NewReader("the original bytes"))
	if err != nil {
		t.Fatal(err)
	}
	path, _ := s.HostPath(fr)
	b, _ := os.ReadFile(path)
	b[0] ^= 0x20
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := s.Open(bg, fr.Ref)
	if err == nil {
		_, err = io.ReadAll(r)
		r.Close()
	}
	if !herr.Has(err, blob.ReasonCorrupt) || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("read of a flipped byte = %v; want attachment/corrupt digest mismatch", err)
	}
}

func TestFileOverLimitRefused(t *testing.T) {
	s := newStore(t, attachments.Config{MaxFileBytes: 4})
	if _, err := s.SaveFile(bg, "big", strings.NewReader("12345")); !herr.Has(err, blob.ReasonTooLarge) {
		t.Fatalf("SaveFile over the limit = %v", err)
	}
}

func TestHostPathAndLookupEdges(t *testing.T) {
	s := newStore(t, attachments.Config{})
	fr, err := s.SaveFile(bg, "a.txt", strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.HostPath(attachments.FileRef{}); ok {
		t.Fatal("a zero ref has a host path")
	}
	object, ok := s.HostPath(attachments.FileRef{Ref: fr.Ref, Name: "../other"})
	if !ok || filepath.Base(object) != fr.Digest {
		t.Fatalf("an unsafe name gave %q %v, want the object", object, ok)
	}
	if ref, ok := s.LookupPath(object); !ok || ref != fr.Ref {
		t.Fatalf("LookupPath(object) = %+v %v", ref, ok)
	}
	named, _ := s.HostPath(fr)
	dir := filepath.Dir(named)
	stray := filepath.Join(dir, "stray.txt")
	if err := os.WriteFile(stray, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{stray, filepath.Join(t.TempDir(), "x"), filepath.Join(filepath.Dir(dir), "x"), filepath.Join(dir, "..", "..", "zz", fr.Digest, "a.txt")} {
		if _, ok := s.LookupPath(p); ok {
			t.Fatalf("LookupPath(%s) matched", p)
		}
	}
	// A different file planted under a stored name is never taken for the link.
	other, err := s.SaveFile(bg, "b.txt", strings.NewReader("other"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.HostPath(other)
	if err := os.WriteFile(filepath.Join(filepath.Dir(b), "planted.txt"), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveFile(bg, "planted.txt", strings.NewReader("other")); !herr.Has(err, blob.ReasonCorrupt) {
		t.Fatalf("SaveFile over a planted name = %v", err)
	}
}

func TestNamedLinkSynced(t *testing.T) {
	s := newStore(t, attachments.Config{})
	var dirs []string
	attachments.SetSyncDir(t, func(d string) error { dirs = append(dirs, filepath.Clean(d)); return nil })
	fr, err := s.SaveFile(bg, "notes.txt", strings.NewReader("linked"))
	if err != nil {
		t.Fatal(err)
	}
	path, _ := s.HostPath(fr)
	if len(dirs) != 1 || dirs[0] != filepath.Dir(path) {
		t.Fatalf("synced %v, want the link's directory %s", dirs, filepath.Dir(path))
	}
}

func TestSaveFileFailsWhenTheLinkSyncFails(t *testing.T) {
	s := newStore(t, attachments.Config{})
	attachments.SetSyncDir(t, func(string) error { return errors.New("sync failed") })
	if _, err := s.SaveFile(bg, "a.txt", strings.NewReader("bytes")); !herr.Has(err, home.ReasonIO) {
		t.Fatalf("SaveFile with a failing sync = %v", err)
	}
	// The link left by the failed save is adopted, and synced, by the retry.
	var dirs []string
	attachments.SetSyncDir(t, func(d string) error { dirs = append(dirs, d); return nil })
	if _, err := s.SaveFile(bg, "a.txt", strings.NewReader("bytes")); err != nil || len(dirs) != 1 {
		t.Fatalf("retried SaveFile = %v, synced %v", err, dirs)
	}
}

// K16: each image a request carries, as a block or a tool-result part, is
// copied once to the request-images directory, private, under its digest; a
// second request with the same image writes nothing, and a reference that is
// not stored fails.
func TestCopyRequestImages(t *testing.T) {
	s := newStore(t, attachments.Config{})
	a, err := s.SaveFile(bg, "a.png", strings.NewReader("png a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.SaveFile(bg, "b.png", strings.NewReader("png b"))
	if err != nil {
		t.Fatal(err)
	}
	// A message's reference has no size; OpenRef reads the stored object by it.
	if r, err := s.OpenRef(bg, b.Ref.String()); err != nil {
		t.Fatalf("OpenRef(%s): %v", b.Ref, err)
	} else if got, err := io.ReadAll(r); r.Close() != nil || err != nil || string(got) != "png b" {
		t.Fatalf("OpenRef(%s) read %q, %v", b.Ref, got, err)
	}
	if _, err := s.OpenRef(bg, "file:"+strings.Repeat("0", 64)); err == nil {
		t.Fatal("OpenRef of an unstored reference succeeded")
	}
	user, err := vocab.NewMessage(vocab.RoleUser, vocab.ImageBlock("image/png", a.Ref.String()), vocab.TextBlock("look"))
	if err != nil {
		t.Fatal(err)
	}
	tool, err := vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("call_1", false, vocab.ImagePart("image/png", b.Ref.String())))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "request-images")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CopyRequestImages(bg, dir, []vocab.Message{user, tool, user}); err != nil || n != 2 {
		t.Fatalf("CopyRequestImages = %d, %v; want 2 files", n, err)
	}
	for ref, want := range map[string]string{a.Digest: "png a", b.Digest: "png b"} {
		path := filepath.Join(dir, ref)
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v", ref, got, err)
		}
		if err := home.CheckPrivate(path); err != nil {
			t.Fatalf("the request image is not private: %v", err)
		}
	}
	if n, err := s.CopyRequestImages(bg, dir, []vocab.Message{user}); err != nil || n != 0 {
		t.Fatalf("a second copy = %d, %v; want nothing written", n, err)
	}
	bad, err := vocab.NewMessage(vocab.RoleUser, vocab.ImageBlock("image/png", "file:"+strings.Repeat("0", 64)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CopyRequestImages(bg, dir, []vocab.Message{bad}); err == nil {
		t.Fatal("an image that is not stored was copied")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("request images %v, want the two copies only", entries)
	}
}

// requestImage is a store holding one image, a request carrying it and an
// empty request-images directory.
func requestImage(t *testing.T, data string) (*attachments.Store, attachments.FileRef, vocab.Message, string) {
	t.Helper()
	s := newStore(t, attachments.Config{})
	fr, err := s.SaveFile(bg, "a.png", strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	m, err := vocab.NewMessage(vocab.RoleUser, vocab.ImageBlock("image/png", fr.Ref.String()))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "request-images")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return s, fr, m, dir
}

// wantOnly fails unless dir holds exactly the private file name with data.
func wantOnly(t *testing.T, dir, name, data string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("request images %v, %v; want %s only", entries, err, name)
	}
	path := filepath.Join(dir, name)
	if got, err := os.ReadFile(path); err != nil || string(got) != data {
		t.Fatalf("%s = %q, %v; want %q", name, got, err, data)
	}
	if err := home.CheckPrivate(path); err != nil {
		t.Fatalf("the request image is not private: %v", err)
	}
}

// K16: a request image is staged and then published whole. A request that
// runs while another's copy is staged but not published sees no file, writes
// its own, and is not undone when the first copy then fails.
func TestCopyRequestImagesPublishesWholeFiles(t *testing.T) {
	const data = "png bytes, published whole"
	s, fr, m, dir := requestImage(t, data)
	path := filepath.Join(dir, fr.Digest)
	calls := 0
	attachments.SetBeforePublish(t, func(tmp string) error {
		calls++
		if got, err := os.ReadFile(tmp); err != nil || string(got) != data {
			t.Errorf("staged %q, %v; want the verified bytes", got, err)
		}
		if calls > 1 {
			return nil
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the image is visible before it is published: %v", err)
		}
		if n, err := s.CopyRequestImages(bg, dir, []vocab.Message{m}); err != nil || n != 1 {
			t.Errorf("concurrent copy = %d, %v; want 1 written", n, err)
		}
		return errors.New("staging failed")
	})
	if n, err := s.CopyRequestImages(bg, dir, []vocab.Message{m}); !herr.Has(err, home.ReasonIO) || n != 0 {
		t.Fatalf("the failing copy = %d, %v; want home/io", n, err)
	}
	wantOnly(t, dir, fr.Digest, data)
}

// K16: an entry is kept only when it is the image: a truncated, altered,
// widened or linked entry is rebuilt; a directory at the name is refused.
func TestCopyRequestImagesRebuildsABadEntry(t *testing.T) {
	const data = "png bytes, checked on reuse"
	cases := map[string]func(t *testing.T, path string){
		"truncated": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(data[:5]), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"altered": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(strings.ToUpper(data)), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"widened": func(t *testing.T, path string) {
			f, err := home.CreatePrivateFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(data); err != nil {
				t.Fatal(err)
			}
			f.Close()
			widen.Dir(t, path)
			if home.CheckPrivate(path) == nil {
				t.Fatal("the entry was not widened")
			}
		},
		"link": func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.WriteFile(target, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Skipf("no symbolic links here: %v", err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			s, fr, m, dir := requestImage(t, data)
			plant(t, filepath.Join(dir, fr.Digest))
			if n, err := s.CopyRequestImages(bg, dir, []vocab.Message{m}); err != nil || n != 1 {
				t.Fatalf("CopyRequestImages = %d, %v; want the entry rebuilt", n, err)
			}
			wantOnly(t, dir, fr.Digest, data)
		})
	}
	t.Run("directory", func(t *testing.T) {
		s, fr, m, dir := requestImage(t, data)
		if err := os.Mkdir(filepath.Join(dir, fr.Digest), 0o700); err != nil {
			t.Fatal(err)
		}
		if n, err := s.CopyRequestImages(bg, dir, []vocab.Message{m}); !herr.Has(err, blob.ReasonCorrupt) || n != 0 {
			t.Fatalf("CopyRequestImages over a directory = %d, %v; want attachment/corrupt", n, err)
		}
	})
}
