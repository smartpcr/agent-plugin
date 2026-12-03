package core

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
			"word/document.xml":  `<w:document xmlns:w="w"><w:r><w:rFonts w:ascii="Go"/></w:r></w:document>`,
			"word/fontTable.xml": `<w:fonts xmlns:w="w"><w:font w:name="Go"/><w:font w:name="Missing Sans"/><w:font w:name="go"/></w:fonts>`,
		}},
		// Fonts used directly, with no font table.
		{office.FormatDOCX, map[string]string{
			"word/document.xml": `<w:document xmlns:w="w"><w:r><w:rFonts w:ascii="Go" w:hAnsi="Missing Sans"/></w:r></w:document>`,
			"word/header1.xml":  `<w:hdr xmlns:w="w"><w:r><w:rFonts w:eastAsia="go" w:cs="Missing Sans"/></w:r></w:hdr>`,
		}},
		// Fonts named through the theme: only the slots the document uses.
		{office.FormatDOCX, map[string]string{
			"word/styles.xml": `<w:styles xmlns:w="w"><w:rFonts w:asciiTheme="minorHAnsi" w:eastAsiaTheme="majorEastAsia"/></w:styles>`,
			"word/theme/theme1.xml": `<a:theme xmlns:a="a"><a:fontScheme>` +
				`<a:majorFont><a:latin typeface="Unused Major"/><a:ea typeface="Go"/><a:font script="Jpan" typeface="Unused Script"/></a:majorFont>` +
				`<a:minorFont><a:latin typeface="Missing Sans"/><a:ea typeface="Unused Minor"/></a:minorFont></a:fontScheme></a:theme>`,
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
	for i, c := range cases {
		t.Run(fmt.Sprintf("%s-%d", c.f, i), func(t *testing.T) {
			s := newService(t, Config{FontDirs: []string{dir}}, newEngine())
			var opens atomic.Int32
			r, err := s.Convert(t.Context(), source("doc."+string(c.f), c.f, archive(t, c.parts), fs.Version{}, &opens), office.Target{Format: office.FormatPDF})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Release()
			if got := r.MissingFonts(); !slices.Equal(got, []string{"Missing Sans"}) || r.FontsIncomplete() {
				t.Fatalf("MissingFonts = %q (incomplete %v), want [Missing Sans] from a whole read", got, r.FontsIncomplete())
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
		got, err := requestedFonts(in, office.FormatDOCX)
		if len(got) != maxReportedFamily || !errors.Is(err, errTooManyFamilies) {
			t.Fatalf("requestedFonts named %d families (%v), want %d and %v", len(got), err, maxReportedFamily, errTooManyFamilies)
		}
	})
}

// A part or font that cannot be read is reported as an incomplete scan, not
// as a clean list: what was read is kept and the reason is given.
func TestIncompleteFontReport(t *testing.T) {
	write := func(t *testing.T, body []byte) string {
		in := filepath.Join(t.TempDir(), "doc.docx")
		if err := os.WriteFile(in, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return in
	}
	raw := func(t *testing.T, h *zip.FileHeader, body string) []byte {
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		w, err := zw.CreateRaw(h)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
		zw.Close()
		return b.Bytes()
	}
	cases := []struct {
		name string
		in   []byte
		want []string
		says string
	}{
		{"malformed XML", archive(t, map[string]string{"word/fontTable.xml": `<w:fonts><w:font w:name="Missing Sans"/><w:font w:name=`}),
			[]string{"Missing Sans"}, "word/fontTable.xml"},
		{"unreadable part", raw(t, &zip.FileHeader{Name: "word/document.xml", Method: 99, CompressedSize64: 4, UncompressedSize64: 4}, "abcd"),
			nil, "word/document.xml"},
		{"over-limit part", raw(t, &zip.FileHeader{Name: "word/styles.xml", Method: zip.Store, CompressedSize64: 4, UncompressedSize64: maxFontPartBytes + 1}, "abcd"),
			nil, "part limit"},
		{"not an archive", []byte("plain text"), nil, "reading the document's fonts"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := requestedFonts(write(t, c.in), office.FormatDOCX)
			if !slices.Equal(got, c.want) || err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("requestedFonts = %q, %v; want %q and an error naming %q", got, err, c.want, c.says)
			}
		})
	}

	t.Run("an absent font directory is no gap; an unreadable font is", func(t *testing.T) {
		dir := fontDir(t)
		fo := &fonts{dirs: []string{filepath.Join(dir, "absent"), dir}}
		if got, err := fo.missing([]string{"Go", "Missing Sans"}); err != nil || !slices.Equal(got, []string{"Missing Sans"}) {
			t.Fatalf("missing = %q, %v", got, err)
		}
		os.WriteFile(filepath.Join(dir, "truetype", "broken.ttf"), []byte("not a font"), 0o600)
		fo = &fonts{dirs: []string{dir}}
		if got, err := fo.missing([]string{"Go", "Missing Sans"}); err == nil || !strings.Contains(err.Error(), "broken.ttf") || !slices.Equal(got, []string{"Missing Sans"}) {
			t.Fatalf("missing = %q, %v; want the list and broken.ttf named", got, err)
		}
	})

	t.Run("a result says its report is partial and the log says why", func(t *testing.T) {
		var logged bytes.Buffer
		s, err := New(Options{Config: Config{FontDirs: []string{fontDir(t)}}, Engine: newEngine(), Dir: t.TempDir(),
			Log: slog.New(slog.NewTextHandler(&logged, nil))})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		body := archive(t, map[string]string{"word/fontTable.xml": `<w:fonts><w:font w:name="Missing Sans"/><bad`})
		var opens atomic.Int32
		r, err := s.PDF(t.Context(), source("doc.docx", office.FormatDOCX, body, fs.Version{}, &opens))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Release()
		if !r.FontsIncomplete() || !slices.Equal(r.MissingFonts(), []string{"Missing Sans"}) || !strings.Contains(logged.String(), "incomplete") {
			t.Fatalf("incomplete %v, missing %q, log %q", r.FontsIncomplete(), r.MissingFonts(), logged.String())
		}
	})
}
