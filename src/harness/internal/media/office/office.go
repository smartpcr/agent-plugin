// Package office is the contract of the office documents area (DH-D-MEDIA-1,
// document-browser-computer.md §6.1): the keys, the Engine the LibreOffice
// provider implements, the status every consumer reads, the outcome codes and
// the fixed text a model is told when no usable LibreOffice is installed. It
// holds no behaviour beyond that text, so tools, previews and engines share it
// without importing one another.
package office

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// The outcome codes this area owns (document-browser-computer.md §6.2).
const (
	ReasonUnavailable       herr.Reason = "office/unavailable"
	ReasonBusy              herr.Reason = "office/busy"
	ReasonInputTooLarge     herr.Reason = "office/input-too-large"
	ReasonOutputTooLarge    herr.Reason = "office/output-too-large"
	ReasonInvalidDocument   herr.Reason = "office/invalid-document"
	ReasonUnsupportedFormat herr.Reason = "office/unsupported-format"
	ReasonInvalidRequest    herr.Reason = "office/invalid-request"
	ReasonInvalidOutput     herr.Reason = "office/invalid-output"
	ReasonTimeout           herr.Reason = "office/timeout"
	ReasonSourceChanged     herr.Reason = "office/source-changed"
	ReasonFailed            herr.Reason = "office/failed"
	ReasonNoImageInput      herr.Reason = "office/model-has-no-image-input"
	// ReasonRange: a worksheet range names no cell, an unknown sheet or more
	// cells than MaxRangeCells; it is refused before the engine starts.
	ReasonRange herr.Reason = "office/range"
)

// Reasons lists every outcome code, for the declaration test.
var Reasons = []herr.Reason{
	ReasonUnavailable, ReasonBusy, ReasonInputTooLarge, ReasonOutputTooLarge,
	ReasonInvalidDocument, ReasonUnsupportedFormat, ReasonInvalidRequest,
	ReasonInvalidOutput, ReasonTimeout, ReasonSourceChanged, ReasonFailed,
	ReasonNoImageInput, ReasonRange,
}

// Format is a document format by its file extension, without the dot.
type Format string

// The formats the engine reads or writes.
const (
	FormatPDF  Format = "pdf"
	FormatDOCX Format = "docx"
	FormatDOC  Format = "doc"
	FormatODT  Format = "odt"
	FormatRTF  Format = "rtf"
	FormatXLSX Format = "xlsx"
	FormatXLS  Format = "xls"
	FormatODS  Format = "ods"
	FormatCSV  Format = "csv"
	FormatPPTX Format = "pptx"
	FormatPPT  Format = "ppt"
	FormatODP  Format = "odp"
	FormatPNG  Format = "png"
)

// Family is the application family a format belongs to; it picks the export
// filter of a conversion.
type Family string

// The families.
const (
	FamilyNone         Family = ""
	FamilyText         Family = "text"
	FamilySpreadsheet  Family = "spreadsheet"
	FamilyPresentation Family = "presentation"
)

// FamilyOf returns the family of f; FamilyNone for PDF, PNG and unknown formats.
func FamilyOf(f Format) Family {
	switch f {
	case FormatDOCX, FormatDOC, FormatODT, FormatRTF:
		return FamilyText
	case FormatXLSX, FormatXLS, FormatODS, FormatCSV:
		return FamilySpreadsheet
	case FormatPPTX, FormatPPT, FormatODP:
		return FamilyPresentation
	}
	return FamilyNone
}

// State is whether a usable engine is installed.
type State string

// The states. Every state but StateAvailable makes an engine operation fail
// with office/unavailable.
const (
	// StateAvailable: LibreOffice was found, is new enough and can be confined.
	StateAvailable State = "available"
	// StateMissing: LibreOffice was not found where the provider looked.
	StateMissing State = "missing"
	// StateTooOld: LibreOffice was found but is older than the minimum, or its
	// version could not be read.
	StateTooOld State = "too-old"
	// StateNoSandbox: LibreOffice was found but no sandbox can run it.
	StateNoSandbox State = "no-sandbox"
)

