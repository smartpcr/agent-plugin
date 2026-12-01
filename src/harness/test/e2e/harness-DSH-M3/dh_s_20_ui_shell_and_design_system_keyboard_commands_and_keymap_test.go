//go:build e2e

package e2e

// Step definitions of dh_s_20_ui_shell_and_design_system_keyboard_commands_and_keymap.feature:
// Stage 3.8, the keyboard commands and keymap of ui.keys (C71, DH-D-UICORE-6).
// TC-09a rebinds through the registry for the owner and through the keys.rebind
// form action, served by a real host.web route table, for a second principal.
// TC-08g loads ui.keys (with its Defaults) on a cordis tree over ui.prefs, the
// shell and host.web, renders a page in-process and compares #ui-keys with the
// committed internal/ui/keys/testdata/keys.golden. Nothing skips.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// kckGoldens is internal/ui/keys/testdata, from this package's directory.
var kckGoldens = filepath.Join("..", "..", "..", "internal", "ui", "keys", "testdata")

const kckOrigin = "http://dsh.test"

// kckPeer is a signed-in listener peer with a form token.
type kckPeer struct{ p access.Principal }

func (p kckPeer) ID() string                  { return p.p.Kind + ":" + p.p.ID }
func (p kckPeer) Principal() access.Principal { return p.p }
func (kckPeer) Context() context.Context      { return context.Background() }
func (p kckPeer) FormToken() string           { return "form-" + p.ID() }

var kckPeers = map[string]kckPeer{
	"owner": {access.OwnerPrincipal()},
	"guest": {access.Principal{Kind: "guest", ID: "g1"}},
}

func kckRoutes() *web.Routes {
	return web.New(web.Config{}, web.Options{Origin: func() string { return kckOrigin },
		Peer: func(req *http.Request) (listen.Peer, bool) {
			p, ok := kckPeers[req.Header.Get("X-Peer")]
			return p, ok
		}})
}

// kckLabels are the catalogue keys of the commands a scenario may name.
var kckLabels = map[string]msg.Key{"nav.focus": msg.KeysNavFocus, "composer.send": msg.KeysComposerSend}

type kckProblem struct {
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Reason string `json:"reason"`
}

type kckState struct {
	root   *cordis.Context
	reg    *keys.Registry
	km     prefs.Pref[keys.Keymap]
	routes *web.Routes
	sh     shell.Shell

	// Conflicting chord refused
	rebindID     string
	rebindChord  keys.Chord
	rebindErr    error
	rebindStored keys.Chord
	formErr      error
	formStored   keys.Chord
	httpCode     int
	httpProb     kckProblem
	httpBody     string

	// Keymap JSON pinned
	ownerKeys string
}

func (s *kckState) cleanup() {
	if s.root != nil {
		s.root.Dispose()
		s.root = nil
	}
}

func (s *kckState) apply(name string, fn func(*cordis.Context) error) error {
	if s.root == nil {
		s.root = cordis.New(cordis.WithExporters())
	}
	f, err := s.root.Apply(name, fn)
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("load %s: %w", name, err)
	}
	return nil
}

// ---- Conflicting chord refused (TC-09a) ----

func (s *kckState) givenCommands(id1, chord1, scope1, id2, chord2, scope2 string) error {
	km, err := prefs.Define(prefs.NewMemory(), keys.KeymapPref, keys.Keymap{})
	if err != nil {
		return err
	}
	s.km, s.reg, s.routes = km, keys.New(km), kckRoutes()
	for _, c := range []keys.Command{
		{ID: id1, Label: kckLabels[id1], Default: keys.Chord(chord1), Scope: scope1},
		{ID: id2, Label: kckLabels[id2], Default: keys.Chord(chord2), Scope: scope2},
	} {
		if _, err := s.reg.Add(c); err != nil {
			return fmt.Errorf("register %s: %w", c.ID, err)
		}
	}
	return s.apply("keys.rebind", func(c *cordis.Context) error {
		_, err := s.routes.Handle(c, s.reg.Route(nil))
		return err
	})
}

