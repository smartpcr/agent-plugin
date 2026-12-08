// Command soffice is the test kit's fake LibreOffice (service:fake-soffice); see
// package fakesoffice for its switches.
package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"image"
	"image/png"
	"io"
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
	case strings.HasPrefix(to, "png:calc_png_Export"):
		area, err := rangeOf(in)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		record(fmt.Sprintf("range %d %s", os.Getpid(), area))
		body = fakesoffice.RangePNG
	case ext == "png":
		b, page, err := pageImage(to, in)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		record(fmt.Sprintf("page %d %s", os.Getpid(), page))
		body = b
	case ext == "pdf":
		if r := option(to, "PageRange"); r != "" {
			// Like the PDF filter: only that page is written. The marker lets
			// a later PNG export say which page it drew.
			body = append(body, pageMark+r+"\n"...)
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

var (
	printArea = regexp.MustCompile(`<definedName name="_xlnm\.Print_Area" localSheetId="(\d+)">([^<]*)</definedName>`)
	activeTab = regexp.MustCompile(`<workbookView\b[^>]*\sactiveTab="(\d+)"`)
)

// rangeOf is "<print area> tab=<active tab> sheet=<localSheetId>" of the xlsx in, like Calc's PNG
// export reads them; a workbook with no print area fails.
func rangeOf(in string) (string, error) {
	zr, err := zip.OpenReader(in)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	rc, err := zr.Open("xl/workbook.xml")
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	m, t := printArea.FindSubmatch(b), activeTab.FindSubmatch(b)
	if m == nil || t == nil {
		return "", fmt.Errorf("%s has no print area or active sheet", in)
	}
	return fmt.Sprintf("%s tab=%s sheet=%s", html.UnescapeString(string(m[2])), t[1], m[1]), nil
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
