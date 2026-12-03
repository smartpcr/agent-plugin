package core

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"golang.org/x/image/font/gofont/goregular"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// archive is a ZIP of the named parts.
func archive(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, body := range parts {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// fontDir holds one installed font file whose family is "Go".
func fontDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fonts", "truetype")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Go-Regular.ttf"), goregular.TTF, 0o600); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "broken.ttf"), []byte("not a font"), 0o600)
	os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("Missing Sans"), 0o600)
	return filepath.Dir(dir)
}

// DH-T-LIBREOFFICEKIT-4: documents that name an installed and a missing font
// family report exactly the missing one; a binary doc reports an empty list.
func TestMissingFonts(t *testing.T) {
	cases := []struct {
		f     office.Format
		parts map[string]string
	}{
		{office.FormatDOCX, map[string]string{
			"word/document.xml":  `<w:document xmlns:w="w"><w:r><w:rFonts w:ascii="Ignored Here"/></w:r></w:document>`,
			"word/fontTable.xml": `<w:fonts xmlns:w="w"><w:font w:name="Go"/><w:font w:name="Missing Sans"/><w:font w:name="go"/></w:fonts>`,
		}},
		{office.FormatXLSX, map[string]string{
			"xl/styles.xml": `<styleSheet><fonts><font><name val="Go"/></font><font><name val="Missing Sans"/></font></fonts></styleSheet>`,
		}},
		{office.FormatPPTX, map[string]string{
			"ppt/theme/theme1.xml":  `<a:theme xmlns:a="a"><a:latin typeface="Go"/><a:latin typeface=""/></a:theme>`,
			"ppt/slides/slide1.xml": `<p:sld xmlns:a="a" xmlns:p="p"><a:latin typeface="+mn-lt"/><a:latin typeface="Missing Sans"/></p:sld>`,
		}},
		{office.FormatODT, map[string]string{
			"content.xml": `<office:document-content xmlns:style="s" xmlns:svg="v"><style:font-face style:name="G" svg:font-family="'Go'"/><style:font-face style:name="M" svg:font-family="&apos;Missing Sans&apos;"/></office:document-content>`,
		}},
	}
	dir := fontDir(t)
	for _, c := range cases {
		t.Run(string(c.f), func(t *testing.T) {
			s := newService(t, Config{FontDirs: []string{dir}}, newEngine())
			var opens atomic.Int32
			r, err := s.Convert(t.Context(), source("doc."+string(c.f), c.f, archive(t, c.parts), fs.Version{}, &opens), office.Target{Format: office.FormatPDF})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Release()
			if got := r.MissingFonts(); !slices.Equal(got, []string{"Missing Sans"}) {
				t.Fatalf("MissingFonts = %q, want [Missing Sans]", got)
			}
		})
	}

	t.Run("a binary doc names no fonts", func(t *testing.T) {
		s := newService(t, Config{FontDirs: []string{dir}}, newEngine())
		var opens atomic.Int32
		doc := append([]byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"), "Missing Sans"...)
		r, err := s.PDF(t.Context(), source("old.doc", office.FormatDOC, doc, fs.Version{}, &opens))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Release()
		if got := r.MissingFonts(); got == nil || len(got) != 0 {
			t.Fatalf("MissingFonts = %#v, want an empty list", got)
		}
	})

	t.Run("the report names at most its bound of families", func(t *testing.T) {
		var b bytes.Buffer
		b.WriteString("<w:fonts>")
		for i := range maxReportedFamily + 10 {
			b.WriteString(`<w:font w:name="Family ` + string(rune('A'+i%26)) + string(rune('A'+i/26)) + `"/>`)
		}
		b.WriteString("</w:fonts>")
		in := filepath.Join(t.TempDir(), "many.docx")
		os.WriteFile(in, archive(t, map[string]string{"word/fontTable.xml": b.String()}), 0o600)
		if got := requestedFonts(in, office.FormatDOCX); len(got) != maxReportedFamily {
			t.Fatalf("requestedFonts named %d families, want %d", len(got), maxReportedFamily)
		}
	})
}
