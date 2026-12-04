package preview

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// reasonBadSheet is a spreadsheet the reader cannot parse.
const reasonBadSheet herr.Reason = "preview/invalid-sheet"

// maxCols is the widest row a sheet draws; cells right of it are cut.
const maxCols = 256

type (
	sheetBody struct {
		Sheets []sheetTab
		Rows   [][]cell
		Cut    bool
		Shown  int
	}
	sheetTab struct {
		ID, Name, Href string
		Current        bool
	}
	cell struct{ Value, Formula string }
)

// sheet reads the spreadsheet p (CSV, TSV or XLSX) and draws its worksheet
// index (0-based) as a table of at most PageRows rows and SheetMaxCells cells.
// A file over SheetMaxBytes is "too large" before it is read; link is the
// address of another worksheet.
func (d Deps) sheet(ctx context.Context, svc *wsfiles.Service, root, p string, index int, link func(int) string) (*sheetBody, msg.Key, error) {
	info, err := svc.Stat(ctx, root, p)
	if err != nil {
		return nil, "", err
	}
	if info.Size > d.Limits.SheetMaxBytes {
		return nil, msg.PreviewTooLarge, nil
	}
	dl, err := svc.Open(ctx, root, p)
	if err != nil {
		return nil, "", err
	}
	data := make([]byte, dl.Body.Len())
	if _, err := io.ReadFull(dl.Body, data); err != nil {
		return nil, "", err
	}
	lim := grid{rows: d.Limits.PageRows, cells: d.Limits.SheetMaxCells}
	var names []string
	switch ext(p) {
	case ".xlsx":
		names, err = readXLSX(ctx, data, index, d.Limits.SheetMaxBytes, &lim)
	case ".tsv":
		err = readDelimited(ctx, data, '\t', &lim)
	default:
		err = readDelimited(ctx, data, ',', &lim)
	}
	if err != nil {
		return nil, "", err
	}
	b := &sheetBody{Rows: lim.out, Cut: lim.cut, Shown: len(lim.out)}
	for i, n := range names {
		b.Sheets = append(b.Sheets, sheetTab{ID: "pv-sheet-" + strconv.Itoa(i), Name: n, Href: link(i), Current: i == index})
	}
	return b, "", nil
}

// grid collects rows up to its bounds; cut says a bound was reached.
type grid struct {
	rows, cells, used int
	out               [][]cell
	cut               bool
}

// add appends row, reporting false once a bound stops the read.
func (g *grid) add(row []cell) bool {
	if len(row) > maxCols {
		row, g.cut = row[:maxCols], true
	}
	if len(g.out) == g.rows || g.used+len(row) > g.cells {
		g.cut = true
		return false
	}
	g.used += len(row)
	g.out = append(g.out, row)
	return true
}

func readDelimited(ctx context.Context, data []byte, comma rune, g *grid) error {
	r := csv.NewReader(bytes.NewReader(data))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes, r.ReuseRecord = comma, -1, true, true
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return herr.Newf(reasonBadSheet, "%v", err)
		}
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		// The row is built no wider than the grid can still hold, so a very
		// wide record does not allocate cells the bound would drop.
		n := min(len(rec), maxCols, g.cells-g.used)
		if n < len(rec) {
			g.cut = true
		}
		if n <= 0 || len(g.out) == g.rows {
			g.cut = true
			return nil
		}
		row := make([]cell, n)
		for i, v := range rec[:n] {
			row[i] = cell{Value: v}
		}
		if !g.add(row) {
			return nil
		}
	}
}

