//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// Stage 8.7 (implementation-plan.md), settings General, Data sharing and
// Provider pages (DH-S-43):
//
//   - Settings pages render stable (golden, TC-32): ui/settings draws the
//     General, Live, Data sharing and Providers pages in every language; each
//     must equal the golden the stage committed under
//     internal/ui/settings/testdata (read in place, so this suite and the
//     unit tests can never drift apart), and General carries the appearance
//     controls posting to theme.RoutePath.
//   - Provider key stored through the keychain wrapper (service:dsh-process):
//     the probe testdata/ui/settings/provider_keychain_probe.go.txt is
//     overlaid into internal/testkit/scenarios (go test -overlay; the source
//     tree is untouched) and drives the testhook dsh web on a scratch home with
//     the fake keychain seam (keychain.TestHookEnv). The probe reports
//     observations, never the key; the steps below assert them.
//   - Live edit in Chromium (service:chromium, TC-32 browser half): the probe
//     testdata/ui/settings/two_tabs_probe.go.txt is overlaid into
//     internal/testkit/web and drives two Chrome tabs on the Live settings
//     page of a release dsh web.
//
// The browser is DSH_BROWSER, else the machine's Chrome; a failed preflight
// fails the scenario, never skips it.

const (
	sgdGoldenDir = "internal/ui/settings/testdata"

	sgdKeyDir    = "internal/testkit/scenarios"
	sgdKeyName   = "TestE2ESGDProviderKeychain"
	sgdKeyFile   = "zz_e2e_sgd_keychain_test.go"
	sgdKeySource = "testdata/ui/settings/provider_keychain_probe.go.txt"

	sgdTabsDir    = "internal/testkit/web"
	sgdTabsName   = "TestE2ESGDSettingsTwoTabs"
	sgdTabsFile   = "zz_e2e_sgd_two_tabs_test.go"
	sgdTabsSource = "testdata/ui/settings/two_tabs_probe.go.txt"
)

var sgdOuterT *testing.T

type sgdKeyOut struct {
	Reached          []string `json:"reached"`
	FreshConsentOff  bool     `json:"freshConsentOff"`
	FreshAddDisabled bool     `json:"freshAddDisabled"`
	ConsentOn        bool     `json:"consentOn"`
	AddOutcome       string   `json:"addOutcome"`
	ProviderShown    bool     `json:"providerShown"`
	KeyOutcome       string   `json:"keyOutcome"`
	KeyShownSet      bool     `json:"keyShownSet"`
	ReloadShowsSet   bool     `json:"reloadShowsSet"`
	CredConfigured   bool     `json:"credConfigured"`
	CredCarriesKey   bool     `json:"credCarriesKey"`
	Ref              string   `json:"ref"`
	RefHolders       []string `json:"refHolders"`
	HolderHasRoute   bool     `json:"holderHasRoute"`
	PlaintextFiles   []string `json:"plaintextFiles"`
	StoreExists      bool     `json:"storeExists"`
	StoreHoldsKey    bool     `json:"storeHoldsKey"`
	StoreKeyFile     bool     `json:"storeKeyFile"`
	RingItems        int      `json:"ringItems"`
	Resolved         bool     `json:"resolved"`
	ResolveErr       string   `json:"resolveErr"`
	AnswersCarryKey  bool     `json:"answersCarryKey"`
	Answers          int      `json:"answers"`
	Finished         bool     `json:"finished"`
}

type sgdField struct {
	Value    string `json:"value"`
	Default  string `json:"default"`
	Conflict bool   `json:"conflict"`
	Shown    string `json:"shown"`
}

type sgdTab struct {
	Prefix   sgdField `json:"prefix"`
	Mark     string   `json:"mark"`
	Live     bool     `json:"live"`
	Location string   `json:"location"`
}

type sgdTabsOut struct {
	Reached   []string `json:"reached"`
	Saved     string   `json:"saved"`
	Draft     string   `json:"draft"`
	BeforeB   sgdTab   `json:"beforeB"`
	AfterA    sgdTab   `json:"afterA"`
	AfterB    sgdTab   `json:"afterB"`
	Tripwires string   `json:"tripwires"`
	Finished  bool     `json:"finished"`
}

