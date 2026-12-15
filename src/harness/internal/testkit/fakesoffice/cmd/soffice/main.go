// Command soffice is the test kit's fake LibreOffice (service:fake-soffice); see
// package fakesoffice for its switches.
package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
)

func main() {
	record(fmt.Sprintf("start %d", os.Getpid()))
	args := os.Args[1:]
	if has(args, "--version") {
		v := os.Getenv("FAKE_SOFFICE_VERSION")
		if v == "" {
			v = fakesoffice.Version
		}
		fmt.Println(v)
		return
	}
	to, outdir := value(args, "--convert-to"), value(args, "--outdir")
	if to == "" || outdir == "" || len(args) == 0 {
		fmt.Fprintln(os.Stderr, "fake soffice: want --convert-to <fmt> --outdir <dir> <input>")
		os.Exit(2)
	}
	in := args[len(args)-1]
	record(fmt.Sprintf("convert %d %s", os.Getpid(), strings.Join(args, " ")))
	if err := checkProfile(args); err != nil {
		fmt.Fprintln(os.Stderr, "fake soffice:", err)
		os.Exit(3)
	}
	if n, _ := strconv.Atoi(os.Getenv("FAKE_SOFFICE_NOISE")); n > 0 {
		noise := strings.Repeat("warn: fake soffice noise line\n", n/30+1)[:n]
		os.Stderr.WriteString(noise)
	}
	if d, err := time.ParseDuration(os.Getenv("FAKE_SOFFICE_SLEEP")); err == nil {
		time.Sleep(d)
	}
	if code, _ := strconv.Atoi(os.Getenv("FAKE_SOFFICE_EXIT")); code != 0 {
		fmt.Fprintln(os.Stderr, "fake soffice: failing as asked")
		os.Exit(code)
	}
	ext, _, _ := strings.Cut(to, ":")
	body := []byte(fakesoffice.PDF)
	switch {
	case ext == "png":
		b, page, err := pageImage(to, in)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		record(fmt.Sprintf("page %d %s", os.Getpid(), page))
		body = b
	case ext == "pdf" && strings.HasPrefix(filepath.Base(in), "range-") && strings.HasSuffix(in, ".xlsx"):
		area, pages, err := rangeOf(in)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		record(fmt.Sprintf("range %d %s", os.Getpid(), area))
		body = []byte(fakesoffice.PDFPages(pages) + rangeMark + "\n")
	case ext == "pdf":
		if r := option(to, "PageRange"); r != "" {
			// Like the PDF filter: only that page is written. The marker lets
			// a later PNG export say which page it drew.
			body = append(body, pageMark+r+"\n"...)
			if src, err := os.ReadFile(in); err == nil && bytes.Contains(src, []byte(rangeMark)) {
				body = append(body, rangeMark+"\n"...)
			}
		}
	default:
		b, err := os.ReadFile(in)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		body = b
	}
	stem := strings.TrimSuffix(filepath.Base(in), filepath.Ext(in))
	names := []string{stem + "." + ext}
	if ext == "csv" && csvSheet(to) == "-1" {
		// Like LibreOffice: every sheet to its own sheet-suffixed file.
		names = []string{stem + "-Sheet1.csv", stem + "-Sheet2.csv"}
	}
	for _, name := range names {
		out := filepath.Join(outdir, name)
		if err := os.WriteFile(out, body, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		fmt.Printf("convert %s -> %s using filter : %s\n", in, out, to)
	}
}

// rangeMark marks a PDF printed from a range copy, and the pages cut from it.
const rangeMark = "% fake soffice range"

// fakeBook and fakeSheet are what the fake reads of a range copy, by local name,
// so a prefixed part reads as an unprefixed one does.
type fakeBook struct {
	Sheets []struct {
		Name  string `xml:"name,attr"`
		State string `xml:"state,attr"`
		ID    string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
	} `xml:"sheets>sheet"`
	Views []struct {
		Active string `xml:"activeTab,attr"`
	} `xml:"bookViews>workbookView"`
	Names []struct {
		Name  string `xml:"name,attr"`
		Local string `xml:"localSheetId,attr"`
		Value string `xml:",chardata"`
	} `xml:"definedNames>definedName"`
}

type fakeSheet struct {
	Fit struct {
		Page string `xml:"fitToPage,attr"`
	} `xml:"sheetPr>pageSetUpPr"`
	Setup struct {
		Width  string `xml:"fitToWidth,attr"`
		Height string `xml:"fitToHeight,attr"`
	} `xml:"pageSetup"`
	RowBreaks *struct{} `xml:"rowBreaks"`
}

var areaCells = regexp.MustCompile(`!\$?([A-Z]+)\$?(\d+):\$?([A-Z]+)\$?(\d+)$`)

// rangeOf reads the range copy in as Calc prints it: "<print area> tab=<active
// tab> sheet=<localSheetId> visible=<n> fit=<0|1> pages=<n>" and the page count.
// It fails for a copy with no print area or active sheet.
func rangeOf(in string) (string, int, error) {
	zr, err := zip.OpenReader(in)
	if err != nil {
		return "", 0, err
	}
	defer zr.Close()
	var wb fakeBook
	if err := readXML(&zr.Reader, "xl/workbook.xml", &wb); err != nil {
		return "", 0, err
	}
	var area, local string
	for _, n := range wb.Names {
		if n.Name == "_xlnm.Print_Area" {
			area, local = n.Value, n.Local
		}
	}
	if area == "" || len(wb.Views) == 0 {
		return "", 0, fmt.Errorf("%s has no print area or active sheet", in)
	}
	tab, _ := strconv.Atoi(wb.Views[0].Active)
	if tab < 0 || tab >= len(wb.Sheets) {
		return "", 0, fmt.Errorf("active tab %d is not a sheet", tab)
	}
	visible := 0
	for _, s := range wb.Sheets {
		if s.State == "" || s.State == "visible" {
			visible++
		}
	}
	var rels struct {
		Rel []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := readXML(&zr.Reader, "xl/_rels/workbook.xml.rels", &rels); err != nil {
		return "", 0, err
	}
	var ws fakeSheet
	for _, r := range rels.Rel {
		if r.ID == wb.Sheets[tab].ID {
			if err := readXML(&zr.Reader, "xl/"+strings.TrimPrefix(r.Target, "/xl/"), &ws); err != nil {
				return "", 0, err
			}
		}
	}
	fit := ws.Fit.Page == "1" && ws.Setup.Width == "1" && ws.Setup.Height == "1" && ws.RowBreaks == nil
	pages, fitted := 1, 1
	if !fit {
		m := areaCells.FindStringSubmatch(area)
		if m == nil {
			return "", 0, fmt.Errorf("print area %q is not a cell area", area)
		}
		r1, _ := strconv.Atoi(m[2])
		r2, _ := strconv.Atoi(m[4])
		cols := colNumber(m[3]) - colNumber(m[1]) + 1
		pages, fitted = (r2-r1+50)/50*((cols+9)/10)+visible-1, 0
	}
	return fmt.Sprintf("%s tab=%d sheet=%s visible=%d fit=%d pages=%d", area, tab, local, visible, fitted, pages), pages, nil
}

func colNumber(s string) int {
	n := 0
	for _, c := range s {
		n = n*26 + int(c-'A'+1)
	}
	return n
}

func readXML(zr *zip.Reader, name string, v any) error {
	rc, err := zr.Open(name)
	if err != nil {
		return err
	}
	defer rc.Close()
	return xml.NewDecoder(rc).Decode(v)
}

const pageMark = "% fake soffice page "

// option is a JSON filter option's value ("" when absent or not JSON).
func option(to, name string) string {
	_, opts, _ := strings.Cut(to, "_Export:")
	var o map[string]struct {
		Value string `json:"value"`
	}
	if json.Unmarshal([]byte(opts), &o) != nil {
		return ""
	}
	return o[name].Value
}

// pageImage reads Draw's PNG filter options (PixelWidth and PixelHeight, as
// JSON) and returns a PNG of that size, and "<page> <w>x<h>". Like Draw it
// draws the first page of its input: the page a PDF filter cut out, or 1.
func pageImage(to, in string) ([]byte, string, error) {
	_, opts, _ := strings.Cut(to, ":draw_png_Export:")
	var o map[string]struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(opts), &o); err != nil {
		return nil, "", fmt.Errorf("png filter options: %w", err)
	}
	src, err := os.ReadFile(in)
	if err != nil {
		return nil, "", err
	}
	page := "1"
	if _, rest, ok := bytes.Cut(src, []byte(pageMark)); ok {
		page, _, _ = strings.Cut(string(rest), "\n")
	}
	w, _ := strconv.Atoi(o["PixelWidth"].Value)
	h, _ := strconv.Atoi(o["PixelHeight"].Value)
	if w < 1 || h < 1 || w*h > 1<<22 {
		return nil, "", fmt.Errorf("png size %dx%d", w, h)
	}
	if v := os.Getenv("FAKE_SOFFICE_PNG_SIZE"); v != "" {
		w++ // a LibreOffice that ignores the size asked for
	}
	var buf bytes.Buffer
	if bytes.Contains(src, []byte(rangeMark)) {
		return fakesoffice.RangeImage(w, h), fmt.Sprintf("%s %dx%d range", page, w, h), nil
	}
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), fmt.Sprintf("%s %dx%d", page, w, h), nil
}

