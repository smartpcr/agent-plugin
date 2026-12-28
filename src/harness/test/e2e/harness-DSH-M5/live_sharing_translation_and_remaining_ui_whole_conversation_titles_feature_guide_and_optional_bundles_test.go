//go:build e2e

// Stage 10.3 (Whole Conversation Titles, Feature Guide and Optional Bundles). The prefix of
// this file's names is wct. The rows on E run E's own tests in a temporary worktree of E.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title/allprompts"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/featureguide"
)

const (
	wctFeature   = "live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles.feature"
	wctPR        = 909
	wctE         = "ab812c6657cc207df25c2e51debbec933ecf0ed0" // the final evidence commit
	wctHead      = "51d44e6e4e79d4cda36b8f9f322780966aa8e861" // the head of #909
	wctSquash    = "ff32d5681c59d198e3216e688a151554dc21d73a" // #909 as merged into main
	wctID        = "x.reasoning-translation"
	wctGuide     = "x.feature-guide"
	wctBundles   = "../../../internal/boot/profile/bundles/"
	wctComposed  = "src/harness/internal/boot/profile/bundles/testdata/composed/"
	wctStatus    = "src/harness/internal/cli/output/status.go"
	wctGateIndex = "TestAuthoredScenariosAreIndexedAndCompileButDoNotRun"
)

var wctSuite struct {
	t    *testing.T
	kw   map[string][]string
	repo *mcrSuite // set on first use, so that the in-process rows need no git
	base string    // the merge base of origin/main and E

	index *wctPending // indexRuns, when a whole run started them early
}

type wctState struct {
	wteState

	log []event.Event // the title session's

	host   attHost
	agents agent.Registry
	tools  []wctTool

	texts, files map[string]string // by language
	answers      []wctAnswer
	owner        []wctOwner
	page         *wctPage
	refused      []string
	lanes        map[string]map[string][]string

	dir      string // the checkout of E
	diff     string
	runs     []mcrRun
	overlays []string

	canary *httptest.Server
	mu     sync.Mutex
	sent   []string // what the canary was sent, each as its path and text
	setup  string   // the layer both translation hosts share
	asked  wctAsked
}

// ---- titles ----

type wctModel func() (title.Attempt, error)

func (f wctModel) Attempt(context.Context, session.Request) (title.Attempt, error) { return f() }

func (s *wctState) titled(replies ...string) (send func(n int, text string), calls *int) {
	bg, root, reg, ended := context.Background(), cordis.New(), views.New(), make(chan struct{}, 8)
	root.Loggers().ClearExporters()
	s.tb.Cleanup(root.Dispose)
	s.must(hrdMust(root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	})).Wait())
	s.must(hrdMust(root.Use(title.Component, title.ComponentConfig{Title: title.Config{Provider: allprompts.ID}, Generator: title.GeneratorConfig{Route: "replay"}})).Wait())
	titles := hrdMust(title.Key.Get(root))
	s.must(hrdMust(root.Use(allprompts.Component, struct{}{})).Wait())
	calls = new(int)
	s.tb.Cleanup(titles.Use(wctModel(func() (title.Attempt, error) {
		if *calls >= len(replies) {
			return title.Attempt{}, fmt.Errorf("the model has no answer %d", *calls+1)
		}
		m, err := vocab.RestoreMessage(fmt.Sprintf("t%d", *calls), vocab.RoleAssistant, nil, vocab.TextBlock(replies[*calls]))
		*calls++
		return title.Attempt{Message: &m, Finish: vocab.Finish{Reason: vocab.FinishStop}}, err
	})))
	hrdMust(session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnEndType.Name() {
			ended <- struct{}{}
		}
		return nil
	}))
	s.tb.Cleanup(titles.Wait)
	h := hrdMust(session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	s.tb.Cleanup(func() { _ = h.Close(bg) })
	return func(n int, text string) {
		user := hrdMust(vocab.RestoreMessage(fmt.Sprintf("u%d", n), vocab.RoleUser, nil, vocab.TextBlock(text)))
		hrdMust(h.AppendGroup(bg, []event.Draft{
			hrdMust(event.TurnStartType.Draft(event.TurnStart{Turn: n})),
			hrdMust(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1})),
			hrdMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
			hrdMust(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})),
			hrdMust(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		}))
		hrdMust(h.Flush(bg))
		hrdMust(ttcReceive(ended, "the turn's end"))
		titles.Wait()
		s.log = hrdMust(h.Read(bg, 0, int(h.Len())))
	}, calls
}

func (s *wctState) titleEvents() (out []string) {
	for _, ev := range s.log {
		if ev.Type() == title.TitleType.Name() {
			out = append(out, hrdMust(title.TitleType.As(ev)).Title)
		}
	}
	return out
}

func (s *wctState) accepted() (n int) {
	for _, ev := range s.log {
		if ev.Type() == title.AttemptType.Name() && hrdMust(title.AttemptType.As(ev)).Outcome == title.OutcomeAccepted {
			n++
		}
	}
	return n
}

// ---- the feature guide ----

type wctTool struct{ name, params string }

// wctOffersEnabling: a tool named for enabling, or with an action or a field "enable".
func wctOffersEnabling(t wctTool) bool {
	return strings.Contains(strings.ToLower(t.name), "enable") || strings.Contains(strings.ToLower(t.params), `"enable`)
}

// wctRunnable: every enable command of text names a shipped profile directly after
// "enable", and both examples are there.
func wctRunnable(text string) error {
	const enable = "dsh plugin enable"
	for _, after := range strings.Split(text, enable)[1:] {
		rest, ok := strings.CutPrefix(after, " --profile ")
		if name, _, _ := strings.Cut(rest, " "); !ok || !slices.Contains(profile.Names(), name) {
			return fmt.Errorf("%q names no shipped profile", enable+strings.SplitN(after, "\n", 2)[0])
		}
	}
	for _, name := range []string{profile.Web, profile.Headless} {
		if want := enable + " --profile " + name + " " + wctID; !strings.Contains(text, want) {
			return fmt.Errorf("the text does not hold %q", want)
		}
	}
	return nil
}

func wctEntries(names ...string) (out []loader.EntryOptions, ops []loader.Op) {
	for _, name := range names {
		b := hrdMust(profile.Bundle(name))
		ops, out = append(ops, b.Ops...), append(out, b.Ops[0].Entries...)
	}
	return out, ops
}

// wctStandard gives the web profile's agent the tools of the shipped standard preset that
// this build's catalogue holds: the kernel's own declaration has none.
func wctStandard() string {
	cat, preset := hrdMust(catalog.Build(builtin.Sets()...)), hrdMust(agentpreset.Shipped(agentpreset.Standard))
	for key, c := range preset.Children {
		name, _, _ := strings.Cut(key, "@")
		if c != nil && c.Component != "" {
			name = c.Component
		}
		if _, err := cat.Lookup(name); err != nil {
			delete(preset.Children, key)
		}
	}
	return "- id: preset.standard\n  merge:\n    children: " + string(hrdMust(json.Marshal(preset.Children))) + "\n"
}

func (s *wctState) guideHost() {
	_, ops := wctEntries(wctID, wctGuide)
	bundles := s.outside("bundles.yml", string(hrdMust(config.YAML.EncodeLayer(nil, ops))))
	layer := strings.NewReplacer("- insert:\n", "- insert:\n    - id: agents\n      name: x.wct-agents\n",
		"x.termtools", wctGuide).Replace(attLayer) + wctStandard()
	agents := make(chan agent.Registry, 1)
	s.host = attBootWith(s.tb, bundles, layer, func(rt http.RoundTripper) http.RoundTripper { return rt },
		ttcHandOver("x.wct-agents", agent.Agents, agents))
	s.agents = hrdMust(ttcReceive(agents, "the agents"))
}

