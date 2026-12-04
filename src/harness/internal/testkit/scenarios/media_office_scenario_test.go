//go:build scenario

package scenarios

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The DH-E-MEDIA scenarios (docs/harness/areas/document-browser-computer.md
// §8; implementation-plan Stage 7.4, step 39.18): the Office tools on the
// operator-installed LibreOffice, driven through dsh's whole tool pipeline by
// the scripted model endpoint (a scenario of credential none). The model loads
// the office skill first, since the tools are declared only once it is loaded
// (office.active), then calls them. The text documents and workbooks are made
// here, so every expected value is known; the deck is the operator's.
//
// Inputs common to the three: DSH_SCENARIO_MEDIA_LAYER, a layer template over
// {endpoint}, {soffice}, {timeout} and {slots} that registers
// DSH_SCENARIO_MEDIA_ROUTE on the scripted endpoint {endpoint} with a
// scenario-local key, sets office.libreoffice.path to {soffice} (empty
// discovers), office.service's run timeout to {timeout} and maxConcurrent to
// {slots} ("0s" and "0" leave the defaults), and lets the session's workspace
// writes run without asking;
// DSH_SCENARIO_MEDIA_MODEL, a model of that route.

const (
	// mediaTurn bounds one scripted turn of Office calls.
	mediaTurn = 10 * time.Minute
	// media3Timeout is DH-E-MEDIA-3's configured run timeout. The small job
	// runs on the profile the timeout spoiled, so it starts cold: the timeout
	// must hold a cold conversion of a one-line document, measured at 44-50 s
	// on the gate host with LibreOffice 26.8.3 (operator pin, 2026-12-04).
	media3Timeout = 90 * time.Second
	// mediaStopLadder bounds the engine's stop of a run past its deadline or
	// cancelled: the interrupt, the grace and the kill of the process tree.
	mediaStopLadder = 30 * time.Second
)

// media3Rows sizes the large workbook: each row's formula scans the whole
// column media3Scans times and adds the row above, so recalculating it is
// quadratic and, being one dependent chain, runs on one thread far beyond
// media3Timeout. Independent rows (100000 x 1 scan, 50000 x 4) are
// calculated in parallel and crashed LibreOffice 26.8.3 on Windows (exit
// 0xC0000409) at about 86 s, before the timeout; there the chain of 30000 x 1
// ran 120 s whole. On Linux (WSL 2, the same release) 30000 x 2 ran 25 s whole,
// so Linux gets twice the rows and three times the scans, about twelve times
// the work.
var media3Rows, media3Scans = func() (int, int) {
	if runtime.GOOS == "linux" {
		return 60000, 6
	}
	return 30000, 2
}()

// mediaEngine is the engine named at the end of each Office result text.
var mediaEngine = regexp.MustCompile(`Engine: LibreOffice ([0-9][0-9.]*[0-9])`)

// mediaRig is one dsh sdk host on the scripted endpoint with a session in a
// workspace the scenario fills.
type mediaRig struct {
	h       *sdkHost
	m       *scriptedModel
	home    string
	ws      string
	session string
}

// startMedia starts a host on home over the layer with soffice as
// office.libreoffice.path ("" discovers), the run timeout and the slots.
func startMedia(t *testing.T, bin, home, soffice string, timeout time.Duration, slots int) *mediaRig {
	t.Helper()
	layerT := need(t, "DSH_SCENARIO_MEDIA_LAYER", "a layer over {endpoint}, {soffice}, {timeout} and {slots} registering DSH_SCENARIO_MEDIA_ROUTE on {endpoint} and setting the office path, run timeout and slots")
	route := &protocol.ModelRoute{
		Provider: need(t, "DSH_SCENARIO_MEDIA_ROUTE", "the route the layer registers on the scripted endpoint"),
		Model:    need(t, "DSH_SCENARIO_MEDIA_MODEL", "a model of that route"),
	}
	m := startScriptedModel(t)
	layer := writeLayer(t, expand(layerT, map[string]string{
		"endpoint": m.URL, "soffice": soffice, "timeout": timeout.String(), "slots": strconv.Itoa(slots),
	}))
	r := &mediaRig{m: m, home: home, ws: t.TempDir()}
	r.h = startSDK(t, bin, nil, []string{"--home", home, "--layer", layer})
	r.session = r.h.createIn(t, route, r.ws, "workspace-write")
	r.h.keepExport(t, r.session)
	// The engine logs each failed LibreOffice run with its output tail; a
	// failed row shows them, so an exit code names its cause (pin 2.3).
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, line := range strings.Split(r.h.Stderr.String(), "\n") {
			if strings.Contains(line, "office:") {
				t.Logf("host log: %s", line)
			}
		}
	})
	return r
}