type sgdState struct {
	// Settings pages render stable.
	deps     settings.Deps
	provider func(lang string) (string, error)
	drawn    map[string]string // "<page>-<lang>" -> HTML as the golden records it
	general  map[string]string // lang -> General section HTML

	// Provider key.
	key sgdKeyOut

	// Live edit.
	info browser.Info
	tabs sgdTabsOut
}

// --- Settings pages render stable ------------------------------------------------

// sgdFixed is the live settings form the stage's goldens were recorded over:
// every kind of field, a computed and a secret one, a shipped label and the
// pending notice, and the sharing entry with telemetry and analytics on.
var sgdFixed = &form.Form{Revision: "r-1", Pending: true, Entries: []form.Entry{
	{ID: "prompt", Name: "tools.prompt", Fields: []form.Field{
		{Path: "config.personaPrefix", Value: json.RawMessage(`"Be brief."`), Layer: "user", Kind: "string"},
		{Path: "config.personaSuffix", Value: json.RawMessage(`"<end>"`), Layer: "default", Computed: true},
	}},
	{ID: "probe", Name: "x.probe", Fields: []form.Field{
		{Path: "config.key", Value: json.RawMessage(`"<set>"`), Layer: "user", Secret: true},
		{Path: "config.loud", Value: json.RawMessage(`true`), Layer: "default", Kind: "boolean"},
		{Path: "config.retries", Value: json.RawMessage(`3`), Layer: "user", Kind: "integer"},
		{Path: "config.tags", Value: json.RawMessage(`["a","b"]`), Layer: "user", Kind: "array"},
	}},
	{ID: "sharing", Name: sharing.Name, Fields: []form.Field{
		{Path: "config.off", Value: json.RawMessage(`false`), Layer: "default", Kind: "boolean"},
		{Path: "config.kinds", Value: json.RawMessage(`{"analytics":{"enabled":true},"telemetry":{"enabled":true,"endpoint":"https://t.example"},"web-fetch":{"enabled":false}}`), Layer: "user", Kind: "object"},
	}},
}}

func sgdOptedIn(lookup func(string) (string, bool)) *sharing.Gate {
	return sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: true}, sharing.Telemetry: {Enabled: true, Endpoint: "https://t.example"}, sharing.WebFetch: {}}}, lookup)
}

type sgdKeyed struct {
	Route   string   `json:"route,omitempty"`
	BaseURL string   `json:"baseURL,omitempty"`
	Key     string   `json:"key,omitempty"`
	Models  []string `json:"models"`
}

// pagesDrawn readies what the pages are drawn from: the appearance section
// over an in-memory preference store, and the providers section over the
// keyed provider components with another layer's read-only "shipped" provider
// and an editable "work" one, added through the settings form, without a key.
func (s *sgdState) pagesDrawn() error {
	p, err := theme.Define(prefs.NewMemory(), "")
	if err != nil {
		return err
	}
	s.deps = settings.Deps{Appearance: p.Section, Keymap: keyhelp.KeymapRoutePattern}

	var items []catalog.Item
	for _, name := range form.ProviderNames {
		items = append(items, catalog.Item{Name: name, Config: reflect.TypeFor[sgdKeyed](),
			Component: cordis.Define(name, func(*cordis.Context, sgdKeyed) error { return nil })})
	}
	cat, err := catalog.Build(items)
	if err != nil {
		return err
	}
	h := temphome.Dir(sgdOuterT)
	def := profile.Definition{Name: "probe"}
	temphome.Write(sgdOuterT, profile.UserLayerPath(h), "- insert:\n    - id: shipped\n      name: llm.gemini\n      config:\n        key: secret://shipped/api-key\n        models: [g-1]\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: h, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		return err
	}
	l := home.New(filepath.Join(sgdOuterT.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		return err
	}
	fs, secrets := form.New(cs, cat), secret.NewStore(file.New(l.Secrets(), file.Options{}))
	f, err := fs.Describe()
	if err != nil {
		return err
	}
	if res := fs.AddProvider(context.Background(), f.Revision, "llm.openai-chat", "work", "https://gw.example/v1", []string{"m-1", "m-2"}); res.Status != form.Applied {
		return fmt.Errorf("adding provider work: %s %v %v", res.Status, res.Issues, res.Err)
	}
	pd := settings.Deps{
		Form:    func() (*form.Service, bool) { return fs, true },
		Secrets: func() (*secret.Store, bool) { return secrets, true },
		Sharing: func() (*sharing.Gate, bool) {
			return sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
				sharing.ModelRequest: {Enabled: true, Endpoint: "https://gw.example"}}}, nil), true
		},
	}
	s.provider = func(lang string) (string, error) {
		h, err := settings.ProviderCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, pd)
		if err != nil {
			return "", err
		}
		f, err := fs.Describe()
		if err != nil {
			return "", err
		}
		return strings.ReplaceAll(h.String()+"\n", f.Revision, "REV"), nil
	}
	return nil
}