func (s *wctState) listTools() {
	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	s.host.session = hrdMust(s.host.talk.Create(ctx, conversation.CreateRequest{Workspace: s.tb.TempDir()})).Session
	a, ok := s.agents.Get(s.host.session)
	if !ok {
		s.tb.Fatalf("the session %s has no live agent", s.host.session)
	}
	s.host.await("the agent's tools", func() bool { // its preset's tools mount after it is listed
		view := hrdMust(s.host.tools.Resolve(ctx, tools.Target{Agent: a.Ref(), Scope: scope.Of(a.Scope())}))
		defer view.Release()
		s.tools = nil
		for _, d := range view.Tools() {
			s.tools = append(s.tools, wctTool{d.Name(), string(d.Schema().Parameters)})
		}
		return slices.ContainsFunc(s.tools, func(t wctTool) bool { return t.name == "skill" })
	})
	for _, e := range s.host.tools.Catalogue() {
		s.tools = append(s.tools, wctTool{e.Name, string(e.Parameters)})
	}
}

func (s *wctState) loadedSkill(on, off string) {
	var text string
	if got, failed := s.host.call("skill", map[string]any{"name": featureguide.SkillName}); failed {
		s.tb.Fatalf("the model cannot load the skill: %s", got)
	} else {
		text = strings.ReplaceAll(got, `\n`, "\n")
	}
	for _, want := range []string{on, off, "dsh plugin enable"} {
		if !strings.Contains(text, want) {
			s.tb.Errorf("the skill text does not hold %q:\n%s", want, text)
		}
	}
}

func (s *wctState) rendered(langs ...string) {
	entries, _ := wctEntries(wctID, wctGuide)
	for _, lang := range langs {
		if err := wctRunnable(featureguide.Body(featureguide.Rows(featureguide.Tree(entries), lang))); err != nil {
			s.tb.Errorf("%s: %v", lang, err)
		}
	}
}

// wctTree is the composed tree the snapshots were taken from: every shipped optional
// bundle (of the two that insert x.browser, one), the guide on and x.browser partly on.
func wctTree() []plugins.Info {
	names := slices.DeleteFunc(profile.BundleNames(), func(n string) bool {
		return !strings.HasPrefix(n, profile.OptionalPrefix) || n == "x.browser-mcp"
	})
	entries, _ := wctEntries(names...)
	list := featureguide.Tree(entries)
	for i, e := range list {
		switch e.ID {
		case wctGuide, "x.browser":
			list[i].Disabled = false
		case "x.browser" + loader.Separator + "cdp":
			list[i].Disabled = true
		}
	}
	return list
}

func (s *wctState) snapshots() {
	s.files = map[string]string{}
	for _, lang := range []string{"en", "zh"} {
		s.files[lang] = string(hrdMust(os.ReadFile("../../../internal/x/featureguide/" + filepath.ToSlash(golden.Path("skill/optional-features."+lang)))))
	}
}

func (s *wctState) loadSkills(langs ...string) {
	s.texts = map[string]string{}
	list := wctTree()
	for _, lang := range langs {
		c, r := cordis.New(), skill.New(skill.Default(), nil)
		s.tb.Cleanup(c.Dispose)
		hrdMust(r.RegisterProvider(c, featureguide.Provider{Lang: lang, Plugins: func(context.Context) ([]plugins.Info, error) { return list, nil }}, featureguide.Options()))
		s.texts[lang] = hrdMust(r.Load(context.Background(), skill.View{}, featureguide.SkillName, skill.ByModel)).Body.Text
	}
}

func (s *wctState) sameAsSnapshots() {
	for lang, want := range s.files {
		if got := s.texts[lang]; got != want {
			s.tb.Errorf("%s: the text differs from its snapshot:\n%s", lang, golden.Diff(want, got))
		}
	}
}

// ---- XMISC-4's answers ----

type wctAnswer struct {
	offers       []string
	step3, step4 bool
	want         []string // the row after its answer
}

func (s *wctState) readAnswers(tab *godog.Table) {
	for _, r := range tab.Rows[1:] {
		offers := scenario.Xmisc4Offers(r.Cells[0].Value)
		a := wctAnswer{offers: offers, step3: len(offers) == 0, step4: scenario.Xmisc4Headless(offers)}
		for _, c := range r.Cells {
			a.want = append(a.want, c.Value)
		}
		s.answers = append(s.answers, a)
	}
}

func (s *wctState) answersRight() {
	verdict := map[bool]string{true: "passes", false: "fails"}
	for _, a := range s.answers {
		got := []string{a.want[0], strconv.Itoa(len(a.offers)), strings.Join(a.offers, ","), verdict[a.step3], verdict[a.step4]}
		if !slices.Equal(got, a.want) {
			s.tb.Errorf("got %q, want %q", got, a.want)
		}
	}
}

// ---- the owner's commands ----

type wctOwner struct {
	profile, root, layer string
	command              string
	enable, list         int
	enableErr, listOut   string
}

func (s *wctState) homes(names ...string) {
	bundle := string(hrdMust(os.ReadFile(wctBundles + wctID + ".yml")))
	for _, name := range names {
		root := temphome.Dir(s.tb)
		s.owner = append(s.owner, wctOwner{profile: name, root: root, layer: temphome.Layer(s.tb, root, name, bundle)})
	}
}

func (s *wctState) dsh(root, line string) (int, string, string) {
	var out, errOut bytes.Buffer
	status := cli.Main(context.Background(), cli.Env{
		Request: bootlaunch.Request{Args: append([]string{"dsh", "--home", root}, strings.Fields(line)[1:]...), Cwd: s.tb.TempDir(), OS: runtime.GOOS},
		Stdin:   strings.NewReader(""), Stdout: &out, Stderr: &errOut,
	})
	return status, out.String(), errOut.String()
}

var wctExample = regexp.MustCompile("`(dsh plugin enable --profile (\\S+) x\\.reasoning-translation)`")

func (s *wctState) ownerRuns() {
	for i := range s.owner {
		o := &s.owner[i]
		for _, m := range wctExample.FindAllStringSubmatch(featureguide.Body(nil), -1) {
			if m[2] == o.profile {
				o.command = m[1]
			}
		}
		if o.command == "" {
			s.tb.Fatalf("the skill text has no example command for %s", o.profile)
		}
		o.enable, _, o.enableErr = s.dsh(o.root, o.command)
		o.list, o.listOut, _ = s.dsh(o.root, "dsh plugin list --profile "+o.profile+" --json")
	}
}

func (s *wctState) ownerListed() {
	for _, o := range s.owner {
		var list []plugins.Info
		if err := json.Unmarshal([]byte(o.listOut), &list); err != nil || o.list != output.OK {
			s.tb.Fatalf("%s: the plugin list ends with %v (%v): %s", o.profile, o.list, err, o.listOut)
		}
		if i := slices.IndexFunc(list, func(p plugins.Info) bool { return p.ID == wctID }); i < 0 || list[i].Disabled {
			s.tb.Errorf("%s: the listing does not show %s enabled: %s", o.profile, wctID, o.listOut)
		}
	}
}

func (s *wctState) ops(name, layer string, data []byte) []loader.Op {
	l, issues, err := profile.ParseLayer(name, layer, data)
	if err != nil || len(issues) > 0 {
		s.tb.Fatalf("parse %s: %v %v\n%s", layer, err, issues, data)
	}
	return l.Ops
}

// wctSwitched: ops are the first ops and then one override of id per value of disabled.
func wctSwitched(ops, first []loader.Op, id string, disabled ...string) error {
	if len(ops) != len(first)+len(disabled) {
		return fmt.Errorf("the layer holds %d ops, want its first %d and %d more", len(ops), len(first), len(disabled))
	}
	for i, want := range disabled {
		if op := ops[len(first)+i]; op.Kind != loader.OpOverride || op.ID != id || len(op.Set) != 1 || string(op.Set["disabled"]) != want {
			return fmt.Errorf("op %d is %+v, want an override of %s that sets only disabled, to %s", len(first)+i+1, op, id, want)
		}
	}
	return nil
}

func (s *wctState) ownerLayers() {
	bundle := hrdMust(os.ReadFile(wctBundles + wctID + ".yml"))
	for _, o := range s.owner {
		s.must(wctSwitched(s.ops(o.profile, o.layer, hrdMust(os.ReadFile(o.layer))), s.ops(o.profile, o.layer, bundle), wctID, "false"))
	}
}

// ---- the shipped profiles ----