func (s *kckState) isReboundTo(id, chord string) error {
	owner := kckPeers["owner"].p
	s.rebindID, s.rebindChord = id, keys.Chord(chord)
	s.rebindErr = s.reg.Rebind(context.Background(), owner, id, chord)
	s.rebindStored = s.km.Get(context.Background(), owner)[id]
	// Clear the owner's keymap so the form action below must store the chord itself.
	if err := s.km.Set(context.Background(), owner, keys.Keymap{}); err != nil {
		return fmt.Errorf("reset the owner's keymap: %w", err)
	}
	// The form action with a lower-case chord and a token field, as a browser posts it.
	s.formErr = s.reg.RebindForm(context.Background(), owner,
		url.Values{keys.FieldCommand: {id}, keys.FieldChord: {strings.ToLower(chord)}, web.TokenField: {"t"}})
	s.formStored = s.km.Get(context.Background(), owner)[id]

	// The same rebinding over HTTP, as the guest, whose keymap is separate.
	g := kckPeers["guest"]
	form := url.Values{keys.FieldCommand: {id}, keys.FieldChord: {chord}, web.TokenField: {g.FormToken()}}
	req := httptest.NewRequest(http.MethodPost, kckOrigin+keys.RoutePattern, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", kckOrigin)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en")
	req.Header.Set("X-Peer", "guest")
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req)
	s.httpCode, s.httpBody, s.httpProb = rec.Code, rec.Body.String(), kckProblem{}
	if rec.Code != http.StatusNoContent {
		if err := json.Unmarshal(rec.Body.Bytes(), &s.httpProb); err != nil {
			return fmt.Errorf("POST %s: %d %q is not a Problem: %w", keys.RoutePattern, rec.Code, s.httpBody, err)
		}
	}
	return nil
}

func kckConflictNaming(err error, owner string) error {
	var ce *keys.ConflictError
	if !errors.As(err, &ce) {
		return fmt.Errorf("got %v, want a *keys.ConflictError", err)
	}
	if ce.Owner != owner || ce.Command != "composer.send" || ce.Chord != "Ctrl+K" {
		return fmt.Errorf("conflict %+v, want composer.send refused Ctrl+K held by %s", *ce, owner)
	}
	if !errors.Is(err, keys.ErrConflict) || herr.Kind(err) != keys.ReasonConflict || !strings.Contains(err.Error(), owner) {
		return fmt.Errorf("error %v: want %s naming %s", err, keys.ReasonConflict, owner)
	}
	return nil
}

func (s *kckState) refusedNaming(owner string) error {
	if err := kckConflictNaming(s.rebindErr, owner); err != nil {
		return fmt.Errorf("Rebind: %w", err)
	}
	if err := kckConflictNaming(s.formErr, owner); err != nil {
		return fmt.Errorf("RebindForm: %w", err)
	}
	if stored := s.km.Get(context.Background(), kckPeers["owner"].p); len(stored) != 0 {
		return fmt.Errorf("stored keymap = %v after the refusal, want empty", stored)
	}
	return nil
}

func (s *kckState) accepted() error {
	if s.rebindErr != nil {
		return fmt.Errorf("Rebind = %v, want accepted", s.rebindErr)
	}
	if s.formErr != nil {
		return fmt.Errorf("RebindForm = %v, want accepted", s.formErr)
	}
	if s.rebindStored != s.rebindChord {
		return fmt.Errorf("Rebind stored %s = %q, want %q", s.rebindID, s.rebindStored, s.rebindChord)
	}
	if s.formStored != s.rebindChord {
		return fmt.Errorf("RebindForm alone stored %s = %q from %q, want %q",
			s.rebindID, s.formStored, strings.ToLower(string(s.rebindChord)), s.rebindChord)
	}
	return nil
}

