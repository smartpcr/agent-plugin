package soffice

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// filters are the export filters by output format; PDF's depends on the family.
var filters = map[office.Format]string{
	office.FormatDOCX: "MS Word 2007 XML",
	office.FormatDOC:  "MS Word 97",
	office.FormatODT:  "writer8",
	office.FormatRTF:  "Rich Text Format",
	office.FormatXLSX: "Calc MS Excel 2007 XML",
	office.FormatXLS:  "MS Excel 97",
	office.FormatODS:  "calc8",
	office.FormatPPTX: "Impress MS PowerPoint 2007 XML",
	office.FormatPPT:  "MS PowerPoint 97",
	office.FormatODP:  "impress8",
}

var pdfFilters = map[office.Family]string{
	office.FamilyText:         "writer_pdf_Export",
	office.FamilySpreadsheet:  "calc_pdf_Export",
	office.FamilyPresentation: "impress_pdf_Export",
}

// recalcProfile is the slot profile's registrymodifications.xcu: Calc
// recalculates every formula on load for Excel and OpenDocument files (mode 0,
// "always"), so a load and save refreshes every result.
const recalcProfile = `<?xml version="1.0" encoding="UTF-8"?>
<oor:items xmlns:oor="http://openoffice.org/2001/registry" xmlns:xs="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<item oor:path="/org.openoffice.Office.Calc/Formula/Load"><prop oor:name="OOXMLRecalcMode" oor:op="fuse"><value>0</value></prop></item>
<item oor:path="/org.openoffice.Office.Calc/Formula/Load"><prop oor:name="ODFRecalcMode" oor:op="fuse"><value>0</value></prop></item>
</oor:items>
`

