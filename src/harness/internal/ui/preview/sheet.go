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
		names, err = readXLSX(data, index, d.Limits.SheetMaxBytes, &lim)
	case ".tsv":
		err = readDelimited(data, '\t', &lim)
	default:
		err = readDelimited(data, ',', &lim)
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

func readDelimited(data []byte, comma rune, g *grid) error {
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
		row := make([]cell, len(rec))
		for i, v := range rec {
			row[i] = cell{Value: v}
		}
		if !g.add(row) {
			return nil
		}
	}
}

// The parts of an XLSX package the reader decodes (ECMA-376 SpreadsheetML).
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
	xShared struct {
		SI []xString `xml:"si"`
	}
	xSheet struct {
		Rows []struct {
			R int `xml:"r,attr"`
			C []struct {
				Ref string  `xml:"r,attr"`
				T   string  `xml:"t,attr"`
				F   string  `xml:"f"`
				V   string  `xml:"v"`
				IS  xString `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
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

// readXLSX reads the worksheet names of the workbook data and the saved
// values of worksheet index into g; each part is read at most limit bytes.
func readXLSX(data []byte, index int, limit int64, g *grid) ([]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, herr.Newf(reasonBadSheet, "not an XLSX package: %v", err)
	}
	parts := map[string]*zip.File{}
	for _, f := range zr.File {
		parts[f.Name] = f
	}
	part := func(name string, v any, need bool) error {
		f, ok := parts[name]
		if !ok {
			if need {
				return herr.Newf(reasonBadSheet, "the package has no %s", name)
			}
			return nil
		}
		if f.UncompressedSize64 > uint64(limit) {
			return herr.Newf(reasonBadSheet, "%s is over %d bytes", name, limit)
		}
		rc, err := f.Open()
		if err != nil {
			return herr.Newf(reasonBadSheet, "%s: %v", name, err)
		}
		defer rc.Close()
		if err := xml.NewDecoder(io.LimitReader(rc, limit)).Decode(v); err != nil {
			return herr.Newf(reasonBadSheet, "%s: %v", name, err)
		}
		return nil
	}
	var wb xWorkbook
	var rels xRels
	var shared xShared
	if err := part("xl/workbook.xml", &wb, true); err != nil {
		return nil, err
	}
	if err := part("xl/_rels/workbook.xml.rels", &rels, true); err != nil {
		return nil, err
	}
	if err := part("xl/sharedStrings.xml", &shared, false); err != nil {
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
	var ws xSheet
	if err := part(target, &ws, true); err != nil {
		return names, err
	}
	next := 1
	for _, r := range ws.Rows {
		// Empty rows between stored ones are drawn, so row numbers hold.
		for ; r.R > next; next++ {
			if !g.add(nil) {
				return names, nil
			}
		}
		var row []cell
		for i, c := range r.C {
			col := column(c.Ref, i)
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
				if n, err := strconv.Atoi(c.V); err == nil && n >= 0 && n < len(shared.SI) {
					v = shared.SI[n].text()
				}
			case "inlineStr":
				v = c.IS.text()
			case "b":
				v = map[string]string{"1": "TRUE", "0": "FALSE"}[c.V]
			}
			row[col] = cell{Value: v, Formula: c.F}
		}
		if !g.add(row) {
			return names, nil
		}
		next++
	}
	return names, nil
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
