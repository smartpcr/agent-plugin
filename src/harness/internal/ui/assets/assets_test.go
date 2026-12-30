package assets_test

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Every file of the embedded tree has exactly one manifest row whose hash and
// size match its bytes and which names a source, version and licence; htmx's row
// reads 2.0.11, and the tree holds no package.json (TC-14a, rule 8, NG-M3-1).
//
//dsh:test DH-T-UICORE-7
func TestManifestCoversTheTree(t *testing.T) {
	if err := assets.Check(); err != nil {
		t.Fatal(err)
	}
	rows := map[string]int{}
	byPath := map[string]assets.Row{}
	for _, r := range assets.Manifest() {
		rows[r.Path]++
		byPath[r.Path] = r
	}
	tree := assets.Files()
	files := 0
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		if base := path.Base(p); base == "package.json" || strings.HasSuffix(base, ".map") {
			t.Errorf("%s: the tree holds no package manifest or generated output", p)
		}
		if rows[p] != 1 {
			t.Errorf("%s has %d manifest rows, want 1", p, rows[p])
			return nil
		}
		b, err := fs.ReadFile(tree, p)
		if err != nil {
			return err
		}
		r := byPath[p]
		if r.Hash != assets.Sum(b) || r.Bytes != int64(len(b)) || r.Licence == "" || r.Source == "" || r.Version == "" {
			t.Errorf("%s: row %+v, file hash %s and %d bytes", p, r, assets.Sum(b), len(b))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files != len(rows) {
		t.Errorf("%d files, %d manifest rows: a row names no file", files, len(rows))
	}
	if r := byPath[assets.HTMX]; r.Version != "2.0.11" || r.Licence != "0BSD" {
		t.Errorf("htmx row %+v, want version 2.0.11 under 0BSD", r)
	}
}

// The manifest is pinned as a golden, one line per row with its served name, so
// a changed file shows as a reviewed diff of its row (ui.theme's stylesheet
// among them).
func TestManifestGolden(t *testing.T) {
	var b strings.Builder
	for _, r := range assets.Manifest() {
		fmt.Fprintf(&b, "%s\t%s\t%d\t%s\t%s\t%s\t%s\n", r.Path, r.Hash, r.Bytes, r.Version, r.Licence, assets.URL(r.Path), r.Source)
	}
	golden.Assert(t, "manifest", []byte(b.String()))
}

// The vendored htmx is 2.0.11 with eval off by default.
func TestHTMXIsVendoredWithEvalOff(t *testing.T) {
	b, err := fs.ReadFile(assets.Files(), assets.HTMX)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `version:"2.0.11"`) || !strings.Contains(s, "allowEval:false") || strings.Contains(s, "allowEval:true") {
		t.Errorf("htmx.min.js is not 2.0.11 with allowEval false")
	}
}

// scriptCap is the first-party script's size cap.
const scriptCap = 16 << 10

// The stream script is plain, hand-written and small: it makes no code or HTML
// from strings, takes its schedule only from the shell's attributes and knows
// all eight states (DH-T-UICORE-7).
//
//dsh:test DH-T-UICORE-7
func TestStreamScriptIsPlain(t *testing.T) {
	b, err := fs.ReadFile(assets.Files(), assets.Stream)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if len(b) > scriptCap {
		t.Errorf("stream.js is %d bytes, over its %d cap", len(b), scriptCap)
	}
	for _, banned := range []string{"eval", "Function(", "innerHTML", "outerHTML", "document.write", "insertAdjacentHTML", "setTimeout('", `setTimeout("`} {
		if strings.Contains(s, banned) {
			t.Errorf("stream.js contains %q", banned)
		}
	}
	for _, want := range []string{"new EventSource(", "reconnectDelays", "reconnectGiveUp", "'park'", "'reset'", "lastEventId", "'side2'"} {
		if !strings.Contains(s, want) {
			t.Errorf("stream.js lacks %q", want)
		}
	}
	for _, st := range assets.States() {
		if !strings.Contains(s, "'"+string(st)+"'") {
			t.Errorf("stream.js never shows %s", st)
		}
	}
	if regexp.MustCompile(`\b(30000|1000|2000)\b`).MatchString(s) {
		t.Errorf("stream.js holds a delay of its own")
	}
	frame, err := fs.ReadFile(assets.Files(), assets.Frame)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"eval", "Function(", "innerHTML", "outerHTML", "document.write", "insertAdjacentHTML", "setTimeout("} {
		if strings.Contains(string(frame), banned) {
			t.Errorf("frame.js contains %q", banned)
		}
	}
	if len(frame) > scriptCap {
		t.Errorf("frame.js is %d bytes, over its %d cap", len(frame), scriptCap)
	}
	page, err := fs.ReadFile(assets.Files(), assets.PageState)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"eval", "Function(", "innerHTML", "outerHTML", "document.write", "insertAdjacentHTML", "setTimeout("} {
		if strings.Contains(string(page), banned) {
			t.Errorf("state.js contains %q", banned)
		}
	}
	if len(page) > 4<<10 {
		t.Errorf("state.js is %d bytes, over its 4 KiB cap", len(page))
	}
}