// turn has the model load the office skill, then make calls, in one turn, and
// returns the turn's events and its tool outcomes after the skill's.
func (r *mediaRig) turn(t *testing.T, what string, calls ...scriptedCall) ([]protocol.Event, []*toolOutcome) {
	t.Helper()
	r.m.script(append([]scriptedCall{{Name: "skill", Args: map[string]any{"name": "office"}, Tag: "load office"}}, calls...)...)
	evs := r.h.runPrompt(t, r.session, what, mediaTurn)
	out := toolOutcomes(t, evs)
	if len(out) != len(calls)+1 || out[0].Name != "skill" || out[0].IsError {
		last := "none"
		if len(out) > 0 {
			last = string(out[len(out)-1].Raw)
		}
		var ended []string
		for _, e := range ofType(evs, "turn/end", "assistant/attempt") {
			ended = append(ended, e.Type+" "+string(e.Data))
		}
		t.Fatalf("%s: the turn made %d calls (first %v), want the office skill then %d Office calls; the last answered %s; then %v", what, len(out), mediaNames(out), len(calls), last, ended)
	}
	for i, o := range out[1:] {
		if o.Name != calls[i].Name {
			t.Fatalf("%s: call %d is %s, want %s (the Office tools were not declared after the skill loaded?)", what, i+1, o.Name, calls[i].Name)
		}
	}
	return evs, out[1:]
}

func mediaNames(out []*toolOutcome) []string {
	var names []string
	for _, o := range out {
		names = append(names, o.Name)
	}
	return names
}

// version is the engine version o's text names; it fails the scenario when
// the result names none.
func (o *toolOutcome) version(t *testing.T) string {
	t.Helper()
	m := mediaEngine.FindSubmatch(o.Raw)
	if m == nil {
		t.Errorf("%s names no engine (\"Engine: LibreOffice <version>\"): %s", o.Name, o.Raw)
		return ""
	}
	return string(m[1])
}

// took is the time from o's tool/call to its tool/result.
func (o *toolOutcome) took(t *testing.T) time.Duration {
	t.Helper()
	a, err1 := time.Parse(time.RFC3339Nano, o.CalledAt)
	b, err2 := time.Parse(time.RFC3339Nano, o.DoneAt)
	if err1 != nil || err2 != nil {
		t.Fatalf("%s: unreadable event times %q, %q", o.Name, o.CalledAt, o.DoneAt)
	}
	return b.Sub(a)
}

// officeProcs lists the soffice processes now running (soffice, soffice.bin
// and oosplash), by pid with their command lines.
func officeProcs(t *testing.T) map[int]string {
	t.Helper()
	procs, err := listOffice()
	if err != nil {
		t.Fatalf("listing processes: %v", err)
	}
	return procs
}

// listOffice is officeProcs without the test, for the confinement sampler.
func listOffice() (map[int]string, error) {
	procs := map[int]string{}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			`Get-CimInstance Win32_Process | Where-Object { $_.Name -like 'soffice*' -or $_.Name -like 'oosplash*' } | ForEach-Object { "$($_.ProcessId) $($_.CommandLine)" }`).Output()
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(string(out), "\n") {
			pid, cmd, _ := strings.Cut(strings.TrimSpace(l), " ")
			if n, err := strconv.Atoi(pid); err == nil {
				procs[n] = cmd
			}
		}
		return procs, nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(cmd) == 0 {
			continue
		}
		exe := filepath.Base(string(bytes.SplitN(cmd, []byte{0}, 2)[0]))
		if strings.HasPrefix(exe, "soffice") || strings.HasPrefix(exe, "oosplash") {
			procs[pid] = string(bytes.ReplaceAll(cmd, []byte{0}, []byte{' '}))
		}
	}
	return procs, nil
}

// officeChild is what the sampler saw of one soffice process while it ran: on
// Linux its network namespace and its status lines NoNewPrivs and Seccomp.
type officeChild struct {
	Cmd        string
	NetNS      string
	NoNewPrivs string
	Seccomp    string
}

