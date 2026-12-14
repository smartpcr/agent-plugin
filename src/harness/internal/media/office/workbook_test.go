package office_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	mainNS = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	relNS  = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
)

// book and sheet are what a reader sees of the prepared copy, by namespace and
// local name, whatever prefix the parts are written with.
type book struct {
	XMLName xml.Name
	Views   []struct {
		Attrs []xml.Attr `xml:",any,attr"`
	} `xml:"bookViews>workbookView"`
	Sheets []struct {
		Name  string `xml:"name,attr"`
		State string `xml:"state,attr"`
	} `xml:"sheets>sheet"`
	Names []struct {
		Name  string `xml:"name,attr"`
		Local string `xml:"localSheetId,attr"`
		Value string `xml:",chardata"`
	} `xml:"definedNames>definedName"`
}

type sheet struct {
	XMLName xml.Name
	Fit     []struct {
		Page string `xml:"fitToPage,attr"`
	} `xml:"sheetPr>pageSetUpPr"`
	Setup []struct {
		Attrs []xml.Attr `xml:",any,attr"`
	} `xml:"pageSetup"`
	Rows      []string   `xml:"sheetData>row>c>v"`
	RowBreaks []struct{} `xml:"rowBreaks"`
	ColBreaks []struct{} `xml:"colBreaks"`
	Print     []struct {
		Attrs []xml.Attr `xml:",any,attr"`
	} `xml:"printOptions"`
	HeaderFooter []struct{} `xml:"headerFooter"`
}

func write(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "book.xlsx")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func parts(t *testing.T, path string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name], _ = io.ReadAll(rc)
		rc.Close()
	}
	return out
}

func attr(attrs []xml.Attr, local string) (string, int) {
	v, n := "", 0
	for _, a := range attrs {
		if a.Name.Local == local {
			v, n = a.Value, n+1
		}
	}
	return v, n
}

