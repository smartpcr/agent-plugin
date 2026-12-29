//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settingspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const ivlFeature = "live_sharing_translation_and_remaining_ui_image_viewer_file_drag_restart_preview_and_six_languages.feature"

// ivlCounts is the loads and unloads of the test's components, by key.
type ivlCounts struct {
	mu           sync.Mutex
	load, unload map[string]int
}

func (c *ivlCounts) loaded(ctx *cordis.Context, key string) error {
	add := func(m map[string]int) { c.mu.Lock(); m[key]++; c.mu.Unlock() }
	add(c.load)
	_, err := ctx.Effect("count "+key, func() (cordis.Disposer, error) {
		return func() error { add(c.unload); return nil }, nil
	})
	return err
}

func (c *ivlCounts) snapshot() [2]map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return [2]map[string]int{maps.Clone(c.load), maps.Clone(c.unload)}
}

type ivlRuntime struct{ subagent.Runtime }

// items stand in for the shipped manager and its dependents, with the services
// those inject and provide. The manager is counted under its maxDepth.
func (c *ivlCounts) items() []catalog.Item {
	dependent := func(name string) catalog.Item {
		return catalog.Item{Name: name, Component: cordis.Define(name, func(ctx *cordis.Context, _ cordis.None) error {
			return c.loaded(ctx, name)
		}, cordis.WithInject(subagent.Key.Name()))}
	}
	return []catalog.Item{
		{Name: subagent.Name, Config: reflect.TypeFor[subagent.Config](), Provides: []string{subagent.Key.Name()},
			Component: cordis.Define(subagent.Name, func(ctx *cordis.Context, cfg subagent.Config) error {
				if err := c.loaded(ctx, fmt.Sprintf("manager%d", cfg.MaxDepth)); err != nil {
					return err
				}
				_, err := subagent.Key.Provide(ctx, ivlRuntime{})
				return err
			})},
		dependent(subagenttools.TargetName), dependent(subagenttools.ControlName), dependent("x.probe-one"), dependent("x.probe-two"),
		{Name: "shell.bash", Component: cordis.Define("shell.bash", func(ctx *cordis.Context, _ cordis.None) error { return c.loaded(ctx, "shell.bash") })},
	}
}

const (
	ivlRoot = `- insert:
    - {id: subagent.manager, name: subagent.manager, config: {maxActive: 2}}
    - {id: tool.subagent, name: tool.subagent}
    - {id: subagent.tools, name: subagent.tools}
    - {id: probe, name: x.probe-one}
    - {id: shell.bash, name: shell.bash}
`
	ivlIsolated = ivlRoot + `    - id: iso
      group: true
      isolate: {subagent.manager: true}
      children:
        - {id: subagent.manager, name: subagent.manager, config: {maxDepth: 2}}
        - id: inner
          group: true
          children:
            - {id: probe, name: x.probe-two}
`
	ivlLevels = `- insert:
    - {id: probe, name: x.probe, config: {level: info}}
    - {id: other, name: x.other, config: {port: 1}}
`
)

type ivlConfig struct {
	Level string `json:"level,omitempty"`
	Port  int    `json:"port,omitempty"`
}

func ivlLevelItems() []catalog.Item {
	var out []catalog.Item
	for _, name := range []string{"x.probe", "x.other"} {
		out = append(out, catalog.Item{Name: name, Config: reflect.TypeFor[ivlConfig](),
			Component: cordis.Define(name, func(*cordis.Context, ivlConfig) error { return nil })})
	}
	return out
}

var ivlLevelCard = settingspage.Card{Entry: "x.probe", Fields: []settingspage.Field{{Path: "config.level", Restart: true}}}

// ivlRecorded records an accepted edit in place of the service's write.
type ivlRecorded struct {
	*config.Service
	accepted []config.Edit
}

func (r *ivlRecorded) Apply(_ context.Context, e config.Edit) (string, error) {
	next, err := r.Candidate(e)
	if err != nil {
		return "", err
	}
	r.accepted = append(r.accepted, e)
	return next.Revision, nil
}