func (s *wctState) composed() {
	r := hrdMust(s.repo().run(s.repo().root, []string{"GOWORK=off"}, "go", "-C", "src/harness", "test", "-v", "-run",
		"^(TestShippedProfilesComposeNoExperimentalEntry|TestNoShippedLayerMountsWebTranslation|TestBuiltinProfilesCompose)$",
		"./internal/boot/profile", "./internal/boot/profile/bundles"))
	s.runs = []mcrRun{wctClean(r)}
}

func wctClean(r mcrRun) mcrRun {
	r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
	return r
}

// wctPassed: r exits 0, each test (a subtest by its full name) has n PASS lines, and
// nothing failed or was skipped.
func wctPassed(r mcrRun, n int, tests ...string) error {
	if r.code != 0 || strings.Contains(r.out, "--- FAIL") || strings.Contains(r.out, "--- SKIP") {
		return fmt.Errorf("%s exits %d, want 0 with no FAIL and no SKIP:\n%s", r.line, r.code, r.out)
	}
	for _, t := range tests {
		if got := wctCount(r.out, "PASS", t); got != n {
			return fmt.Errorf("%s has %d PASS lines of %s, want %d:\n%s", r.line, got, t, n, r.out)
		}
	}
	return nil
}

func wctCount(out, result, test string) (n int) {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "--- "+result+": "+test+" (") {
			n++
		}
	}
	return n
}

// wctShippedEntry is the first entry of a composed golden (id, tab, component) that no
// shipped profile may hold.
func wctShippedEntry(golden string) string {
	for _, l := range strings.Split(golden, "\n") {
		for _, f := range strings.Fields(l) {
			if strings.HasPrefix(f, profile.OptionalPrefix) || strings.Contains(f, "translate.web") {
				return l
			}
		}
	}
	return ""
}

// ---- the plugins page ----

type wctPage struct {
	layer        string
	first        []byte
	cfg          *config.Service
	owner, guest *httptest.Server
	html         string
}

func (s *wctState) serve(who access.Principal, routes []web.Route) *httptest.Server {
	var origin string
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.tb.Cleanup(root.Dispose)
	r := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return csuPeer{who}, true }})
	s.must(hrdMust(root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := r.Handle(ctx, routes...)
		return err
	})).Wait())
	srv := httptest.NewServer(r)
	s.tb.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

func (s *wctState) openPage() {
	first := hrdMust(os.ReadFile("../../../internal/ui/settings/testdata/optional-features-layer.golden"))
	root := temphome.Dir(s.tb)
	p := &wctPage{first: first, layer: temphome.Layer(s.tb, root, profile.Web, string(first)), cfg: mapcCompose(s.tb, root)}
	routes := settings.PluginRoutes(settings.Deps{Plugins: func() (settings.PluginManager, bool) {
		return plugins.New(p.cfg, plugins.Local{Home: root}, plugins.Options{}), true
	}})
	p.owner, p.guest = s.serve(access.OwnerPrincipal(), routes), s.serve(access.Principal{Kind: "guest", ID: "g1"}, routes)
	s.page = p
	s.featureIs(wctGuide, true, false)
	s.featureIs(wctID, false, false)
}

