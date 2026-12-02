//go:build e2e

package e2e

// Stage 8.2 (implementation-plan.md), the UI kit and core additions
// (DH-S-40 part 2, TC-28):
//
//   - Pick-list filter and argument reader (in-process): util/textsearch over
//     200 candidates with "rv fl", and util/jsonscan reading a tool call's
//     arguments as they stream, chunk boundaries inside a key, a multibyte
//     character, an escape and a nested string.
//   - Rendered kit HTML and island hashes stable (golden): the ui/kit/dock and
//     ui/menu examples registered with ui/gallery, rendered server-side and
//     compared with their committed gallery goldens; the islands they draw and
//     the island scripts' manifest rows (ui/assets) compared with
//     testdata/ui/kit/islands.golden.
//   - Drop and paste upload in Chromium (service:chromium): the probe in
//     testdata/ui/upload_probe.go.txt is overlaid into internal/testkit/web
//     (go test -overlay; the source tree is untouched) and run as a child
//     go test under the scenario tag; it starts the testhook dsh web with
//     storage.attachments, pastes and drops on the composer in headless
//     Chromium and reports what the page and the home hold. The browser is
//     DSH_BROWSER, else the machine's Chrome; a failed preflight fails the
//     scenario, never skips it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/jsonscan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/textsearch"
)

var ukaOuterT *testing.T

const (
	ukaWebDir      = "internal/testkit/web"
	ukaProbeName   = "TestE2EUKAUpload"
	ukaProbeFile   = "zz_e2e_uka_upload_test.go"
	ukaProbeSource = "testdata/ui/upload_probe.go.txt"
	ukaIslands     = "testdata/ui/kit/islands.golden"
	ukaProbeWait   = 10 * time.Minute
)

// ukaHarnessDir is src/harness, three levels above this package's directory.
func ukaHarnessDir() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }

type ukaChunk struct {
	fields                  []string
	path, content           string
	pathOK, pathWhole       bool
	contentOK, contentWhole bool
	complete                bool
	err                     error
}

type ukaRendered struct{ name, got, tags string }