type ivlState struct {
	tb  *pfoTB
	vap *vapState
	ivlRecord

	counts  *ivlCounts
	start   [2]map[string]int
	notices chan loader.ReloadNotice
	file    string
	cs      *config.Service
	rec     *ivlRecorded
	files   map[string]string
	handler http.Handler

	before, rev  string
	entry        string
	form         url.Values
	code         int
	body         string
	codes        []int
	shown        string
	catalogue    *msg.Catalog
	texts, wants map[string]string
	spaces       map[string][]string
}

func (s *ivlState) step(f func()) func() error { return func() error { return s.tb.run(f) } }

func (s *ivlState) need(ok bool, f string, a ...any) {
	if !ok {
		s.tb.Errorf(f, a...)
	}
}

func (s *ivlState) must(err error) {
	if err != nil {
		s.tb.Fatal(err)
	}
}

const ivlOrigin = "http://dsh.test"

// routes serves the two settings routes of cfg, as ui.settings registers them.
func (s *ivlState) routes(cfg settingspage.Config, card settingspage.Card) {
	h := web.New(web.Config{}, web.Options{Origin: func() string { return ivlOrigin },
		Peer: func(*http.Request) (listen.Peer, bool) { return vapOwner{}, true }})
	tree := cordis.New()
	tree.Loggers().ClearExporters()
	s.tb.Cleanup(tree.Dispose)
	fiber, err := tree.Apply("routes", func(ctx *cordis.Context) error {
		_, err := h.Handle(ctx, settingspage.Routes(settingspage.Deps{
			Config: func() (settingspage.Config, bool) { return cfg, true },
			Cards:  func() []settingspage.Card { return []settingspage.Card{card} },
		})...)
		return err
	})
	s.must(err)
	s.must(fiber.Wait())
	s.handler = h
}

// home composes layer over items in a temp home and serves the routes for card.
func (s *ivlState) home(layer string, items []catalog.Item, card settingspage.Card) {
	root, def := temphome.Dir(s.tb), profile.Definition{Name: "probe"}
	s.file = profile.LayerPath(root, def.Name)
	temphome.Write(s.tb, s.file, layer)
	cat, err := catalog.Build(items)
	s.must(err)
	tree := testkit.Tree(s.tb)
	fiber, err := tree.Use(loader.Component, loader.Options{Resolver: cat})
	s.must(err)
	s.must(fiber.Wait())
	ldr, err := loader.Key.Get(tree)
	s.must(err)
	s.cs, err = config.NewService(config.ServiceOptions{Loader: ldr, Catalog: cat, Context: tree,
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(read)})
		}})
	s.must(err)
	s.tb.Cleanup(s.cs.Close)
	s.must(ldr.ApplyLayers(s.cs.Current().Layers))
	s.notices = make(chan loader.ReloadNotice, 16)
	_, err = loader.Reloaded.On(tree, func(_ *cordis.Context, n loader.ReloadNotice) error { s.notices <- n; return nil })
	s.must(err)
	s.routes(s.cs, card)
	s.before, s.rev = s.read(), s.cs.Revision()
}

func (s *ivlState) read() string {
	b, err := os.ReadFile(s.file)
	s.must(err)
	return string(b)
}

