package soffice_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// workbookXML is a workbook part over sheets Summary and Data, with a print
// area on Summary and no definedNames element unless names is set.
func workbookXML(views, names string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		views + `<sheets><sheet name="Summary" sheetId="1" r:id="rId1"/><sheet name="Data" sheetId="2" r:id="rId2"/>` +
		`<sheet name="O'Brien &amp; Co" sheetId="3" r:id="rId3"/></sheets>` + names + `<calcPr calcId="191029"/></workbook>`
}

// xlsx writes a workbook with the given workbook part into dir.
func xlsx(t *testing.T, dir, part string) string {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, body := range map[string]string{
		"[Content_Types].xml":      `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"xl/workbook.xml":          part,
		"xl/worksheets/sheet2.xml": `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/></worksheet>`,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(dir, "source.xlsx")
	if err := os.WriteFile(in, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return in
}

func hash(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// Scenario: an invalid range is refused before soffice starts (M5-TC-06,
// DH-T-MEDIA-16): a missing sheet fails with office/range and the fake records
// no start, not even a version probe; Data!A1:B2 yields the fake's fixed PNG,
// drawn from a copy whose print area is the range, and the source is unchanged.
func TestRangeRefusedBeforeSofficeStarts(t *testing.T) {
	bin := fakesoffice.Build(t)
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	e := newEngine(t, soffice.Options{Config: soffice.Config{Path: bin}, Env: subprocess.Env(fo.Env()), Plan: unconfined()}, &recorder{})
	dir := t.TempDir()
	in := xlsx(t, dir, workbookXML(`<bookViews><workbookView xWindow="0" activeTab="0"/></bookViews>`,
		`<definedNames><definedName name="_xlnm.Print_Area" localSheetId="0">Summary!$A$1:$C$3</definedName></definedNames>`))
	before := hash(t, in)
	out := filepath.Join(dir, "result.png")

	missing, err := office.ParseRange("", "Missing!A1:B2")
	if err != nil {
		t.Fatalf("ParseRange = %v", err)
	}
	err = e.RenderRange(t.Context(), in, out, missing)
	if herr.Kind(err) != office.ReasonRange || !strings.Contains(err.Error(), `no sheet "Missing"`) {
		t.Fatalf("RenderRange(Missing!A1:B2) = %v, want %s naming the sheet", err, office.ReasonRange)
	}
	if recs := fakesoffice.Records(t, fo.Record); len(recs) != 0 {
		t.Fatalf("fake soffice recorded %q for a refused range, want no start", recs)
	}

	data, err := office.ParseRange("", "Data!a1:b2")
	if err != nil {
		t.Fatalf("ParseRange = %v", err)
	}
	if err := e.RenderRange(t.Context(), in, out, data); err != nil {
		t.Fatalf("RenderRange(Data!A1:B2) = %v", err)
	}
	if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, fakesoffice.RangePNG) {
		t.Fatalf("range image = %d bytes, %v; want the fake's fixed PNG", len(got), err)
	}
	if !slices.ContainsFunc(fakesoffice.Records(t, fo.Record), func(l string) bool {
		return strings.HasPrefix(l, "range ") && strings.HasSuffix(l, " Data!$A$1:$B$2 tab=1 sheet=1")
	}) {
		t.Fatalf("records %q: the copy's print area is not Data!$A$1:$B$2 on the active sheet", fakesoffice.Records(t, fo.Record))
	}
	if hash(t, in) != before {
		t.Fatal("the source workbook changed")
	}
	if got := names(t, dir); !slices.Equal(got, []string{"result.png", "source.xlsx"}) {
		t.Fatalf("scratch directory holds %v, want only the source and the image", got)
	}
	gone(t, fo.Record)
}

// PrepareRange keeps one print area, the range's, on the active sheet, with or
// without a definedNames or bookViews element, and quotes the sheet name.
func TestPrepareRangeSetsOnePrintArea(t *testing.T) {
	for name, c := range map[string]struct {
		part, sheet, want string
	}{
		"replaces": {workbookXML(`<bookViews><workbookView activeTab="0"/></bookViews>`,
			`<definedNames><definedName name="_xlnm.Print_Area" localSheetId="0">Summary!$A$1:$C$3</definedName><definedName name="Keep">Data!$A$1</definedName></definedNames>`),
			"Data", `localSheetId="1">Data!$B$2:$F$20</definedName><definedName name="Keep">`},
		"adds names": {workbookXML(`<bookViews><workbookView/></bookViews>`, ""),
			"O'Brien & Co", `localSheetId="2">'O''Brien &amp; Co'!$B$2:$F$20</definedName></definedNames><calcPr`},
		"adds views": {workbookXML("", "<definedNames/>"), "", `localSheetId="0">Summary!$B$2:$F$20</definedName></definedNames>`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			in := xlsx(t, dir, c.part)
			copyPath := filepath.Join(dir, "copy.xlsx")
			if err := soffice.PrepareRange(in, copyPath, office.Range{Sheet: c.sheet, Cells: "F20:B2"}); err != nil {
				t.Fatalf("PrepareRange = %v", err)
			}
			zr, err := zip.OpenReader(copyPath)
			if err != nil {
				t.Fatal(err)
			}
			defer zr.Close()
			if len(zr.File) != 3 {
				t.Fatalf("copy has %d entries, want 3", len(zr.File))
			}
			rc, err := zr.Open("xl/workbook.xml")
			if err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			b.ReadFrom(rc)
			rc.Close()
			got := b.String()
			index := map[string]int{"": 0, "Data": 1, "O'Brien & Co": 2}[c.sheet]
			if strings.Count(got, "_xlnm.Print_Area") != 1 || !strings.Contains(got, c.want) ||
				strings.Count(got, "activeTab=") != 1 || !strings.Contains(got, fmt.Sprintf(`activeTab="%d"`, index)) {
				t.Fatalf("workbook part = %s", got)
			}
		})
	}
}