// EngineInfo names the engine that produced a result; it is part of the
// generation, so a change drops cached results.
type EngineInfo struct {
	Provider string `json:"provider"`
	Path     string `json:"path,omitempty"`
	Version  string `json:"version,omitempty"`
	// Enforcement is the sandbox state the engine runs under (full, partial
	// or unconfined) and Ungoverned the effects, comma-separated, it does not
	// govern, as the host computed them for the engine's probe run.
	Enforcement string `json:"enforcement,omitempty"`
	Ungoverned  string `json:"ungoverned,omitempty"`
}

// Status is the engine's state as the status view and previews read it, and the
// payload of StatusChanged.
type Status struct {
	State State `json:"state"`
	// Reason says, for a state other than available, what was searched or what
	// was found wrong; it completes the sentence "LibreOffice ...".
	Reason string     `json:"reason,omitempty"`
	Engine EngineInfo `json:"engine"`
	// Generation increases each time State or Engine changes.
	Generation uint64 `json:"generation"`
	// Confinement is the configured confinement: required, strict or off.
	Confinement string `json:"confinement,omitempty"`
}

// Available reports whether s lets an engine operation run.
func (s Status) Available() bool { return s.State == StateAvailable }

// Engine is the one engine seam (deepseek-ai-libreoffice-kit.md §6). in is a
// file inside a scratch directory the caller owns; out is the file the engine
// must write in the same directory. Every operation fails with
// office/unavailable while Status is not available. Status is an addition to the
// library spec's Info: the service reads it to answer without a scratch copy.
// Current is Status, probed again once the last probe is older than the
// engine's reprobe interval; the service calls it on every call, cache hits
// included, so an upgraded or removed install changes the cache generation.
type Engine interface {
	Info() EngineInfo
	Status() Status
	Current(ctx context.Context) Status
	ToPDF(ctx context.Context, in, out string) error
	Convert(ctx context.Context, in, out string, f Format, sheet string) error
	Recalculate(ctx context.Context, in, out string, f Format) error
	// RenderRange prints r of the xlsx workbook in to a PDF at out from a
	// scratch copy fit to one page (DH-D-MEDIA-7). The sheet and cells are
	// checked against in before any process starts; in is only read.
	RenderRange(ctx context.Context, in, out string, r Range) error
}

type runTimeoutKey struct{}

// WithRunTimeout returns ctx carrying office.service's timeout, which bounds each
// engine run of the job instead of the engine's own default.
func WithRunTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, runTimeoutKey{}, d)
}

// RunTimeout returns the run timeout ctx carries; ok is false when it carries
// none or a non-positive one.
func RunTimeout(ctx context.Context) (d time.Duration, ok bool) {
	d, ok = ctx.Value(runTimeoutKey{}).(time.Duration)
	return d, ok && d > 0
}

// EngineKey is the key the LibreOffice provider provides its Engine under.
var EngineKey = cordis.NewServiceKey[Engine]("office.engine")

// Source is a document the caller has already authorised. Size and Version are
// what the caller resolved; Open runs only after admission, once per call, and
// returns the version it opened so a change in between is caught.
type Source struct {
	// Key names the document for the source-version index (a resolved path).
	Key string
	// Ext is the document's format, without the dot.
	Ext     Format
	Size    int64
	Version fs.Version
	Open    func(ctx context.Context) (io.ReadCloser, fs.Version, error)
}

// Target is a conversion's output format; Sheet, for CSV only, is the 1-based
// position of the worksheet. Range is set for a worksheet-range image only.
type Target struct {
	Format Format
	Sheet  string
	Range  Range
}

// Result is a finished output held in the service's cache. It stays readable
// until Release, even if the cache drops it meanwhile.
type Result interface {
	Open() (io.ReadCloser, error)
	Size() int64
	// Pages is a PDF's page count; zero for other formats.
	Pages() int
	// MissingFonts are the families the source requests that no installed font
	// supplies; FontsIncomplete says the list was made from a partial read.
	MissingFonts() []string
	FontsIncomplete() bool
	Engine() EngineInfo
	Release()
}