func (s *ivlState) post(entry, step string, form url.Values) (int, string) {
	form.Set(web.TokenField, vapOwner{}.FormToken())
	r := httptest.NewRequest(http.MethodPost, ivlOrigin+"/settings/"+entry+"/"+step, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", ivlOrigin)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	s.tb.Logf("POST /settings/%s/%s %s at %s: %d", entry, step, form.Get("field"), form.Get("revision"), w.Code)
	return w.Code, w.Body.String()
}

func ivlEdit(rev, field, value string) url.Values {
	return url.Values{"revision": {rev}, "field": {field}, "value": {value}}
}

var (
	ivlSigned = regexp.MustCompile(`name="preview" value="([0-9a-f]{64})"`)
	ivlListed = regexp.MustCompile(`<li>([^<]*)</li>`)
)

// preview posts the edit of entry and keeps it as the dialog posts it to apply.
func (s *ivlState) preview(entry, field, value string) {
	rev := s.cs.Revision()
	s.code, s.body = s.post(entry, "preview", ivlEdit(rev, field, value))
	m := ivlSigned.FindStringSubmatch(s.body)
	if s.code != http.StatusOK || m == nil {
		s.tb.Fatalf("preview of %s: %d, signature %v\n%s", entry, s.code, m, s.body)
	}
	s.entry, s.form = entry, ivlEdit(rev, field, value)
	s.form.Set("preview", m[1])
}

func (s *ivlState) tempHome(tree string) error {
	return s.tb.run(func() {
		s.counts = &ivlCounts{load: map[string]int{}, unload: map[string]int{}}
		s.home(map[string]string{"root": ivlRoot, "isolated": ivlIsolated}[tree], s.counts.items(), settings.RestartCard)
		for k, n := range s.counts.snapshot()[0] {
			s.need(n == 1, "%s loaded %d times before any edit", k, n)
		}
	})
}

func (s *ivlState) previews(entry string) error {
	return s.tb.run(func() {
		s.before = s.read()
		s.preview(entry, "config.maxActive", "4")
		s.unchanged()
	})
}

func (s *ivlState) unchanged() {
	s.need(s.read() == s.before, "the settings file changed:\n%s", s.read())
}

func (s *ivlState) lists(want string) error {
	return s.tb.run(func() {
		var got []string
		for _, m := range ivlListed.FindAllStringSubmatch(s.body, -1) {
			got = append(got, m[1])
		}
		s.need(slices.Equal(got, strings.Split(want, ", ")), "the dialog lists %q, want %s", got, want)
	})
}

func (s *ivlState) applies() {
	s.start = s.counts.snapshot()
	code, body := s.post(s.entry, "apply", s.form)
	s.need(code == http.StatusOK, "apply: %d\n%s", code, body)
}

// reloaded waits until each of want has unloaded and loaded once more than before
// the apply; no other component may have done either.
func (s *ivlState) reloaded(want string) error {
	return s.tb.run(func() {
		keys := strings.Split(want, ", ")
		var now [2]map[string]int
		moved := func() bool {
			now = s.counts.snapshot()
			return !slices.ContainsFunc(keys, func(k string) bool { return now[0][k] == s.start[0][k] || now[1][k] == s.start[1][k] })
		}
		s.must(pfoPoll(moved))
		for k := range now[0] {
			n := 0
			if slices.Contains(keys, k) {
				n = 1
			}
			loads, unloads := now[0][k]-s.start[0][k], now[1][k]-s.start[1][k]
			s.tb.Logf("%s: %d unloads, %d loads", k, unloads, loads)
			s.need(loads == n && unloads == n, "%s unloaded %d and loaded %d times, want %d", k, unloads, loads, n)
		}
	})
}

func (s *ivlState) notice(want string) error {
	return s.tb.run(func() {
		select {
		case n := <-s.notices:
			got := append(slices.Clone(n.Updated), n.Restarted...)
			s.need(slices.Equal(got, []string{want}), "the notice names %q", got)
		case <-time.After(10 * time.Second):
			s.tb.Error("no reload notice after the apply")
		}
	})
}

func (s *ivlState) editsPosted(tb *godog.Table) error {
	return s.tb.run(func() {
		s.start = s.counts.snapshot()
		for _, r := range tb.Rows[1:] {
			code, _ := s.post(r.Cells[0].Value, r.Cells[1].Value, ivlEdit(s.rev, r.Cells[2].Value, "4"))
			s.codes = append(s.codes, code)
		}
	})
}

func (s *ivlState) allRefused(want int) error {
	return s.tb.run(func() {
		s.need(len(s.codes) > 0 && !slices.ContainsFunc(s.codes, func(c int) bool { return c != want }), "the answers are %v", s.codes)
	})
}

func (s *ivlState) nothingComposed() {
	s.need(s.cs.Revision() == s.rev, "the revision moved from %s to %s", s.rev, s.cs.Revision())
	s.need(reflect.DeepEqual(s.counts.snapshot(), s.start), "components reloaded: %v", s.counts.snapshot())
	s.need(len(s.notices) == 0, "%d reload notices", len(s.notices))
}

// inMemory has its home below the null device, where nothing can be written.
func (s *ivlState) inMemory() {
	root, def := filepath.Join(os.DevNull, "home"), profile.Definition{Name: "probe"}
	s.file = profile.LayerPath(root, def.Name)
	s.files = map[string]string{s.file: ivlLevels}
	cat, err := catalog.Build(ivlLevelItems())
	s.must(err)
	s.cs, err = config.NewService(config.ServiceOptions{Catalog: cat,
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(read)})
		},
		Read: func(path string) ([]byte, error) {
			if t, ok := s.files[path]; ok {
				return []byte(t), nil
			}
			return nil, &fs.PathError{Op: "read", Path: path, Err: fs.ErrNotExist}
		},
		Guard: func(_ string, fn func() error) error { return fn() },
	})
	s.must(err)
	s.tb.Cleanup(s.cs.Close)
	s.rec, s.rev = &ivlRecorded{Service: s.cs}, s.cs.Revision()
	s.routes(s.rec, ivlLevelCard)
}

