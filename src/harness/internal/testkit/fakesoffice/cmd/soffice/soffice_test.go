package main

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
)

// pngTo is a Draw PNG export of w by h pixels, as the renderer asks for it.
func pngTo(w, h string) string {
	return `png:draw_png_Export:{"PixelWidth":{"type":"long","value":"` + w + `"},"PixelHeight":{"type":"long","value":"` + h + `"}}`
}

// profileArg is -env:UserInstallation naming dir as a file URL, as the
// renderer encodes it.
func profileArg(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "-env:UserInstallation=file://" + p
}

// runMain runs main with args and returns what it printed; main must not exit.
func runMain(t *testing.T, args ...string) string {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	oldArgs, oldOut, oldErr := os.Args, os.Stdout, os.Stderr
	os.Args, os.Stdout, os.Stderr = append([]string{"soffice"}, args...), out, out
	defer func() { os.Args, os.Stdout, os.Stderr = oldArgs, oldOut, oldErr }()
	main()
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The fake prints the version asked for, or LibreOffice's.
func TestMainPrintsItsVersion(t *testing.T) {
	if got := runMain(t, "--version"); got != fakesoffice.Version+"\n" {
		t.Errorf("version %q, want %q", got, fakesoffice.Version)
	}
	t.Setenv("FAKE_SOFFICE_VERSION", "LibreOffice 7.0")
	if got := runMain(t, "--version"); got != "LibreOffice 7.0\n" {
		t.Errorf("version %q, want the one asked for", got)
	}
}

// Each conversion writes what LibreOffice would name, with the fake's body for
// its format, and records the run.
func TestMainConverts(t *testing.T) {
	dir, profile := t.TempDir(), t.TempDir()
	rec := filepath.Join(dir, "record.txt")
	t.Setenv("FAKE_SOFFICE_RECORD", rec)
	t.Setenv("FAKE_SOFFICE_NOISE", "40")
	t.Setenv("FAKE_SOFFICE_SLEEP", "1ms")
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	convert := func(to, in string) string {
		return runMain(t, "--headless", profileArg(profile), "--convert-to", to, "--outdir", dir, in)
	}

	if out := convert("pdf", write("letter.docx", "docx")); !strings.Contains(out, "letter.pdf using filter : pdf") || !strings.HasPrefix(out, "warn: fake soffice noise line") {
		t.Errorf("pdf printed %q", out)
	}
	if got := read("letter.pdf"); got != fakesoffice.PDF {
		t.Errorf("letter.pdf %q, want the fake PDF", got)
	}

	ranged := write("cut.pdf", fakesoffice.PDF+rangeMark+"\n")
	convert(`pdf:writer_pdf_Export:{"PageRange":{"type":"string","value":"2"}}`, ranged)
	if got := read("cut.pdf"); got != fakesoffice.PDF+pageMark+"2\n"+rangeMark+"\n" {
		t.Errorf("a page range wrote %q", got)
	}
	convert(pngTo("40", "30"), filepath.Join(dir, "cut.pdf"))
	if got := read("cut.png"); got != string(fakesoffice.RangeImage(40, 30)) {
		t.Error("a page of a range print is not the range image")
	}

	book := write("range-sales.xlsx", string(fakesoffice.Workbook(
		`<definedName name="_xlnm.Print_Area" localSheetId="0">Sales!$A$1:$L$60</definedName>`,
		fakesoffice.Sheet{Name: "Sales"})))
	convert("pdf", book)
	if got := read("range-sales.pdf"); got != fakesoffice.PDFPages(4)+rangeMark+"\n" {
		t.Errorf("a range copy printed %q", got)
	}

	convert("txt", write("notes.txt", "plain text"))
	if got := read("notes.txt"); got != "plain text" {
		t.Errorf("a copy wrote %q", got)
	}
	convert("csv:Text - txt - csv (StarCalc):44,34,76,1,,0,false,true,false,false,false,-1", write("book.xlsx", "xlsx"))
	for _, n := range []string{"book-Sheet1.csv", "book-Sheet2.csv"} {
		if got := read(n); got != "xlsx" {
			t.Errorf("%s %q", n, got)
		}
	}

	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"start ", "convert ", "page ", " 2 40x30 range", "range ", "Sales!$A$1:$L$60 tab=0 sheet=0 visible=1 fit=0 pages=4"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("record lacks %q:\n%s", want, b)
		}
	}
}

