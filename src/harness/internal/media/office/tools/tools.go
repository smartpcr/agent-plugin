// Package tools is office.tools (DH-D-MEDIA-4): office_render, office_convert
// and office_recalculate over the office service. They are declared to an agent
// once its session has loaded an Office skill (office.active). They read the
// input and write every output through the filesystem operation service, so
// each access is fenced by the session's policy and every output is an
// ordinary workspace file.
package tools

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// The tools' model-facing names (document-browser-computer.md §6.2).
const (
	RenderName      = "office_render"
	ConvertName     = "office_convert"
	RecalculateName = "office_recalculate"
)

// DefaultActivationSkills are the Office skills context/skill/office ships.
var DefaultActivationSkills = []string{"office", "office-docx", "office-xlsx", "office-pptx"}

// Bounds of office_render's arguments.
const (
	MinDPI   = 24
	MaxDPI   = 600
	maxPages = 1000
)

// RenderIn is office_render's input.
type RenderIn struct {
	// Input is the document; a relative path is from the working directory.
	Input string `json:"input" dsh:"required"`
	// Pages is a 1-based selection such as "1-3,7"; empty is every page.
	Pages string `json:"pages,omitempty"`
	// Sheet and Range name one worksheet range of an xlsx workbook, rendered as
	// one image (DH-D-MEDIA-7): Range is "B2:F20" or "Data!B2:F20"; Sheet, when
	// set, names the sheet; with neither the first sheet is used.
	Sheet string `json:"sheet,omitempty"`
	Range string `json:"range,omitempty"`
	// DPI is the resolution, 24 to 600; 0 is 144.
	DPI int `json:"dpi,omitempty"`
	// SaveDir, when set, also writes each page image there as a PNG file.
	SaveDir string `json:"save_dir,omitempty"`
}