func (s *ivlState) previewAndApply(value string) error {
	return s.tb.run(func() {
		s.preview("probe", "config.level", value)
		s.shown = s.body
		s.code, s.body = s.post("probe", "apply", s.form)
	})
}

func (s *ivlState) carriesA() {
	s.need(strings.Contains(s.shown, `name="revision" value="`+s.rev+`"`), "the preview does not carry revision %s:\n%s", s.rev, s.shown)
}

func (s *ivlState) acceptedAtA() {
	s.need(s.code == http.StatusOK && len(s.rec.accepted) == 1 && s.rec.accepted[0].Revision == s.rev, "apply: %d, accepted %+v", s.code, s.rec.accepted)
}

func (s *ivlState) movesToB() {
	s.files[s.file] = strings.Replace(ivlLevels, "port: 1", "port: 2", 1)
}

func (s *ivlState) conflicts(code string) error {
	return s.tb.run(func() {
		for step, form := range map[string]url.Values{"apply": s.form, "preview": ivlEdit(s.rev, "config.level", "debug")} {
			got, body := s.post("probe", step, form)
			s.need(got == http.StatusConflict && strings.Contains(body, code), "%s at A: %d\n%s", step, got, body)
		}
	})
}

func (s *ivlState) serviceStale(reason string) error {
	return s.tb.run(func() {
		_, err := s.cs.Apply(context.Background(), s.rec.accepted[0])
		s.need(herr.Has(err, herr.Reason(reason)) && herr.Has(err, config.ReasonStale), "config.Service.Apply: %v", err)
	})
}

func (s *ivlState) staleHome() {
	s.home(ivlLevels, ivlLevelItems(), ivlLevelCard)
	s.preview("probe", "config.level", "debug")
}

func (s *ivlState) otherWriter() {
	_, err := s.cs.Apply(context.Background(), config.Edit{Revision: s.cs.Revision(),
		Ops: []loader.Op{{Kind: loader.OpMerge, ID: "other", Patch: json.RawMessage(`{"port":2}`)}}})
	s.must(err)
	s.need(s.cs.Revision() != s.rev && s.read() != s.before, "the other writer moved nothing")
	s.before = s.read()
}

func (s *ivlState) catalogues() {
	var err error
	s.catalogue, err = msg.Load(os.DirFS("../../../internal/ui/msg"))
	s.must(err)
	tags := s.catalogue.Tags()
	s.need(len(tags) == 8 && len(msg.Builtin) == 8, "the catalogues are %q", tags)
	s.wants = map[string]string{}
	for _, tag := range tags {
		b, err := os.ReadFile("../../../internal/ui/msg/testdata/keys/" + tag + ".golden")
		s.must(err)
		s.wants[tag] = string(b)
	}
}