// The parts of an XLSX package the reader decodes whole (ECMA-376
// SpreadsheetML): the workbook and its relationships are small. Shared strings
// and worksheet rows are streamed token by token so the cell bound limits what
// is held, not only what is drawn.
type (
	xWorkbook struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	xRels struct {
		Rels []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	xRun struct {
		T string `xml:"t"`
	}
	xString struct {
		T string `xml:"t"`
		R []xRun `xml:"r"`
	}
	xCell struct {
		Ref string  `xml:"r,attr"`
		T   string  `xml:"t,attr"`
		F   string  `xml:"f"`
		V   string  `xml:"v"`
		IS  xString `xml:"is"`
	}
)

func (s xString) text() string {
	if len(s.R) == 0 {
		return s.T
	}
	var b strings.Builder
	for _, r := range s.R {
		b.WriteString(r.T)
	}
	return b.String()
}

// xlsx is an opened XLSX package whose parts are read at most limit bytes.
type xlsx struct {
	parts map[string]*zip.File
	limit int64
}

func (x xlsx) open(name string, need bool) (io.ReadCloser, error) {
	f, ok := x.parts[name]
	if !ok {
		if need {
			return nil, herr.Newf(reasonBadSheet, "the package has no %s", name)
		}
		return nil, nil
	}
	if f.UncompressedSize64 > uint64(x.limit) {
		return nil, herr.Newf(reasonBadSheet, "%s is over %d bytes", name, x.limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, herr.Newf(reasonBadSheet, "%s: %v", name, err)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(rc, x.limit), rc}, nil
}

func (x xlsx) decode(name string, v any) error {
	rc, err := x.open(name, true)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := xml.NewDecoder(rc).Decode(v); err != nil {
		return herr.Newf(reasonBadSheet, "%s: %v", name, err)
	}
	return nil
}

// each calls fn on every element named local under the decoder, stopping
// when fn answers false or ctx ends; fn decodes or skips the element.
func each(ctx context.Context, name string, dec *xml.Decoder, local string, fn func(xml.StartElement) (bool, error)) error {
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return herr.Newf(reasonBadSheet, "%s: %v", name, err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != local {
			continue
		}
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		more, err := fn(se)
		if err != nil {
			return herr.Newf(reasonBadSheet, "%s: %v", name, err)
		}
		if !more {
			return nil
		}
	}
}

// shared reads at most n shared strings; a cell naming one past them is drawn
// empty and marks the grid cut.
func (x xlsx) shared(ctx context.Context, n int) ([]string, error) {
	const name = "xl/sharedStrings.xml"
	rc, err := x.open(name, false)
	if rc == nil || err != nil {
		return nil, err
	}
	defer rc.Close()
	var out []string
	dec := xml.NewDecoder(rc)
	err = each(ctx, name, dec, "si", func(se xml.StartElement) (bool, error) {
		var s xString
		if err := dec.DecodeElement(&s, &se); err != nil {
			return false, err
		}
		out = append(out, s.text())
		return len(out) < n, nil
	})
	return out, err
}

// readXLSX reads the worksheet names of the workbook data and the saved
// values of worksheet index into g; each part is read at most limit bytes and
// reading stops when g is full or ctx ends.
func readXLSX(ctx context.Context, data []byte, index int, limit int64, g *grid) ([]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, herr.Newf(reasonBadSheet, "not an XLSX package: %v", err)
	}
	x := xlsx{parts: map[string]*zip.File{}, limit: limit}
	for _, f := range zr.File {
		x.parts[f.Name] = f
	}
	var wb xWorkbook
	var rels xRels
	if err := x.decode("xl/workbook.xml", &wb); err != nil {
		return nil, err
	}
	if err := x.decode("xl/_rels/workbook.xml.rels", &rels); err != nil {
		return nil, err
	}
	names := make([]string, len(wb.Sheets))
	for i, s := range wb.Sheets {
		names[i] = s.Name
	}
	if index >= len(wb.Sheets) {
		return names, herr.Newf(reasonBadSheet, "the workbook has %d worksheets", len(wb.Sheets))
	}
	target := ""
	for _, r := range rels.Rels {
		if r.ID == wb.Sheets[index].RID {
			target = r.Target
		}
	}
	if strings.HasPrefix(target, "/") {
		target = strings.TrimPrefix(target, "/")
	} else {
		target = path.Clean("xl/" + target)
	}
	shared, err := x.shared(ctx, g.cells)
	if err != nil {
		return names, err
	}
	rc, err := x.open(target, true)
	if err != nil {
		return names, err
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	next := 1
	err = each(ctx, target, dec, "row", func(se xml.StartElement) (bool, error) {
		if g.used >= g.cells {
			// The cell budget is spent: the rest of the sheet is not read.
			g.cut = true
			return false, nil
		}
		r := 0
		for _, a := range se.Attr {
			if a.Name.Local == "r" {
				r, _ = strconv.Atoi(a.Value)
			}
		}
		// Empty rows between stored ones are drawn, so row numbers hold.
		for ; r > next; next++ {
			if !g.add(nil) {
				return false, nil
			}
		}
		next++
		row, err := g.row(dec, shared)
		if err != nil {
			return false, err
		}
		return g.add(row), nil
	})
	return names, err
}

// row reads the cells of the row element dec is in, holding at most the
// cells g has left; the rest are skipped unread.
func (g *grid) row(dec *xml.Decoder, shared []string) ([]cell, error) {
	var row []cell
	held, i := 0, 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "row" {
				return row, nil
			}
		case xml.StartElement:
			if t.Name.Local != "c" {
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				continue
			}
			if g.used+held >= g.cells {
				g.cut = true
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				continue
			}
			var c xCell
			if err := dec.DecodeElement(&c, &t); err != nil {
				return nil, err
			}
			col := column(c.Ref, i)
			i++
			if col >= maxCols {
				g.cut = true
				continue
			}
			for len(row) <= col {
				row = append(row, cell{})
			}
			v := c.V
			switch c.T {
			case "s":
				v = ""
				if n, err := strconv.Atoi(c.V); err == nil && n >= 0 {
					if n < len(shared) {
						v = shared[n]
					} else {
						g.cut = true
					}
				}
			case "inlineStr":
				v = c.IS.text()
			case "b":
				v = map[string]string{"1": "TRUE", "0": "FALSE"}[c.V]
			}
			row[col] = cell{Value: v, Formula: c.F}
			held++
		}
	}
}

// column is the 0-based column of the cell reference ref ("C7" is 2); a cell
// without a reference is at its position i.
func column(ref string, i int) int {
	n := 0
	for _, ch := range ref {
		if ch < 'A' || ch > 'Z' {
			break
		}
		n = n*26 + int(ch-'A'+1)
		if n > maxCols {
			return maxCols
		}
	}
	if n == 0 {
		return i
	}
	return n - 1
}