func (s *wctState) post(srv *httptest.Server, who access.Principal, id, on string) (int, string) {
	form := url.Values{web.TokenField: {csuPeer{who}.FormToken()}, "on": {on}}
	req := hrdMust(http.NewRequest(http.MethodPost, srv.URL+settings.FeaturesPath+"/"+url.PathEscape(id), strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("HX-Request", "true")
	resp := hrdMust(srv.Client().Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(hrdMust(io.ReadAll(resp.Body)))
}

func (s *wctState) ownerPosts(id, on string) {
	code, html := s.post(s.page.owner, access.OwnerPrincipal(), id, on)
	if code != http.StatusOK || !strings.Contains(html, `data-outcome="switched"`) {
		s.tb.Fatalf("the switch answers %d:\n%s", code, html)
	}
	s.page.html = html
}

var wctForm = regexp.MustCompile(`(?s)<form [^>]*>.*?</form>`)

// wctShown is the state the section draws for id, "" when it draws none.
func wctShown(html, id string) string {
	for _, f := range wctForm.FindAllString(html, -1) {
		if strings.Contains(f, `data-feature="`+id+`"`) {
			for _, state := range []string{"on", "off"} {
				if strings.Contains(f, `data-state="`+state+`"`) {
					return state
				}
			}
		}
	}
	return ""
}

func (s *wctState) featureIs(id string, on, shown bool) {
	found := false
	for _, e := range s.page.cfg.Desired().Report.Tree {
		found = found || e.ID == id && e.Disabled != on
	}
	if !found {
		s.tb.Errorf("the composed tree does not have %s on=%v", id, on)
	}
	if got := wctShown(s.page.html, id); shown && got != map[bool]string{true: "on", false: "off"}[on] {
		s.tb.Errorf("the section shows %s as %q, want on=%v:\n%s", id, got, on, s.page.html)
	}
}

func (s *wctState) refusals(tab *godog.Table) {
	for _, r := range tab.Rows[1:] {
		srv, who := s.page.owner, access.OwnerPrincipal()
		if r.Cells[0].Value == "guest" {
			srv, who = s.page.guest, access.Principal{Kind: "guest", ID: "g1"}
		}
		id, want := r.Cells[1].Value, r.Cells[2].Value
		code, html := s.post(srv, who, id, "true")
		var bad string
		if strconv.Itoa(code) != want || code == http.StatusOK && !strings.Contains(html, `data-outcome="refused"`) || strings.Contains(html, `data-outcome="switched"`) {
			bad = fmt.Sprintf("the %s's switch of %s answers %d, want %s and refused:\n%s", r.Cells[0].Value, id, code, want, html)
		} else if got := hrdMust(os.ReadFile(s.page.layer)); !bytes.Equal(got, s.page.first) {
			bad = fmt.Sprintf("the %s's refused switch of %s changed the layer:\n%s", r.Cells[0].Value, id, golden.Diff(string(s.page.first), string(got)))
		}
		s.refused = append(s.refused, bad)
	}
}

// ---- the pull request and its browser run ----

// repo is this checkout, with its full history and the commits of #909.
func (s *wctState) repo() *mcrSuite {
	if wctSuite.repo == nil {
		root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			s.tb.Fatalf("fail (preflight: service:repo-files): %v", err)
		}
		g := &mcrSuite{t: wctSuite.t, root: filepath.Clean(strings.TrimSpace(string(root))), pr: wctPR, head: wctHead, worktrees: map[string]string{}}
		if out := hrdMust(g.git("rev-parse", "--is-shallow-repository")); strings.TrimSpace(out) != "false" {
			s.tb.Fatal("fail (preflight: service:repo-files): the checkout is shallow")
		}
		for _, c := range []string{"refs/remotes/origin/main", wctHead, wctSquash, wctE} {
			s.fetched(g, c, fmt.Sprintf("main refs/pull/%d/head", wctPR))
		}
		wctSuite.repo = g
	}
	return wctSuite.repo
}

// wctJSON decodes the first value of gh's output, which may be followed by a hint.
func wctJSON(out string, v any) error { return json.NewDecoder(strings.NewReader(out)).Decode(v) }

func (s *wctState) browserRun() {
	g := s.repo()
	var runs []struct {
		DatabaseID int64
		Status     string
	}
	s.must(wctJSON(hrdMust(g.gh("run", "list", "--repo", mcrSlug, "--workflow", "harness-browser-lane.yml", "--commit", wctHead, "--event", "pull_request", "--json", "databaseId,status")), &runs))
	if len(runs) == 0 || runs[0].Status != "completed" {
		s.tb.Fatalf("the PR head has no completed browser-lane run: %+v", runs)
	}
	id := strconv.FormatInt(runs[0].DatabaseID, 10)
	var arts struct{ Artifacts []blrArtifact }
	s.must(wctJSON(hrdMust(g.gh("api", "repos/"+mcrSlug+"/actions/runs/"+id+"/artifacts?per_page=100")), &arts))
	s.lanes = map[string]map[string][]string{}
	for job, artifact := range blrImages {
		hrdMust(blrNewest(runs[0].DatabaseID, artifact, arts.Artifacts))
		dir := s.tb.TempDir()
		hrdMust(g.gh("run", "download", id, "--repo", mcrSlug, "--name", artifact, "--dir", dir))
		s.lanes[job] = hrdMust(blrLane(string(hrdMust(os.ReadFile(filepath.Join(dir, "lane.json"))))))
	}
}

// wctLanePassed: test has pass events and no other in each job's lane.json. Another test
// may have turned the job red.
func wctLanePassed(lanes map[string]map[string][]string, test string, jobs ...string) error {
	for _, job := range jobs {
		acts := lanes[job][test]
		if len(acts) == 0 || slices.ContainsFunc(acts, func(a string) bool { return a != "pass" }) {
			return fmt.Errorf("%s: %s has the events %q, want pass only", job, test, acts)
		}
	}
	return nil
}

// ---- the rows on E ----

func (s *wctState) checkoutE() {
	g := s.repo()
	if wctSuite.base == "" {
		if body := hrdMust(g.description()); !strings.Contains(body, "E is `"+wctE+"`") {
			s.tb.Fatalf("#%d does not name %s as its evidence commit E", wctPR, wctE)
		}
		wctSuite.base = strings.TrimSpace(hrdMust(g.git("merge-base", "origin/main", wctE)))
	}
	if g.worktrees[wctE] == "" {
		s.fixedCheckout(g)
	}
	s.dir = hrdMust(filepath.EvalSymlinks(hrdMust(g.checkout(wctE)))) // expands an 8.3 name
	if wctSuite.index == nil && !strings.Contains(flag.Lookup("test.run").Value.String(), "/") {
		p := s.start(wctIndexRuns()...)
		wctSuite.t.Cleanup(func() { <-p.done }) // before the checkout is removed
		wctSuite.index = p
	}
}

// fixedCheckout checks E out at the same path in every run: go's build cache keys a
// package by its directory, so in a new folder all of E compiles again, for minutes. A
// second suite at the same time finds the path locked and gets mcrSuite's new folder.
func (s *wctState) fixedCheckout(g *mcrSuite) {
	base := filepath.Join(hrdMust(os.UserCacheDir()), "dsh-e2e-wct")
	s.must(os.MkdirAll(base, 0o700))
	lock, err := fsx.TryLock(filepath.Join(base, "lock"))
	if errors.Is(err, fsx.ErrLocked) {
		return
	}
	s.must(err)
	dir := filepath.Join(base, "wt")
	remove := func() {
		_ = exec.Command("git", "-C", g.root, "worktree", "remove", "--force", dir).Run()
		_ = os.RemoveAll(dir)
		_ = exec.Command("git", "-C", g.root, "worktree", "prune").Run()
	}
	remove() // what a killed run left
	wctSuite.t.Cleanup(func() {
		remove()
		_ = lock.Unlock()
	})
	hrdMust(g.git("worktree", "add", "--quiet", "--detach", dir, wctE))
	if h := strings.TrimSpace(hrdMust(g.must(dir, "git", "rev-parse", "HEAD"))); h != wctE {
		s.tb.Fatalf("the worktree is at %s, not at E", h)
	}
	if st := hrdMust(g.must(dir, "git", "status", "--porcelain", "--ignored")); st != "" {
		s.tb.Fatalf("the worktree of E is not clean:\n%s", st)
	}
	g.worktrees[wctE] = dir
}

func (s *wctState) gitE(args ...string) string {
	i := slices.Index(args, "--")
	args = slices.Insert(slices.Clone(args), i, wctSuite.base, wctE)
	return hrdMust(s.repo().git(append([]string{"diff"}, args...)...))
}

type wctCommand struct {
	env  []string
	args []string
}

func wctGo(env string, args ...string) wctCommand {
	return wctCommand{strings.Fields("GOWORK=off " + env), args}
}

type wctPending struct {
	runs []mcrRun
	errs []error
	done chan struct{}
}

// start runs the go commands on E at the same time, in the background. Each has its own
// scratch folders.
func (s *wctState) start(cmds ...wctCommand) *wctPending {
	g, dir := s.repo(), s.dir
	p := &wctPending{make([]mcrRun, len(cmds)), make([]error, len(cmds)), make(chan struct{})}
	var wg sync.WaitGroup
	for i, c := range cmds {
		wg.Go(func() {
			r, err := g.run(dir, c.env, "go", c.args...)
			p.runs[i], p.errs[i] = wctClean(r), err
		})
	}
	go func() { wg.Wait(); close(p.done) }()
	return p
}

func (s *wctState) wait(p *wctPending) {
	<-p.done
	s.must(errors.Join(p.errs...))
	s.runs = p.runs
	for _, r := range s.runs {
		s.tb.Logf("exit %d: %s", r.code, r.line)
	}
}

func (s *wctState) onE(cmds ...wctCommand) { s.wait(s.start(cmds...)) }

// wctIndexRuns are the commands of the default-test-run row. The last one vets the whole
// module, longer than all other rows together, so a whole run starts them at its first row
// on E and judges them in its last row; a run of one row starts only its own.
func wctIndexRuns() []wctCommand {
	return []wctCommand{
		wctGo("", "-C", "src/harness", "test", "-tags=", "-list", ".", "./internal/testkit/scenarios/..."),
		wctGo("", "-C", "src/harness", "test", "-count=1", "-v", "-run", "^(TestXmisc4OffersReadTheProfile|TestXmisc3NamesTask)$", "./internal/testkit/scenario"),
		wctGo("DSH_GATE_SELF=1", "-C", "tools/harness-gate", "test", "-tags=", "-count=1", "-v", "-timeout", "30m", "-run", "^"+wctGateIndex+"$", "."),
	}
}

func (s *wctState) outside(name, text string) string {
	f := filepath.Join(hrdMust(filepath.EvalSymlinks(s.tb.TempDir())), name)
	s.must(os.WriteFile(f, []byte(text), 0o600))
	return f
}

// overlay writes an overlay file that replaces each file of E's checkout by its text.
func (s *wctState) overlay(replace map[string]string) {
	m := map[string]string{}
	for file, text := range replace {
		at := filepath.Join(s.dir, filepath.FromSlash(file))
		if !filepath.IsAbs(at) || !wteExists(at) {
			s.tb.Fatalf("the overlay would replace %s, which is no file of the checkout", at)
		}
		m[at] = s.outside(filepath.Base(at), text)
	}
	s.overlays = append(s.overlays, s.outside("overlay.json", string(hrdMust(json.Marshal(map[string]any{"Replace": m})))))
}

func (s *wctState) show(commit, file string) string {
	return strings.ReplaceAll(hrdMust(s.repo().git("show", commit+":"+file)), "\r\n", "\n")
}

// wctEdit replaces the one occurrence of old, so an overlay cannot silently change nothing.
func wctEdit(src, old, text string) (string, error) {
	if n := strings.Count(src, old); n != 1 {
		return "", fmt.Errorf("the source holds %q %d times, want once", old, n)
	}
	return strings.Replace(src, old, text, 1), nil
}

// wctOpenpath are P-212 (1)'s lines.
var wctOpenpath = []string{
	"\t\"openpath/owner-local\":  Denied,",
	"\t\"openpath/path-refused\": Invalid,",
	"\t\"openpath/start-failed\": Failed,",
	"\t\"openpath/unknown-app\":  Invalid,",
	"\t\"openpath/unregistered\": Invalid,",
}

// wctStatusDiff: the diff of status.go is empty, or adds exactly P-212 (1)'s lines and one
// blank line directly before "otlplog/closed".
func wctStatusDiff(diff string) error {
	if strings.TrimSpace(diff) == "" {
		return nil
	}
	_, body, _ := strings.Cut(strings.ReplaceAll(diff, "\r\n", "\n"), "\n@@")
	lines := strings.Split(body, "\n")[1:]
	var added []string
	last := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "-") || strings.HasPrefix(l, "@@") {
			return fmt.Errorf("the diff has more than one added block: %q", l)
		}
		if a, ok := strings.CutPrefix(l, "+"); ok {
			if last >= 0 && last != i-1 {
				return fmt.Errorf("the added lines are not together:\n%s", diff)
			}
			added, last = append(added, a), i
		}
	}
	if !slices.Equal(added, append(slices.Clone(wctOpenpath), "")) {
		return fmt.Errorf("the diff adds %q", added)
	}
	if last+1 >= len(lines) || !strings.HasPrefix(lines[last+1], " \t\"otlplog/closed\":") {
		return fmt.Errorf("the lines do not stand directly before otlplog/closed:\n%s", diff)
	}
	return nil
}