// checkProfile decodes -env:UserInstallation as LibreOffice does and fails
// unless it names an existing directory, so a badly encoded URL is caught.
func checkProfile(args []string) error {
	for _, a := range args {
		raw, ok := strings.CutPrefix(a, "-env:UserInstallation=")
		if !ok {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "file" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("UserInstallation %q is not a plain file URL", raw)
		}
		p := u.Path
		if u.Host != "" {
			p = "//" + u.Host + p
		} else if len(p) > 2 && p[0] == '/' && p[2] == ':' {
			p = p[1:] // /C:/x -> C:/x
		}
		if fi, err := os.Stat(filepath.FromSlash(p)); err != nil || !fi.IsDir() {
			return fmt.Errorf("UserInstallation %q is not a directory", raw)
		}
		return nil
	}
	return fmt.Errorf("no -env:UserInstallation")
}

// csvSheet is the 12th filter-option token of a csv --convert-to value.
func csvSheet(to string) string {
	_, opts, ok := strings.Cut(to, ":")
	if !ok {
		return ""
	}
	_, opts, ok = strings.Cut(opts, ":")
	if !ok {
		return ""
	}
	tokens := strings.Split(opts, ",")
	if len(tokens) < 12 {
		return ""
	}
	return tokens[11]
}

func has(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func value(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func record(line string) {
	p := os.Getenv("FAKE_SOFFICE_RECORD")
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}