// sampleOffice samples, until the returned stop is called, every soffice
// process started since before (DH-E-MEDIA-1's "the process list and the
// network namespace of the soffice child are sampled while it runs"); stop
// returns each process seen, by pid, with what was read of it, and the first
// error listing the processes (a sampler that could not look is no evidence).
// A process read only in part (it was starting or ending) is read again at
// each sample while it lives.
func sampleOffice(before map[int]string) (stop func() (map[int]officeChild, error)) {
	type sample struct {
		seen map[int]officeChild
		err  error
	}
	done := make(chan struct{})
	result := make(chan sample, 1)
	go func() {
		s := sample{seen: map[int]officeChild{}}
		for {
			procs, err := listOffice()
			if err != nil && s.err == nil {
				s.err = err
			}
			for pid, cmd := range procs {
				if _, old := before[pid]; old {
					continue
				}
				if c, ok := s.seen[pid]; ok && (runtime.GOOS != "linux" || c.usable()) {
					continue
				}
				c := officeChild{Cmd: cmd}
				if runtime.GOOS == "linux" {
					c.NetNS, _ = os.Readlink(fmt.Sprintf("/proc/%d/ns/net", pid))
					if st, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
						c.NoNewPrivs, c.Seccomp = statusField(st, "NoNewPrivs"), statusField(st, "Seccomp")
					}
				}
				if prev, ok := s.seen[pid]; !ok || c.usable() || (prev.NetNS == "" && prev.NoNewPrivs == "") {
					s.seen[pid] = c
				}
			}
			select {
			case <-done:
				result <- s
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return func() (map[int]officeChild, error) { close(done); s := <-result; return s.seen, s.err }
}

// usable reports whether both the network namespace and NoNewPrivs were read.
func (c officeChild) usable() bool { return c.NetNS != "" && c.NoNewPrivs != "" }

// statusField is the value of a /proc/<pid>/status line "name:\tvalue".
func statusField(status []byte, name string) string {
	for _, l := range strings.Split(string(status), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && k == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// confinedOffice checks DH-E-MEDIA-1's "every soffice process ran with
// Confinement full and no network" against what the sampler saw of each child
// on Linux: a network namespace other than the test's own (the sandbox's
// network denial; only loopback is left) and no_new_privs set (the backend's
// confinement holds for the child and its descendants). Every Office call
// starts soffice, so a turn of them with no process sampled fails too.
func confinedOffice(t *testing.T, step string, seen map[int]officeChild, sampleErr error) {
	t.Helper()
	if sampleErr != nil {
		t.Errorf("%s: the soffice processes could not be listed while the calls ran: %v", step, sampleErr)
	}
	if len(seen) == 0 {
		t.Errorf("%s: no soffice process was sampled while the calls ran", step)
		return
	}
	if runtime.GOOS != "linux" {
		return
	}
	own, err := os.Readlink("/proc/self/ns/net")
	if err != nil || own == "" {
		t.Fatalf("reading the test's own network namespace: %v", err)
	}
	usable := 0
	for pid, c := range seen {
		switch {
		case !c.usable():
			// Read only in part every time it was sampled; it is no evidence
			// either way, and at least one other observation must cover the run.
			t.Logf("%s: soffice %d was never read whole (net %q, NoNewPrivs %q): %s", step, pid, c.NetNS, c.NoNewPrivs, c.Cmd)
		case c.NetNS == own:
			usable++
			t.Errorf("%s: soffice %d ran in the test's own network namespace %s (the network was not denied): %s", step, pid, own, c.Cmd)
		case c.NoNewPrivs != "1":
			usable++
			t.Errorf("%s: soffice %d ran with NoNewPrivs %q, not confined: %s", step, pid, c.NoNewPrivs, c.Cmd)
		default:
			usable++
			t.Logf("evidence: soffice %d net %s NoNewPrivs %s Seccomp %s", pid, c.NetNS, c.NoNewPrivs, c.Seccomp)
		}
	}
	if usable == 0 {
		t.Errorf("%s: none of the %d sampled soffice processes was read whole; their confinement is not established", step, len(seen))
	}
}

// newOffice is the soffice processes now running that were not in before.
func newOffice(t *testing.T, before map[int]string) []string {
	t.Helper()
	var out []string
	for pid, cmd := range officeProcs(t) {
		if _, ok := before[pid]; !ok {
			out = append(out, fmt.Sprintf("%d %s", pid, cmd))
		}
	}
	return out
}

// noOfficeLeft waits out the stop ladder for every soffice started since
// before to end, and fails the scenario with those that remain.
func noOfficeLeft(t *testing.T, step string, before map[int]string) {
	t.Helper()
	deadline := time.Now().Add(mediaStopLadder)
	for {
		left := newOffice(t, before)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%s: soffice processes remain %s after the call: %v", step, mediaStopLadder, left)
			return
		}
		<-time.After(time.Second)
	}
}

// jobScratch lists the office service's job scratch directories under home
// (run/office/service-*/job-*): none remain once the calls have ended.
func jobScratch(t *testing.T, home string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(home, "*", "office", "service-*", "job-*"))
	if err != nil {
		t.Fatal(err)
	}
	more, _ := filepath.Glob(filepath.Join(home, "*", "*", "office", "service-*", "job-*"))
	return append(dirs, more...)
}

// digests is the SHA-256 of each named file under dir.
func digests(t *testing.T, dir string, names ...string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		out[n] = sha256.Sum256(b)
	}
	return out
}

// The OOXML parts the made documents share.
const (
	mediaRels  = `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="%s"/></Relationships>`
	mediaTypes = `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>%s</Types>`
	mediaSheet = `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>%s</sheetData></worksheet>`
)

// writeZip writes an OOXML package of parts (name, text, in order) to path.
func writeZip(t *testing.T, path string, parts ...string) {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i+1 < len(parts); i += 2 {
		w, err := z.Create(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(parts[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeDOCX writes a two-page text document: a page break between two paragraphs.
func writeDOCX(t *testing.T, path string) {
	t.Helper()
	writeZip(t, path,
		"[Content_Types].xml", fmt.Sprintf(mediaTypes, `<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>`),
		"_rels/.rels", fmt.Sprintf(mediaRels, "word/document.xml"),
		"word/document.xml", `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`+
			`<w:p><w:r><w:t>DH-E-MEDIA page one</w:t></w:r></w:p><w:p><w:r><w:br w:type="page"/></w:r></w:p>`+
			`<w:p><w:r><w:t>DH-E-MEDIA page two</w:t></w:r></w:p></w:body></w:document>`)
}

// writeXLSX writes a workbook of two sheets whose first sheet's rows are given
// as sheetData XML; the second sheet holds one note.
func writeXLSX(t *testing.T, path, rows string) {
	t.Helper()
	const sheetType = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"
	writeZip(t, path,
		"[Content_Types].xml", fmt.Sprintf(mediaTypes, `<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`+
			`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="`+sheetType+`"/><Override PartName="/xl/worksheets/sheet2.xml" ContentType="`+sheetType+`"/>`),
		"_rels/.rels", fmt.Sprintf(mediaRels, "xl/workbook.xml"),
		"xl/workbook.xml", `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`+
			`<sheets><sheet name="Data" sheetId="1" r:id="rId1"/><sheet name="Notes" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`+
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>`+
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml", fmt.Sprintf(mediaSheet, rows),
		"xl/worksheets/sheet2.xml", fmt.Sprintf(mediaSheet, `<row r="1"><c r="A1" t="inlineStr"><is><t>notes</t></is></c></row>`))
}

// mediaStale is the small workbook's first sheet: A3 = A1*A2+1 = 7, stored
// with the stale cached value 0, so only a recalculation yields 7.
const mediaStale = `<row r="1"><c r="A1"><v>2</v></c></row><row r="2"><c r="A2"><v>3</v></c></row>` +
	`<row r="3"><c r="A3"><f>A1*A2+1</f><v>0</v></c></row>`

// mediaStaleCSV is that sheet as CSV once recalculated.
var mediaStaleCSV = []string{"2", "3", "7"}

// writeLargeXLSX writes the large workbook: media3Rows values and, beside
// each, a formula adding the cell above to media3Scans counts of the whole
// column's values against it.
func writeLargeXLSX(t *testing.T, path string) {
	t.Helper()
	var rows strings.Builder
	for i := 1; i <= media3Rows; i++ {
		scans := make([]string, media3Scans)
		for k := range scans {
			scans[k] = fmt.Sprintf(`SUMPRODUCT((A$1:A$%d&gt;A%d-%d)*1)`, media3Rows, i, k)
		}
		if i > 1 {
			scans = append([]string{fmt.Sprintf("B%d", i-1)}, scans...)
		}
		fmt.Fprintf(&rows, `<row r="%d"><c r="A%d"><v>%d</v></c><c r="B%d"><f>%s</f><v>0</v></c></row>`, i, i, (i*7919)%media3Rows, i, strings.Join(scans, "+"))
	}
	writeXLSX(t, path, rows.String())
}

// csvRows is the non-empty lines of a CSV file, each trimmed of its line end.
func csvRows(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			rows = append(rows, l)
		}
	}
	return rows
}

// mediaOutputs are the files the four MEDIA-1 calls write, relative to the workspace.
var mediaOutputs = []string{"pages/report-page-1.png", "pages/report-page-2.png", "deck.pdf", "book-recalc.xlsx", "book.csv"}

var (
	pptxSlide   = regexp.MustCompile(`^ppt/slides/slide[0-9]+\.xml$`)
	hiddenSlide = regexp.MustCompile(`<p:sld\b[^>]*\bshow="(0|false)"`)
	pdfPage     = regexp.MustCompile(`/Type\s*/Page(?:[^s]|$)`)
	pdfCount    = regexp.MustCompile(`/Type\s*/Pages\b[^>]*?/Count\s+([0-9]+)|/Count\s+([0-9]+)[^>]*?/Type\s*/Pages\b`)
	xlsxA3      = regexp.MustCompile(`<c r="A3"[^>]*>(?:<f[^>]*>([^<]*)</f>|<f[^>]*/>)?<v>([^<]*)</v>`)
)

// zipParts reads the parts of the OOXML package at path, by name.
func zipParts(t *testing.T, path string) map[string][]byte {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("%s is not an OOXML package: %v", path, err)
	}
	defer z.Close()
	parts := map[string][]byte{}
	for _, f := range z.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("%s: %s: %v", path, f.Name, err)
		}
		var b bytes.Buffer
		_, err = b.ReadFrom(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("%s: %s: %v", path, f.Name, err)
		}
		parts[f.Name] = b.Bytes()
	}
	return parts
}

// deckSlides is the number of shown slides of the deck at path: the pages its
// PDF must have. A deck with no slide is not a usable input.
func deckSlides(t *testing.T, path string) int {
	t.Helper()
	n := 0
	for name, b := range zipParts(t, path) {
		if pptxSlide.MatchString(name) && !hiddenSlide.Match(b) {
			n++
		}
	}
	if n == 0 {
		t.Fatalf("the deck DSH_SCENARIO_MEDIA_PPTX has no shown slide")
	}
	return n
}

// pdfPages is the page count of the PDF at path, read from the file itself:
// its page objects, which must agree with its page tree's /Count. LibreOffice
// writes no compressed object streams, so both are plain text; a file without
// the PDF header and end marker fails.
func pdfPages(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte("%PDF-")) || !bytes.Contains(b[max(0, len(b)-1024):], []byte("%%EOF")) {
		t.Fatalf("%s is not a whole PDF (no %%PDF- header or %%%%EOF end)", path)
	}
	n := len(pdfPage.FindAll(b, -1))
	count := -1
	for _, m := range pdfCount.FindAllSubmatch(b, -1) {
		c, _ := strconv.Atoi(string(m[1]) + string(m[2]))
		count = max(count, c)
	}
	if count != n {
		t.Errorf("%s has %d page objects but its page tree counts %d", path, n, count)
	}
	return n
}

// savedA3 is the formula and the stored value of cell A3 on the first sheet of
// the workbook at path, read from the file as written, with no engine.
func savedA3(t *testing.T, path string) (formula, value string) {
	t.Helper()
	parts := zipParts(t, path)
	sheet, ok := parts["xl/worksheets/sheet1.xml"]
	if !ok {
		t.Fatalf("%s has no first sheet xl/worksheets/sheet1.xml", path)
	}
	m := xlsxA3.FindSubmatch(sheet)
	if m == nil {
		t.Fatalf("%s holds no stored value in A3", path)
	}
	return string(m[1]), string(m[2])
}

// imageParts is the image parts of a tool result: their media types and their
// attachment references ("image:<sha256>").
func imageParts(t *testing.T, o *toolOutcome) (types, refs []string) {
	t.Helper()
	var p struct {
		Message struct {
			Blocks []struct {
				ToolResult *struct {
					Parts []struct {
						Image *struct {
							MediaType string `json:"media_type"`
							Ref       string `json:"ref"`
						} `json:"image"`
					} `json:"parts"`
				} `json:"tool_result"`
			} `json:"blocks"`
		} `json:"message"`
	}
	if err := json.Unmarshal(o.Raw, &p); err != nil {
		t.Fatalf("%s: unreadable result: %v", o.Name, err)
	}
	for _, b := range p.Message.Blocks {
		if b.ToolResult == nil {
			continue
		}
		for _, part := range b.ToolResult.Parts {
			if part.Image != nil {
				types, refs = append(types, part.Image.MediaType), append(refs, part.Image.Ref)
			}
		}
	}
	return types, refs
}

// attachmentBytes is the stored object an attachment reference names, found
// in home's blob store by its digest and verified against it.
func attachmentBytes(t *testing.T, home, ref string) []byte {
	t.Helper()
	kind, digest, ok := strings.Cut(ref, ":")
	if !ok || len(digest) != 64 {
		t.Fatalf("attachment reference %q is not <kind>:<sha256>", ref)
	}
	var found []byte
	err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != digest || filepath.Base(filepath.Dir(filepath.Dir(p))) != kind {
			return nil
		}
		b, err := os.ReadFile(p)
		if err == nil && fmt.Sprintf("%x", sha256.Sum256(b)) == digest {
			found = b
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil || found == nil {
		t.Fatalf("attachment %s is not in the home's store (%v)", ref, err)
	}
	return found
}

// mediaPaths runs the MEDIA-1 calls on r (render two pages of the text
// document, the deck to PDF, recalculate the workbook, one sheet to CSV) and
// checks DH-E-MEDIA-1's Then; it returns the engine version the results name.
func mediaPaths(t *testing.T, r *mediaRig, deck string) string {
	t.Helper()
	writeDOCX(t, filepath.Join(r.ws, "report.docx"))
	writeXLSX(t, filepath.Join(r.ws, "book.xlsx"), mediaStale)
	b, err := os.ReadFile(deck)
	if err != nil {
		t.Fatalf("reading the deck DSH_SCENARIO_MEDIA_PPTX: %v", err)
	}
	if err := os.WriteFile(filepath.Join(r.ws, "deck.pptx"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	sources := []string{"report.docx", "deck.pptx", "book.xlsx"}
	before := digests(t, r.ws, sources...)
	slides := deckSlides(t, filepath.Join(r.ws, "deck.pptx"))
	procs := officeProcs(t)

	// The render, the deck and the recalculation; the saved workbook is read
	// before any other engine run could recalculate it on load.
	stop := sampleOffice(procs)
	_, out := r.turn(t, "Render, convert and recalculate the documents.",
		scriptedCall{Name: "office_render", Tag: "render", Args: map[string]any{"input": "report.docx", "pages": "1-2", "save_dir": "pages"}},
		scriptedCall{Name: "office_convert", Tag: "deck", Args: map[string]any{"input": "deck.pptx", "format": "pdf", "output": "deck.pdf"}},
		scriptedCall{Name: "office_recalculate", Tag: "recalc", Args: map[string]any{"input": "book.xlsx", "format": "xlsx", "output": "book-recalc.xlsx"}})
	seen, sampleErr := stop()
	if f, v := savedA3(t, filepath.Join(r.ws, "book-recalc.xlsx")); v != mediaStaleCSV[2] || !strings.Contains(f, "A1*A2+1") {
		t.Errorf("book-recalc.xlsx stores A3 = %q (formula %q), want %s from A1*A2+1 (the stale 0 recalculated and saved)", v, f, mediaStaleCSV[2])
	}
	recalc := digests(t, r.ws, "book-recalc.xlsx")

	// The sheet to CSV, from the saved workbook.
	stop = sampleOffice(procs)
	_, out2 := r.turn(t, "Export the recalculated sheet as CSV.",
		scriptedCall{Name: "office_convert", Tag: "csv", Args: map[string]any{"input": "book-recalc.xlsx", "format": "csv", "sheet": "1", "output": "book.csv"}})
	more, err2 := stop()
	for pid, c := range more {
		seen[pid] = c
	}
	if sampleErr == nil {
		sampleErr = err2
	}
	out = append(out, out2...)

	var version string
	for _, o := range out {
		if o.IsError {
			t.Errorf("%s failed: %s", o.Name, o.Raw)
			continue
		}
		v := o.version(t)
		if version == "" {
			version = v
		} else if v != version {
			t.Errorf("%s names engine %s, an earlier result %s", o.Name, v, version)
		}
		if runtime.GOOS == "windows" {
			// DH-E-MEDIA-2: each result reports enforcement partial with the
			// network named ungoverned.
			if low := bytes.ToLower(o.Raw); !bytes.Contains(low, []byte("partial")) || !bytes.Contains(low, []byte("network")) {
				t.Errorf("%s does not report enforcement partial with the network ungoverned: %s", o.Name, o.Raw)
			}
		}
	}
	if !bytes.Contains(out[0].Raw, []byte("Rendered 2 of 2 page(s)")) {
		t.Errorf("the render does not report 2 of 2 pages: %s", out[0].Raw)
	}
	for _, p := range mediaOutputs[:2] {
		if b, err := os.ReadFile(filepath.Join(r.ws, p)); err != nil || !bytes.HasPrefix(b, []byte("\x89PNG")) {
			t.Errorf("page image %s is not a PNG: %v", p, err)
		}
	}
	types, refs := imageParts(t, out[0])
	if len(refs) != 2 {
		t.Errorf("the render's result holds %d image attachments, want 2: %s", len(refs), out[0].Raw)
	}
	for i, ref := range refs {
		if b := attachmentBytes(t, r.home, ref); types[i] != "image/png" || !bytes.HasPrefix(b, []byte("\x89PNG")) {
			t.Errorf("attachment %s (%s) is not a stored PNG", ref, types[i])
		}
	}
	if !bytes.Contains(out[1].Raw, []byte(fmt.Sprintf(", %d pages", slides))) {
		t.Errorf("the deck's PDF does not report its %d slides as pages: %s", slides, out[1].Raw)
	}
	if n := pdfPages(t, filepath.Join(r.ws, "deck.pdf")); n != slides {
		t.Errorf("deck.pdf has %d pages, want the deck's %d shown slides", n, slides)
	}
	if got := csvRows(t, filepath.Join(r.ws, "book.csv")); !slices.Equal(got, mediaStaleCSV) {
		t.Errorf("the recalculated sheet as CSV is %q, want %q (the stale formula recalculated)", got, mediaStaleCSV)
	}
	if !mapsEqual(recalc, digests(t, r.ws, "book-recalc.xlsx")) {
		t.Error("the CSV export changed book-recalc.xlsx")
	}
	noOfficeLeft(t, "the four calls", procs)
	confinedOffice(t, "the four calls", seen, sampleErr)
	if left := jobScratch(t, r.home); len(left) != 0 {
		t.Errorf("job scratch directories remain after the calls: %v", left)
	}
	if after := digests(t, r.ws, sources...); !mapsEqual(before, after) {
		t.Error("a source document changed")
	}
	// fs.changes appends each turn's summary after the turn's end, off the
	// event stream, so the turns' changes are read from the stored history.
	var changes []protocol.Event
	recorded, endRecorded := context.WithTimeout(t.Context(), time.Minute)
	defer endRecorded()
	if err := scenario.Poll(recorded, func() bool {
		changes = ofType(r.h.history(t, r.session), fs4ChangesType)
		return len(changes) >= 2
	}); err != nil {
		t.Fatalf("the two turns recorded %d %s summaries within a minute, want one each", len(changes), fs4ChangesType)
	}
	var files []fs4File
	for _, c := range changes {
		files = append(files, changesOf(t, c).Files...)
	}
	for _, want := range mediaOutputs {
		if !slices.ContainsFunc(files, func(f fs4File) bool {
			return filepath.ToSlash(f.Path) == want || strings.HasSuffix(filepath.ToSlash(f.Path), "/"+want)
		}) {
			t.Errorf("the turns' changes do not list %s: %s", want, describeFiles(files))
		}
	}
	t.Logf("evidence: engine LibreOffice %s; deck %d pages; attachments %v; changes %s", version, slides, refs, describeFiles(files))
	return version
}

func mapsEqual(a, b map[string][32]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestOfficeDocumentsOnLinux is the DH-E-MEDIA-1 scenario
// (document-browser-computer.md §8; DH-D-MEDIA-1, DH-D-MEDIA-2, DH-D-MEDIA-3;
// step 39.18 on E4 Linux with service:libreoffice).
//
// Given LibreOffice installed on Linux at or above the minimum version, a
// two-page text document, a deck and a workbook with a stale formula in the
// workspace,
// When the model renders two pages of the text document, converts the deck to
// PDF, recalculates the workbook and exports one sheet to CSV,
// Then each result is correct (the PDF's own page count equals the deck's
// shown slides, the saved workbook stores the recalculated A3 before any other
// engine run, the CSV rows, two PNG image attachments in the home's store),
// each names the LibreOffice version, every sampled soffice ran in its own
// network namespace with no_new_privs set, no soffice and no job scratch
// remains, the sources are unchanged and the outputs are in the turns' changes.
//
// Inputs: the common DSH_SCENARIO_MEDIA_* inputs (top of this file) and
// DSH_SCENARIO_MEDIA_PPTX, the deck (its shown slides give the expected pages).
//
//dsh:scenario DH-E-MEDIA-1
func TestOfficeDocumentsOnLinux(t *testing.T) {
	scenario.Run(t, "DH-E-MEDIA-1", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Programs: []string{"soffice"}, Deadline: 20 * time.Minute,
		Env: []string{"DSH_SCENARIO_MEDIA_LAYER", "DSH_SCENARIO_MEDIA_ROUTE", "DSH_SCENARIO_MEDIA_MODEL", "DSH_SCENARIO_MEDIA_PPTX"},
	}, func(s *scenario.S) {
		r := startMedia(t, s.Bin, s.Home, "", 0, 0)
		mediaPaths(t, r, os.Getenv("DSH_SCENARIO_MEDIA_PPTX"))
	})
}

// TestOfficeDocumentsOnWindows is the Windows half of DH-E-MEDIA-2 (the macOS
// half is recorded not run, D-2): discovery without configuration, the same
// results as Linux, and a wrong configured path.
//
// Given LibreOffice installed in its standard Windows location and
// office.libreoffice.path unset,
// When the DH-E-MEDIA-1 calls run; then office.libreoffice.path is set to a
// path that does not exist and one call is repeated,
// Then dsh status shows the discovered path and version, the results equal
// Linux's, the sandbox status and each Office result report partial
// enforcement with the network ungoverned; with the wrong path the call
// answers office/unavailable and no soffice starts.
//
// Inputs: the common DSH_SCENARIO_MEDIA_* inputs, DSH_SCENARIO_MEDIA_PPTX, and
// DSH_SCENARIO_MEDIA2_SOFFICE, the path of the installed soffice.exe that
// discovery must find.
//
//dsh:scenario DH-E-MEDIA-2
func TestOfficeDocumentsOnWindows(t *testing.T) {
	scenario.Run(t, "DH-E-MEDIA-2", scenario.Needs{
		Bin: true, OS: []string{"windows"}, Deadline: 25 * time.Minute,
		Env: []string{"DSH_SCENARIO_MEDIA_LAYER", "DSH_SCENARIO_MEDIA_ROUTE", "DSH_SCENARIO_MEDIA_MODEL", "DSH_SCENARIO_MEDIA_PPTX", "DSH_SCENARIO_MEDIA2_SOFFICE"},
	}, func(s *scenario.S) {
		installed := os.Getenv("DSH_SCENARIO_MEDIA2_SOFFICE")
		r := startMedia(t, s.Bin, s.Home, "", 0, 0)
		version := mediaPaths(t, r, os.Getenv("DSH_SCENARIO_MEDIA_PPTX"))

		// --layer is launch-only (the CLI refuses it on a command). dsh status
		// reads a listening host's host.status, and an sdk host writes no
		// runtime record, so a web host on a fresh home with nothing
		// configured shows the engine it discovers (its first status read
		// starts the probe, so the status is polled).
		// The home is short: t.TempDir's path is too long for the control
		// socket's address, so the host would never be reachable.
		webHome, err := os.MkdirTemp("", "m2")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(webHome) })
		// Discovery may pick soffice.com, the console launcher beside
		// soffice.exe; the installation is its program directory.
		installDir := strings.ToLower(filepath.Dir(installed)) + string(filepath.Separator)
		showsEngine := func(out string) bool {
			return strings.Contains(strings.ToLower(out), installDir+"soffice.") && strings.Contains(out, "LibreOffice "+version)
		}
		web := startDshOnTerminal(t, []string{"DSH_HOME=" + webHome}, s.Bin, "--home", webHome, "web", "--port", "0", "--no-open")
		var shown string
		showing, endShowing := context.WithTimeout(t.Context(), 3*time.Minute)
		_ = scenario.Poll(showing, func() bool {
			st := runDsh(t, time.Minute, nil, s.Bin, "--home", webHome, "status")
			shown = st.stdout + st.stderr
			return showsEngine(shown)
		})
		endShowing()
		if err := terminate(t, web); err != nil || !web.await(time.Minute) {
			t.Errorf("the status web host did not stop: %v", err)
		}
		if !showsEngine(shown) {
			t.Errorf("dsh status does not show the discovered LibreOffice %s at %s:\n%s", version, installed, shown)
		}
		t.Logf("evidence: status %s", strings.TrimSpace(shown))
		sb := runDsh(t, time.Minute, nil, s.Bin, "--home", s.Home, "sandbox", "status")
		if v := readVerdict(sb.stdout); v.State != "Partial" || !strings.Contains(strings.ToLower(v.Missing), "network") {
			t.Errorf("dsh sandbox status reports %s; want Partial with the network ungoverned", v)
		}
		t.Logf("evidence: sandbox %s", readVerdict(sb.stdout))

		wrong := startMedia(t, s.Bin, t.TempDir(), filepath.Join(t.TempDir(), "missing", "soffice.exe"), 0, 0)
		writeDOCX(t, filepath.Join(wrong.ws, "report.docx"))
		procs := officeProcs(t)
		_, out := wrong.turn(t, "Convert the document.",
			scriptedCall{Name: "office_convert", Tag: "wrong path", Args: map[string]any{"input": "report.docx", "format": "pdf", "output": "report.pdf"}})
		if !out[0].IsError || !out[0].has("office/unavailable") {
			t.Errorf("with a wrong path the call answered %s, want office/unavailable", out[0].Raw)
		}
		if left := newOffice(t, procs); len(left) != 0 {
			t.Errorf("with a wrong path soffice started: %v", left)
		}
	})
}

// TestOfficeTimeoutAndCancel is the DH-E-MEDIA-3 scenario
// (document-browser-computer.md §8; DH-D-MEDIA-1, DH-D-MEDIA-2; step 39.18 on
// E4 Linux and Windows with service:libreoffice).
//
// Given LibreOffice installed, office.service's run timeout media3Timeout and
// maxConcurrent 1, and a workbook large enough to exceed it,
// When the large workbook is recalculated and immediately afterwards a small
// document is converted on the same slot; separately, a recalculation of the
// large workbook is cancelled from the session while it runs,
// Then the large job ends office/timeout within the timeout plus the stop
// ladder and leaves no soffice; the small job then succeeds (its slot's
// profile was rebuilt); the cancelled call's result gives the cancellation as
// its cause, and no soffice process or job scratch directory remains.
//
// Inputs: the common DSH_SCENARIO_MEDIA_* inputs (top of this file).
//
//dsh:scenario DH-E-MEDIA-3
func TestOfficeTimeoutAndCancel(t *testing.T) {
	scenario.Run(t, "DH-E-MEDIA-3", scenario.Needs{
		Bin: true, OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_MEDIA_LAYER", "DSH_SCENARIO_MEDIA_ROUTE", "DSH_SCENARIO_MEDIA_MODEL"},
	}, func(s *scenario.S) {
		r := startMedia(t, s.Bin, s.Home, "", media3Timeout, 1)
		writeLargeXLSX(t, filepath.Join(r.ws, "large.xlsx"))
		writeDOCX(t, filepath.Join(r.ws, "small.docx"))

		// The timeout, then the small job on the one slot.
		procs := officeProcs(t)
		_, out := r.turn(t, "Recalculate the large workbook, then convert the small document.",
			scriptedCall{Name: "office_recalculate", Tag: "large", Args: map[string]any{"input": "large.xlsx", "format": "xlsx", "output": "large-recalc.xlsx"}},
			scriptedCall{Name: "office_convert", Tag: "small", Args: map[string]any{"input": "small.docx", "format": "pdf", "output": "small.pdf"}})
		large, small := out[0], out[1]
		if !large.IsError || !large.has("office/timeout") {
			t.Errorf("the large workbook answered %s, want office/timeout", large.Raw)
		}
		if took := large.took(t); took > media3Timeout+mediaStopLadder {
			t.Errorf("the large workbook took %s, beyond the timeout %s plus the stop ladder %s", took, media3Timeout, mediaStopLadder)
		} else {
			t.Logf("evidence: the large workbook ended after %s", took)
		}
		if small.IsError {
			t.Errorf("the small document after the timeout failed: %s", small.Raw)
		} else {
			small.version(t)
		}
		if b, err := os.ReadFile(filepath.Join(r.ws, "small.pdf")); err != nil || !bytes.HasPrefix(b, []byte("%PDF")) {
			t.Errorf("small.pdf is not a PDF: %v", err)
		}
		if _, err := os.Stat(filepath.Join(r.ws, "large-recalc.xlsx")); !os.IsNotExist(err) {
			t.Errorf("the timed-out recalculation wrote its output: %v", err)
		}
		noOfficeLeft(t, "the timeout", procs)

		// The cancellation: once the large job's soffice runs, cancel the turn.
		procs = officeProcs(t)
		r.m.script(scriptedCall{Name: "skill", Args: map[string]any{"name": "office"}, Tag: "load office"},
			scriptedCall{Name: "office_recalculate", Tag: "cancelled", Args: map[string]any{"input": "large.xlsx", "format": "xlsx", "output": "cancelled.xlsx"}})
		receipt := r.h.prompt(t, r.session, "Recalculate the large workbook.")
		waitUntil(t, 2*time.Minute, "a soffice process for the cancelled call", func() bool { return len(newOffice(t, procs)) > 0 })
		var cancelled protocol.SessionCancelResult
		r.h.call(t, "session/cancel", protocol.SessionCancelParams{SessionID: r.session, Scope: "turn", Inbox: "keep"}, &cancelled)
		run := r.h.awaitRun(t, r.session, receipt, mediaTurn)
		res := toolOutcomes(t, inRun(r.h.history(t, r.session), run.FirstSeq, run.LastSeq))
		i := slices.IndexFunc(res, func(o *toolOutcome) bool { return o.Name == "office_recalculate" })
		switch {
		case i < 0:
			t.Errorf("the cancelled turn holds no office_recalculate result (calls %v)", mediaNames(res))
		case !res[i].IsError || !bytes.Contains(bytes.ToLower(res[i].Raw), []byte("cancel")):
			t.Errorf("the cancelled call answered %s, want the cancellation as its cause", res[i].Raw)
		}
		noOfficeLeft(t, "the cancellation", procs)
		if left := jobScratch(t, s.Home); len(left) != 0 {
			t.Errorf("job scratch directories remain after the cancellation: %v", left)
		}
		if _, err := os.Stat(filepath.Join(r.ws, "cancelled.xlsx")); !os.IsNotExist(err) {
			t.Errorf("the cancelled recalculation wrote its output: %v", err)
		}
	})
}
