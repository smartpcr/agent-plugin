package product_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// composedGolden is the committed composition of every shipped profile, which
// the profile package's golden test (TC-14g) writes.
var composedGolden = filepath.Join("..", "..", "boot", "profile", "testdata", "composed.golden")

// webEntry is one composed component as the inventory names it: the tree id and
// the component.
type webEntry struct{ id, name string }

// TC-14g, TC-14a: the shipped web layers compose to the web section of
// composed.golden, and the C69 inventory of a booted web host lists exactly
// that composition, entry for entry: every composed component is active and
// listed, and the inventory lists no component the composition does not hold.
//
//dsh:test DH-T-WEBAPP-1
func TestCompositionEqualsInventory(t *testing.T) {
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := profile.BundleLayers(def)
	if err != nil {
		t.Fatal(err)
	}
	tree, issues, err := profile.Compose(def, layers)
	if err != nil || len(issues) > 0 {
		t.Fatalf("web: %v %v", err, issues)
	}
	got, err := json.MarshalIndent(tree, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	section := webSection(t)
	if string(got) != section {
		t.Fatalf("web composes to\n%s\nwant its section of composed.golden\n%s", got, section)
	}
	var golden []loader.EntryOptions
	if err := json.Unmarshal([]byte(section), &golden); err != nil {
		t.Fatal(err)
	}
	want := entriesOf(golden)
	if len(want) == 0 {
		t.Fatal("the web section of composed.golden holds no component")
	}

	// The shipped web profile, booted on a temp home with a free port and no
	// launch link, and one more entry that captures the tree's inventory.
	homeDir := temphome.Dir(shortT{t})
	root := filepath.Dir(homeDir)
	overlay := filepath.Join(root, "overlay.yml")
	temphome.Write(t, overlay, "- insert:\n    - id: probe\n      name: x.capture\n"+
		"- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n"+
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n")
	captured := make(chan *cordis.Context, 1)
	capture := catalog.Item{Name: "x.capture", Component: cordis.Define("x.capture", func(c *cordis.Context, _ struct{}) error {
		select {
		case captured <- c:
		default:
		}
		return nil
	}, cordis.WithInject(inventory.Key.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{capture})...)
	if err != nil {
		t.Fatal(err)
	}
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", profile.Web}, Cwd: root, Home: homeDir, Profile: profile.Web, Overlays: []string{overlay}},
		Profile: def,
		Catalog: cat,
		App:     app,
		Stderr:  &stderr,
	}
	done := make(chan int, 1)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() {
		defer wg.Done()
		done <- boot.Run(context.Background(), opts)
	}()
	t.Cleanup(func() { app.Stop(launch.Requested, output.OK) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(2 * time.Minute):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	inv, err := inventory.Key.Get(<-captured)
	if err != nil {
		t.Fatal(err)
	}
	var listed []webEntry
	for _, e := range inv.List() {
		if e.Kind == inventory.KindComponent && e.Component != "probe" {
			listed = append(listed, webEntry{e.Component, e.Name})
		}
	}
	sortEntries(listed)
	for _, w := range want {
		if !slices.Contains(listed, w) {
			t.Errorf("composed entry %s (%s) is not an active component of the inventory", w.id, w.name)
		}
	}
	for _, l := range listed {
		if !slices.Contains(want, l) {
			t.Errorf("the inventory lists %s (%s), which the web composition does not hold", l.id, l.name)
		}
	}
	// H-9 is closed (step 34.8) and base mounts plugin.host (P-25): the
	// assembled product's plugin part is available and, on a fresh home with no
	// plugin installed, lists no row, never the "not available yet" key.
	if p := inv.Plugins(); !p.Available || len(p.Rows) != 0 {
		t.Errorf("the inventory's plugin part is %+v, want available with no row (P-25)", p)
	}
	for _, lang := range ui.Langs {
		html, err := inventory.PluginsView.HTML(ui.Req{Lang: lang}, inv.Plugins())
		if err != nil {
			t.Fatal(err)
		}
		if text := msg.Table(lang)[msg.InventoryPluginsNotAvailableYet]; text == "" || strings.Contains(html.String(), text) {
			t.Errorf("%s: the available plugin part reads %q:\n%s", lang, text, html)
		}
	}
	if t.Failed() {
		t.Logf("host log:\n%s", stderr.String())
	}
}

// Tech-spec sec. 4.6: what M3 builds but holds open is visibly disabled with
// the "not available yet" catalogue key, never silently absent. H-9 (the
// inventory's plugin rows) is closed (step 34.8) and, with plugin.host in base
// (P-25), the booted product draws an available plugin part in
// TestCompositionEqualsInventory. H-22 is closed (step
// 43.2): the appearance menu links the General settings section, which TC-14s
// reads on the real product's pages. H-8 is closed (step 41.10: the transcript's
// TestSentTextMasksCredentials). H-5 is closed (step 23.13): a model the catalogue does
// not hold is 400 naming its id, not a notice. H-6 is closed (step 25.8): skill
// completions answer the skill catalogue.
//
//dsh:test DH-T-WEBAPP-1
func TestHeldOpenPartsReadNotAvailableYet(t *testing.T) {
	model := conversation.Map(&llm.UnknownRouteError{ID: "vendor/model-"})
	for _, c := range []struct {
		part string
		got  string
		want msg.Key
	}{
		{"H-5 unknown catalogue id", model.Detail.Key, msg.ConversationUnknownModel},
		{"H-9 inventory plugins", string(msg.InventoryPluginsNotAvailableYet), msg.InventoryPluginsNotAvailableYet},
	} {
		if c.got != string(c.want) {
			t.Errorf("%s is drawn with %q, want %q", c.part, c.got, c.want)
		}
		if !msg.Has(c.want) {
			t.Errorf("%s: %q has no text in every language", c.part, c.want)
		}
	}
	if model.Status != http.StatusBadRequest || !strings.Contains(model.Detail.En, "vendor/model-") {
		t.Errorf("H-5 answers %d %q, want 400 naming the id", model.Status, model.Detail.En)
	}
	// H-22 is closed (step 43.2): the appearance menu every page's header
	// carries links the General settings section, in every language, and marks
	// nothing held open.
	p, err := theme.Define(prefs.NewMemory(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range ui.Langs {
		menu, err := p.Menu(context.Background(), ui.Req{Lang: lang})
		if err != nil {
			t.Fatal(err)
		}
		text := msg.Table(lang)[msg.ThemeGeneral]
		link := `<a class="theme-general" id="theme-general" href="/settings?section=general">` + text + `</a>`
		if text == "" || !strings.Contains(menu.String(), link) || strings.Contains(menu.String(), `data-held-open="H-22"`) {
			t.Errorf("%s: the appearance menu does not link General settings (%q):\n%s", lang, link, menu)
		}
	}
}

// webSection is the web profile's tree as composed.golden holds it: the lines
// under "# web" up to the next profile's header, comments dropped.
func webSection(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(composedGolden)
	if err != nil {
		t.Fatal(err)
	}
	headers := map[string]bool{}
	for _, d := range profile.Definitions() {
		headers["# "+d.Name] = true
	}
	var out []string
	in, found := false, false
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if headers[line] {
			if in {
				break
			}
			in = line == "# "+profile.Web
			found = found || in
			continue
		}
		if in && !strings.HasPrefix(line, "# ") {
			out = append(out, line)
		}
	}
	if !found {
		t.Fatal("composed.golden has no web section")
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// entriesOf is every enabled component entry of tree, under enabled groups only,
// sorted.
func entriesOf(tree []loader.EntryOptions) []webEntry {
	var out []webEntry
	var walk func(string, []loader.EntryOptions)
	walk = func(parent string, es []loader.EntryOptions) {
		for _, e := range es {
			if e.Disabled {
				continue
			}
			// A nested entry's tree id is qualified by its parent's, as the
			// loader (and so the inventory) names it.
			id := e.ID
			if parent != "" {
				id = parent + loader.Separator + e.ID
			}
			if !e.Group {
				out = append(out, webEntry{id, e.Name})
			}
			walk(id, e.Children)
		}
	}
	walk("", tree)
	sortEntries(out)
	return out
}

// shortT roots a temp home in a short directory of its own: host.launch binds
// its control socket at <home>/run/web-<hash>.sock, and under t.TempDir (named
// after the test) that path can pass the length limit of a Unix socket address.
type shortT struct{ *testing.T }

func (t shortT) TempDir() string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dwp")
	if err != nil {
		t.Fatalf("short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func sortEntries(es []webEntry) {
	slices.SortFunc(es, func(a, b webEntry) int { return strings.Compare(a.id+"\x00"+a.name, b.id+"\x00"+b.name) })
}
