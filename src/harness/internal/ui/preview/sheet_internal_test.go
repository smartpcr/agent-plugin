package preview

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

// wide is a one-sheet workbook of n shared strings and one row of n cells,
// each naming its own string.
func wide(t *testing.T, n int) []byte {
	t.Helper()
	var si, cells strings.Builder
	for i := range n {
		fmt.Fprintf(&si, "<si><t>s%d</t></si>", i)
		fmt.Fprintf(&cells, `<c t="s"><v>%d</v></c>`, i)
	}
	parts := [][2]string{
		{"xl/workbook.xml", `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="A" r:id="rId1"/></sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`},
		{"xl/sharedStrings.xml", "<sst>" + si.String() + "</sst>"},
		{"xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1">` + cells.String() + `</row><row r="2"><c t="s"><v>0</v></c></row></sheetData></worksheet>`},
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, p := range parts {
		w, err := z.Create(p[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, p[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The cell bound limits what parsing holds: of 5000 shared strings and a
// 5000-cell row (capped at maxCols) only SheetMaxCells strings and cells are
// kept, the rest are skipped unread, and the grid says it was cut.
func TestXLSXHoldsNoMoreThanTheCellBound(t *testing.T) {
	data := wide(t, 5000)
	x, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	pkg := xlsx{parts: map[string]*zip.File{}, limit: 1 << 20}
	for _, f := range x.File {
		pkg.parts[f.Name] = f
	}
	shared, err := pkg.shared(context.Background(), 10)
	if err != nil || len(shared) != 10 || shared[9] != "s9" {
		t.Fatalf("shared = %d strings, %v", len(shared), err)
	}
	g := grid{rows: 100, cells: 10}
	if _, err := readXLSX(context.Background(), data, 0, 1<<20, &g); err != nil {
		t.Fatal(err)
	}
	if !g.cut || len(g.out) != 1 || len(g.out[0]) != 10 || g.out[0][9].Value != "s9" {
		t.Fatalf("grid = cut %v, %d rows, %+v", g.cut, len(g.out), g.out)
	}
}

// A request that ends stops the read with its cause, CSV and XLSX alike.
func TestSheetReadStopsWhenTheRequestEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g := grid{rows: 100, cells: 1000}
	if _, err := readXLSX(ctx, wide(t, 50), 0, 1<<20, &g); !errors.Is(err, context.Canceled) {
		t.Fatalf("xlsx: err = %v", err)
	}
	if err := readDelimited(ctx, []byte("a,b\nc,d\n"), ',', &g); !errors.Is(err, context.Canceled) {
		t.Fatalf("csv: err = %v", err)
	}
	if len(g.out) != 0 {
		t.Fatalf("rows read after the end: %v", g.out)
	}
}

// allocated is the fewest bytes f allocated over a few runs.
func allocated(f func()) uint64 {
	least := ^uint64(0)
	for range 5 {
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		f()
		runtime.ReadMemStats(&b)
		least = min(least, b.TotalAlloc-a.TotalAlloc)
	}
	return least
}

// A very wide CSV record is built no wider than the cell bound: beyond what
// the CSV reader itself allocates for the record, the 20000-field row costs
// far less than its 20000 cells, and only the bound's cells are kept.
func TestCSVBuildsNoMoreCellsThanTheBound(t *testing.T) {
	const fields = 20000
	data := []byte(strings.Repeat("x,", fields-1) + "x\nnext\n")
	reader := allocated(func() {
		r := csv.NewReader(bytes.NewReader(data))
		r.FieldsPerRecord, r.LazyQuotes, r.ReuseRecord = -1, true, true
		_, _ = r.Read()
	})
	var g grid
	got := allocated(func() {
		g = grid{rows: 100, cells: 10}
		if err := readDelimited(context.Background(), data, ',', &g); err != nil {
			t.Fatal(err)
		}
	})
	if extra := int64(got) - int64(reader); extra > fields*int64(unsafe.Sizeof(cell{}))/4 {
		t.Fatalf("reading allocated %d bytes past the CSV reader's %d: the row was built whole", extra, reader)
	}
	if !g.cut || len(g.out) != 1 || len(g.out[0]) != 10 {
		t.Fatalf("grid = cut %v, %d rows, first %d cells", g.cut, len(g.out), len(g.out[0]))
	}
}