// ConvertIn is office_convert's input.
type ConvertIn struct {
	Input  string `json:"input" dsh:"required"`
	Format string `json:"format" dsh:"required"`
	// Sheet is the 1-based worksheet a CSV is made from.
	Sheet     string `json:"sheet,omitempty"`
	Output    string `json:"output" dsh:"required"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// RecalculateIn is office_recalculate's input.
type RecalculateIn struct {
	Input     string `json:"input" dsh:"required"`
	Format    string `json:"format" dsh:"required"`
	Output    string `json:"output" dsh:"required"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// Options are what a Set is built over. The function fields are read at each
// call, so a service mounted after the tools, or replaced, is the one used.
type Options struct {
	Ops *ops.Service
	// Service is the office service now mounted; false answers
	// office/unavailable.
	Service func() (office.Service, bool)
	// Store keeps page images as attachments; false refuses a render.
	Store func() (*attachments.Store, bool)
	// Catalogue says whether a route accepts images, and its image budget;
	// nil accepts none.
	Catalogue func() *llm.Catalogue
	// Loaded is the skills the log of a session live here records as loaded
	// (the office.active fold); nil leaves the tools undeclared.
	Loaded func(context.Context, session.ID) ([]string, error)
	// ActivationSkills are the skills whose load declares the tools; empty is
	// DefaultActivationSkills.
	ActivationSkills []string
	// Limits bound office_render's images, below the rasteriser's own and the
	// model's image budget; a zero field is the rasteriser's default.
	Limits office.ImageLimits
}

// Set is the three tools over Options.
type Set struct{ o Options }

// New is the tool set over o.
func New(o Options) *Set {
	if len(o.ActivationSkills) == 0 {
		o.ActivationSkills = DefaultActivationSkills
	}
	return &Set{o: o}
}

// Active is office.active for t: the session's log records a load (through
// the skill tool, or a user invocation) of a skill named in ActivationSkills.
// The fold reads the log, so a compaction, a resume or a fork keeps it.
func (s *Set) Active(t htools.Target) (bool, error) {
	if s.o.Loaded == nil {
		return false, nil
	}
	names, err := s.o.Loaded(context.Background(), t.Agent.Session)
	if err != nil {
		return false, err
	}
	for _, n := range names {
		if slices.Contains(s.o.ActivationSkills, n) {
			return true, nil
		}
	}
	return false, nil
}

// SectionName is the Office section of the system prompt.
const SectionName = "office-tools"

// SectionText is the Office section, in the prompt while office.active.
const SectionText = "Office documents: office_render shows pages of a Word document, spreadsheet, presentation or PDF " +
	"as images; choose pages (\"1-3,7\") and a dpi, since every page image counts against this model's image budget. " +
	"office_convert writes a converted copy (pdf, docx, odt, rtf, xlsx, ods, csv, pptx, odp) to an output path, and " +
	"office_recalculate writes a workbook with every formula recalculated; neither replaces an existing file unless " +
	"overwrite is set. They need LibreOffice: when one answers office/unavailable, tell the user and do not substitute " +
	"another converter."

// Section is the Office section's text for t: SectionText while Active, else
// empty, which leaves the section out.
func (s *Set) Section(t htools.Target) (string, error) {
	if ok, err := s.Active(t); err != nil || !ok {
		return "", err
	}
	return SectionText, nil
}

// Declarations are the three tools, each declared only while Active. With no
// LibreOffice they stay declared and answer office/unavailable.
func (s *Set) Declarations() []*htools.Declaration {
	return []*htools.Declaration{
		htools.Define(htools.Spec[RenderIn, htools.Content]{
			Name: RenderName, When: s.Active, BoundsOwnOutput: true,
			Effects: []htools.Effect{htools.EffectFiles, htools.EffectProcess},
			Description: "Render pages of an Office document (Word, spreadsheet, presentation) or a PDF as images you can look at. " +
				"pages selects 1-based pages such as \"1-3,7\" (default: all); dpi is 24 to 600 (default 144); " +
				"save_dir also writes each page there as a PNG file. For one area of an xlsx workbook give range " +
				"(\"Data!B2:F20\") instead of pages and dpi; it is rendered as one image. Needs LibreOffice, PDFs included.",
			Overlap: func(in RenderIn) htools.Overlap {
				if in.SaveDir == "" {
					return htools.Free
				}
				return htools.Writes(filepath.Clean(in.SaveDir))
			},
			Run: s.Render,
		}),
		htools.Define(htools.Spec[ConvertIn, string]{
			Name: ConvertName, When: s.Active,
			Effects: []htools.Effect{htools.EffectFiles, htools.EffectProcess},
			Description: "Convert an Office document with LibreOffice and write the result to output " +
				"(format: pdf, docx, odt, rtf, xlsx, ods, csv, pptx or odp; sheet picks the 1-based worksheet of a csv). " +
				"An existing output is replaced only with overwrite.",
			Run: s.Convert,
		}),
		htools.Define(htools.Spec[RecalculateIn, string]{
			Name: RecalculateName, When: s.Active,
			Effects: []htools.Effect{htools.EffectFiles, htools.EffectProcess},
			Description: "Recalculate every formula of a workbook with LibreOffice and write it to output as xlsx or ods. " +
				"An existing output is replaced only with overwrite.",
			Run: s.Recalculate,
		}),
	}
}

// Render renders the chosen pages and returns a summary, then a label and an
// image part per page; the images are kept as attachments.
func (s *Set) Render(ctx context.Context, in RenderIn, run htools.Run) (htools.Content, error) {
	if in.Range != "" || in.Sheet != "" {
		return s.renderRange(ctx, in, run)
	}
	if in.DPI != 0 && (in.DPI < MinDPI || in.DPI > MaxDPI) {
		return htools.Content{}, herr.Newf(office.ReasonInvalidRequest, "dpi %d is not between %d and %d", in.DPI, MinDPI, MaxDPI)
	}
	pages, err := ParsePages(in.Pages)
	if err != nil {
		return htools.Content{}, err
	}
	budget, ok := s.imageBudget(run)
	if !ok {
		return htools.Content{}, herr.New(office.ReasonNoImageInput,
			"office_render returns images and this conversation's model does not accept image input; use office_convert instead")
	}
	store, ok := s.store()
	if !ok {
		return htools.Content{}, herr.New(office.ReasonNoImageInput, "office_render: no attachment store is mounted to keep page images")
	}
	c := call(run)
	src, err := s.source(ctx, c, in.Input)
	if err != nil {
		return htools.Content{}, err
	}
	svc, err := s.service("render", src.Key)
	if err != nil {
		return htools.Content{}, err
	}
	dir, err := os.MkdirTemp("", "office-render-")
	if err != nil {
		return htools.Content{}, herr.Wrap(office.ReasonFailed, err, "preparing page images")
	}
	defer os.RemoveAll(dir)
	// The model's image count bounds the export; its edge and byte budget
	// bound each admitted image, which admission downscales to fit.
	imgs, r, err := svc.Images(ctx, src, pages, in.DPI, dir, s.o.Limits.Narrow(office.ImageLimits{MaxImages: budget.MaxImages}))
	if err != nil {
		return htools.Content{}, err
	}
	defer r.Release()
	admit := admission(budget)

	dpi := in.DPI
	if dpi == 0 {
		dpi = 144
	}
	parts := []vocab.Part{vocab.TextPart(fmt.Sprintf("Rendered %d of %d page(s) of %s at %d dpi.%s", len(imgs), r.Pages(), src.Key, dpi, report(r)))}
	stem := strings.TrimSuffix(filepath.Base(src.Key), filepath.Ext(src.Key))
	var saved []string
	for _, im := range imgs {
		data, err := os.ReadFile(im.Path)
		if err != nil {
			return htools.Content{}, herr.Wrap(office.ReasonFailed, err, "reading a page image")
		}
		a, err := attachments.AdmitImage(ctx, data, admit)
		if err != nil {
			return htools.Content{}, err
		}
		if budget.MaxBytes > 0 && int64(len(a.Data)) > budget.MaxBytes {
			return htools.Content{}, herr.Newf(office.ReasonOutputTooLarge,
				"page %d is %d bytes as an image, over this model's %d: lower dpi", im.Page, len(a.Data), budget.MaxBytes)
		}
		name := fmt.Sprintf("%s-page-%d.png", stem, im.Page)
		ir, err := store.SaveAdmitted(ctx, name, a)
		if err != nil {
			return htools.Content{}, err
		}
		label := fmt.Sprintf("Page %d (%dx%d)", im.Page, ir.Width, ir.Height)
		if in.SaveDir != "" {
			out, err := s.write(ctx, c, filepath.Join(in.SaveDir, name), data, false)
			if err != nil {
				if len(saved) == 0 {
					return htools.Content{}, err
				}
				return htools.Content{}, herr.Wrap(office.ReasonFailed, err,
					fmt.Sprintf("saving page %d failed; the pages before it were saved as %s", im.Page, strings.Join(saved, ", ")))
			}
			saved = append(saved, out.Target.Display)
			label += ", saved as " + out.Target.Display
		}
		parts = append(parts, vocab.TextPart(label), vocab.ImagePart(ir.MediaType, ir.Ref.String()))
	}
	return htools.Content{Parts: parts}, nil
}

// renderRange renders one worksheet range of a workbook as one image
// (DH-D-MEDIA-7). The range is checked before the source is read and the
// sheet before LibreOffice starts; the workbook is never written.
func (s *Set) renderRange(ctx context.Context, in RenderIn, run htools.Run) (htools.Content, error) {
	if in.Pages != "" || in.DPI != 0 {
		return htools.Content{}, herr.New(office.ReasonInvalidRequest, "office_render takes pages and dpi, or a worksheet range (sheet, range), not both")
	}
	rng, err := office.ParseRange(in.Sheet, in.Range)
	if err != nil {
		return htools.Content{}, err
	}
	budget, ok := s.imageBudget(run)
	if !ok {
		return htools.Content{}, herr.New(office.ReasonNoImageInput,
			"office_render returns images and this conversation's model does not accept image input; use office_convert instead")
	}
	store, ok := s.store()
	if !ok {
		return htools.Content{}, herr.New(office.ReasonNoImageInput, "office_render: no attachment store is mounted to keep page images")
	}
	c := call(run)
	src, err := s.source(ctx, c, in.Input)
	if err != nil {
		return htools.Content{}, err
	}
	svc, err := s.service("render", src.Key)
	if err != nil {
		return htools.Content{}, err
	}
	r, err := svc.Range(ctx, src, rng)
	if err != nil {
		return htools.Content{}, err
	}
	defer r.Release()
	rc, err := r.Open()
	if err != nil {
		return htools.Content{}, herr.Wrap(office.ReasonFailed, err, "reading the range image")
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return htools.Content{}, herr.Wrap(office.ReasonFailed, err, "reading the range image")
	}
	if err := withinLimits(data, s.o.Limits); err != nil {
		return htools.Content{}, err
	}
	a, err := attachments.AdmitImage(ctx, data, admission(budget))
	if err != nil {
		return htools.Content{}, err
	}
	if budget.MaxBytes > 0 && int64(len(a.Data)) > budget.MaxBytes {
		return htools.Content{}, herr.Newf(office.ReasonOutputTooLarge,
			"range %s is %d bytes as an image, over this model's %d: choose a smaller range", rng, len(a.Data), budget.MaxBytes)
	}
	stem := strings.TrimSuffix(filepath.Base(src.Key), filepath.Ext(src.Key))
	name := fmt.Sprintf("%s-range-%s.png", stem, strings.ReplaceAll(rng.Cells, ":", "-"))
	ir, err := store.SaveAdmitted(ctx, name, a)
	if err != nil {
		return htools.Content{}, err
	}
	label := fmt.Sprintf("Range %s (%dx%d)", rng, ir.Width, ir.Height)
	if in.SaveDir != "" {
		out, err := s.write(ctx, c, filepath.Join(in.SaveDir, name), data, false)
		if err != nil {
			return htools.Content{}, err
		}
		label += ", saved as " + out.Target.Display
	}
	return htools.Content{Parts: []vocab.Part{
		vocab.TextPart(fmt.Sprintf("Rendered range %s of %s as one image.%s", rng, src.Key, report(r))),
		vocab.TextPart(label), vocab.ImagePart(ir.MediaType, ir.Ref.String()),
	}}, nil
}

// withinLimits checks a range image against office_render's configured image
// limits; nothing is downscaled to fit them.
func withinLimits(data []byte, lim office.ImageLimits) error {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return herr.Newf(office.ReasonInvalidOutput, "the range image is not a PNG: %v", err)
	}
	switch {
	case lim.MaxImageDimension > 0 && max(cfg.Width, cfg.Height) > lim.MaxImageDimension:
		return herr.Newf(office.ReasonOutputTooLarge, "the range image is %dx%d, over the %d-pixel side limit: choose a smaller range", cfg.Width, cfg.Height, lim.MaxImageDimension)
	case lim.MaxImagePixels > 0 && int64(cfg.Width)*int64(cfg.Height) > lim.MaxImagePixels:
		return herr.Newf(office.ReasonOutputTooLarge, "the range image is %dx%d, over the %d-pixel limit: choose a smaller range", cfg.Width, cfg.Height, lim.MaxImagePixels)
	case lim.MaxImageBytes > 0 && int64(len(data)) > lim.MaxImageBytes:
		return herr.Newf(office.ReasonOutputTooLarge, "the range image is %d bytes, over the %d-byte limit: choose a smaller range", len(data), lim.MaxImageBytes)
	}
	return nil
}

