package office

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The xlsx parts a worksheet range reads and rewrites (DH-D-MEDIA-7).
const (
	workbookPart    = "xl/workbook.xml"
	workbookRels    = "xl/_rels/workbook.xml.rels"
	maxRangePart    = 32 << 20
	printAreaName   = "_xlnm.Print_Area"
	printTitlesName = "_xlnm.Print_Titles"
)

// The SpreadsheetML and relationship namespaces, transitional and strict; an
// element is matched by namespace and local name, whatever prefix it is written
// with.
var (
	mainSpaces = []string{"http://schemas.openxmlformats.org/spreadsheetml/2006/main", "http://purl.oclc.org/ooxml/spreadsheetml/main"}
	relSpaces  = []string{"http://schemas.openxmlformats.org/officeDocument/2006/relationships", "http://purl.oclc.org/ooxml/officeDocument/relationships"}
)

// CheckRange resolves r against the xlsx workbook at path without changing it:
// the returned range names its sheet ("" is the first) and index is the sheet's
// position. An unknown sheet or a bad range fails with office/range; a file that
// is not a readable workbook fails with office/invalid-document.
func CheckRange(path string, r Range) (resolved Range, index int, err error) {
	if _, _, _, _, err := r.Bounds(); err != nil {
		return Range{}, 0, err
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return Range{}, 0, herr.Newf(ReasonInvalidDocument, "cannot render a range of %q: it is not a readable xlsx archive", filepath.Base(path))
	}
	defer zr.Close()
	wb, err := readWorkbook(&zr.Reader, filepath.Base(path))
	if err != nil {
		return Range{}, 0, err
	}
	return wb.find(r, filepath.Base(path))
}

// PrepareRange writes to copyPath a copy of the xlsx workbook in that prints r
// and nothing else, on one page: r's sheet is the only visible one and the
// active one, its print area is r, its print titles, header and footer, printed
// headings and gridlines are removed, and it is set to fit to one page wide and
// one tall, with its manual page breaks removed. Every other part is copied as
// stored and in is only read. It fails as CheckRange does, writing nothing.
func PrepareRange(in, copyPath string, r Range) error {
	name := filepath.Base(in)
	if _, _, _, _, err := r.Bounds(); err != nil {
		return err
	}
	zr, err := zip.OpenReader(in)
	if err != nil {
		return herr.Newf(ReasonInvalidDocument, "cannot render a range of %q: it is not a readable xlsx archive", name)
	}
	defer zr.Close()
	wb, err := readWorkbook(&zr.Reader, name)
	if err != nil {
		return err
	}
	r, index, err := wb.find(r, name)
	if err != nil {
		return err
	}
	bad := func(err error) error {
		return herr.Newf(ReasonInvalidDocument, "cannot render %s of %q: %v", r, name, err)
	}
	sheetPart, err := wb.sheetPart(&zr.Reader, index)
	if err != nil {
		return bad(err)
	}
	sheet, err := partOf(&zr.Reader, sheetPart)
	if err != nil {
		return bad(err)
	}
	sheetXML, err := fitToOnePage(sheet)
	if err != nil {
		return bad(err)
	}
	return copyParts(&zr.Reader, copyPath, map[string][]byte{
		workbookPart: wb.printOnly(index, QuoteSheet(r.Sheet)+"!"+r.Absolute()),
		sheetPart:    sheetXML,
	})
}

// node is one element of an XML part, located in the part's bytes.
type node struct {
	name           xml.Name
	attr           []xml.Attr
	start, tagEnd  int // the start tag is b[start:tagEnd]
	end            int // the element is b[start:end]
	parent         int // index of the parent node, -1 for the root
	prefix, closer string
	empty          bool // written as <x/>
}