// DH-D-MEDIA-7 (library spec §6): the copy prints the range and nothing else,
// on one page. Its sheet is the only visible and the active one, the range is
// its only print area, and the sheet fits to one page with no manual breaks,
// print titles, header, footer, printed headings or gridlines. A prefixed part, single-quoted attributes and missing elements are all
// rewritten by namespace; every other part and name is kept as it was.
func TestPrepareRangePrintsOnlyTheRangeOnOnePage(t *testing.T) {
	const data = `<sheetPr codeName="D"/><sheetData><row r="1"><c r="A1"><v>7</v></c></row></sheetData>` +
		`<printOptions headings="1" gridLines="1" horizontalCentered="1"/>` +
		`<pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/>` +
		`<pageSetup orientation="landscape" fitToHeight="0"/><headerFooter><oddFooter>&amp;P of &amp;N</oddFooter></headerFooter>` +
		`<rowBreaks count="1"><brk id="50" max="16383" man="1"/></rowBreaks>` +
		`<colBreaks count="1"><brk id="9" max="1048575" man="1"/></colBreaks>`
	plain := fakesoffice.Workbook(`<definedName name="_xlnm.Print_Area" localSheetId="0">Summary!$A$1:$C$3</definedName><definedName name="Keep">Data!$A$1</definedName>`+
		`<definedName name="_xlnm.Print_Titles" localSheetId="1">Data!$1:$1</definedName><definedName name="_xlnm.Print_Titles" localSheetId="0">Summary!$A:$A</definedName>`,
		fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "Data", Body: data}, fakesoffice.Sheet{Name: "O'Brien & Co"})
	prefixed := fakesoffice.Zip(map[string]string{
		"xl/workbook.xml": `<s:workbook xmlns:s='` + mainNS + `' xmlns:rel='` + relNS + `'><s:bookViews><s:workbookView firstSheet='0' activeTab='0'/></s:bookViews>` +
			`<s:sheets><s:sheet name='Summary' sheetId='1' rel:id='rId1'/><s:sheet name='Data' sheetId='2' rel:id='rId2' state='hidden'/></s:sheets></s:workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Target="/xl/worksheets/data.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": `<x:worksheet xmlns:x="` + mainNS + `"><x:sheetData/></x:worksheet>`,
		"xl/worksheets/data.xml":   `<x:worksheet xmlns:x="` + mainNS + `"><x:sheetData><x:row r="1"><x:c r="A1"><x:v>7</x:v></x:c></x:row></x:sheetData></x:worksheet>`,
		"xl/media/keep.bin":        "kept as stored",
	})
	bare := fakesoffice.Zip(map[string]string{
		"xl/workbook.xml": `<workbook xmlns="` + mainNS + `" xmlns:r="` + relNS + `"><sheets><sheet name="Summary" sheetId="1" r:id="rId1"/>` +
			`<sheet name="O'Brien &amp; Co" sheetId="3" r:id="rId3"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/><Relationship Id="rId3" Target="worksheets/sheet3.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": `<worksheet xmlns="` + mainNS + `"><sheetData/></worksheet>`,
		"xl/worksheets/sheet3.xml": `<worksheet xmlns="` + mainNS + `"><dimension ref="A1"/><sheetData/><drawing/></worksheet>`,
	})
	quarters := fakesoffice.Workbook("", fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "2024"}, fakesoffice.Sheet{Name: "Q1"})
	for name, c := range map[string]struct {
		in              []byte
		sheet           string
		index           string
		part, area      string
		visible, hidden []string
		names           int
	}{
		"replaces":  {plain, "Data", "1", "xl/worksheets/sheet2.xml", "Data!$B$2:$F$20", []string{"Data"}, []string{"Summary", "O'Brien & Co"}, 3},
		"prefixed":  {prefixed, "Data", "1", "xl/worksheets/data.xml", "Data!$B$2:$F$20", []string{"Data"}, []string{"Summary"}, 1},
		"adds both": {bare, "O'Brien & Co", "1", "xl/worksheets/sheet3.xml", "'O''Brien & Co'!$B$2:$F$20", []string{"O'Brien & Co"}, []string{"Summary"}, 1},
		"year":      {quarters, "2024", "1", "xl/worksheets/sheet2.xml", "'2024'!$B$2:$F$20", []string{"2024"}, []string{"Summary", "Q1"}, 1},
		"cell-like": {quarters, "Q1", "2", "xl/worksheets/sheet3.xml", "'Q1'!$B$2:$F$20", []string{"Q1"}, []string{"Summary", "2024"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			in := write(t, c.in)
			before := sha256.Sum256(c.in)
			copyPath := filepath.Join(t.TempDir(), "range-result.xlsx")
			if err := office.PrepareRange(in, copyPath, office.Range{Sheet: c.sheet, Cells: "F20:B2"}); err != nil {
				t.Fatalf("PrepareRange = %v", err)
			}
			if got, _ := os.ReadFile(in); sha256.Sum256(got) != before {
				t.Fatal("the source workbook changed")
			}
			src, out := parts(t, in), parts(t, copyPath)
			if len(out) != len(src) {
				t.Fatalf("copy has %d parts, want %d", len(out), len(src))
			}
			for p, b := range src {
				if p != "xl/workbook.xml" && p != c.part && !bytes.Equal(out[p], b) {
					t.Errorf("part %s changed", p)
				}
			}

			var wb book
			if err := xml.Unmarshal(out["xl/workbook.xml"], &wb); err != nil || wb.XMLName.Space != mainNS {
				t.Fatalf("workbook part %s: %v", out["xl/workbook.xml"], err)
			}
			var areas []string
			for _, n := range wb.Names {
				if n.Name == "_xlnm.Print_Area" {
					areas = append(areas, n.Local+" "+n.Value)
				}
				if n.Name == "_xlnm.Print_Titles" && n.Local == c.index {
					t.Fatalf("the sheet's print titles were kept: %s", out["xl/workbook.xml"])
				}
			}
			if len(areas) != 1 || areas[0] != c.index+" "+c.area || len(wb.Names) != c.names {
				t.Fatalf("print areas %q of %d names, want [%s %s]: %s", areas, len(wb.Names), c.index, c.area, out["xl/workbook.xml"])
			}
			if len(wb.Views) != 1 {
				t.Fatalf("%d workbook views: %s", len(wb.Views), out["xl/workbook.xml"])
			}
			if tab, n := attr(wb.Views[0].Attrs, "activeTab"); tab != c.index || n != 1 {
				t.Fatalf("activeTab = %q (%d of them), want %s: %s", tab, n, c.index, out["xl/workbook.xml"])
			}
			if _, n := attr(wb.Views[0].Attrs, "firstSheet"); n != 0 {
				t.Fatalf("firstSheet kept: %s", out["xl/workbook.xml"])
			}
			for _, s := range wb.Sheets {
				hidden := s.State == "hidden"
				if want := !strings.Contains(strings.Join(c.visible, "\x00"), s.Name); hidden != want {
					t.Errorf("sheet %q state %q, want hidden=%v", s.Name, s.State, want)
				}
			}

			var ws sheet
			if err := xml.Unmarshal(out[c.part], &ws); err != nil || ws.XMLName.Space != mainNS {
				t.Fatalf("sheet part %s: %v", out[c.part], err)
			}
			w, nw := attr(ws.Setup[0].Attrs, "fitToWidth")
			h, nh := attr(ws.Setup[0].Attrs, "fitToHeight")
			if len(ws.Fit) != 1 || ws.Fit[0].Page != "1" || len(ws.Setup) != 1 || w != "1" || h != "1" || nw != 1 || nh != 1 ||
				len(ws.RowBreaks)+len(ws.ColBreaks) != 0 {
				t.Fatalf("sheet part is not fit to one page: %s", out[c.part])
			}
			if len(ws.HeaderFooter) != 0 {
				t.Fatalf("header and footer kept: %s", out[c.part])
			}
			for _, p := range ws.Print {
				_, nh := attr(p.Attrs, "headings")
				_, ng := attr(p.Attrs, "gridLines")
				if nh+ng != 0 {
					t.Fatalf("printed headings or gridlines kept: %s", out[c.part])
				}
			}
			var src2 sheet
			_ = xml.Unmarshal(src[c.part], &src2)
			if strings.Join(ws.Rows, ",") != strings.Join(src2.Rows, ",") {
				t.Fatalf("cells %q, want %q", ws.Rows, src2.Rows)
			}
		})
	}
}