// admission is the attachment store's image limits lowered to the model's
// budget: a longer edge or a larger encoding is downscaled at admission.
func admission(b llm.ImageBudget) attachments.ImageLimits {
	l := attachments.DefaultImageLimits
	if b.MaxEdge > 0 && b.MaxEdge < l.MaxLongEdge {
		l.MaxLongEdge = b.MaxEdge
		l.BudgetPixels = min(l.BudgetPixels, int64(b.MaxEdge)*int64(b.MaxEdge))
	}
	if b.MaxBytes > 0 && b.MaxBytes < int64(l.TargetBytes) {
		l.TargetBytes = int(b.MaxBytes)
	}
	return l
}

// Convert converts the input to in.Format and writes it to in.Output.
func (s *Set) Convert(ctx context.Context, in ConvertIn, run htools.Run) (string, error) {
	f := office.Format(strings.ToLower(strings.TrimPrefix(in.Format, ".")))
	if f != office.FormatPDF && office.FamilyOf(f) == office.FamilyNone {
		return "", herr.Newf(office.ReasonUnsupportedFormat, "%q is not a format office_convert writes", in.Format)
	}
	if in.Sheet != "" && f != office.FormatCSV {
		return "", herr.New(office.ReasonInvalidRequest, "sheet applies only to a csv output")
	}
	return s.produce(ctx, run, "convert", in.Input, in.Output, in.Overwrite, f,
		func(svc office.Service, src office.Source) (office.Result, error) {
			return svc.Convert(ctx, src, office.Target{Format: f, Sheet: in.Sheet})
		})
}