// scan locates every element of b. Names are namespace-resolved, so a prefixed
// part and an unprefixed one scan alike.
func scan(b []byte) ([]node, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	var nodes []node
	var stack []int
	for {
		off := int(d.InputOffset())
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := node{name: t.Name, attr: t.Attr, start: off, tagEnd: int(d.InputOffset()), parent: -1}
			if len(stack) > 0 {
				n.parent = stack[len(stack)-1]
			}
			raw := b[n.start:n.tagEnd]
			n.empty = bytes.HasSuffix(raw, []byte("/>"))
			qname := raw[1:]
			if i := bytes.IndexAny(qname, " \t\r\n/>"); i >= 0 {
				qname = qname[:i]
			}
			if p, _, ok := bytes.Cut(qname, []byte(":")); ok {
				n.prefix = string(p)
			}
			n.closer = "</" + string(qname) + ">"
			nodes = append(nodes, n)
			stack = append(stack, len(nodes)-1)
		case xml.EndElement:
			nodes[stack[len(stack)-1]].end = int(d.InputOffset())
			stack = stack[:len(stack)-1]
		}
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no root element")
	}
	return nodes, nil
}

func (n node) is(local string) bool {
	return n.name.Local == local && slices.Contains(mainSpaces, n.name.Space)
}

// get is the value of the unprefixed attribute local.
func (n node) get(local string) (string, bool) {
	for _, a := range n.attr {
		if a.Name.Space == "" && a.Name.Local == local {
			return a.Value, true
		}
	}
	return "", false
}

// q is local qualified with n's prefix, for an element inserted beside n.
func (n node) q(local string) string {
	if n.prefix == "" {
		return local
	}
	return n.prefix + ":" + local
}

// endTag is where n's end tag begins.
func (n node) endTag() int { return n.end - len(n.closer) }

// child is the first child of parent that is the SpreadsheetML element local.
func child(nodes []node, parent int, local string) int {
	for i, n := range nodes {
		if n.parent == parent && n.is(local) {
			return i
		}
	}
	return -1
}

// edit replaces b[at:to] with text.
type edit struct {
	at, to int
	text   string
}

func apply(b []byte, edits []edit) []byte {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].at > edits[j].at })
	out := slices.Clone(b)
	for _, e := range edits {
		out = slices.Concat(out[:e.at:e.at], []byte(e.text), out[e.to:])
	}
	return out
}

// setAttrs is the start tag of n with the unprefixed attributes in drop and in
// set removed, whichever quote they were written with, and set added.
func setAttrs(b []byte, n node, drop []string, set ...string) edit {
	tag := string(b[n.start:n.tagEnd])
	for i := 0; i+1 < len(set); i += 2 {
		drop = append(drop, set[i])
	}
	for _, a := range drop {
		tag = regexp.MustCompile(`\s+`+regexp.QuoteMeta(a)+`\s*=\s*(?:"[^"]*"|'[^']*')`).ReplaceAllString(tag, "")
	}
	end := ">"
	if n.empty {
		end = "/>"
	}
	tag = strings.TrimRight(strings.TrimSuffix(tag, end), " \t\r\n")
	for i := 0; i+1 < len(set); i += 2 {
		tag += fmt.Sprintf(` %s="%s"`, set[i], escape(set[i+1]))
	}
	return edit{n.start, n.tagEnd, tag + end}
}