type ukaObject struct {
	Digest string `json:"digest"`
	Links  int    `json:"links"`
	Kind   string `json:"kind"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Text   string `json:"text"`
}

type ukaProbeOut struct {
	Reached []string        `json:"reached"`
	Chips   []string        `json:"chips"`
	Refs    []string        `json:"refs"`
	Pending bool            `json:"pending"`
	Added   []ukaObject     `json:"added"`
	Wires   json.RawMessage `json:"wires"`
	Quiet   bool            `json:"quiet"`
	Stopped bool            `json:"stopped"`
}

type ukaState struct {
	// Pick-list filter and argument reader.
	items  []textsearch.Keys
	ix     *textsearch.Index
	query  string
	ranked []int
	args   []byte
	reader *jsonscan.Reader
	chunks []ukaChunk

	// Rendered kit HTML.
	views    []string
	rendered []ukaRendered

	// Drop and paste upload.
	info     browser.Info
	insert   string
	out      ukaProbeOut
	probeLog string
	probeErr error
	dropped  string
}

// --- Pick-list filter and argument reader --------------------------------------

func (s *ukaState) candidates(n int, filler string, table *godog.Table) error {
	if !strings.Contains(filler, "NNN") {
		return fmt.Errorf("filler pattern %q has no NNN", filler)
	}
	s.items = make([]textsearch.Keys, n)
	for i := range s.items {
		s.items[i] = textsearch.Keys{
			Fuzzy:     []string{strings.Replace(filler, "NNN", fmt.Sprintf("%03d", i), 1)},
			Substring: []string{"a filler row"},
		}
	}
	for _, row := range table.Rows[1:] {
		pos, err := strconv.Atoi(row.Cells[0].Value)
		if err != nil || pos < 0 || pos >= n {
			return fmt.Errorf("bad position %q", row.Cells[0].Value)
		}
		k := textsearch.Keys{Fuzzy: []string{row.Cells[1].Value}}
		if d := row.Cells[2].Value; d != "" {
			k.Substring = []string{d}
		}
		s.items[pos] = k
	}
	s.ix = textsearch.New(s.items)
	if s.ix.Len() != n {
		return fmt.Errorf("the index holds %d items, want %d", s.ix.Len(), n)
	}
	return nil
}

func (s *ukaState) jsonArgs(doc *godog.DocString) error {
	s.args = []byte(strings.TrimRight(doc.Content, "\r\n"))
	if !json.Valid(s.args) {
		return fmt.Errorf("the arguments are not valid JSON: %s", s.args)
	}
	return nil
}

func (s *ukaState) filterRuns(q string) error {
	s.query = q
	s.ranked = s.ix.Search(q)
	return nil
}

func ukaInts(list string) ([]int, error) {
	var out []int
	for _, f := range regexp.MustCompile(`\d+`).FindAllString(list, -1) {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *ukaState) readerConsumes(list string) error {
	ends, err := ukaInts(list)
	if err != nil {
		return err
	}
	if len(ends) == 0 || ends[len(ends)-1] != len(s.args) {
		return fmt.Errorf("the chunks end at %v; the last must be the arguments' length %d", ends, len(s.args))
	}
	s.reader = &jsonscan.Reader{}
	start := 0
	for _, end := range ends {
		if end <= start {
			return fmt.Errorf("chunk ends %v do not increase", ends)
		}
		s.reader.Append(string(s.args[start:end]))
		start = end
		c := ukaChunk{fields: s.reader.Fields(), complete: s.reader.Complete(), err: s.reader.Err()}
		if t, ok := s.reader.String("path", 0); ok {
			c.path, c.pathOK, c.pathWhole = t.Value, true, t.Complete
		}
		if t, ok := s.reader.String("content", 0); ok {
			c.content, c.contentOK, c.contentWhole = t.Value, true, t.Complete
		}
		s.chunks = append(s.chunks, c)
	}
	return nil
}

func (s *ukaState) rankedAre(list string) error {
	want, err := ukaInts(list)
	if err != nil {
		return err
	}
	if !slices.Equal(s.ranked, want) {
		return fmt.Errorf("Search(%q) ranked %v, want %v", s.query, s.ranked, want)
	}
	return nil
}

func (s *ukaState) sameOrderRepeated() error {
	for i := range 5 {
		if again := s.ix.Search(s.query); !slices.Equal(again, s.ranked) {
			return fmt.Errorf("run %d of Search(%q) ranked %v, first run %v", i+2, s.query, again, s.ranked)
		}
	}
	// A fresh index over the same list, and one updated from it, rank the same.
	if again := textsearch.New(s.items).Search(s.query); !slices.Equal(again, s.ranked) {
		return fmt.Errorf("a fresh index ranked %v, want %v", again, s.ranked)
	}
	if again := s.ix.Update(s.items).Search(s.query); !slices.Equal(again, s.ranked) {
		return fmt.Errorf("an updated index ranked %v, want %v", again, s.ranked)
	}
	return nil
}

func ukaYes(v string) (bool, error) {
	switch v {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	}
	return false, fmt.Errorf("want yes or no, got %q", v)
}

func (s *ukaState) yieldsPerChunk(table *godog.Table) error {
	rows := table.Rows[1:]
	if len(rows) != len(s.chunks) {
		return fmt.Errorf("the table has %d chunks, the reader consumed %d", len(rows), len(s.chunks))
	}
	var errs []error
	for i, row := range rows {
		v := func(j int) string { return row.Cells[j].Value }
		c := s.chunks[i]
		if c.err != nil {
			errs = append(errs, fmt.Errorf("chunk %s: reader error %v", v(0), c.err))
			continue
		}
		var want []string
		if v(1) != "" {
			want = strings.Split(v(1), ",")
		}
		if !slices.Equal(c.fields, want) && !(len(c.fields) == 0 && len(want) == 0) {
			errs = append(errs, fmt.Errorf("chunk %s: fields %q, want %q", v(0), c.fields, want))
		}
		check := func(name, wantV, wholeCell string, ok, whole bool, got string) {
			wantWhole, err := ukaYes(wholeCell)
			if err != nil {
				errs = append(errs, err)
				return
			}
			if wantV == "-" {
				if ok {
					errs = append(errs, fmt.Errorf("chunk %s: %s reads %q, want not arrived", v(0), name, got))
				}
				return
			}
			if !ok || got != wantV || whole != wantWhole {
				errs = append(errs, fmt.Errorf("chunk %s: %s reads %q (arrived %v, whole %v), want %q (whole %v)", v(0), name, got, ok, whole, wantV, wantWhole))
			}
		}
		check("path", v(2), v(3), c.pathOK, c.pathWhole, c.path)
		check("content", v(4), v(5), c.contentOK, c.contentWhole, c.content)
		if want, err := ukaYes(v(6)); err != nil {
			errs = append(errs, err)
		} else if c.complete != want {
			errs = append(errs, fmt.Errorf("chunk %s: object complete %v, want %v", v(0), c.complete, want))
		}
	}
	return errors.Join(errs...)
}

func (s *ukaState) rawFields(k1, v1, k2, v2 string) error {
	for _, kv := range [][2]string{{k1, v1}, {k2, v2}} {
		raw, ok := s.reader.Raw(kv[0])
		if !ok || string(raw) != kv[1] {
			return fmt.Errorf("Raw(%q) = %s (%v), want %s", kv[0], raw, ok, kv[1])
		}
	}
	// The whole text read at once yields the same as the chunks did.
	whole := &jsonscan.Reader{}
	whole.Append(string(s.args))
	if !whole.Complete() || !slices.Equal(whole.Fields(), s.reader.Fields()) {
		return fmt.Errorf("the whole text read at once: complete %v fields %q, chunked %q", whole.Complete(), whole.Fields(), s.reader.Fields())
	}
	return nil
}

// --- Rendered kit HTML and island hashes -----------------------------------------

func (s *ukaState) kitPages(a, b, c, d string) error {
	s.views = []string{a, b, c, d}
	have := map[string]bool{}
	for _, e := range gallery.Kit() {
		have[e.View] = true
	}
	for _, v := range s.views {
		if !have[v] {
			return fmt.Errorf("the gallery registers no example of %s", v)
		}
	}
	return nil
}

var ukaIslandTag = regexp.MustCompile(`<([a-z][a-z0-9]*-[a-z0-9-]+)\b[^>]*\sdata-island\b`)

func (s *ukaState) renderAll() error {
	for _, e := range gallery.Kit() {
		if !slices.Contains(s.views, e.View) {
			continue
		}
		var b strings.Builder
		tags := map[string]bool{}
		for _, lang := range ui.Langs {
			h, err := e.HTML(ui.Req{Lang: lang})
			if err != nil {
				return fmt.Errorf("%s/%s (%s): %w", e.View, e.State, lang, err)
			}
			b.WriteString("<!-- " + lang + " -->\n" + h.String() + "\n")
			for _, m := range ukaIslandTag.FindAllStringSubmatch(h.String(), -1) {
				tags[m[1]] = true
			}
		}
		list := make([]string, 0, len(tags))
		for t := range tags {
			list = append(list, t)
		}
		slices.Sort(list)
		if len(list) == 0 {
			list = []string{"-"}
		}
		s.rendered = append(s.rendered, ukaRendered{name: e.View + "/" + e.State, got: b.String(), tags: strings.Join(list, ",")})
	}
	if len(s.rendered) == 0 {
		return errors.New("no example rendered")
	}
	return nil
}

func (s *ukaState) equalGalleryGoldens() error {
	h, err := ukaHarnessDir()
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range s.rendered {
		p := filepath.Join(h, "internal", "ui", "gallery", golden.Path(r.name))
		want, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.name, err))
			continue
		}
		if string(want) != r.got {
			errs = append(errs, fmt.Errorf("%s differs from %s:\n%s", r.name, p, golden.Diff(string(want), r.got)))
		}
	}
	return errors.Join(errs...)
}

// ukaIslandList is the islands each example draws ("-" for none), then every island script's
// manifest row: path, hash, bytes, served URL and subresource integrity.
func (s *ukaState) ukaIslandList() string {
	var b strings.Builder
	b.WriteString("# example\tislands\n")
	for _, r := range s.rendered {
		fmt.Fprintf(&b, "%s\t%s\n", r.name, r.tags)
	}
	b.WriteString("# script\thash\tbytes\turl\tintegrity\n")
	for _, r := range assets.Manifest() {
		if !strings.HasSuffix(r.Path, ".js") || strings.HasPrefix(r.Path, "htmx/") {
			continue
		}
		fmt.Fprintf(&b, "%s\t%s\t%d\t%s\t%s\n", r.Path, r.Hash, r.Bytes, assets.URL(r.Path), assets.Integrity(r.Path))
	}
	return b.String()
}

func (s *ukaState) islandsGolden(name string) error {
	got := s.ukaIslandList()
	if os.Getenv("DSH_E2E_UPDATE_GOLDEN") == "1" && os.Getenv("CI") == "" {
		if err := os.WriteFile(name, []byte(got), 0o644); err != nil {
			return err
		}
	}
	want, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if string(want) != got {
		return fmt.Errorf("the island list differs from %s:\n%s", name, golden.Diff(string(want), got))
	}
	for _, need := range []string{"k-panes", "kit/panes.js", "kit/context.js", "upload.js", "keys.js"} {
		if !strings.Contains(got, need) {
			return fmt.Errorf("the island list names no %s", need)
		}
	}
	return nil
}

func (s *ukaState) assetsMatch() error { return assets.Check() }

// --- Drop and paste upload in Chromium ---------------------------------------------

func (s *ukaState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the upload scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *ukaState) webWith(component string) error {
	if component != "storage.attachments" {
		return fmt.Errorf("the probe mounts storage.attachments, not %s", component)
	}
	s.insert = component
	return nil
}

func ukaEnv(drop []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func (s *ukaState) pasteAndDrop(name, text string) error {
	h, err := ukaHarnessDir()
	if err != nil {
		return err
	}
	src, err := os.ReadFile(ukaProbeSource)
	if err != nil {
		return err
	}
	dir := ukaOuterT.TempDir()
	probe := filepath.Join(dir, ukaProbeFile)
	if err := os.WriteFile(probe, src, 0o644); err != nil {
		return err
	}
	ov, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(h, filepath.FromSlash(ukaWebDir), ukaProbeFile): probe,
	}})
	if err != nil {
		return err
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, ov, 0o644); err != nil {
		return err
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	outFile := filepath.Join(dir, "out.json")
	s.dropped = text + "\n"
	ctx, cancel := context.WithTimeout(context.Background(), ukaProbeWait+2*time.Minute)
	defer cancel()
	// -count=1: the probe builds dsh at run time, which the test cache does not track.
	cmd := exec.CommandContext(ctx, tool, "test", "-overlay", overlay, "-count=1", "-v", "-tags", "scenario",
		"-timeout", ukaProbeWait.String(), "-run", "^"+ukaProbeName+"$", "./"+ukaWebDir+"/")
	cmd.Dir = h
	vars := []string{"GOWORK", "GOFLAGS", "UKA_OUT", "UKA_DROPPED", "UKA_DROPPED_NAME", browser.EnvBrowser}
	cmd.Env = ukaEnv(vars, "GOWORK=off", "UKA_OUT="+outFile, "UKA_DROPPED="+s.dropped, "UKA_DROPPED_NAME="+name,
		browser.EnvBrowser+"="+s.info.Path)
	b, runErr := cmd.CombinedOutput()
	s.probeLog, s.probeErr = string(b), runErr
	data, err := os.ReadFile(outFile)
	if err != nil {
		return fmt.Errorf("the upload probe wrote no result (%v): %v\n%s", runErr, err, s.probeLog)
	}
	if err := json.Unmarshal(data, &s.out); err != nil {
		return fmt.Errorf("the upload probe's result: %w", err)
	}
	if runErr != nil {
		return fmt.Errorf("the upload probe failed after %v: %v\n%s", s.out.Reached, runErr, s.probeLog)
	}
	return nil
}

func (s *ukaState) chipsShown(a, b string) error {
	if want := []string{a, b}; !slices.Equal(s.out.Chips, want) {
		return fmt.Errorf("the composer shows %q, want %q", s.out.Chips, want)
	}
	if !s.out.Pending {
		return errors.New("the attachments are not shown as pending (list hidden or send disabled)")
	}
	return nil
}

func (s *ukaState) storedOnce(n, links int) error {
	if len(s.out.Added) != n {
		return fmt.Errorf("the uploads stored %d new objects %+v, want %d", len(s.out.Added), s.out.Added, n)
	}
	for _, o := range s.out.Added {
		if o.Links != links {
			return fmt.Errorf("object %s has %d named links, want %d", o.Digest, o.Links, links)
		}
	}
	return nil
}

func (s *ukaState) objectKinds(w, h int) error {
	png, text := s.objectOf("png"), s.objectOf("text")
	if png == nil || png.Width != w || png.Height != h {
		return fmt.Errorf("no admitted %dx%d PNG among %+v", w, h, s.out.Added)
	}
	if text == nil || text.Text != s.dropped {
		return fmt.Errorf("no object holds the dropped text %q verbatim among %+v", s.dropped, s.out.Added)
	}
	return nil
}

func (s *ukaState) objectOf(kind string) *ukaObject {
	for i := range s.out.Added {
		if s.out.Added[i].Kind == kind {
			return &s.out.Added[i]
		}
	}
	return nil
}

func (s *ukaState) refsName() error {
	png, text := s.objectOf("png"), s.objectOf("text")
	if png == nil || text == nil {
		return fmt.Errorf("missing objects in %+v", s.out.Added)
	}
	if want := []string{"file:" + png.Digest, "file:" + text.Digest}; !slices.Equal(s.out.Refs, want) {
		return fmt.Errorf("the chips name %q, want %q", s.out.Refs, want)
	}
	return nil
}

func (s *ukaState) noTripwire() error {
	if !s.out.Stopped || !s.out.Quiet {
		return fmt.Errorf("the lane stopped %v with tripwires %s", s.out.Stopped, s.out.Wires)
	}
	return nil
}

func InitializeScenario_browser_ui_at_parity_ui_kit_and_core_additions(ctx *godog.ScenarioContext) {
	s := &ukaState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = ukaState{}
		return c, nil
	})

	ctx.Step(`^(\d+) pick-list candidates, fillers named "([^"]*)" except these rows:$`, s.candidates)
	ctx.Step(`^a tool call's JSON arguments:$`, s.jsonArgs)
	ctx.Step(`^the filter runs with "([^"]*)"$`, s.filterRuns)
	ctx.Step(`^the reader consumes the arguments in chunks ending at bytes (.+)$`, s.readerConsumes)
	ctx.Step(`^the ranked matches are the positions (.+)$`, s.rankedAre)
	ctx.Step(`^the filter gives the same order on every repeated run$`, s.sameOrderRepeated)
	ctx.Step(`^after each chunk the reader yields the fields complete so far:$`, s.yieldsPerChunk)
	ctx.Step(`^the field "([^"]*)" reads as the JSON (\S+) and "([^"]*)" as (\S+)$`, s.rawFields)

	ctx.Step(`^the kit pages "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" of the gallery$`, s.kitPages)
	ctx.Step(`^every example of those pages is rendered server-side in each language$`, s.renderAll)
	ctx.Step(`^each rendered example equals its committed gallery golden$`, s.equalGalleryGoldens)
	ctx.Step(`^the islands the examples draw and the island scripts' hashes equal the golden "([^"]*)"$`, s.islandsGolden)
	ctx.Step(`^every embedded asset matches its manifest hash$`, s.assetsMatch)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^the testhook dsh web runs on a fresh home with "([^"]*)" mounted and its session page open$`, s.webWith)
	ctx.Step(`^a (\d+)x(\d+) PNG is pasted into the composer and the file "([^"]*)" holding "([^"]*)" is dropped on it$`,
		func(w, h int, name, text string) error {
			if w != 6 || h != 4 {
				return fmt.Errorf("the probe pastes a 6x4 PNG, not %dx%d", w, h)
			}
			return s.pasteAndDrop(name, text)
		})
	ctx.Step(`^the composer shows the pending attachments "([^"]*)" and "([^"]*)"$`, s.chipsShown)
	ctx.Step(`^the host stored exactly (\d+) new objects, each with one named link$`, func(n int) error { return s.storedOnce(n, 1) })
	ctx.Step(`^one object is the admitted (\d+)x(\d+) PNG and the other is the dropped text verbatim$`, s.objectKinds)
	ctx.Step(`^the chips name "file:<digest>" of the PNG then of the text$`, s.refsName)
	ctx.Step(`^no tripwire fired on the lane$`, s.noTripwire)
}

func TestE2E_browser_ui_at_parity_ui_kit_and_core_additions(t *testing.T) {
	ukaOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_ui_kit_and_core_additions,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_ui_kit_and_core_additions.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the UI kit and core additions scenarios failed")
	}
}