// Recalculate recalculates the workbook and writes it to in.Output.
func (s *Set) Recalculate(ctx context.Context, in RecalculateIn, run htools.Run) (string, error) {
	f := office.Format(strings.ToLower(strings.TrimPrefix(in.Format, ".")))
	if f != office.FormatXLSX && f != office.FormatODS {
		return "", herr.Newf(office.ReasonUnsupportedFormat, "office_recalculate writes xlsx or ods, not %q", in.Format)
	}
	return s.produce(ctx, run, "recalculate", in.Input, in.Output, in.Overwrite, f,
		func(svc office.Service, src office.Source) (office.Result, error) {
			return svc.Recalculate(ctx, src, f)
		})
}

func (s *Set) produce(ctx context.Context, run htools.Run, op, input, output string, overwrite bool, f office.Format,
	do func(office.Service, office.Source) (office.Result, error)) (string, error) {
	if output == "" {
		return "", herr.Newf(office.ReasonInvalidRequest, "office %s needs an output path", op)
	}
	c := call(run)
	src, err := s.source(ctx, c, input)
	if err != nil {
		return "", err
	}
	svc, err := s.service(op, src.Key)
	if err != nil {
		return "", err
	}
	r, err := do(svc, src)
	if err != nil {
		return "", err
	}
	defer r.Release()
	rc, err := r.Open()
	if err != nil {
		return "", herr.Wrap(office.ReasonFailed, err, "reading the office result")
	}
	var b bytes.Buffer
	_, err = io.Copy(&b, rc)
	rc.Close()
	if err != nil {
		return "", herr.Wrap(office.ReasonFailed, err, "reading the office result")
	}
	out, err := s.write(ctx, c, output, b.Bytes(), overwrite)
	if err != nil {
		return "", err
	}
	text := fmt.Sprintf("Wrote %s (%s, %d bytes", out.Target.Display, f, b.Len())
	if r.Pages() > 0 {
		text += fmt.Sprintf(", %d pages", r.Pages())
	}
	return text + ")." + report(r), nil
}