func (s *ivlState) renders() {
	s.texts, s.spaces = map[string]string{}, map[string][]string{}
	for _, tag := range s.catalogue.Tags() {
		keys := map[string][]string{}
		for k := range s.catalogue.Table(tag) {
			keys[msg.Namespace(k)] = append(keys[msg.Namespace(k)], string(k))
		}
		s.spaces[tag] = slices.Sorted(maps.Keys(keys))
		t := fmt.Sprintf("# %s: %d namespaces, %d keys\n", tag, len(keys), len(s.catalogue.Table(tag)))
		for _, ns := range s.spaces[tag] {
			slices.Sort(keys[ns])
			t += fmt.Sprintf("\n[%s] %d\n%s\n", ns, len(keys[ns]), strings.Join(keys[ns], "\n"))
		}
		s.texts[tag] = t
		s.tb.Logf("%s", strings.SplitN(t, "\n", 2)[0])
	}
}

func (s *ivlState) snapshotsHold(a, b string) error {
	return s.tb.run(func() {
		for tag, declared := range s.spaces {
			for _, ns := range declared {
				for _, base := range []string{a, b} {
					s.need(strings.Contains(s.wants[base], "\n["+ns+"] "), "the %s snapshot lacks namespace %s of %s", base, ns, tag)
				}
			}
		}
	})
}

func (s *ivlState) mandatory(lang string) error {
	return s.tb.run(func() {
		files := fstest.MapFS{"catalogue/en.json": {Data: []byte(`{"kit.close":"Close","kit.copy":"Copy"}`)}}
		files["catalogue/"+lang+".json"] = &fstest.MapFile{Data: []byte(`{"kit.close":"关闭"}`)}
		_, err := msg.Load(files)
		for _, want := range []string{lang, "namespace kit", `"kit.copy"`} {
			s.need(err != nil && strings.Contains(err.Error(), want), "the load says %v, want it to name %s", err, want)
		}
		s.tb.Logf("refused: %v", err)
	})
}

func (s *ivlState) builtCatalogue(tags string) error {
	return s.tb.run(func() {
		s.catalogue = msg.NewCatalog()
		for _, tag := range strings.Split(tags, ", ") {
			s.must(s.catalogue.Register(msg.Language{Tag: tag, Name: tag, Dir: "ltr"}, map[msg.Key]string{"kit.close": tag}))
		}
	})
}

func (s *ivlState) matches(pref, want string) error {
	return s.tb.run(func() {
		got := s.catalogue.Match(pref)
		s.need(got == want, "Match(%q) = %q", pref, got)
	})
}