// ReconnectPlan(8) is exactly 1s, 2s, 4s, 8s, 16s, 30s, 30s, 30s, and Delays
// writes them in that order (F5).
//
//dsh:test DH-T-UICORE-8
func TestReconnectPlanGivesUpAfterTheLimit(t *testing.T) {
	s := time.Second
	want := []time.Duration{s, 2 * s, 4 * s, 8 * s, 16 * s, 30 * s, 30 * s, 30 * s}
	got := assets.ReconnectPlan(8)
	if len(got) != len(want) {
		t.Fatalf("plan %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("plan %v, want %v", got, want)
		}
	}
	if d := assets.Delays(got); d != "1000 2000 4000 8000 16000 30000 30000 30000" {
		t.Errorf("Delays = %q", d)
	}
	if len(assets.ReconnectPlan(0)) != 0 || len(assets.ReconnectPlan(-1)) != 0 {
		t.Errorf("a plan of no attempts is not empty")
	}
}

// Each file is served under /assets/<hash>-<name>, and the served tree opens
// only those names.
func TestServedNames(t *testing.T) {
	served := assets.Served()
	for _, r := range assets.Manifest() {
		u := assets.URL(r.Path)
		want := assets.Mount + r.Hash[:16] + "-" + path.Base(r.Path)
		if u != want {
			t.Errorf("URL(%s) = %s, want %s", r.Path, u, want)
		}
		b, err := fs.ReadFile(served, strings.TrimPrefix(u, assets.Mount))
		if err != nil || assets.Sum(b) != r.Hash {
			t.Errorf("served %s: %v", u, err)
		}
	}
	for _, name := range []string{assets.Stream, "0000000000000000-stream.js", "htmx", "x/" + strings.TrimPrefix(assets.URL(assets.Stream), assets.Mount)} {
		if _, err := served.Open(name); err == nil {
			t.Errorf("served tree opens %q", name)
		}
	}
}

// Each of the eight #ui-state values renders, without script, as its committed
// golden: the state's label shown in en and zh, the others hidden, and the "try
// again" button shown only when stalled (TC-08g).
//
//dsh:test DH-T-UICORE-8
func TestConnectionStateGoldens(t *testing.T) {
	if err := ui.Check(); err != nil {
		t.Fatal(err)
	}
	for _, st := range assets.States() {
		var b strings.Builder
		for _, lang := range ui.Langs {
			h, err := assets.NewIndicator(st, 3, 8).HTML(ui.Req{Lang: lang})
			if err != nil {
				t.Fatal(err)
			}
			b.WriteString(lang + ":\n" + h.String() + "\n")
			shown := regexp.MustCompile(`<span [^>]*data-ui-state="([a-z]+)">`).FindAllStringSubmatch(h.String(), -1)
			if len(shown) != 1 || shown[0][1] != string(st) {
				t.Errorf("%s %s: shown labels %v", st, lang, shown)
			}
			if retry := strings.Contains(h.String(), `data-ui-retry>`); retry != (st == assets.Stalled) {
				t.Errorf("%s %s: try again shown %v", st, lang, retry)
			}
		}
		golden.Assert(t, "state-"+string(st), b.String())
	}
}