// source resolves path through the operation service, and opens it there
// again for the office service, so the call's access is proven for a cached
// result too.
func (s *Set) source(ctx context.Context, c ops.Call, path string) (office.Source, error) {
	if s.o.Ops == nil {
		return office.Source{}, herr.New(office.ReasonUnavailable, "office tools: no filesystem is mounted")
	}
	info, err := s.o.Ops.Stat(ctx, c, fs.Ref{Path: path})
	if err != nil {
		return office.Source{}, err
	}
	if !info.Exists {
		return office.Source{}, herr.Newf(fs.CodeNotFound, "%s does not exist", info.Target.Display)
	}
	if info.Type != fs.TypeFile {
		return office.Source{}, herr.Newf(fs.CodeInvalidPath, "%s is a %s, not a file", info.Target.Display, info.Type)
	}
	ext := office.Format(strings.ToLower(strings.TrimPrefix(filepath.Ext(info.Target.Display), ".")))
	return office.Source{Key: info.Target.Display, Ext: ext, Size: info.Size, Version: info.Version,
		Open: func(ctx context.Context) (io.ReadCloser, fs.Version, error) {
			rc, in, err := s.o.Ops.Open(ctx, c, fs.Ref{Path: path})
			return rc, in.Version, err
		}}, nil
}

