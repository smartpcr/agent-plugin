//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// media6Range is the second sheet's area the chart covers.
const media6Range = "Chart!B2:F20"

// TestRangeImageOnLinux is the DH-E-MEDIA-6 scenario (58.19, DH-D-MEDIA-7).
//
// Given the built dsh, LibreOffice on Linux at or above the minimum version
// and a workbook whose second sheet "Chart" holds a bar chart anchored over
// B2:F20 (five 30-character columns over nineteen 12-point rows, so the range
// is more than twice as wide as it is tall),
// When the model calls office_render with range Chart!B2:F20, then with the
// same cells of a sheet that does not exist,
// Then the first returns one PNG image attachment of the range's shape whose
// pixels show the chart's fill; the workbook's bytes are unchanged and no
// copy of it remains in the workspace or the run directory; the second fails
// with office/range and no soffice process started for it.
// Cleanup: no soffice process started by the scenario remains; the home and
// workspace go with the test.
//
// Preflight (TEC-3): `soffice --version` of DSH_SOFFICE (else soffice on PATH)
// names a release at or above the minimum, else the row fails "preflight:
// libreoffice: ..." -- a preflight failure is a fail, never a skip. The run is
// executed only in Stage 11.6.
//
// Inputs: the common DSH_SCENARIO_MEDIA_* inputs (media_office_scenario_test.go)
// and DSH_SOFFICE, the soffice to run (optional; unset, PATH's).
//
//dsh:scenario DH-E-MEDIA-6
func TestRangeImageOnLinux(t *testing.T) {
	scenario.Run(t, "DH-E-MEDIA-6", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 20 * time.Minute,
		Env: []string{"DSH_SCENARIO_MEDIA_LAYER", "DSH_SCENARIO_MEDIA_ROUTE", "DSH_SCENARIO_MEDIA_MODEL"},
	}, func(s *scenario.S) {
		soffice, version, err := media6Preflight(s.Context())
		if err != nil {
			scenario.Cause(t, "preflight: libreoffice: "+err.Error())
			t.Fatalf("preflight: libreoffice: %v", err)
		}
		t.Logf("evidence: %s", version)
		start := officeProcs(t)
		s.Cleanup(func() { noOfficeLeft(t, "cleanup", start) })

		r := startMedia(t, s.Bin, s.Home, soffice, 0, 0)
		book := filepath.Join(r.ws, "chart.xlsx")
		writeChartXLSX(t, book)
		before := digests(t, r.ws, "chart.xlsx")

		_, out := r.turn(t, "Show me the chart.",
			scriptedCall{Name: "office_render", Tag: "range", Args: map[string]any{"input": "chart.xlsx", "range": media6Range}})
		if out[0].IsError {
			t.Fatalf("office_render %s failed: %s", media6Range, out[0].Raw)
		}
		out[0].version(t)
		types, refs := imageParts(t, out[0])
		if len(refs) != 1 || types[0] != "image/png" {
			t.Fatalf("office_render %s gave images %v, want one image/png", media6Range, types)
		}
		img, _, err := image.Decode(bytes.NewReader(attachmentBytes(t, r.home, refs[0])))
		if err != nil {
			t.Fatalf("the range image does not decode: %v", err)
		}
		size := img.Bounds().Size()
		if size.X <= 2*size.Y {
			t.Errorf("the range image is %dx%d, not the range's shape (more than twice as wide as tall): not the range alone?", size.X, size.Y)
		}
		if share := media6Colored(img); share < 0.005 {
			t.Errorf("%.2f%% of the range image's pixels show the chart's fill, want at least 0.5%%", share*100)
		}
		t.Logf("evidence: range image %dx%d", size.X, size.Y)
		noOfficeLeft(t, "range", start)

		procs := officeProcs(t)
		_, out = r.turn(t, "Show me the missing sheet.",
			scriptedCall{Name: "office_render", Tag: "missing", Args: map[string]any{"input": "chart.xlsx", "range": "Missing!B2:F20"}})
		if !out[0].IsError || !out[0].has("office/range") {
			t.Errorf("a missing sheet answered %s, want office/range", out[0].Raw)
		}
		if left := newOffice(t, procs); len(left) != 0 {
			t.Errorf("a missing sheet started soffice: %v", left)
		}

		if after := digests(t, r.ws, "chart.xlsx"); !mapsEqual(before, after) {
			t.Error("office_render changed the workbook")
		}
		var copies []string
		for _, dir := range []string{r.ws, s.Home} {
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && p != book && (strings.HasPrefix(d.Name(), "range-") || filepath.Dir(p) == r.ws && strings.HasSuffix(d.Name(), ".xlsx")) {
					copies = append(copies, p)
				}
				return nil
			})
		}
		if len(copies) != 0 || len(jobScratch(t, s.Home)) != 0 {
			t.Errorf("copies of the workbook %v or job scratch %v remain", copies, jobScratch(t, s.Home))
		}
	})
}