// rangeOf reads the print area, active tab and fit of a range copy, and fails
// for a copy it cannot print.
func TestRangeOf(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	area := `<definedName name="_xlnm.Print_Area" localSheetId="0">Data!$B$2:$D$9</definedName>`
	fitted := fakesoffice.Sheet{Name: "Data", Body: `<sheetPr><pageSetUpPr fitToPage="1"/></sheetPr><sheetData/><pageSetup fitToWidth="1" fitToHeight="1"/>`}
	got, pages, err := rangeOf(write("fit.xlsx", fakesoffice.Workbook(area, fitted, fakesoffice.Sheet{Name: "Other"})))
	if want := "Data!$B$2:$D$9 tab=0 sheet=0 visible=2 fit=1 pages=1"; err != nil || got != want || pages != 1 {
		t.Errorf("fitted: %q %d %v, want %q", got, pages, err, want)
	}

	for _, c := range []struct{ name, file string }{
		{"not a zip", write("bad.xlsx", []byte("not a zip"))},
		{"no print area", write("none.xlsx", fakesoffice.Workbook("", fakesoffice.Sheet{Name: "Data"}))},
		{"not a cell area", write("named.xlsx", fakesoffice.Workbook(
			`<definedName name="_xlnm.Print_Area" localSheetId="0">Data!Totals</definedName>`, fakesoffice.Sheet{Name: "Data"}))},
		{"no active sheet", write("tab.xlsx", fakesoffice.Zip(map[string]string{
			"xl/workbook.xml": `<workbook><bookViews><workbookView activeTab="3"/></bookViews><sheets><sheet name="A"/></sheets>` +
				`<definedNames><definedName name="_xlnm.Print_Area">A!$A$1:$B$2</definedName></definedNames></workbook>`}))},
		{"no relationships", write("rels.xlsx", fakesoffice.Zip(map[string]string{
			"xl/workbook.xml": `<workbook><bookViews><workbookView activeTab="0"/></bookViews><sheets><sheet name="A"/></sheets>` +
				`<definedNames><definedName name="_xlnm.Print_Area">A!$A$1:$B$2</definedName></definedNames></workbook>`}))},
		{"a missing sheet part", write("part.xlsx", fakesoffice.Zip(map[string]string{
			"xl/workbook.xml": `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><bookViews><workbookView activeTab="0"/></bookViews>` +
				`<sheets><sheet name="A" r:id="rId1"/></sheets><definedNames><definedName name="_xlnm.Print_Area">A!$A$1:$B$2</definedName></definedNames></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="/xl/worksheets/gone.xml"/></Relationships>`}))},
	} {
		if got, _, err := rangeOf(c.file); err == nil {
			t.Errorf("%s: %q, want an error", c.name, got)
		}
	}
}

// pageImage draws a PNG of the size asked for, of the page a PDF filter cut,
// and refuses options it cannot read and sizes LibreOffice would not draw.
func TestPageImage(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.pdf")
	if err := os.WriteFile(plain, []byte(fakesoffice.PDF+pageMark+"3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, page, err := pageImage(pngTo("8", "6"), plain)
	if err != nil || page != "3 8x6" {
		t.Fatalf("page %q, %v", page, err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("decode the page image: %v", err)
	}
	if img.Bounds().Dx() != 8 || img.Bounds().Dy() != 6 {
		t.Fatalf("image %v; want 8x6", img.Bounds())
	}
	t.Setenv("FAKE_SOFFICE_PNG_SIZE", "1")
	if _, page, err := pageImage(pngTo("8", "6"), plain); err != nil || page != "3 9x6" {
		t.Errorf("a wrong size %q, %v; want 3 9x6", page, err)
	}
	for _, c := range []struct{ name, to, in string }{
		{"options not JSON", "png:draw_png_Export:{", plain},
		{"no input", pngTo("8", "6"), filepath.Join(dir, "gone.pdf")},
		{"no size", pngTo("0", "6"), plain},
		{"too large", pngTo("4096", "4096"), plain},
	} {
		if _, page, err := pageImage(c.to, c.in); err == nil {
			t.Errorf("%s: %q, want an error", c.name, page)
		}
	}
}

// checkProfile accepts only a plain file URL naming a directory.
func TestCheckProfile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkProfile([]string{"--headless", profileArg(dir)}); err != nil {
		t.Errorf("a profile directory: %v", err)
	}
	for _, c := range []struct {
		name string
		args []string
	}{
		{"none", []string{"--headless"}},
		{"not a file URL", []string{"-env:UserInstallation=http://host/x"}},
		{"a query", []string{profileArg(dir) + "?x=1"}},
		{"a file", []string{profileArg(file)}},
		{"a host", []string{"-env:UserInstallation=file://server/share/profile"}},
	} {
		if err := checkProfile(c.args); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
}

// The argument helpers read what LibreOffice's command line holds.
func TestArgumentHelpers(t *testing.T) {
	args := []string{"--headless", "--convert-to", "pdf", "--outdir"}
	if !has(args, "--headless") || has(args, "--version") {
		t.Error("has")
	}
	if value(args, "--convert-to") != "pdf" || value(args, "--outdir") != "" || value(args, "--infilter") != "" {
		t.Error("value")
	}
	for to, want := range map[string]string{
		"csv": "", "csv:Text": "", "csv:Text:44,34": "",
		"csv:Text - txt - csv (StarCalc):44,34,76,1,,0,false,true,false,false,false,2": "2",
	} {
		if got := csvSheet(to); got != want {
			t.Errorf("csvSheet(%q) = %q, want %q", to, got, want)
		}
	}
	if option("pdf", "PageRange") != "" || option(`pdf:writer_pdf_Export:{"PageRange":{"value":"4"}}`, "PageRange") != "4" {
		t.Error("option")
	}
	if colNumber("A") != 1 || colNumber("Z") != 26 || colNumber("AA") != 27 {
		t.Error("colNumber")
	}
}

// record appends to the record file when one is set, and never fails a run.
func TestRecord(t *testing.T) {
	t.Setenv("FAKE_SOFFICE_RECORD", "")
	record("nowhere")
	dir := t.TempDir()
	t.Setenv("FAKE_SOFFICE_RECORD", dir)
	record("into a directory")
	p := filepath.Join(dir, "record.txt")
	t.Setenv("FAKE_SOFFICE_RECORD", p)
	record("one")
	record("two")
	if b, err := os.ReadFile(p); err != nil || string(b) != "one\ntwo\n" {
		t.Errorf("record %q, %v", b, err)
	}
}
