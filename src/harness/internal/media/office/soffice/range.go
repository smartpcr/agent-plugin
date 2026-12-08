package soffice

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// RenderRange renders r of the xlsx workbook in to a PDF at out with the
// scratch-copy method of the library spec §6 (DH-D-MEDIA-7): office.PrepareRange
// writes a copy beside in whose only visible sheet is r's, with r as its print
// area and fit to one page, and Calc's PDF export prints that copy. The sheet and
// cells are checked before LibreOffice starts, the copy is removed after the run
// and in is only read. The caller rasterises the PDF's one page.
func (e *Engine) RenderRange(ctx context.Context, in, out string, r office.Range) error {
	name := filepath.Base(in)
	if formatOf(in) != office.FormatXLSX || formatOf(out) != office.FormatPDF {
		return herr.Newf(office.ReasonUnsupportedFormat, "cannot render a range of %q: a range is printed from an xlsx workbook to a PDF", name)
	}
	copyPath := filepath.Join(filepath.Dir(in), "range-"+strings.TrimSuffix(filepath.Base(out), ".pdf")+".xlsx")
	if copyPath == in || copyPath == out {
		return herr.New(office.ReasonInvalidRequest, "the range copy would overwrite its source or output")
	}
	if err := office.PrepareRange(in, copyPath, r); err != nil {
		return err
	}
	defer os.Remove(copyPath)
	return e.toPDF(ctx, "render", copyPath, out)
}