func (s *kckState) httpAnswersNaming(code int, owner string) error {
	if s.httpCode != code {
		return fmt.Errorf("POST %s = %d %s, want %d", keys.RoutePattern, s.httpCode, s.httpBody, code)
	}
	if s.httpProb.Reason != string(keys.ReasonConflict) || !strings.Contains(s.httpProb.Detail, owner) {
		return fmt.Errorf("problem %+v: want %s naming %s", s.httpProb, keys.ReasonConflict, owner)
	}
	if stored := s.km.Get(context.Background(), kckPeers["guest"].p); len(stored) != 0 {
		return fmt.Errorf("guest's stored keymap = %v after the refusal, want empty", stored)
	}
	return nil
}

func (s *kckState) httpAnswers(code int) error {
	if s.httpCode != code {
		return fmt.Errorf("POST %s = %d %s, want %d", keys.RoutePattern, s.httpCode, s.httpBody, code)
	}
	return nil
}

func (s *kckState) chordsAre(id1, chord1, id2, chord2 string) error {
	for _, who := range []string{"owner", "guest"} {
		got := map[string]keys.Chord{}
		for _, b := range s.reg.Bindings(context.Background(), kckPeers[who].p) {
			got[b.ID] = b.Chord
		}
		if got[id1] != keys.Chord(chord1) || got[id2] != keys.Chord(chord2) {
			return fmt.Errorf("%s: %s = %q, %s = %q; want %s and %s", who, id1, got[id1], id2, got[id2], chord1, chord2)
		}
	}
	return nil
}

// ---- Keymap JSON pinned (TC-08g) ----

func (s *kckState) theDefaultRegistryLoaded() error {
	s.sh, s.routes = shell.New(shell.WithTabIDs(func() string { return "tab" })), kckRoutes()
	if err := s.apply("host", func(c *cordis.Context) error {
		if _, err := shell.Key.Provide(c, s.sh); err != nil {
			return err
		}
		// ui.shell declares its landmarks, shell.head among them, on mount.
		if err := s.sh.Declare(c, shell.Region{Name: shell.RegionHead, Kind: shell.List}); err != nil {
			return err
		}
		if _, err := web.Key.Provide(c, s.routes); err != nil {
			return err
		}
		_, err := prefs.Key.Provide(c, prefs.NewMemory(prefs.OnChange(func(string) { s.sh.Refresh() })))
		return err
	}); err != nil {
		return err
	}
	if err := s.apply(keys.Name, func(c *cordis.Context) error {
		u, err := c.Use(keys.Component, cordis.None{})
		if err != nil {
			return err
		}
		return u.Wait()
	}); err != nil {
		return err
	}
	var err error
	if s.reg, err = keys.Key.Get(s.root); err != nil {
		return err
	}
	if got := len(s.reg.Commands()); got != len(keys.Defaults) {
		return fmt.Errorf("the registry has %d commands, want the %d defaults", got, len(keys.Defaults))
	}
	return nil
}

// pageKeys renders a page for who and answers the text of the region id, unescaped.
func (s *kckState) pageKeys(who, id string) (string, error) {
	p := kckPeers[who].p
	var b strings.Builder
	if err := s.sh.Render(context.Background(), &b, ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}}, shell.Page{}); err != nil {
		return "", err
	}
	open := `<div id="` + strings.TrimPrefix(id, "#") + `" hidden>`
	_, rest, ok := strings.Cut(b.String(), open)
	inner, _, ok2 := strings.Cut(rest, "</div>")
	if !ok || !ok2 {
		return "", fmt.Errorf("no %s in the page:\n%s", id, b.String())
	}
	return html.UnescapeString(inner), nil
}

func (s *kckState) theShellRenders(id string) error {
	var err error
	s.ownerKeys, err = s.pageKeys("owner", id)
	return err
}