func InitializeScenario_live_sharing_translation_and_remaining_ui_image_viewer_file_drag_restart_preview_and_six_languages(ctx *godog.ScenarioContext) {
	s := &ivlState{tb: &pfoTB{TB: vapOuterT}, vap: &vapState{}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.vap.stop != nil {
			s.vap.stop()
		}
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)

	ctx.Step(`^a temp home whose "(root|isolated)" tree has the subagent manager's card and load-counting probes$`, s.tempHome)
	ctx.Step(`^the owner previews config.maxActive 4 on "([^"]+)"$`, s.previews)
	ctx.Step(`^the dialog lists exactly "([^"]+)"$`, s.lists)
	ctx.Step(`^the layer file is byte-identical$`, s.step(s.unchanged))
	ctx.Step(`^the owner applies it at the previewed revision$`, s.step(s.applies))
	ctx.Step(`^the layer file holds "([^"]+)"$`, func(text string) error {
		return s.tb.run(func() { s.need(strings.Contains(s.read(), text), "the file is\n%s", s.read()) })
	})
	ctx.Step(`^the reload notice names only "([^"]+)"$`, s.notice)
	ctx.Step(`^exactly "([^"]+)" unloaded and loaded once$`, s.reloaded)
	ctx.Step(`^these edits are posted at the current revision:$`, s.editsPosted)
	ctx.Step(`^each is refused with (\d+)$`, s.allRefused)
	ctx.Step(`^nothing was composed or reloaded$`, s.step(s.nothingComposed))

	ctx.Step(`^a config service over an in-memory layer at revision A with a card that offers config.level$`, s.step(s.inMemory))
	ctx.Step(`^the owner previews config.level "([^"]+)" at A and applies it with that preview's signature$`, s.previewAndApply)
	ctx.Step(`^the preview answers 200 and carries revision A$`, s.step(s.carriesA))
	ctx.Step(`^the apply answers 200 and one edit is accepted, at revision A$`, s.step(s.acceptedAtA))
	ctx.Step(`^the in-memory layer moves to revision B$`, s.step(s.movesToB))
	ctx.Step(`^the same signed apply and a new preview at A each answer 409 "([^"]+)"$`, s.conflicts)
	ctx.Step(`^config.Service.Apply of the accepted edit returns "([^"]+)"$`, s.serviceStale)
	ctx.Step(`^the count of accepted edits is still one$`, s.step(func() { s.need(len(s.rec.accepted) == 1, "%d accepted", len(s.rec.accepted)) }))
	ctx.Step(`^a temp home settings file and a preview of config.level "debug" taken at its revision$`, s.step(s.staleHome))
	ctx.Step(`^another writer moves the settings to the next revision$`, s.step(s.otherWriter))
	ctx.Step(`^the owner applies the preview at the old revision$`, s.step(func() { s.code, s.body = s.post("probe", "apply", s.form) }))
	ctx.Step(`^the answer is 409 "([^"]+)"$`, func(code string) error {
		return s.tb.run(func() {
			s.need(s.code == http.StatusConflict && strings.Contains(s.body, code), "%d\n%s", s.code, s.body)
		})
	})
	ctx.Step(`^the settings file is as the other writer left it$`, s.step(s.unchanged))

	ctx.Step(`^the eight committed catalogue files and their committed key snapshots$`, s.step(s.catalogues))
	ctx.Step(`^each catalogue's key set is rendered per namespace$`, s.step(s.renders))
	ctx.Step(`^each rendering equals its snapshot byte for byte$`, s.step(func() {
		for tag, want := range s.wants {
			s.need(s.texts[tag] == want, "%s renders %d bytes that are not its snapshot's %d", tag, len(s.texts[tag]), len(want))
		}
	}))
	ctx.Step(`^the "([^"]+)" and "([^"]+)" snapshots contain every namespace any catalogue declares$`, s.snapshotsHold)
	ctx.Step(`^a catalogue whose "([^"]+)" lacks a mandatory key fails, naming the language, the namespace and the key$`, s.mandatory)
	ctx.Step(`^a catalogue built in memory with "([^"]+)"$`, s.builtCatalogue)
	ctx.Step(`^"([^"]+)" matches "([^"]+)"$`, s.matches)

	ctx.Step(`^the browser lane and a transcript with one image and one file$`, s.vap.transcriptWithImageAndFile)
	ctx.Step(`^the user opens the session page with no dialog loaded$`, s.vap.opensPage)
	ctx.Step(`^the user clicks the image$`, s.vap.clicksImage)
	ctx.Step(`^the lightbox shows the image modal$`, s.vap.lightboxModal)
	ctx.Step(`^the fit view draws the image within the viewport$`, s.vap.fitWithinViewport)
	ctx.Step(`^the user drags the file$`, s.vap.dragsFile)
	ctx.Step(`^the drag carries the file's byte route URL$`, s.vap.dragCarriesByteRoute)
	ctx.Step(`^the byte route answers the file's bytes$`, s.vap.byteRouteAnswers)

	s.registerRecord(ctx)
}

func TestE2E_live_sharing_translation_and_remaining_ui_image_viewer_file_drag_restart_preview_and_six_languages(t *testing.T) {
	vapOuterT = t
	var err error
	if woiKW, err = woiKeywords(ivlFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	ivlShared = &ivlSuite{g: &mcrSuite{t: t, root: pcgRoot, worktrees: map[string]string{}}, goldens: map[string]*ivlGolden{}, chain: map[string][]wteCommit{}, facts: map[string]wteFacts{}}
	old := tcrEnd
	tcrEnd, _ = t.Deadline()
	t.Cleanup(func() { tcrEnd = old })
	suite := godog.TestSuite{
		Name:                strings.TrimSuffix(ivlFeature, ".feature"),
		ScenarioInitializer: InitializeScenario_live_sharing_translation_and_remaining_ui_image_viewer_file_drag_restart_preview_and_six_languages,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ivlFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the image viewer, file drag, restart preview and six languages scenarios failed")
	}
}