// write creates path, or with overwrite replaces the version it finds there.
func (s *Set) write(ctx context.Context, c ops.Call, path string, data []byte, overwrite bool) (fs.WriteOutcome, error) {
	var g fs.Guard = fs.CreateIfAbsent
	if overwrite {
		info, err := s.o.Ops.Stat(ctx, c, fs.Ref{Path: path})
		if err != nil {
			return fs.WriteOutcome{}, err
		}
		if info.Exists {
			g = fs.ReplaceIfVersion{Version: info.Version}
		}
	}
	return s.o.Ops.Write(ctx, c, fs.Ref{Path: path}, data, g)
}

func (s *Set) service(op, key string) (office.Service, error) {
	if s.o.Service != nil {
		if svc, ok := s.o.Service(); ok && svc != nil {
			return svc, nil
		}
	}
	return nil, office.Unavailable(op, filepath.Base(key), office.Status{Reason: "is not configured: no office.service component is loaded"})
}

func (s *Set) store() (*attachments.Store, bool) {
	if s.o.Store == nil {
		return nil, false
	}
	st, ok := s.o.Store()
	return st, ok && st != nil
}

// imageBudget is the image budget of the model of run's step, false when it
// accepts no image; with no step target or no catalogue none does.
func (s *Set) imageBudget(run htools.Run) (llm.ImageBudget, bool) {
	t, ok := run.Target()
	if !ok || s.o.Catalogue == nil || t.Model.Route == "" {
		return llm.ImageBudget{}, false
	}
	cat := s.o.Catalogue()
	if cat == nil {
		return llm.ImageBudget{}, false
	}
	e, err := cat.Lookup(t.Model.Route)
	return e.Images, err == nil && e.Images.Accepts()
}

// report is r's missing fonts and engine, as sentences.
func report(r office.Result) string {
	var b strings.Builder
	if m := r.MissingFonts(); len(m) > 0 {
		fmt.Fprintf(&b, " Missing fonts (substituted): %s.", strings.Join(m, ", "))
	}
	if r.FontsIncomplete() {
		b.WriteString(" The font check could not read the whole document.")
	}
	if e := r.Engine(); e.Version != "" {
		fmt.Fprintf(&b, " Engine: LibreOffice %s.", e.Version)
	}
	// A run the sandbox confines only partly says so, naming what it leaves
	// ungoverned (DH-ADR-MEDIA-3: on Windows, the network).
	if e := r.Engine(); e.Enforcement != "" && e.Enforcement != "full" {
		fmt.Fprintf(&b, " Sandbox enforcement: %s", e.Enforcement)
		if e.Ungoverned != "" {
			fmt.Fprintf(&b, " (%s ungoverned)", e.Ungoverned)
		}
		b.WriteString(".")
	}
	return b.String()
}

// ParsePages parses a selection such as "1-3,7" into 1-based pages in the
// order given; empty is nil, every page.
func ParsePages(sel string) ([]int, error) {
	if strings.TrimSpace(sel) == "" {
		return nil, nil
	}
	bad := herr.Newf(office.ReasonInvalidRequest, "pages %q is not a list of 1-based pages and ranges such as \"1-3,7\"", sel)
	var out []int
	for p := range strings.SplitSeq(sel, ",") {
		lo, hi, isRange := strings.Cut(strings.TrimSpace(p), "-")
		a, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil || a < 1 {
			return nil, bad
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil || b < a {
				return nil, bad
			}
		}
		// b >= a >= 1, so b-a cannot overflow, and the bound is checked before
		// the range is expanded.
		if b-a >= maxPages-len(out) {
			return nil, herr.Newf(office.ReasonOutputTooLarge, "pages %q selects more than %d pages", sel, maxPages)
		}
		for n := range b - a + 1 {
			out = append(out, a+n)
		}
	}
	return out, nil
}

// call is the operation-service call of one tool call; a directory the call's
// Ask approved is an extra write root of that call.
func call(run htools.Run) ops.Call {
	c := ops.Call{Session: run.Agent.Session, CallID: run.CallID}
	if a := run.Approved; a != nil && a.Kind == htools.SubjectDirectory {
		c.Roots = []string{a.Name}
	}
	return c
}