// insertInto adds text as the last content of n, opening an empty n.
func insertInto(b []byte, n node, text string) edit {
	if n.empty {
		open := strings.TrimRight(strings.TrimSuffix(string(b[n.start:n.tagEnd]), "/>"), " \t\r\n")
		return edit{n.start, n.tagEnd, open + ">" + text + n.closer}
	}
	return edit{n.endTag(), n.endTag(), text}
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// workbook is the scanned workbook part.
type workbook struct {
	b      []byte
	nodes  []node
	sheets []int // the sheet nodes, in order
}

func readWorkbook(zr *zip.Reader, name string) (*workbook, error) {
	b, err := partOf(zr, workbookPart)
	if err == nil {
		wb := &workbook{b: b}
		if wb.nodes, err = scan(b); err == nil {
			if !wb.nodes[0].is("workbook") {
				err = fmt.Errorf("%s is not a SpreadsheetML workbook", workbookPart)
			} else if sheets := child(wb.nodes, 0, "sheets"); sheets >= 0 {
				for i, n := range wb.nodes {
					if n.parent == sheets && n.is("sheet") {
						wb.sheets = append(wb.sheets, i)
					}
				}
			}
		}
		if err == nil && len(wb.sheets) > 0 {
			return wb, nil
		}
	}
	if err == nil {
		err = fmt.Errorf("it lists no worksheet")
	}
	return nil, herr.Newf(ReasonInvalidDocument, "cannot render a range of %q: %v", name, err)
}

func (wb *workbook) find(r Range, name string) (Range, int, error) {
	var names []string
	for i, s := range wb.sheets {
		sheet, _ := wb.nodes[s].get("name")
		names = append(names, strconv.Quote(sheet))
		if sheet == r.Sheet || (r.Sheet == "" && i == 0) {
			r.Sheet = sheet
			return r, i, nil
		}
	}
	return Range{}, 0, herr.Newf(ReasonRange, "cannot render %s of %q: it has no sheet %q (sheets: %s)", r, name, r.Sheet, strings.Join(names, ", "))
}

// printOnly is the workbook part with sheet index the only visible and the active
// sheet, area its only print area, every other print area removed, and sheet
// index's print titles removed so no row or column outside area repeats.
func (wb *workbook) printOnly(index int, area string) []byte {
	b, nodes, root := wb.b, wb.nodes, wb.nodes[0]
	var edits []edit
	for i, s := range wb.sheets {
		switch state, _ := nodes[s].get("state"); {
		case i == index:
			edits = append(edits, setAttrs(b, nodes[s], []string{"state"}))
		case state != "veryHidden":
			edits = append(edits, setAttrs(b, nodes[s], nil, "state", "hidden"))
		}
	}

	names := child(nodes, 0, "definedNames")
	owner := root
	if names >= 0 {
		owner = nodes[names]
	}
	def := fmt.Sprintf(`<%s name="%s" localSheetId="%d">%s</%s>`, owner.q("definedName"), printAreaName, index, escape(area), owner.q("definedName"))
	if names >= 0 {
		for _, n := range nodes {
			if n.parent != names || !n.is("definedName") {
				continue
			}
			v, _ := n.get("name")
			local, _ := n.get("localSheetId")
			if v == printAreaName || (v == printTitlesName && local == strconv.Itoa(index)) {
				edits = append(edits, edit{n.start, n.end, ""})
			}
		}
		edits = append(edits, insertInto(b, nodes[names], def))
	} else {
		after := -1
		for _, local := range []string{"sheets", "functionGroups", "externalReferences"} {
			if i := child(nodes, 0, local); i >= 0 && (after < 0 || nodes[i].end > nodes[after].end) {
				after = i
			}
		}
		edits = append(edits, edit{nodes[after].end, nodes[after].end, "<" + root.q("definedNames") + ">" + def + "</" + root.q("definedNames") + ">"})
	}

	active := strconv.Itoa(index)
	views, found := child(nodes, 0, "bookViews"), false
	for _, n := range nodes {
		if views >= 0 && n.parent == views && n.is("workbookView") {
			edits = append(edits, setAttrs(b, n, []string{"firstSheet"}, "activeTab", active))
			found = true
		}
	}
	switch view := "<" + root.q("workbookView") + ` activeTab="` + active + `"/>`; {
	case found:
	case views >= 0:
		edits = append(edits, insertInto(b, nodes[views], view))
	default:
		sheets := nodes[nodes[wb.sheets[0]].parent]
		edits = append(edits, edit{sheets.start, sheets.start, "<" + root.q("bookViews") + ">" + view + "</" + root.q("bookViews") + ">"})
	}
	return apply(b, edits)
}

// sheetPart is the zip name of sheet index's worksheet part, through the
// workbook's relationships.
func (wb *workbook) sheetPart(zr *zip.Reader, index int) (string, error) {
	var id string
	for _, a := range wb.nodes[wb.sheets[index]].attr {
		if a.Name.Local == "id" && slices.Contains(relSpaces, a.Name.Space) {
			id = a.Value
		}
	}
	b, err := partOf(zr, workbookRels)
	if err != nil {
		return "", err
	}
	var rels struct {
		Rel []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.Unmarshal(b, &rels); err != nil {
		return "", fmt.Errorf("%s: %w", workbookRels, err)
	}
	for _, r := range rels.Rel {
		if r.ID == id && id != "" {
			if strings.HasPrefix(r.Target, "/") {
				return path.Clean(strings.TrimPrefix(r.Target, "/")), nil
			}
			return path.Join("xl", r.Target), nil
		}
	}
	return "", fmt.Errorf("sheet %d has no worksheet part", index+1)
}

// pageSetupAfter are the worksheet children that come before pageSetup
// (CT_Worksheet's sequence), so a new pageSetup goes after the last of them.
var pageSetupAfter = []string{"sheetPr", "dimension", "sheetViews", "sheetFormatPr", "cols", "sheetData", "sheetCalcPr", "sheetProtection", "protectedRanges", "scenarios", "autoFilter", "sortState", "dataConsolidate", "customSheetViews", "mergeCells", "phoneticPr", "conditionalFormatting", "dataValidations", "hyperlinks", "printOptions", "pageMargins"}

// fitToOnePage is the worksheet part b set to print its print area alone on one
// page: fitToPage on, one page wide and tall, no manual page breaks, no header
// or footer, and no printed headings or gridlines.
func fitToOnePage(b []byte) ([]byte, error) {
	nodes, err := scan(b)
	if err != nil {
		return nil, err
	}
	root := nodes[0]
	if !root.is("worksheet") {
		return nil, fmt.Errorf("the sheet's part is not a SpreadsheetML worksheet")
	}
	var edits []edit
	fit := "<" + root.q("pageSetUpPr") + ` fitToPage="1"/>`
	switch pr := child(nodes, 0, "sheetPr"); {
	case pr < 0:
		edits = append(edits, edit{root.tagEnd, root.tagEnd, "<" + root.q("sheetPr") + ">" + fit + "</" + root.q("sheetPr") + ">"})
	case child(nodes, pr, "pageSetUpPr") >= 0:
		edits = append(edits, setAttrs(b, nodes[child(nodes, pr, "pageSetUpPr")], nil, "fitToPage", "1"))
	default:
		edits = append(edits, insertInto(b, nodes[pr], fit))
	}
	if ps := child(nodes, 0, "pageSetup"); ps >= 0 {
		edits = append(edits, setAttrs(b, nodes[ps], nil, "fitToWidth", "1", "fitToHeight", "1"))
	} else {
		after := -1
		for i, n := range nodes {
			if n.parent == 0 && slices.ContainsFunc(pageSetupAfter, n.is) {
				after = i
			}
		}
		if after < 0 {
			return nil, fmt.Errorf("the worksheet has no sheetData")
		}
		edits = append(edits, edit{nodes[after].end, nodes[after].end, "<" + root.q("pageSetup") + ` fitToWidth="1" fitToHeight="1"/>`})
	}
	for _, local := range []string{"rowBreaks", "colBreaks", "headerFooter"} {
		if i := child(nodes, 0, local); i >= 0 {
			edits = append(edits, edit{nodes[i].start, nodes[i].end, ""})
		}
	}
	if po := child(nodes, 0, "printOptions"); po >= 0 {
		edits = append(edits, setAttrs(b, nodes[po], []string{"headings", "gridLines"}))
	}
	return apply(b, edits), nil
}

func partOf(zr *zip.Reader, name string) ([]byte, error) {
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		if f.UncompressedSize64 > maxRangePart {
			return nil, fmt.Errorf("%s is over %d bytes", f.Name, maxRangePart)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, maxRangePart+1))
		if err == nil && len(b) > maxRangePart {
			err = fmt.Errorf("%s is over %d bytes", f.Name, maxRangePart)
		}
		return b, err
	}
	return nil, fmt.Errorf("it has no %s", name)
}

// copyParts writes zr to path with the parts in replace rewritten, every other
// entry as stored.
func copyParts(zr *zip.Reader, path string, replace map[string][]byte) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return herr.Wrap(ReasonFailed, err, "preparing the range copy")
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
			err = herr.Wrap(ReasonFailed, err, "preparing the range copy")
		}
	}()
	zw := zip.NewWriter(f)
	for _, zf := range zr.File {
		if part, ok := replace[zf.Name]; ok {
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