var (
	wctNumstat = regexp.MustCompile(`^0\t(\d+)\ttools/harness-gate/coverage\.go$`)
	wctEntry   = regexp.MustCompile(`^-\s*"github\.com/smartpcr/agent-plugin/src/harness/internal/(ui/modelpicker|delegate/plan)":\s*[\d.]+,`)
)

// wctGateDiff: tools/harness-gate is unchanged, or loses only one or both of the two allowed
// entries of coverage.go.
func wctGateDiff(numstat, diff string) error {
	numstat, diff = strings.TrimSpace(numstat), strings.TrimSpace(diff)
	if numstat == "" && diff == "" {
		return nil
	}
	m := wctNumstat.FindStringSubmatch(numstat)
	if m == nil {
		return fmt.Errorf("the numstat is %q", numstat)
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(diff, "\n") {
		if l == "--- a/tools/harness-gate/coverage.go" || l == "+++ b/tools/harness-gate/coverage.go" {
			continue
		}
		if e := wctEntry.FindStringSubmatch(l); e != nil && !seen[e[1]] {
			seen[e[1]] = true
		} else if strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-") {
			return fmt.Errorf("the diff has the line %q", l)
		}
	}
	if strconv.Itoa(len(seen)) != m[1] {
		return fmt.Errorf("the numstat counts %s deleted lines, the diff shows %d", m[1], len(seen))
	}
	return nil
}

func wctNoTests(r mcrRun) error {
	if r.code != 0 || !strings.Contains(r.out, "/internal/testkit/scenarios") || ptsCount(strings.Split(r.out, "\n"), "Test") != 0 {
		return fmt.Errorf("%s exits %d, want 0, the package and no test:\n%s", r.line, r.code, r.out)
	}
	return nil
}

// wctFailed: r exits 1 with a FAIL line of test, why in its output and no skip.
func wctFailed(r mcrRun, test, why string) error {
	if r.code != 1 || wctCount(r.out, "FAIL", test) == 0 || !strings.Contains(r.out, why) || strings.Contains(r.out, "--- SKIP") {
		return fmt.Errorf("%s exits %d, want 1 with a FAIL line of %s and %q:\n%s", r.line, r.code, test, why, r.out)
	}
	return nil
}

const (
	wctStub    = "src/harness/internal/testkit/browser/testdata/stubbrowser/main.go"
	wctBrowser = "src/harness/internal/testkit/scenario/browser_test.go"
	wctUnused  = "TestOpenBrowserFailsAndNeverSkipsWithoutAUsableChromium"
	wctLocal   = "src/harness/internal/delegate/jobs/local/local.go"
	wctJournal = "src/harness/internal/delegate/jobs/local/journal_test.go"
	wctClose   = "TestCloseBetweenReserveAndLaunch"
	wctCancel  = "\tcancel(errors.New(string(cause)))\n"
)

// slowStub's stub makes its marker after the sleep, so a start killed in it leaves the next
// one slow too: Preflight reads the version again beside its headless start.
func (s *wctState) slowStub() {
	slow := hrdMust(wctEdit(s.show(wctE, wctStub), "func main() {\n", `func main() {
	if self, err := os.Executable(); err != nil {
		panic(err)
	} else if _, err := os.Stat(self + ".started"); err != nil {
		time.Sleep(6 * time.Second)
		if err := os.WriteFile(self+".started", nil, 0o600); err != nil {
			panic(err)
		}
	}
`))
	s.overlay(map[string]string{wctStub: slow})
	s.overlay(map[string]string{wctStub: slow, wctBrowser: s.show(wctSuite.base, wctBrowser)})
}

func (s *wctState) stubRuns() {
	run := func(env string) wctCommand {
		return wctGo(env, "-C", "src/harness", "test", "-count=1", "-v", "-run", "^"+wctUnused+"$", "./internal/testkit/scenario")
	}
	s.onE(run("GOFLAGS=-overlay="+s.overlays[0]), run("GOFLAGS="), run("GOFLAGS=-overlay="+s.overlays[1]))
}

func (s *wctState) cancelOverlays() {
	src := s.show(wctE, wctLocal)
	s.overlay(map[string]string{wctLocal: hrdMust(wctEdit(src, wctCancel, "\ttime.Sleep(20 * time.Millisecond)\n"+wctCancel))})
	s.overlay(map[string]string{wctLocal: hrdMust(wctEdit(src, wctCancel, "\t_, _ = cancel, errors.New\n"))})
}

func (s *wctState) cancelRuns(old string) {
	s.fetched(s.repo(), old, "main")
	s.overlay(map[string]string{wctLocal: hrdMust(wctEdit(s.show(wctE, wctLocal), wctCancel, "\ttime.Sleep(20 * time.Millisecond)\n"+wctCancel)), wctJournal: s.show(old, wctJournal)})
	run := func(overlay ...string) wctCommand {
		return wctGo("", append(append([]string{"-C", "src/harness", "test", "-tags=", "-count=20", "-v", "-run", "^" + wctClose + "$"}, overlay...), "./internal/delegate/jobs/local")...)
	}
	s.onE(run(), run("-overlay="+s.overlays[0]), run("-overlay="+s.overlays[2]), run("-overlay="+s.overlays[1]))
}

// ---- a stock installation ----

const (
	wctThought    = "The user wants a short answer, so one word is enough."
	wctTranslated = "Der Nutzer will eine kurze Antwort."
)

func (s *wctState) endpoint() {
	s.canary = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sent = append(s.sent, r.URL.Path+" "+r.PostFormValue("q"))
		_, _ = io.WriteString(w, `[[["`+wctTranslated+`"]]]`) // google's reply
	}))
	s.tb.Cleanup(s.canary.Close)
	census := string(hrdMust(os.ReadFile("../../../internal/archtest/testdata/egress/census.golden")))
	if !strings.Contains(census, "internal/x/translate/web\tsupplied by egress:") || !strings.Contains(census, "permit:translation") {
		s.tb.Fatal("the egress census does not hold translate/web to egress under permit:translation")
	}
}

func (s *wctState) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// translationLayer settles everything a translation needs but the group's own switch, so
// that the switch alone decides whether one is sent.
func (s *wctState) translationLayer() {
	const termtools = "- id: x.termtools\n  disabled: false\n"
	base, ok := strings.CutSuffix(attLayer, termtools)
	if !ok {
		s.tb.Fatalf("attLayer does not end with %q", termtools)
	}
	s.setup = strings.Replace(base, "name: x.route\n", "name: x.wct-route\n", 1) + `- id: sharing
  name: host.sharing
  merge: {kinds: {translation: {enabled: true, endpoint: "` + s.canary.URL + `"}}}
- id: ` + wctID + `
  insert:
    - {id: web, name: translate.web, config: {enabled: true, bingEndpoint: "` + s.canary.URL + `/translate", googleEndpoint: "` + s.canary.URL + `/translate_a/single"}}
- id: ` + wctID + `:view
  name: translate.view
  merge: {provider: google, targetLanguage: de}
`
}

// wctAsked is a host's answer to the owner who asks for a translation.
type wctAsked struct {
	path, stderr string
	code         int
	block        string
}

