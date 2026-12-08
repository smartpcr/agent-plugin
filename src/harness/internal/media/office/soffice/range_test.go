package soffice_test

import (
	"crypto/sha256"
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

// book writes the workbook b into dir as source.xlsx.
func book(t *testing.T, dir string, b []byte) string {
	t.Helper()
	in := filepath.Join(dir, "source.xlsx")
	if err := os.WriteFile(in, b, 0o600); err != nil {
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
// no start, not even a version probe. Data!A1:Z200 - more than one printed page
// as the sheet is laid out - is printed from a copy fit to one page, whose only
// visible sheet is Data and whose print area is the range, to a one-page PDF;
// the source is unchanged and the copy removed.
func TestRangeRefusedBeforeSofficeStarts(t *testing.T) {
	bin := fakesoffice.Build(t)
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	e := newEngine(t, soffice.Options{Config: soffice.Config{Path: bin}, Env: subprocess.Env(fo.Env()), Plan: unconfined()}, &recorder{})
	dir := t.TempDir()
	in := book(t, dir, fakesoffice.Workbook(`<definedName name="_xlnm.Print_Area" localSheetId="0">Summary!$A$1:$C$3</definedName>`,
		fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "Data"}, fakesoffice.Sheet{Name: "Notes"}))
	before := hash(t, in)
	out := filepath.Join(dir, "result.pdf")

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
	if err := e.RenderRange(t.Context(), in, filepath.Join(dir, "result.png"), office.Range{Cells: "A1"}); herr.Kind(err) != office.ReasonUnsupportedFormat {
		t.Fatalf("RenderRange to a PNG = %v, want %s", err, office.ReasonUnsupportedFormat)
	}

	data, err := office.ParseRange("", "Data!a1:z200")
	if err != nil {
		t.Fatalf("ParseRange = %v", err)
	}
	if err := e.RenderRange(t.Context(), in, out, data); err != nil {
		t.Fatalf("RenderRange(Data!A1:Z200) = %v", err)
	}
	if got, err := os.ReadFile(out); err != nil || !strings.HasPrefix(string(got), "%PDF-") || !strings.Contains(string(got), "/Count 1 ") {
		t.Fatalf("range PDF = %q, %v; want one page", got, err)
	}
	if !slices.ContainsFunc(fakesoffice.Records(t, fo.Record), func(l string) bool {
		return strings.HasPrefix(l, "range ") && strings.HasSuffix(l, " Data!$A$1:$Z$200 tab=1 sheet=1 visible=1 fit=1 pages=1")
	}) {
		t.Fatalf("records %q: the copy did not print Data!$A$1:$Z$200 alone on one page", fakesoffice.Records(t, fo.Record))
	}
	if hash(t, in) != before {
		t.Fatal("the source workbook changed")
	}
	if got := names(t, dir); !slices.Equal(got, []string{"result.pdf", "source.xlsx"}) {
		t.Fatalf("scratch directory holds %v, want only the source and the PDF", got)
	}
	gone(t, fo.Record)
}

// The fake paginates as Calc does, so a copy that is not fit to one page is
// caught: the same range with only its print area set prints on 4x3 pages plus
// one for each other visible sheet.
func TestUnfitRangePrintsOnManyPages(t *testing.T) {
	bin := fakesoffice.Build(t)
	fo := fakesoffice.Options{Record: filepath.Join(t.TempDir(), "record")}
	e := newEngine(t, soffice.Options{Config: soffice.Config{Path: bin}, Env: subprocess.Env(fo.Env()), Plan: unconfined()}, &recorder{})
	dir := t.TempDir()
	in := filepath.Join(dir, "range-unfit.xlsx")
	if err := os.WriteFile(in, fakesoffice.Workbook(`<definedName name="_xlnm.Print_Area" localSheetId="1">Data!$A$1:$Z$200</definedName>`,
		fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "Data"}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.ToPDF(t.Context(), in, filepath.Join(dir, "unfit.pdf")); err != nil {
		t.Fatalf("ToPDF = %v", err)
	}
	if !slices.ContainsFunc(fakesoffice.Records(t, fo.Record), func(l string) bool {
		return strings.HasSuffix(l, " Data!$A$1:$Z$200 tab=0 sheet=1 visible=2 fit=0 pages=13")
	}) {
		t.Fatalf("records %q: an unfit range was not paginated", fakesoffice.Records(t, fo.Record))
	}
	gone(t, fo.Record)
}