func (s *sgdState) pagesRendered() error {
	if s.provider == nil {
		return fmt.Errorf("the settings pages were not readied")
	}
	s.drawn, s.general = map[string]string{}, map[string]string{}
	for _, lang := range ui.Langs {
		rq := ui.Req{Lang: lang, FormToken: "form-owner"}
		gen, err := settings.Page(context.Background(), rq, s.deps, settings.General)
		if err != nil {
			return fmt.Errorf("General in %s: %w", lang, err)
		}
		s.general[lang] = gen.String()
		s.drawn["general-"+lang] = gen.String() + "\n"

		live, err := settings.Cards(rq, settingroutes.Layer, sgdFixed)
		if err != nil {
			return err
		}
		off, err := settings.Cards(rq, settingroutes.Layer, nil)
		if err != nil {
			return err
		}
		s.drawn["live-"+lang] = live.String() + "\n" + off.String() + "\n"

		var b strings.Builder
		for _, g := range []*sharing.Gate{sgdOptedIn(nil), sgdOptedIn(func(name string) (string, bool) { return "1", name == sharing.EnvOff }), nil} {
			h, err := settings.SharingCards(rq, g, sgdFixed)
			if err != nil {
				return err
			}
			b.WriteString(h.String() + "\n")
		}
		s.drawn["sharing-"+lang] = b.String()

		if s.drawn["providers-"+lang], err = s.provider(lang); err != nil {
			return err
		}
	}
	return nil
}