func formatOf(path string) office.Format {
	return office.Format(strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")))
}

// ToPDF renders in to the PDF out.
func (e *Engine) ToPDF(ctx context.Context, in, out string) error {
	return e.toPDF(ctx, "render", in, out)
}

func (e *Engine) toPDF(ctx context.Context, op, in, out string) error {
	fam := office.FamilyOf(formatOf(in))
	if fam == office.FamilyNone {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot %s %q: LibreOffice reads text, spreadsheet and presentation documents only", op, filepath.Base(in))
	}
	return e.run(ctx, op, in, out, "pdf:"+pdfFilters[fam])
}

// minSheetSelect is the first LibreOffice whose CSV filter reads the 12th
// token, the sheet to export.
var minSheetSelect = version.MustParse("7.2.0")

// Convert converts in to format f at out; sheet, for CSV only, is the 1-based
// position of the worksheet to export.
func (e *Engine) Convert(ctx context.Context, in, out string, f office.Format, sheet string) error {
	if f == office.FormatPDF {
		if sheet != "" {
			return herr.New(office.ReasonInvalidRequest, "a sheet is named only for a CSV conversion")
		}
		return e.toPDF(ctx, "convert", in, out)
	}
	src := office.FamilyOf(formatOf(in))
	if src == office.FamilyNone || office.FamilyOf(f) != src {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot convert %q to %s", filepath.Base(in), f)
	}
	if f == office.FormatCSV {
		// The 12th token selects the worksheet by 1-based position. -1 would
		// export every sheet, which is not one result, so with no sheet named
		// the first is exported (as <stem>-<sheet name>.csv; see madeFile).
		n := 1
		if sheet != "" {
			v, err := strconv.Atoi(sheet)
			if err != nil || v < 1 {
				return herr.Newf(office.ReasonInvalidRequest, "sheet %q is not a worksheet position", sheet)
			}
			n = v
		}
		// Before 7.2 the 12th token is ignored and the first sheet is always
		// exported, so another sheet would silently come back as the wrong data.
		if n != 1 {
			if v, err := version.Parse(e.Current(ctx).Engine.Version); err == nil && !version.AtLeast(v, minSheetSelect) {
				return office.Unavailable("convert", filepath.Base(in), office.Status{State: office.StateTooOld,
					Reason: fmt.Sprintf("%s is older than %s, the first release that exports a chosen sheet as CSV", v, minSheetSelect)})
			}
		}
		// Comma, double quote, UTF-8, first line 1, no column types, then the
		// sheet selector.
		return e.run(ctx, "convert", in, out, fmt.Sprintf("csv:Text - txt - csv (StarCalc):44,34,76,1,,0,false,true,false,false,false,%d", n))
	}
	if sheet != "" {
		return herr.New(office.ReasonInvalidRequest, "a sheet is named only for a CSV conversion")
	}
	filter, ok := filters[f]
	if !ok {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot convert to %s", f)
	}
	return e.run(ctx, "convert", in, out, string(f)+":"+filter)
}

// Recalculate loads the workbook in under the recalculating slot profile and
// saves it as f (xlsx or ods) at out.
func (e *Engine) Recalculate(ctx context.Context, in, out string, f office.Format) error {
	if f != office.FormatXLSX && f != office.FormatODS {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot recalculate to %s: only xlsx and ods", f)
	}
	if office.FamilyOf(formatOf(in)) != office.FamilySpreadsheet || formatOf(in) == office.FormatCSV {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot recalculate %q: not a workbook", filepath.Base(in))
	}
	return e.run(ctx, "recalculate", in, out, string(f)+":"+filters[f])
}

// minPageExport is the first LibreOffice whose --convert-to takes JSON filter
// options, which the one-page PDF cut of ExportPage needs.
var minPageExport = version.MustParse("7.4.0")

var _ office.PageExporter = (*Engine)(nil)

// ExportPage writes page of the PDF in as a width x height PNG at out (the
// page-image fallback of deepseek-ai-libreoffice-kit.md §5) in two runs.
// Draw's graphic filters always draw the first page of their input and read
// no page selection (PageNumber only fills page-number fields), so the page
// is first cut out with the PDF filter's PageRange option, and that one-page
// PDF is then drawn as a PNG of the asked size.
func (e *Engine) ExportPage(ctx context.Context, in, out string, page, width, height int) error {
	if formatOf(in) != office.FormatPDF || formatOf(out) != office.FormatPNG {
		return herr.New(office.ReasonInvalidRequest, "a page is exported from a PDF to a PNG")
	}
	if page < 1 || width < 1 || height < 1 {
		return herr.Newf(office.ReasonInvalidRequest, "page %d at %dx%d is not a page image", page, width, height)
	}
	if v, err := version.Parse(e.Current(ctx).Engine.Version); err == nil && !version.AtLeast(v, minPageExport) {
		return office.Unavailable("render", filepath.Base(in), office.Status{State: office.StateTooOld,
			Reason: fmt.Sprintf("%s is older than %s, the first release that exports one page as an image", v, minPageExport)})
	}
	one := strings.TrimSuffix(out, filepath.Ext(out)) + "-page.pdf"
	if one == in {
		return herr.New(office.ReasonInvalidRequest, "the page image would overwrite its PDF")
	}
	defer os.Remove(one)
	cut := fmt.Sprintf(`pdf:draw_pdf_Export:{"PageRange":{"type":"string","value":"%d"}}`, page)
	if err := e.run(ctx, "render", in, one, cut); err != nil {
		return err
	}
	draw := fmt.Sprintf(`png:draw_png_Export:{"PixelWidth":{"type":"long","value":"%d"},"PixelHeight":{"type":"long","value":"%d"}}`, width, height)
	return e.run(ctx, "render", one, out, draw)
}

// run runs one soffice --convert-to job in a free slot. in and out are in the
// job's scratch directory, the only directory besides the slot profile the
// child may write; the output is moved to out.
func (e *Engine) run(ctx context.Context, op, in, out, convertTo string) error {
	dir := filepath.Dir(in)
	if !filepath.IsAbs(in) || filepath.Dir(out) != dir || in == out {
		return herr.Newf(office.ReasonInvalidRequest, "%s: input and output must be two files of one scratch directory", op)
	}
	ctx, done, ok := e.enter(ctx)
	if !ok {
		return office.Unavailable(op, filepath.Base(in), office.Status{Reason: "was unloaded from this host"})
	}
	defer done()
	s := e.Current(ctx)
	if !s.Available() {
		return office.Unavailable(op, filepath.Base(in), s)
	}
	var slot int
	select {
	case slot = <-e.slots:
	case <-ctx.Done():
		return herr.Wrap(office.ReasonBusy, context.Cause(ctx), "waiting for a LibreOffice slot")
	}
	defer func() { e.slots <- slot }()
	profile, err := e.profile(slot)
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "preparing the LibreOffice profile")
	}
	outdir, err := os.MkdirTemp(dir, "out-")
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "preparing the output directory")
	}
	defer os.RemoveAll(outdir)
	// LibreOffice stages some outputs (PDF among them) in its temporary
	// directory, which the sandbox grants only inside the scratch directory:
	// the host's TMP is not writable from the child.
	tmp, err := os.MkdirTemp(dir, "tmp-")
	if err != nil {
		return herr.Wrap(office.ReasonFailed, err, "preparing the temporary directory")
	}
	defer os.RemoveAll(tmp)
	env := e.o.Env.With("TMP", tmp).With("TEMP", tmp).With("TMPDIR", tmp)

	argv := []string{s.Engine.Path, "--headless", "--norestore", "--nolockcheck",
		"-env:UserInstallation=" + fileURL(profile), "--convert-to", convertTo, "--outdir", outdir, in}
	launch, err := e.plan(ctx, argv, []string{dir, profile})
	if err != nil {
		return office.Unavailable(op, filepath.Base(in), office.Status{Reason: fmt.Sprintf("was found at %q, but no sandbox is available to run it in (%v)", s.Engine.Path, err)})
	}
	timeout := e.o.Timeout
	if d, ok := office.RunTimeout(ctx); ok {
		timeout = d
	}
	tail := subprocess.NewCollector(subprocess.CollectOptions{TailBytes: e.o.TailBytes})
	r, err := subprocess.Run(ctx, subprocess.Spec{Argv: argv, Dir: dir, Env: env, Launch: launch, Stdout: tail, Stderr: tail},
		subprocess.RunOptions{Timeout: timeout})
	got := tail.Collected()
	if e.o.Observe != nil {
		e.o.Observe(Run{Argv: argv, ExitCode: r.ExitCode, Confinement: r.Confinement, Tail: got.Tail, Written: got.Written, Err: err})
	}
	// What soffice printed goes to the log only; the caller gets a stable error.
	diag := func(msg string) {
		e.o.Log.Warn(msg, "op", op, "input", filepath.Base(in), "exit", r.ExitCode,
			"written", got.Written, "tail", string(got.Tail), "err", err)
	}
	switch {
	case herr.Has(err, subprocess.ReasonDeadline) || herr.Has(err, subprocess.ReasonHardLimit):
		e.spoil(slot)
		diag("office: LibreOffice timed out")
		return herr.Newf(office.ReasonTimeout, "LibreOffice did not %s %q within %v; it was stopped", op, filepath.Base(in), timeout)
	case err != nil && r.Started:
		e.spoil(slot)
		diag("office: LibreOffice run ended early")
		return err
	case err != nil:
		diag("office: LibreOffice could not start")
		return herr.Newf(office.ReasonFailed, "LibreOffice could not start for %s of %q", op, filepath.Base(in))
	case r.ExitCode != 0:
		diag("office: LibreOffice failed")
		return herr.Newf(office.ReasonFailed, "LibreOffice exited %d during %s of %q", r.ExitCode, op, filepath.Base(in))
	}
	ext, _, _ := strings.Cut(convertTo, ":")
	made := madeFile(outdir, in, ext)
	if fi, err := os.Lstat(made); err != nil || !fi.Mode().IsRegular() {
		diag("office: LibreOffice wrote no output")
		return herr.Newf(office.ReasonFailed, "LibreOffice wrote no %s for %q", ext, filepath.Base(in))
	}
	if err := os.Rename(made, out); err != nil {
		return herr.Wrap(office.ReasonFailed, err, "moving the LibreOffice output")
	}
	return nil
}

