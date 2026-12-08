package soffice

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// workbookPart is the xlsx part that lists the sheets and holds the print areas.
const workbookPart = "xl/workbook.xml"

// maxWorkbookPart bounds the workbook part read to check a range.
const maxWorkbookPart = 8 << 20

// RangeFilter is the --convert-to value of a range image: Calc's PNG export
// draws the print area of the active sheet as one image.
const RangeFilter = "png:calc_png_Export"

// RenderRange renders r of the xlsx workbook in as one PNG at out
// (DH-D-MEDIA-7). The sheet and cells are checked against the workbook before
// LibreOffice is probed or started; the image is made from a copy in in's
// directory whose print area is r and whose active sheet is r's, and the copy
// is removed after the run. in is only read.
func (e *Engine) RenderRange(ctx context.Context, in, out string, r office.Range) error {
	name := filepath.Base(in)
	if formatOf(in) != office.FormatXLSX || formatOf(out) != office.FormatPNG {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot render a range of %q: a range image is made from an xlsx workbook to a PNG", name)
	}
	copyPath := filepath.Join(filepath.Dir(in), "range-"+strings.TrimSuffix(filepath.Base(out), ".png")+".xlsx")
	if copyPath == in || copyPath == out {
		return herr.New(office.ReasonInvalidRequest, "the range copy would overwrite its source or output")
	}
	if err := PrepareRange(in, copyPath, r); err != nil {
		return err
	}
	defer os.Remove(copyPath)
	return e.run(ctx, "render", copyPath, out, RangeFilter)
}

// workbook is the part of xl/workbook.xml a range needs.
type workbook struct {
	Sheets []struct {
		Name string `xml:"name,attr"`
	} `xml:"sheets>sheet"`
}

// PrepareRange checks r against the xlsx workbook in and writes to copyPath a
// copy of it whose only print area is r and whose active sheet is r's sheet
// ("" is the first). An unknown sheet or a bad range fails with office/range
// and writes nothing; in is only read.
func PrepareRange(in, copyPath string, r office.Range) error {
	name := filepath.Base(in)
	if _, _, _, _, err := r.Bounds(); err != nil {
		return err
	}
	zr, err := zip.OpenReader(in)
	if err != nil {
		return herr.Newf(office.ReasonInvalidDocument, "cannot render a range of %q: it is not a readable xlsx archive", name)
	}
	defer zr.Close()
	var part []byte
	for _, f := range zr.File {
		if f.Name == workbookPart {
			if part, err = readPart(f); err != nil {
				return herr.Newf(office.ReasonInvalidDocument, "cannot render a range of %q: %v", name, err)
			}
		}
	}
	var wb workbook
	if part == nil || xml.Unmarshal(part, &wb) != nil || len(wb.Sheets) == 0 {
		return herr.Newf(office.ReasonInvalidDocument, "cannot render a range of %q: it lists no worksheet", name)
	}
	index := -1
	var names []string
	for i, s := range wb.Sheets {
		names = append(names, strconv.Quote(s.Name))
		if s.Name == r.Sheet || (r.Sheet == "" && i == 0) {
			index = i
		}
	}
	if index < 0 {
		return herr.Newf(office.ReasonRange, "cannot render %s of %q: it has no sheet %q (sheets: %s)", r, name, r.Sheet, strings.Join(names, ", "))
	}
	r.Sheet = wb.Sheets[index].Name
	rewritten := printArea(string(part), index, office.QuoteSheet(r.Sheet)+"!"+r.Absolute())
	return copyWorkbook(zr, copyPath, []byte(rewritten))
}

func readPart(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > maxWorkbookPart {
		return nil, fmt.Errorf("%s is over %d bytes", f.Name, maxWorkbookPart)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxWorkbookPart+1))
}

var (
	printAreaName = regexp.MustCompile(`<definedName\b[^>]*\bname="_xlnm\.Print_Area"[^>]*(?:/>|>[^<]*</definedName>)`)
	definedNames  = regexp.MustCompile(`<definedNames\s*/>|<definedNames\s*>`)
	workbookView  = regexp.MustCompile(`<workbookView\b[^>]*>`)
	activeTab     = regexp.MustCompile(`\sactiveTab="[^"]*"`)
)

// printArea is the workbook part with every print area removed, area set as
// the print area of sheet index, and that sheet active.
func printArea(part string, index int, area string) string {
	part = printAreaName.ReplaceAllString(part, "")
	def := fmt.Sprintf(`<definedName name="_xlnm.Print_Area" localSheetId="%d">%s</definedName>`, index, xmlEscape(area))
	switch loc := definedNames.FindStringIndex(part); {
	case loc != nil && strings.HasSuffix(part[loc[0]:loc[1]], "/>"):
		part = part[:loc[0]] + "<definedNames>" + def + "</definedNames>" + part[loc[1]:]
	case loc != nil:
		part = part[:loc[1]] + def + part[loc[1]:]
	default:
		after := "</sheets>"
		if strings.Contains(part, "</externalReferences>") {
			after = "</externalReferences>"
		}
		part = strings.Replace(part, after, after+"<definedNames>"+def+"</definedNames>", 1)
	}
	if !workbookView.MatchString(part) {
		return strings.Replace(part, "<sheets>", fmt.Sprintf(`<bookViews><workbookView activeTab="%d"/></bookViews><sheets>`, index), 1)
	}
	return workbookView.ReplaceAllStringFunc(part, func(v string) string {
		end := ">"
		if strings.HasSuffix(v, "/>") {
			end = "/>"
		}
		return fmt.Sprintf(`%s activeTab="%d"%s`, activeTab.ReplaceAllString(strings.TrimSuffix(v, end), ""), index, end)
	})
}
func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

// copyWorkbook writes zr to path, every entry as stored but the workbook
// part, which is part.
func copyWorkbook(zr *zip.ReadCloser, path string, part []byte) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "preparing the range copy")
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
			err = herr.Wrap(office.ReasonFailed, err, "preparing the range copy")
		}
	}()
	zw := zip.NewWriter(f)
	for _, zf := range zr.File {
		if zf.Name == workbookPart {
			w, err := zw.CreateHeader(&zip.FileHeader{Name: zf.Name, Method: zip.Deflate, Modified: zf.Modified})
			if err != nil {
				return err
			}
			if _, err := w.Write(part); err != nil {
				return err
			}
			continue
		}
		if err := zw.Copy(zf); err != nil {
			return err
		}
	}
	return zw.Close()
}