func (s *kckState) theJSONEquals(name string) error {
	want, err := os.ReadFile(filepath.Join(kckGoldens, name))
	if err != nil {
		return fmt.Errorf("read the committed golden: %w", err)
	}
	if got, w := s.ownerKeys+"\n", strings.ReplaceAll(string(want), "\r\n", "\n"); got != w {
		return fmt.Errorf("#ui-keys differs from %s:\n%s", name, golden.Diff(w, got))
	}
	var t struct {
		Version  int            `json:"version"`
		Commands []keys.Binding `json:"commands"`
	}
	if err := json.Unmarshal([]byte(s.ownerKeys), &t); err != nil {
		return fmt.Errorf("#ui-keys is not JSON: %w", err)
	}
	if t.Version != keys.TableVersion || len(t.Commands) != len(keys.Defaults) {
		return fmt.Errorf("#ui-keys = %+v, want version %d with the %d defaults", t, keys.TableVersion, len(keys.Defaults))
	}
	return nil
}

func (s *kckState) aRebindingRedrawsOnlyTheOwners(id, chord, region string) error {
	changed := s.sh.Changed()
	if err := s.reg.Rebind(context.Background(), kckPeers["owner"].p, id, chord); err != nil {
		return err
	}
	select {
	case <-changed:
	default:
		return fmt.Errorf("the rebinding did not refresh the shell")
	}
	after, err := s.pageKeys("owner", region)
	if err != nil {
		return err
	}
	if want := `"id":"` + id + `","scope":"global","chord":"` + chord + `"`; !strings.Contains(after, want) {
		return fmt.Errorf("owner's %s after the rebinding = %s, want %s", region, after, want)
	}
	g, err := s.pageKeys("guest", region)
	if err != nil {
		return err
	}
	if g != s.ownerKeys {
		return fmt.Errorf("guest's %s = %s, want the defaults %s", region, g, s.ownerKeys)
	}
	return nil
}

func InitializeScenario_dh_s_20_ui_shell_and_design_system_keyboard_commands_and_keymap(ctx *godog.ScenarioContext) {
	s := &kckState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^commands "([^"]+)" on "([^"]+)" in scope "([^"]+)" and "([^"]+)" on "([^"]+)" in scope "([^"]+)"$`, s.givenCommands)
	ctx.Step(`^"([^"]+)" is rebound to "([^"]+)"$`, s.isReboundTo)
	ctx.Step(`^the rebinding is refused naming "([^"]+)"$`, s.refusedNaming)
	ctx.Step(`^the rebinding is accepted$`, s.accepted)
	ctx.Step(`^the rebinding form over HTTP answers (\d+) naming "([^"]+)"$`, s.httpAnswersNaming)
	ctx.Step(`^the rebinding form over HTTP answers (\d+)$`, s.httpAnswers)
	ctx.Step(`^"([^"]+)" is on "([^"]+)" and "([^"]+)" is on "([^"]+)"$`, s.chordsAre)

	ctx.Step(`^the default registry loaded as ui\.keys in a shell$`, s.theDefaultRegistryLoaded)
	ctx.Step(`^the shell renders "([^"]+)"$`, s.theShellRenders)
	ctx.Step(`^the JSON equals "([^"]+)"$`, s.theJSONEquals)
	ctx.Step(`^a rebinding of "([^"]+)" to "([^"]+)" redraws only the owner's "([^"]+)"$`, s.aRebindingRedrawsOnlyTheOwners)
}

func TestE2E_dh_s_20_ui_shell_and_design_system_keyboard_commands_and_keymap(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "dh_s_20_ui_shell_and_design_system_keyboard_commands_and_keymap",
		ScenarioInitializer: InitializeScenario_dh_s_20_ui_shell_and_design_system_keyboard_commands_and_keymap,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_20_ui_shell_and_design_system_keyboard_commands_and_keymap.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