// madeFile is the file soffice wrote for in as ext in outdir: <stem>.<ext>,
// or, for a CSV of a chosen sheet, which LibreOffice 7.2 and later name
// <stem>-<sheet name>.csv, the one such file.
func madeFile(outdir, in, ext string) string {
	stem := strings.TrimSuffix(filepath.Base(in), filepath.Ext(in))
	made := filepath.Join(outdir, stem+"."+ext)
	if _, err := os.Lstat(made); err == nil || ext != string(office.FormatCSV) {
		return made
	}
	sheets, _ := filepath.Glob(filepath.Join(outdir, globEscape(stem)+"-*."+ext))
	if len(sheets) == 1 {
		return sheets[0]
	}
	return made
}

// globEscape quotes the glob metacharacters of s.
func globEscape(s string) string {
	return strings.NewReplacer(`[`, `[[]`, `*`, `[*]`, `?`, `[?]`).Replace(s)
}

// profile returns slot's profile directory, rebuilt when a killed run left it
// suspect; a new profile gets the recalculating Calc settings.
func (e *Engine) profile(slot int) (string, error) {
	dir := filepath.Join(e.o.Home, fmt.Sprintf("slot-%d", slot))
	e.mu.Lock()
	dirty := e.dirty[slot]
	e.dirty[slot] = false
	e.mu.Unlock()
	if dirty {
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
	}
	user := filepath.Join(dir, "user")
	if err := os.MkdirAll(user, 0o700); err != nil {
		return "", err
	}
	xcu := filepath.Join(user, "registrymodifications.xcu")
	if _, err := os.Stat(xcu); os.IsNotExist(err) {
		if err := os.WriteFile(xcu, []byte(recalcProfile), 0o600); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// spoil marks slot's profile for a rebuild: a killed LibreOffice can leave it locked.
func (e *Engine) spoil(slot int) {
	e.mu.Lock()
	e.dirty[slot] = true
	e.mu.Unlock()
}