// The prepared parts keep the source's prefixes and the attributes they do not
// set: a prefixed workbook gains prefixed elements, a landscape page stays
// landscape and a codeName stays.
func TestPrepareRangeKeepsPrefixesAndOtherAttributes(t *testing.T) {
	in := write(t, fakesoffice.Zip(map[string]string{
		"xl/workbook.xml": `<s:workbook xmlns:s="` + mainNS + `" xmlns:r="` + relNS + `"><s:sheets><s:sheet name="A" sheetId="1" r:id="rId1"/></s:sheets></s:workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": `<x:worksheet xmlns:x="` + mainNS + `"><x:sheetPr codeName='A'/><x:sheetData/><x:pageSetup orientation='landscape' fitToWidth='3'/></x:worksheet>`,
	}))
	copyPath := filepath.Join(t.TempDir(), "copy.xlsx")
	if err := office.PrepareRange(in, copyPath, office.Range{Cells: "A1:B2"}); err != nil {
		t.Fatalf("PrepareRange = %v", err)
	}
	out := parts(t, copyPath)
	for part, want := range map[string][]string{
		"xl/workbook.xml": {`<s:bookViews><s:workbookView activeTab="0"/></s:bookViews><s:sheets>`,
			`</s:sheets><s:definedNames><s:definedName name="_xlnm.Print_Area" localSheetId="0">A!$A$1:$B$2</s:definedName></s:definedNames></s:workbook>`},
		"xl/worksheets/sheet1.xml": {`<x:sheetPr codeName='A'><x:pageSetUpPr fitToPage="1"/></x:sheetPr>`,
			`<x:pageSetup orientation='landscape' fitToWidth="1" fitToHeight="1"/>`},
	} {
		for _, w := range want {
			if !strings.Contains(string(out[part]), w) {
				t.Errorf("%s = %s, want it to contain %s", part, out[part], w)
			}
		}
	}
}

// CheckRange resolves the sheet ("" is the first) without writing anything; an
// unknown sheet is office/range naming the sheets, and a file that is not a
// workbook is office/invalid-document.
func TestCheckRange(t *testing.T) {
	in := write(t, fakesoffice.Workbook("", fakesoffice.Sheet{Name: "Summary"}, fakesoffice.Sheet{Name: "Data"}))
	if r, i, err := office.CheckRange(in, office.Range{Cells: "A1"}); err != nil || r.Sheet != "Summary" || i != 0 {
		t.Fatalf("CheckRange(A1) = %v, %d, %v", r, i, err)
	}
	if r, i, err := office.CheckRange(in, office.Range{Sheet: "Data", Cells: "A1"}); err != nil || r.Sheet != "Data" || i != 1 {
		t.Fatalf("CheckRange(Data!A1) = %v, %d, %v", r, i, err)
	}
	_, _, err := office.CheckRange(in, office.Range{Sheet: "Missing", Cells: "A1"})
	if herr.Kind(err) != office.ReasonRange || !strings.Contains(err.Error(), `no sheet "Missing"`) || !strings.Contains(err.Error(), `"Data"`) {
		t.Fatalf("CheckRange(Missing!A1) = %v", err)
	}
	if _, _, err := office.CheckRange(write(t, []byte("not a zip")), office.Range{Cells: "A1"}); herr.Kind(err) != office.ReasonInvalidDocument {
		t.Fatalf("CheckRange(not a zip) = %v", err)
	}
	if _, _, err := office.CheckRange(write(t, fakesoffice.Zip(map[string]string{"xl/workbook.xml": `<document/>`})), office.Range{Cells: "A1"}); herr.Kind(err) != office.ReasonInvalidDocument {
		t.Fatalf("CheckRange(not a workbook) = %v", err)
	}
}

// TestQuoteSheet: a sheet name is left bare only when no formula could read it
// as a number, a cell, an R1C1 reference or a boolean.
func TestQuoteSheet(t *testing.T) {
	for name, want := range map[string]string{
		"Data": "Data", "Sheet1": "Sheet1", "Data_2": "Data_2", "RED": "RED", "CAT": "CAT", "Q1x": "Q1x",
		"2024": "'2024'", "1Q": "'1Q'", "Q1": "'Q1'", "a1": "'a1'", "XFD1048576": "'XFD1048576'",
		"R": "'R'", "C": "'C'", "RC": "'RC'", "R1C1": "'R1C1'", "r2": "'r2'", "C3": "'C3'", "true": "'true'",
		"My data": "'My data'", "O'Brien": "'O''Brien'",
	} {
		if got := office.QuoteSheet(name); got != want {
			t.Errorf("QuoteSheet(%q) = %s, want %s", name, got, want)
		}
	}
}
