// Package fakesoffice is the test kit's service:fake-soffice (TC-23): Build
// compiles the fake LibreOffice (./cmd/soffice) as `soffice` into a test's temp
// directory, and Options render the FAKE_SOFFICE_* switches that steer it. The
// fake answers `--version`, and for `--convert-to <fmt> --outdir <dir> <in>`
// writes PDF (the fixed bytes below), for a png:draw_png_Export page export a
// blank PNG of the PixelWidth x PixelHeight asked for, or, for any other format,
// a copy of the input to <dir>/<stem>.<fmt>, as soffice names its output. A PDF
// print of a range copy (range-*.xlsx) is paginated like Calc: one page when the
// range's sheet fits to one page, otherwise 50 rows by 10 columns a page plus one
// page per other visible sheet, and a page export of it draws RangeImage.
package fakesoffice

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Package is the fake's import path.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice/cmd/soffice"

// Version is what the fake prints for --version unless Options.Version is set.
const Version = "LibreOffice 24.2.0.3 420(Build:3)"

// PDF is the fixed document the fake writes for a PDF conversion.
const PDF = "%PDF-1.7\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF\n"

// RangeImage is the image the fake draws for a page of a range print, at the
// size the page export asks: white paper with the range printed as a gray block
// at RangeArea, so trimming the paper leaves the range alone.
func RangeImage(w, h int) []byte {
	img := image.NewGray(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, RangeArea(w, h), image.NewUniform(color.Gray{Y: 96}), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// RangeArea is where RangeImage(w, h) prints the range: inside the margins,
// wider than tall.
func RangeArea(w, h int) image.Rectangle {
	x, y := w/12, h/12
	return image.Rect(x, y, x+max(w*2/3, 1), y+max(h/6, 1))
}

// PDFPages is a PDF like PDF with n letter-size pages.
func PDFPages(n int) string {
	var kids, pages strings.Builder
	for i := range n {
		fmt.Fprintf(&kids, " %d 0 R", 3+i)
		fmt.Fprintf(&pages, "%d 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >> endobj\n", 3+i)
	}
	return fmt.Sprintf("%%PDF-1.7\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [%s ] /Count %d >> endobj\n%strailer << /Root 1 0 R >>\n%%%%EOF\n", kids.String(), n, pages.String())
}

// Sheet is one worksheet of a Workbook: its name and the content of its part
// (empty: an empty sheetData).
type Sheet struct{ Name, Body string }

// Workbook is an xlsx archive over sheets: a workbook part with a bookViews
// element, each sheet a part xl/worksheets/sheet<n>.xml reached through the
// workbook's relationships, and names as the workbook's definedNames content
// ("" leaves the element out).
func Workbook(names string, sheets ...Sheet) []byte {
	const main = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
	var wb, rels strings.Builder
	wb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n<workbook " + main +
		` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><bookViews><workbookView activeTab="0"/></bookViews><sheets>`)
	rels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	parts := map[string]string{"[Content_Types].xml": `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`}
	for i, s := range sheets {
		var name bytes.Buffer
		_ = xml.EscapeText(&name, []byte(s.Name))
		fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, name.String(), i+1, i+1)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
		body := s.Body
		if body == "" {
			body = `<sheetData/>`
		}
		parts[fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)] = "<worksheet " + main + ">" + body + "</worksheet>"
	}
	wb.WriteString(`</sheets>`)
	if names != "" {
		wb.WriteString(`<definedNames>` + names + `</definedNames>`)
	}
	wb.WriteString(`<calcPr calcId="191029"/></workbook>`)
	parts["xl/workbook.xml"] = wb.String()
	parts["xl/_rels/workbook.xml.rels"] = rels.String() + `</Relationships>`
	return Zip(parts)
}

// Zip is a ZIP archive of parts, in name order.
func Zip(parts map[string]string) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		w, err := zw.Create(name)
		if err != nil {
			panic(err)
		}
		w.Write([]byte(parts[name]))
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// Build compiles the fake into a temp directory and returns its absolute path;
// the file is named soffice (soffice.exe on Windows).
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}

// Options steer one fake.
type Options struct {
	// Version, when set, is what --version prints.
	Version string
	// Noise, when positive, is how many bytes the fake writes to its standard
	// error before converting: a chatty LibreOffice.
	Noise int
	// Sleep, when positive, is how long the fake waits before converting: a
	// LibreOffice that hangs.
	Sleep time.Duration
	// Exit, when not zero, is the exit code of a conversion that writes nothing.
	Exit int
	// WrongPNGSize makes a page export one pixel wider than asked.
	WrongPNGSize bool
	// Record, when set, is a file the fake appends "start <pid>" and
	// "convert <pid> <argv...>" lines to, "page <pid> <page> <w>x<h>" for a
	// page export and "range <pid> <print area> tab=<active tab>
	// sheet=<its localSheetId> visible=<sheets> fit=<0|1> pages=<n>" for the
	// PDF print of a range copy.
	Record string
}

// Env is the switches as KEY=VALUE entries for the fake's environment.
func (o Options) Env() []string {
	var env []string
	if o.Version != "" {
		env = append(env, "FAKE_SOFFICE_VERSION="+o.Version)
	}
	if o.Noise > 0 {
		env = append(env, "FAKE_SOFFICE_NOISE="+strconv.Itoa(o.Noise))
	}
	if o.Sleep > 0 {
		env = append(env, "FAKE_SOFFICE_SLEEP="+o.Sleep.String())
	}
	if o.Exit != 0 {
		env = append(env, "FAKE_SOFFICE_EXIT="+strconv.Itoa(o.Exit))
	}
	if o.WrongPNGSize {
		env = append(env, "FAKE_SOFFICE_PNG_SIZE=1")
	}
	if o.Record != "" {
		env = append(env, "FAKE_SOFFICE_RECORD="+o.Record)
	}
	return env
}

// Records reads the record file's lines.
func Records(t testing.TB, path string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("fakesoffice: read records: %v", err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// Pids are the process ids of the "start" records.
func Pids(t testing.TB, path string) []int {
	t.Helper()
	var pids []int
	for _, l := range Records(t, path) {
		if rest, ok := strings.CutPrefix(l, "start "); ok {
			pid, err := strconv.Atoi(rest)
			if err != nil {
				t.Fatalf("fakesoffice: bad record %q", l)
			}
			pids = append(pids, pid)
		}
	}
	return pids
}