func (s *sgdState) pagesEqualGoldens(p1, p2, p3, p4, dir string) error {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", filepath.FromSlash(dir)))
	if err != nil {
		return err
	}
	var bad []string
	for _, page := range []string{p1, p2, p3, p4} {
		for _, lang := range ui.Langs {
			name := page + "-" + lang
			got, ok := s.drawn[name]
			if !ok {
				return fmt.Errorf("the %s page was not drawn in %s", page, lang)
			}
			want, err := os.ReadFile(filepath.Join(root, name+".golden"))
			if err != nil {
				return fmt.Errorf("the committed golden %s: %w", name, err)
			}
			if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
				bad = append(bad, fmt.Sprintf("%s:\n got: %s\nwant: %s", name, got, want))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d drawn pages differ from their goldens:\n%s", len(bad), strings.Join(bad, "\n"))
	}
	return nil
}

func (s *sgdState) appearanceControls(route string) error {
	if route != theme.RoutePath {
		return fmt.Errorf("the appearance route is %q, the step names %q", theme.RoutePath, route)
	}
	for _, lang := range ui.Langs {
		g := s.general[lang]
		for _, want := range []string{`id="general-appearance"`, `action="` + route + `"`, `name="appearance" value="dark"`,
			`id="general-size" name="size"`, `id="general-font" name="font"`, `id="general-keys-open" href="` + keyhelp.KeymapRoutePattern + `"`} {
			if !strings.Contains(g, want) {
				return fmt.Errorf("%s: the General section has no %s:\n%s", lang, want, g)
			}
		}
	}
	return nil
}

// --- Provider key stored through the keychain wrapper ---------------------------------

func (s *sgdState) fakeKeychainHome() error {
	if _, err := os.Stat(sgdKeySource); err != nil {
		return fmt.Errorf("the keychain probe: %w", err)
	}
	return nil
}

func (s *sgdState) providerAndKeyAdded(id string) error {
	if id != "work" {
		return fmt.Errorf("the probe adds provider work, the step names %q", id)
	}
	if err := ccfProbe(sgdKeySource, sgdKeyDir, sgdKeyFile, sgdKeyName, nil, &s.key); err != nil {
		return fmt.Errorf("the keychain probe stopped after %v: %w", s.key.Reached, err)
	}
	if !s.key.Finished {
		return fmt.Errorf("the keychain probe stopped after %v", s.key.Reached)
	}
	return nil
}

func (s *sgdState) freshOff() error {
	if !s.key.FreshConsentOff || !s.key.FreshAddDisabled {
		return fmt.Errorf("on a fresh home model requests off %v, adding disabled %v", s.key.FreshConsentOff, s.key.FreshAddDisabled)
	}
	if !s.key.ConsentOn {
		return fmt.Errorf("the Data sharing section's forms did not turn model requests on")
	}
	return nil
}

func (s *sgdState) savedAndSet() error {
	k := s.key
	if k.AddOutcome != "saved" || !k.ProviderShown {
		return fmt.Errorf("adding the provider answered outcome %q, drawn %v", k.AddOutcome, k.ProviderShown)
	}
	if k.KeyOutcome != "saved" || !k.KeyShownSet || !k.ReloadShowsSet {
		return fmt.Errorf("saving the key answered outcome %q, set %v, set after a reload %v", k.KeyOutcome, k.KeyShownSet, k.ReloadShowsSet)
	}
	if !k.CredConfigured {
		return fmt.Errorf("the credential route does not describe the key as configured")
	}
	return nil
}

func (s *sgdState) onlyReference(ref string) error {
	if s.key.Ref != ref {
		return fmt.Errorf("the probe looked for %q, the step names %q", s.key.Ref, ref)
	}
	if len(s.key.RefHolders) != 1 {
		return fmt.Errorf("settings layers holding %s: %v, want the writable one", ref, s.key.RefHolders)
	}
	if !s.key.HolderHasRoute {
		return fmt.Errorf("%s holds the reference without the provider's route", s.key.RefHolders[0])
	}
	return nil
}

func (s *sgdState) keyNowhere() error {
	k := s.key
	if len(k.PlaintextFiles) > 0 {
		return fmt.Errorf("files of the home hold the plaintext key: %v", k.PlaintextFiles)
	}
	if !k.StoreExists || k.StoreHoldsKey {
		return fmt.Errorf("the managed store exists %v, holds the plaintext key %v", k.StoreExists, k.StoreHoldsKey)
	}
	if k.CredCarriesKey || k.AnswersCarryKey || k.Answers == 0 {
		return fmt.Errorf("of %d providers-section answers, one carries the key or its last characters %v; the credential route carries the key %v", k.Answers, k.AnswersCarryKey, k.CredCarriesKey)
	}
	return nil
}

func (s *sgdState) ringOnly() error {
	if s.key.StoreKeyFile {
		return fmt.Errorf("backend keychain left a store.key beside the store")
	}
	if s.key.RingItems != 1 {
		return fmt.Errorf("the fake keychain holds %d items, want the store's data key only", s.key.RingItems)
	}
	return nil
}

func (s *sgdState) roundTrips() error {
	if !s.key.Resolved {
		return fmt.Errorf("the stored key does not resolve back through the keychain (%s)", s.key.ResolveErr)
	}
	return nil
}

// --- Live edit in Chromium ---------------------------------------------------------------

func (s *sgdState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *sgdState) twoTabs() error {
	if s.info.Path == "" {
		return fmt.Errorf("no browser passed the preflight")
	}
	if _, err := os.Stat(sgdTabsSource); err != nil {
		return fmt.Errorf("the two-tab probe: %w", err)
	}
	return nil
}

func (s *sgdState) editedInA() error {
	err := ccfProbe(sgdTabsSource, sgdTabsDir, sgdTabsFile, sgdTabsName, []string{browser.EnvBrowser + "=" + s.info.Path}, &s.tabs)
	if err != nil {
		return fmt.Errorf("the two-tab probe stopped after %v: %w", s.tabs.Reached, err)
	}
	if s.tabs.BeforeB.Prefix.Value != s.tabs.Draft || s.tabs.BeforeB.Prefix.Default == s.tabs.Saved {
		return fmt.Errorf("before A's save tab B held %+v, want its draft %q over another value", s.tabs.BeforeB.Prefix, s.tabs.Draft)
	}
	return nil
}

func (s *sgdState) aOwnSave() error {
	a := s.tabs.AfterA.Prefix
	if a.Default != s.tabs.Saved || a.Value != s.tabs.Saved || a.Conflict {
		return fmt.Errorf("tab A after its save: %+v, want %q without a conflict", a, s.tabs.Saved)
	}
	return nil
}

func (s *sgdState) bLive() error {
	b := s.tabs.AfterB
	if b.Prefix.Default != s.tabs.Saved {
		return fmt.Errorf("tab B shows %q, want tab A's %q", b.Prefix.Default, s.tabs.Saved)
	}
	if b.Mark != "tab-b-document" || !b.Live || b.Location != "/settings?section=live" {
		return fmt.Errorf("tab B was reloaded or left the page: mark %q, live %v, at %s", b.Mark, b.Live, b.Location)
	}
	return nil
}

func (s *sgdState) bDraftConflict() error {
	b := s.tabs.AfterB.Prefix
	if b.Value != s.tabs.Draft || !b.Conflict {
		return fmt.Errorf("tab B's field %+v, want its draft %q marked as a conflict", b, s.tabs.Draft)
	}
	if !strings.Contains(b.Shown, s.tabs.Saved) {
		return fmt.Errorf("tab B's conflict notice %q does not name %q", b.Shown, s.tabs.Saved)
	}
	return nil
}

func (s *sgdState) noTripwire() error {
	if !s.tabs.Finished {
		return fmt.Errorf("the probe stopped after %v", s.tabs.Reached)
	}
	if s.tabs.Tripwires != "" {
		return fmt.Errorf("tripwires %s", s.tabs.Tripwires)
	}
	return nil
}

func InitializeScenario_browser_ui_at_parity_settings_general_data_and_provider_pages(ctx *godog.ScenarioContext) {
	s := &sgdState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sgdState{}
		return c, nil
	})

	ctx.Step(`^the settings pages drawn by ui/settings in every language$`, s.pagesDrawn)
	ctx.Step(`^each settings page is rendered$`, s.pagesRendered)
	ctx.Step(`^the "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" pages each equal their committed golden in "([^"]*)"$`, s.pagesEqualGoldens)
	ctx.Step(`^the General section contains the appearance controls posting to "([^"]*)"$`, s.appearanceControls)

	ctx.Step(`^dsh web on a temp home with the fake keychain$`, s.fakeKeychainHome)
	ctx.Step(`^a provider "([^"]*)" and its key are added via the page API$`, s.providerAndKeyAdded)
	ctx.Step(`^the providers page showed model requests off and adding disabled on the fresh home$`, s.freshOff)
	ctx.Step(`^the provider was saved and its key shown as set$`, s.savedAndSet)
	ctx.Step(`^the settings layer stores only the secret reference "([^"]*)" with the provider's route$`, s.onlyReference)
	ctx.Step(`^no file of the home and no answer of the page carries the key$`, s.keyNowhere)
	ctx.Step(`^the secret store's data key is the only item of the fake keychain$`, s.ringOnly)
	ctx.Step(`^the key round-trips through the secret wrapper over the fake keychain$`, s.roundTrips)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^dsh web with two browser tabs on the Live settings page$`, s.twoTabs)
	ctx.Step(`^a setting is edited and saved in tab A while tab B holds a draft of it$`, s.editedInA)
	ctx.Step(`^tab A shows its own save without a conflict$`, s.aOwnSave)
	ctx.Step(`^tab B shows tab A's value live without a reload$`, s.bLive)
	ctx.Step(`^tab B keeps its draft marked as a conflict naming tab A's value$`, s.bDraftConflict)
	ctx.Step(`^the host fired no tripwire$`, s.noTripwire)
}

func TestE2E_browser_ui_at_parity_settings_general_data_and_provider_pages(t *testing.T) {
	sgdOuterT, ccfOuterT = t, t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_settings_general_data_and_provider_pages,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_settings_general_data_and_provider_pages.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("settings General, Data sharing and Provider pages scenarios failed")
	}
}