// media6Preflight runs `soffice --version` on DSH_SOFFICE, else PATH's
// soffice, and checks the release; it returns the path and the version line.
func media6Preflight(ctx context.Context) (path, version string, err error) {
	path = strings.TrimSpace(os.Getenv("DSH_SOFFICE"))
	if path == "" {
		if path, err = exec.LookPath("soffice"); err != nil {
			return "", "", fmt.Errorf("DSH_SOFFICE is not set and soffice is not on PATH")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return "", "", fmt.Errorf("%s --version: %v", path, err)
	}
	if err := scenario.CheckLibreOffice(string(out)); err != nil {
		return "", "", fmt.Errorf("%s --version: %v", path, err)
	}
	return path, strings.TrimSpace(string(out)), nil
}

// media6Colored is the share of img's pixels that are clearly coloured (not
// white, grey or black): the chart's fill, 1F4E9E.
func media6Colored(img image.Image) float64 {
	b := img.Bounds()
	n := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			hi, lo := max(r, g, bl)>>8, min(r, g, bl)>>8
			if hi-lo > 48 {
				n++
			}
		}
	}
	return float64(n) / float64(max(1, b.Dx()*b.Dy()))
}

// writeChartXLSX writes the workbook: sheet "Summary", then sheet "Chart" with
// values in B3:C20 and a bar chart of them anchored over B2:F20.
func writeChartXLSX(t *testing.T, path string) {
	t.Helper()
	const (
		ns        = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
		relNS     = `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`
		relType   = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
		sheetType = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"
		dml       = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart"`
	)
	var rows strings.Builder
	for i := 2; i <= 20; i++ {
		fmt.Fprintf(&rows, `<row r="%d" ht="12" customHeight="1">`, i)
		if i > 2 {
			fmt.Fprintf(&rows, `<c r="B%d"><v>%d</v></c><c r="C%d"><v>%d</v></c>`, i, i-2, i, (i-2)*(i-2))
		}
		rows.WriteString(`</row>`)
	}
	writeZip(t, path,
		"[Content_Types].xml", fmt.Sprintf(mediaTypes, `<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`+
			`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="`+sheetType+`"/><Override PartName="/xl/worksheets/sheet2.xml" ContentType="`+sheetType+`"/>`+
			`<Override PartName="/xl/drawings/drawing1.xml" ContentType="application/vnd.openxmlformats-officedocument.drawing+xml"/>`+
			`<Override PartName="/xl/charts/chart1.xml" ContentType="application/vnd.openxmlformats-officedocument.drawingml.chart+xml"/>`),
		"_rels/.rels", fmt.Sprintf(mediaRels, "xl/workbook.xml"),
		"xl/workbook.xml", `<?xml version="1.0" encoding="UTF-8"?><workbook `+ns+`>`+
			`<sheets><sheet name="Summary" sheetId="1" r:id="rId1"/><sheet name="Chart" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels", relNS+
			`<Relationship Id="rId1" Type="`+relType+`worksheet" Target="worksheets/sheet1.xml"/>`+
			`<Relationship Id="rId2" Type="`+relType+`worksheet" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml", fmt.Sprintf(mediaSheet, `<row r="1"><c r="A1" t="inlineStr"><is><t>see the Chart sheet</t></is></c></row>`),
		"xl/worksheets/sheet2.xml", `<?xml version="1.0" encoding="UTF-8"?><worksheet `+ns+`><cols><col min="2" max="6" width="30" customWidth="1"/></cols>`+
			`<sheetData>`+rows.String()+`</sheetData><drawing r:id="rId1"/></worksheet>`,
		"xl/worksheets/_rels/sheet2.xml.rels", relNS+`<Relationship Id="rId1" Type="`+relType+`drawing" Target="../drawings/drawing1.xml"/></Relationships>`,
		"xl/drawings/drawing1.xml", `<?xml version="1.0" encoding="UTF-8"?><xdr:wsDr xmlns:xdr="http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing" `+dml+`>`+
			`<xdr:twoCellAnchor><xdr:from><xdr:col>1</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>1</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from>`+
			`<xdr:to><xdr:col>6</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>20</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to>`+
			`<xdr:graphicFrame macro=""><xdr:nvGraphicFramePr><xdr:cNvPr id="2" name="Chart 1"/><xdr:cNvGraphicFramePr/></xdr:nvGraphicFramePr>`+
			`<xdr:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/></xdr:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/chart">`+
			`<c:chart r:id="rId1"/></a:graphicData></a:graphic></xdr:graphicFrame><xdr:clientData/></xdr:twoCellAnchor></xdr:wsDr>`,
		"xl/drawings/_rels/drawing1.xml.rels", relNS+`<Relationship Id="rId1" Type="`+relType+`chart" Target="../charts/chart1.xml"/></Relationships>`,
		"xl/charts/chart1.xml", `<?xml version="1.0" encoding="UTF-8"?><c:chartSpace `+dml+`><c:chart><c:plotArea><c:layout/>`+
			`<c:barChart><c:barDir val="col"/><c:grouping val="clustered"/><c:ser><c:idx val="0"/><c:order val="0"/>`+
			`<c:spPr><a:solidFill><a:srgbClr val="1F4E9E"/></a:solidFill></c:spPr>`+
			`<c:cat><c:numRef><c:f>Chart!$B$3:$B$20</c:f></c:numRef></c:cat><c:val><c:numRef><c:f>Chart!$C$3:$C$20</c:f></c:numRef></c:val></c:ser>`+
			`<c:axId val="1"/><c:axId val="2"/></c:barChart>`+
			`<c:catAx><c:axId val="1"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:axPos val="b"/><c:crossAx val="2"/></c:catAx>`+
			`<c:valAx><c:axId val="2"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:axPos val="l"/><c:crossAx val="1"/></c:valAx>`+
			`</c:plotArea></c:chart></c:chartSpace>`)
}
