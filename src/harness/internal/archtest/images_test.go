package archtest

import (
	"os"
	"testing"
	"testing/fstest"
)

// TestOnlyAttachmentsDecodeImages is the sole-decoder rule of DH-D-STORAGE-4
// over the real harness module: no non-test file outside
// internal/storage/attachments and internal/testkit decodes an image or
// registers an image decoder.
func TestOnlyAttachmentsDecodeImages(t *testing.T) {
	found, err := ImageDecoders(os.DirFS(moduleDirs[HarnessModule]))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// The rule names each outside decode and none inside the owner, in tests or in
// testdata; encoding is not decoding.
func TestImageDecoderChecksCatchViolations(t *testing.T) {
	file := func(src string) *fstest.MapFile { return &fstest.MapFile{Data: []byte("package p\n" + src)} }
	for _, tc := range []struct {
		name  string
		files fstest.MapFS
		found int
	}{
		{"clean", fstest.MapFS{"a/a.go": file(`import "image"; var _ = image.Rect`)}, 0},
		{"encoding", fstest.MapFS{"a/a.go": file(`import ("image/png"; "image/jpeg"); var _, _ = png.Encode, jpeg.Encode`)}, 0},
		{"image.Decode", fstest.MapFS{"a/a.go": file(`import "image"; var _, _ = image.Decode, image.DecodeConfig`)}, 2},
		{"renamed gif", fstest.MapFS{"a/a.go": file(`import g "image/gif"; var _ = g.DecodeAll`)}, 1},
		{"blank format imports", fstest.MapFS{"a/a.go": file(`import (_ "image/png"; _ "golang.org/x/image/webp"; _ "image")`)}, 2},
		{"webp decode", fstest.MapFS{"a/a.go": file(`import "golang.org/x/image/webp"; var _ = webp.Decode`)}, 1},
		{"dot import", fstest.MapFS{"a/a.go": file(`import . "image/jpeg"; var _ = Decode`)}, 1},
		{"a local named image", fstest.MapFS{"a/a.go": file(`type t struct{}; func (t) Decode() {}; func f() { var image t; image.Decode() }`)}, 0},
		{"the owner and test kit are exempt", fstest.MapFS{
			"a/a.go":                    file(""),
			ImageOwner + "/i.go":        file(`import ("image"; _ "image/png"); var _ = image.Decode`),
			ImageOwner + "/sub/i.go":    file(`import "image/gif"; var _ = gif.Decode`),
			TestkitDir + "/corpus/c.go": file(`import "image"; var _ = image.Decode`),
		}, 0},
		{"a lookalike owner is not exempt", fstest.MapFS{ImageOwner + "x/i.go": file(`import "image"; var _ = image.Decode`)}, 1},
		{"tests and testdata are exempt", fstest.MapFS{"a/a.go": file(""), "a/a_test.go": file(`import "image"; var _ = image.Decode`), "a/testdata/x.go": file(`import _ "image/png"`)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := ImageDecoders(tc.files)
			if err != nil || len(found) != tc.found {
				t.Errorf("ImageDecoders = %q, %v; want %d", found, err, tc.found)
			}
		})
	}
	if _, err := ImageDecoders(fstest.MapFS{}); err == nil {
		t.Error("an empty tree passed")
	}
}