// Service is the bounded, shared, cached office service (DH-D-MEDIA-1).
type Service interface {
	Status() Status
	// Current is Status, probed first when the engine's last probe is stale
	// or none ran yet; a page that offers an engine operation asks it.
	Current(ctx context.Context) Status
	PDF(ctx context.Context, src Source) (Result, error)
	Convert(ctx context.Context, src Source, t Target) (Result, error)
	Recalculate(ctx context.Context, src Source, f Format) (Result, error)
	// Images renders src to PDF (a PDF source as is) and rasterises pages of it
	// into a fresh directory under dir (DH-D-MEDIA-3). The Result is the PDF's:
	// its missing fonts and engine; the caller releases it. lim narrows the
	// service's own image limits for this call; a zero field leaves them.
	Images(ctx context.Context, src Source, pages []int, dpi int, dir string, lim ImageLimits) ([]Image, Result, error)
	// Range renders one worksheet range of the workbook src to one image
	// (DH-D-MEDIA-7): the sheet and cells are checked before the engine is
	// probed or started, a scratch copy fit to one page is printed to PDF, that
	// one page rasterised into a fresh directory under dir, under the same image
	// limits as Images, and its blank paper trimmed, so the image is the range.
	// The source is never written. The Result is the PDF's; the caller releases
	// it.
	Range(ctx context.Context, src Source, r Range, dpi int, dir string, lim ImageLimits) ([]Image, Result, error)
}

// ImageLimits bound one rasterising call; a zero field is unbounded by this
// value (the rasteriser's defaults still apply).
type ImageLimits struct {
	MaxImages         int   `json:"maxImages,omitempty"`
	MaxImagePixels    int64 `json:"maxImagePixels,omitempty"`
	MaxImageDimension int   `json:"maxImageDimension,omitempty"`
	// MaxImageBytes bounds the decoded RGBA bytes of all images together, and
	// the PNG files written.
	MaxImageBytes int64 `json:"maxImageBytes,omitempty"`
}

// Narrow is l with each field lowered to o's where o sets a lower one.
func (l ImageLimits) Narrow(o ImageLimits) ImageLimits {
	return ImageLimits{
		MaxImages:         lower(l.MaxImages, o.MaxImages),
		MaxImagePixels:    lower(l.MaxImagePixels, o.MaxImagePixels),
		MaxImageDimension: lower(l.MaxImageDimension, o.MaxImageDimension),
		MaxImageBytes:     lower(l.MaxImageBytes, o.MaxImageBytes),
	}
}

// lower is the lower of two bounds, where 0 (or less) is no bound.
func lower[T int | int64](a, b T) T {
	switch {
	case b <= 0:
		return a
	case a <= 0:
		return b
	}
	return min(a, b)
}

// Image is one page image: a PNG file the caller owns.
type Image struct {
	Page   int    `json:"page"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Path   string `json:"path"`
	Size   int64  `json:"size"`
}

// Rasterizer turns chosen pages of a PDF into PNG images. pages are 1-based and
// rendered in the order given; none means every page. Image count, pixels per
// image, side length and total bytes are checked from the page sizes and dpi
// before any page is rendered; a selection over a limit fails with
// office/output-too-large and nothing is truncated. lim narrows the
// rasteriser's own limits for this call.
type Rasterizer interface {
	Images(ctx context.Context, pdf, dir string, pages []int, dpi int, lim ImageLimits) ([]Image, error)
}

// PageExporter writes page (1-based) of the PDF in as a width x height PNG at
// out, in the same directory: the engine side of the only Rasterizer.
type PageExporter interface {
	ExportPage(ctx context.Context, in, out string, page, width, height int) error
}

// Key is the key office.service provides its Service under.
var Key = cordis.NewServiceKey[Service]("office.service")

// StatusChanged is notified with the new Status each time an engine's state or
// identity changes, including the first probe.
var StatusChanged = cordis.NewEvent[Status]("office.StatusChanged")

// Unavailable is the office/unavailable refusal of operation op ("convert",
// "render", "recalculate") on path, with the fixed text of
// document-browser-computer.md §6.1: the model is told to ask the user and never
// to substitute another converter.
func Unavailable(op, path string, s Status) error {
	cause := s.Reason
	if cause == "" {
		cause = "is not available on this machine"
	}
	return herr.New(ReasonUnavailable, fmt.Sprintf(
		"cannot %s %q: LibreOffice %s. Tell the user that office tools need LibreOffice installed, or its path set in office.libreoffice.path; do not substitute another converter.",
		op, path, cause))
}