// ask starts dsh web with both stock bundles under the shared layer and more, has the model
// reply with a reasoning block and posts the view's translation action for that block.
func (s *wctState) ask(more string) (a wctAsked) {
	model := fakemodel.NewScripted(s.tb, fakemodel.Chunks(
		vocab.BlockStart{Index: 0, Kind: vocab.KindReasoning},
		vocab.ReasoningDelta{Index: 0, Text: wctThought},
		vocab.BlockEnd{Index: 0, Block: vocab.ReasoningBlock(wctThought, "", false)},
		vocab.BlockStart{Index: 1, Kind: vocab.KindText},
		vocab.TextDelta{Index: 1, Text: "noted"},
		vocab.BlockEnd{Index: 1, Block: vocab.TextBlock("noted")},
		vocab.Finish{Reason: vocab.FinishStop},
	))
	route := catalog.Item{Name: "x.wct-route", Component: cordis.Define("x.wct-route", func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = ctx.Effect("x.wct-route", func() (cordis.Disposer, error) {
			reg, err := rt.Register("x.wct-route", llm.Route{ID: ttcFakeRoute, Models: []llm.Model{{Name: fakemodel.ModelName}}, Adapter: model})
			if err != nil {
				return nil, err
			}
			return func() error { reg.Close(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name()))}
	_, ops := wctEntries(wctID, wctGuide)
	h := attBootWith(s.tb, s.outside("bundles.yml", string(hrdMust(config.YAML.EncodeLayer(nil, ops)))), s.setup+more,
		func(rt http.RoundTripper) http.RoundTripper { return rt }, route)

	ctx, cancel := context.WithTimeout(context.Background(), attWait)
	defer cancel()
	h.session = hrdMust(h.talk.Create(ctx, conversation.CreateRequest{Workspace: s.tb.TempDir()})).Session
	hrdMust(h.talk.Prompt(ctx, conversation.PromptRequest{Session: h.session, RequestID: "m1", Text: "hello"}))
	h.await("the turn's end", func() bool {
		return slices.ContainsFunc(h.events(), func(e event.Event) bool { return e.Type() == event.TurnEndType.Name() })
	})
	for _, e := range h.events() {
		if e.Type() != event.AssistantMessage.Name() {
			continue
		}
		for i, b := range hrdMust(event.AssistantMessage.As(e)).Message.Blocks() {
			if b.Kind == vocab.KindReasoning && b.Reasoning.Text == wctThought {
				a.path = fmt.Sprintf("/sessions/%s/events/%d/reasoning/%d/translation", h.session, e.Seq(), i)
			}
		}
	}
	if a.path == "" {
		s.tb.Fatal("the session logged no reasoning block")
	}

	client := &http.Client{Jar: hrdMust(cookiejar.New(nil)), Timeout: attWait}
	defer client.CloseIdleConnections()
	send := func(method, target string, form url.Values) (int, string) {
		req := hrdMust(http.NewRequestWithContext(ctx, method, target, strings.NewReader(form.Encode())))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", h.listen.Origin())
			req.Header.Set("HX-Request", "true")
		}
		resp := hrdMust(client.Do(req))
		defer resp.Body.Close()
		return resp.StatusCode, string(hrdMust(io.ReadAll(resp.Body)))
	}
	if code, body := send(http.MethodGet, hrdMust(h.auth.Mint()), nil); code != http.StatusOK {
		s.tb.Fatalf("signing in answers %d:\n%s", code, body)
	}
	code, page := send(http.MethodGet, h.listen.Origin()+"/sessions/"+string(h.session), nil)
	token := wctToken.FindStringSubmatch(html.UnescapeString(page))
	if code != http.StatusOK || token == nil {
		s.tb.Fatalf("the session's page answers %d, with the form token %q:\n%s", code, token, page)
	}
	a.code, a.block = send(http.MethodPost, h.listen.Origin()+a.path, url.Values{web.TokenField: {token[1]}, "action": {"translation"}})
	if strings.Contains(a.block, `data-state="translating"`) { // the post waits only briefly for a slow endpoint
		h.await("the translation's end", func() bool {
			_, a.block = send(http.MethodGet, h.listen.Origin()+a.path, nil)
			return !strings.Contains(a.block, `data-state="translating"`)
		})
	}
	a.stderr = h.stderr.String()
	return a
}

var wctToken = regexp.MustCompile(`"` + web.HeaderToken + `":"([^"]+)"`)

func (s *wctState) stockInactive() {
	for _, want := range []string{wctID + ":web (translate.web)", wctID + ":view (translate.view)", wctGuide + ":feature-guide (x.feature-guide)"} {
		if !strings.Contains(strings.Join(strings.Fields(s.asked.stderr), " "), want) {
			s.tb.Errorf("the host does not report %s composed and inactive:\n%s", want, s.asked.stderr)
		}
	}
}

func (s *wctState) stockUnavailable() {
	if s.asked.code != http.StatusNotFound {
		s.tb.Errorf("the post of %s answers %d, want 404:\n%s", s.asked.path, s.asked.code, s.asked.block)
	}
}

func (s *wctState) stockSilent() {
	if got := s.requests(); len(got) != 0 {
		s.tb.Errorf("the endpoint got %q from a stock installation", got)
	}
}

func (s *wctState) switchedOnSends() {
	a := s.ask("- id: " + wctID + "\n  disabled: false\n")
	if a.code != http.StatusOK || !strings.Contains(a.block, `data-state="translated"`) || !strings.Contains(a.block, wctTranslated) {
		s.tb.Errorf("the post of %s answers %d, want the endpoint's translation:\n%s", a.path, a.code, a.block)
	}
	if got, want := s.requests(), []string{"/translate_a/single " + wctThought}; !slices.Equal(got, want) {
		s.tb.Errorf("the endpoint got %q, want %q", got, want)
	}
}

// ---- godog ----

func InitializeScenario_live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles(ctx *godog.ScenarioContext) {
	s := &wctState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if wctSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = wctState{wteState: wteState{tb: &mapcTB{TB: wctSuite.t}}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Printf("  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
		return c, err
	})
	(&mcrTrace{}).register(ctx, wctSuite.kw)
	step := func(text string, f func()) {
		ctx.Step(mapcLit(text), func() error { return s.run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return s.run(func() { f(a) }) })
	}
	step2 := func(expr string, f func(a, b string)) {
		ctx.Step(expr, func(a, b string) error { return s.run(func() { f(a, b) }) })
	}
	table := func(text string, f func(*godog.Table)) {
		ctx.Step(mapcLit(text), func(tab *godog.Table) error { return s.run(func() { f(tab) }) })
	}

	var send func(int, string)
	var calls *int
	ctx.Step(`^a session titled from all its prompts, by a model that answers "([^"]*)", "([^"]*)" and "([^"]*)"$`, func(a, b, c string) error {
		return s.run(func() { send, calls = s.titled(a, b, strings.ReplaceAll(c, `\t`, "\t")) })
	})
	step("the user sends three prompts, and each one's title is computed", func() {
		for i, text := range []string{"fix the login bug", "now add a test for it", "thanks, continue"} {
			send(i+1, text)
		}
	})
	step("the model was asked 3 times and every answer was accepted", func() {
		if *calls != 3 || s.accepted() != 3 {
			s.tb.Errorf("the model was asked %d times and %d answers were accepted, want 3 and 3", *calls, s.accepted())
		}
	})
	ctx.Step(`^the log holds exactly two "([^"]*)" events, "([^"]*)" and "([^"]*)"$`, func(typ, a, b string) error {
		return s.run(func() {
			if got := s.titleEvents(); title.TitleType.Name() != typ || !slices.Equal(got, []string{a, b}) {
				s.tb.Errorf("the %s events are %q", title.TitleType.Name(), got)
			}
		})
	})

	step("a dsh web host with x.feature-guide on and x.reasoning-translation off, both stacked from the build's embedded bundles", s.guideHost)
	step("the tool catalogue and the tools of a new session's agent are listed", s.listTools)
	step("the agent can load skills, and no listed tool names or offers enabling", func() {
		for _, t := range s.tools {
			if wctOffersEnabling(t) {
				s.tb.Errorf("the tool %s offers enabling: %s", t.name, t.params)
			}
		}
	})
	step2(`^the model's call of "([^"]*)" with the action "([^"]*)" is refused, as the agent has no such tool$`, func(tool, action string) {
		if text, failed := s.host.call(tool, map[string]any{"action": action, "id": wctID}); !failed || !strings.Contains(text, "is not a registered tool") {
			s.tb.Errorf("the call (error %v) returned: %s", failed, text)
		}
	})
	step2(`^the skill the model loads shows "([^"]*)" and "([^"]*)"$`, s.loadedSkill)
	step2(`^the skill text rendered in memory in "([^"]*)" and in "([^"]*)" names only enable commands that give a shipped profile, with both examples$`, func(a, b string) { s.rendered(a, b) })

	step("the committed optional-features.en.golden and optional-features.zh.golden", s.snapshots)
	step2(`^the skill is loaded in "([^"]*)" and in "([^"]*)" over every shipped optional bundle$`, func(a, b string) { s.loadSkills(a, b) })
	step("each text equals its snapshot byte for byte", s.sameAsSnapshots)
	step("each committed file names only enable commands that give a shipped profile, with both examples", func() {
		s.must(errors.Join(wctRunnable(s.files["en"]), wctRunnable(s.files["zh"])))
	})

	table("Xmisc4Offers reads these answers:", s.readAnswers)
	step("each yields the offers, the profile and the verdicts of its row", s.answersRight)

	step2(`^a home for each of "([^"]*)" and "([^"]*)" whose profile layer holds the committed x\.reasoning-translation\.yml$`, func(a, b string) { s.homes(a, b) })
	step("each profile's example command is taken from the skill text and run through cli.Main, and then its plugin list", s.ownerRuns)
	step1(`^each enable command exits 0 with no "([^"]*)"$`, func(not string) {
		for _, o := range s.owner {
			if o.enable != output.OK || strings.Contains(o.enableErr, not) {
				s.tb.Errorf("%s exits %v: %s", o.command, o.enable, o.enableErr)
			}
		}
	})
	step("each listing shows x.reasoning-translation not disabled", s.ownerListed)
	step("each layer file ends with one override of x.reasoning-translation that sets disabled to false", s.ownerLayers)

	step("the shipped bundles include x.reasoning-translation and x.feature-guide", func() {
		if names := profile.BundleNames(); !slices.Contains(names, wctID) || !slices.Contains(names, wctGuide) {
			s.tb.Errorf("the shipped bundles are %q", names)
		}
	})
	step("the shipped profiles and bundles are composed by their own tests", s.composed)
	step1(`^"([^"]*)" passes for base, core, web, headless, sdk, acp, minimal and offline$`, func(test string) {
		names := []string{test}
		for _, p := range strings.Fields("base core web headless sdk acp minimal offline") {
			names = append(names, test+"/"+p)
		}
		s.must(wctPassed(s.runs[0], 1, names...))
	})
	step2(`^"([^"]*)" and "([^"]*)" pass, and nothing is skipped$`, func(a, b string) { s.must(wctPassed(s.runs[0], 1, a, b)) })
	step("the head of #909 left the composed goldens as its merge base with origin/main had them", func() {
		base := strings.TrimSpace(hrdMust(s.repo().git("merge-base", "origin/main", wctHead)))
		hrdMust(s.repo().git("diff", "--exit-code", base, wctHead, "--", wctComposed))
	})
	step(`no committed composed golden holds an "x." entry or "translate.web"`, func() {
		files := hrdMust(filepath.Glob(wctBundles + "testdata/composed/*.golden"))
		if len(files) != 8 {
			s.tb.Errorf("%d composed goldens, want 8: %q", len(files), files)
		}
		for _, f := range files {
			if l := wctShippedEntry(string(hrdMust(os.ReadFile(f)))); l != "" {
				s.tb.Errorf("%s holds %q", f, l)
			}
		}
	})

	step("the plugins page over a home whose web layer has x.feature-guide on and x.reasoning-translation off", s.openPage)
	step2(`^the owner posts the switch of "([^"]*)" with "on" (set|cleared)$`, func(id, on string) {
		s.ownerPosts(id, map[string]string{"set": "true", "cleared": ""}[on])
	})
	step2(`^the composed tree and the section have "([^"]*)" (on|off)$`, func(id, on string) { s.featureIs(id, on == "on", true) })
	step1(`^the layer file holds its first ops and then exactly two overrides of "([^"]*)", disabled false and then true$`, func(id string) {
		got := hrdMust(os.ReadFile(s.page.layer))
		if !bytes.HasPrefix(got, s.page.first) {
			s.tb.Errorf("the first ops were rewritten:\n%s", got)
		}
		s.must(wctSwitched(s.ops(profile.Web, s.page.layer, got), s.ops(profile.Web, s.page.layer, s.page.first), id, "false", "true"))
	})
	table("these switch requests are posted:", s.refusals)
	step("each is refused, and after each the layer file is optional-features-layer.golden byte for byte", func() {
		for _, bad := range s.refused {
			if bad != "" {
				s.tb.Error(bad)
			}
		}
	})

	step("the harness-browser-lane run on the head of #909", func() { s.repo() })
	var jobs []string
	step2(`^the lane\.json of its "([^"]*)" and "([^"]*)" jobs is read$`, func(a, b string) { jobs = []string{a, b}; s.browserRun() })
	step1(`^"([^"]*)" passed in both, and failed or was skipped in neither$`, func(test string) { s.must(wctLanePassed(s.lanes, test, jobs...)) })
	step1(`^its file "([^"]*)" was merged as that run had it$`, func(file string) {
		hrdMust(s.repo().git("cat-file", "-e", wctHead+":"+file))
		hrdMust(s.repo().git("diff", "--exit-code", wctHead, wctSquash, "--", file))
	})

	step("a clean checkout of E, the final evidence commit that #909 names", s.checkoutE)
	step("E's change of status.go is read and TestEveryReasonHasAStatus runs on E", func() {
		s.diff = s.gitE("--", wctStatus)
		s.onE(wctGo("", "-C", "src/harness", "test", "-count=1", "-run", "^TestEveryReasonHasAStatus$", "./internal/cli/output"))
	})
	step(`the change is P-212's five lines and one blank line directly before "otlplog/closed", or nothing when the merge base holds them`, func() { s.must(wctStatusDiff(s.diff)) })
	step("each of the five openpath reasons stands once in the file", func() {
		src := s.show(wctE, wctStatus)
		for _, l := range wctOpenpath {
			if key := strings.SplitAfter(strings.TrimSpace(l), ":")[0]; strings.Count(src, key) != 1 || !strings.Contains(src, l+"\n") {
				s.tb.Errorf("the file does not hold %q once, as %q", key, l)
			}
		}
	})
	step("the test exits 0", func() {
		if r := s.runs[0]; r.code != 0 || !strings.HasPrefix(r.out, "ok ") || strings.Contains(r.out, "no tests to run") {
			s.tb.Errorf("%s exits %d:\n%s", r.line, r.code, r.out)
		}
	})

	step("the default run of the scenarios package is listed, and the two moved checks and the gate's index check run on E", func() {
		if wctSuite.index == nil {
			wctSuite.index = s.start(wctIndexRuns()...)
		}
		s.wait(wctSuite.index)
	})
	step("the list exits 0 and names no test", func() { s.must(wctNoTests(s.runs[0])) })
	step2(`^"([^"]*)" and "([^"]*)" each pass once$`, func(a, b string) { s.must(wctPassed(s.runs[1], 1, a, b)) })
	step1(`^"([^"]*)" passes once$`, func(test string) { s.must(wctPassed(s.runs[2], 1, test)) })
	step("E's change of tools/harness-gate is empty, or deletes only the allowed entries of coverage.go", func() {
		s.must(wctGateDiff(s.gitE("--numstat", "--", "tools/harness-gate"), s.gitE("--no-color", "--no-ext-diff", "--no-renames", "-U0", "--", "tools/harness-gate")))
	})

	step("an overlay whose stub browser sleeps 6 seconds on its first start, and one that also restores the merge base's browser_test.go", s.slowStub)
	step("the unusable-browser test runs with the slow stub, without an overlay, and with the slow stub and the old test", s.stubRuns)
	step("the first two runs pass with their four subtests and no skip", func() {
		for _, r := range s.runs[:2] {
			s.must(wctPassed(r, 1, wctUnused, wctUnused+"/missing", wctUnused+"/too_old", wctUnused+"/exits_on_start", wctUnused+"/hangs_on_start"))
		}
	})
	step2(`^the run with the old test exits 1, failing "([^"]*)" with "([^"]*)"$`, func(sub, why string) { s.must(wctFailed(s.runs[2], wctUnused+"/"+sub, why)) })

	step("overlay A, whose Registry.stop cancels 20 ms late, and overlay B, whose Registry.stop never cancels", s.cancelOverlays)
	step1(`^`+wctClose+` runs 20 times with no overlay, with A, with A and the test of "([0-9a-f]+)", and with B$`, s.cancelRuns)
	step("the first two runs pass 20 times with no skip", func() {
		for _, r := range s.runs[:2] {
			s.must(wctPassed(r, 20, wctClose))
		}
	})
	step1(`^the last two runs exit 1 with "([^"]*)"$`, func(why string) {
		for _, r := range s.runs[2:] {
			s.must(wctFailed(r, wctClose, why))
		}
	})
	step("E changes nothing under delegate/jobs but journal_test.go", func() {
		if got := strings.TrimSpace(s.gitE("--name-only", "--", "src/harness/internal/delegate/jobs")); got != "" && got != wctJournal {
			s.tb.Errorf("E changes %q", got)
		}
	})

	step("a fake translation endpoint that counts requests, and an egress census that holds translate.web to its permit", s.endpoint)
	step("a layer that adds translate.web for that endpoint, chooses google for the view and allows the translation sender", s.translationLayer)
	step("a dsh web host with both stock bundles under that layer replies with a reasoning block, and the owner posts its translation", func() { s.asked = s.ask("") })
	step("the host reports translate.web, translate.view and the feature guide composed and inactive", s.stockInactive)
	step("the post answers 404, as the host has no translation action", s.stockUnavailable)
	step("the endpoint got no request", s.stockSilent)
	step("the same script and post on a host with only x.reasoning-translation switched on show the endpoint's translation of one request that holds the reasoning", s.switchedOnSends)
}

func TestE2E_live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles(t *testing.T) {
	kw, err := mcrKeywords(wctFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	wctSuite.t, wctSuite.kw, wctSuite.repo, wctSuite.base, wctSuite.index = t, kw, nil, "", nil
	t.Cleanup(func() { wctSuite.t = nil })
	suite := godog.TestSuite{
		Name:                "live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles",
		ScenarioInitializer: InitializeScenario_live_sharing_translation_and_remaining_ui_whole_conversation_titles_feature_guide_and_optional_bundles,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{wctFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the whole conversation titles, feature guide and optional bundles scenarios failed")
	}
}

// ---- what the judges must take and refuse ----

func wctVerdict(t *testing.T, what string, err error, ok bool) {
	t.Helper()
	if (err == nil) != ok {
		t.Errorf("%s: %v, want it accepted: %v", what, err, ok)
	}
}

func TestWctAnEnableCommandWithoutAProfileIsNotRunnable(t *testing.T) {
	both := "`dsh plugin enable --profile web x.reasoning-translation` or `dsh plugin enable --profile headless x.reasoning-translation`"
	wctVerdict(t, "both examples", wctRunnable(both), true)
	for _, extra := range []string{"dsh plugin enable <id>", "dsh plugin enable x.webhook", "dsh plugin enable --profile nope x.webhook", "dsh plugin enable --profile=web x.webhook"} {
		wctVerdict(t, extra, wctRunnable(both+"\n"+extra), false)
	}
	wctVerdict(t, "one example", wctRunnable("dsh plugin enable --profile web x.reasoning-translation"), false)
	wctVerdict(t, "no command", wctRunnable("ask the owner"), false)
}

func TestWctAStatusLineInTheWrongPlaceIsRefused(t *testing.T) {
	head, after := "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1,4 +1,10 @@ var x\n \t\"a/b\": Failed,\n \n", " \t\"otlplog/closed\":    Unavailable,\n"
	add := "+" + strings.Join(wctOpenpath, "\n+") + "\n+\n"
	wctVerdict(t, "empty", wctStatusDiff(""), true)
	wctVerdict(t, "the five lines", wctStatusDiff(head+add+after), true)
	wctVerdict(t, "elsewhere", wctStatusDiff(head+add+" \t\"z/z\": Failed,\n"+after), false)
	wctVerdict(t, "a sixth line", wctStatusDiff(head+"+\t\"openpath/new\": Failed,\n"+add+after), false)
	wctVerdict(t, "a deleted line", wctStatusDiff(head+"-\t\"o/o\": Failed,\n"+add+after), false)
	wctVerdict(t, "four lines", wctStatusDiff(head+strings.Replace(add, "+"+wctOpenpath[2]+"\n", "", 1)+after), false)
}

func TestWctAGateChangeBeyondTheTwoEntriesIsRefused(t *testing.T) {
	head := "diff --git a/tools/harness-gate/coverage.go b/tools/harness-gate/coverage.go\n--- a/tools/harness-gate/coverage.go\n+++ b/tools/harness-gate/coverage.go\n@@ -9 +8,0 @@\n"
	entry := func(p, v string) string {
		return "-\t\"github.com/smartpcr/agent-plugin/src/harness/internal/" + p + "\": " + v + ",\n"
	}
	stat := func(add, del int) string { return fmt.Sprintf("%d\t%d\ttools/harness-gate/coverage.go\n", add, del) }
	wctVerdict(t, "no change", wctGateDiff("", ""), true)
	wctVerdict(t, "one entry", wctGateDiff(stat(0, 1), head+entry("delegate/plan", "71.4")), true)
	wctVerdict(t, "both entries", wctGateDiff(stat(0, 2), head+entry("delegate/plan", "71.4")+entry("ui/modelpicker", "60")), true)
	wctVerdict(t, "another entry", wctGateDiff(stat(0, 1), head+entry("delegate/jobs", "71.4")), false)
	wctVerdict(t, "an entry twice", wctGateDiff(stat(0, 2), head+entry("delegate/plan", "71.4")+entry("delegate/plan", "72")), false)
	wctVerdict(t, "an added line", wctGateDiff(stat(1, 1), head+entry("delegate/plan", "71.4")+"+\t// x\n"), false)
	wctVerdict(t, "another file", wctGateDiff("0\t1\ttools/harness-gate/main.go", ""), false)
	wctVerdict(t, "a hidden deletion", wctGateDiff(stat(0, 2), head+entry("delegate/plan", "71.4")), false)
}

func TestWctASkippedOrMissingTestIsNoPass(t *testing.T) {
	pass := "--- PASS: TestA (0.00s)\n    --- PASS: TestA/b (0.00s)\nPASS\n"
	wctVerdict(t, "passed", wctPassed(mcrRun{out: pass}, 1, "TestA", "TestA/b"), true)
	wctVerdict(t, "a missing subtest", wctPassed(mcrRun{out: pass}, 1, "TestA/c"), false)
	wctVerdict(t, "a skip", wctPassed(mcrRun{out: pass + "    --- SKIP: TestA/c (0.00s)\n"}, 1, "TestA"), false)
	wctVerdict(t, "exit 1", wctPassed(mcrRun{out: pass, code: 1}, 1, "TestA"), false)
	fail := "    --- FAIL: TestA/b (0.00s)\n        a_test.go:1: why\n"
	wctVerdict(t, "failed as expected", wctFailed(mcrRun{out: fail, code: 1}, "TestA/b", "why"), true)
	wctVerdict(t, "failed for another reason", wctFailed(mcrRun{out: fail, code: 1}, "TestA/b", "because"), false)
	wctVerdict(t, "did not build", wctFailed(mcrRun{out: "why [build failed]", code: 1}, "TestA/b", "why"), false)
	wctVerdict(t, "a listed test", wctNoTests(mcrRun{out: "TestA\nok  \tm/internal/testkit/scenarios\t0.1s\n"}), false)
	wctVerdict(t, "no listed test", wctNoTests(mcrRun{out: "ok  \tm/internal/testkit/scenarios\t0.1s\n"}), true)
}

func TestWctALaneThatOnlyPassedOnOneSystemIsNoProof(t *testing.T) {
	lanes := map[string]map[string][]string{"linux": {"TestLaneA": {"pass"}}, "windows": {"TestLaneA": {"pass", "fail"}}, "none": {}}
	wctVerdict(t, "passed", wctLanePassed(lanes, "TestLaneA", "linux"), true)
	wctVerdict(t, "also failed", wctLanePassed(lanes, "TestLaneA", "linux", "windows"), false)
	wctVerdict(t, "absent", wctLanePassed(lanes, "TestLaneA", "linux", "none"), false)
}
