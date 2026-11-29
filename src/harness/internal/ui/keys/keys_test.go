package keys_test

import (
	"bytes"
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

// registry is a registry over a memory store, with cmds added.
func registry(t *testing.T, cmds ...keys.Command) (*keys.Registry, prefs.Pref[keys.Keymap]) {
	t.Helper()
	km, err := prefs.Define(prefs.NewMemory(), keys.KeymapPref, keys.Keymap{})
	if err != nil {
		t.Fatal(err)
	}
	r := keys.New(km)
	for _, c := range cmds {
		if _, err := r.Add(c); err != nil {
			t.Fatalf("Add(%s): %v", c.ID, err)
		}
	}
	return r, km
}

func chordOf(t *testing.T, r *keys.Registry, who access.Principal, id string) keys.Chord {
	t.Helper()
	for _, b := range r.Bindings(bg, who) {
		if b.ID == id {
			return b.Chord
		}
	}
	t.Fatalf("no binding for %s", id)
	return ""
}

// Rebinding composer.send to nav.focus's chord is refused, naming nav.focus,
// when both are in one scope, by Rebind and by the form action, and the stored
// keymap is unchanged; in a different scope the same rebinding is accepted.
//
//dsh:test DH-T-UICORE-10
func TestConflictingChordRefused(t *testing.T) {
	who := access.OwnerPrincipal()
	t.Run("same scope", func(t *testing.T) {
		r, km := registry(t,
			keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
			keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal})
		err := r.Rebind(bg, who, "composer.send", "Ctrl+K")
		var ce *keys.ConflictError
		if !errors.As(err, &ce) || ce.Owner != "nav.focus" || ce.Command != "composer.send" || ce.Chord != "Ctrl+K" {
			t.Fatalf("Rebind = %v, want a conflict naming nav.focus", err)
		}
		if !errors.Is(err, keys.ErrConflict) || herr.Kind(err) != keys.ReasonConflict || !strings.Contains(err.Error(), "nav.focus") {
			t.Errorf("Rebind error %v: want %s naming nav.focus", err, keys.ReasonConflict)
		}
		form := url.Values{keys.FieldCommand: {"composer.send"}, keys.FieldChord: {"ctrl+k"}, "_token": {"t"}}
		if err := r.RebindForm(bg, who, form); !errors.As(err, &ce) || ce.Owner != "nav.focus" {
			t.Errorf("RebindForm = %v, want a conflict naming nav.focus", err)
		}
		if got := chordOf(t, r, who, "composer.send"); got != "Ctrl+Enter" {
			t.Errorf("composer.send = %s after the refusals, want Ctrl+Enter", got)
		}
		if stored := km.Get(bg, who); len(stored) != 0 {
			t.Errorf("stored keymap = %v after the refusals, want empty", stored)
		}
	})
	t.Run("different scope", func(t *testing.T) {
		r, _ := registry(t,
			keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
			keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: "composer"})
		form := url.Values{keys.FieldCommand: {"composer.send"}, keys.FieldChord: {"Ctrl+K"}}
		if err := r.RebindForm(bg, who, form); err != nil {
			t.Fatalf("RebindForm = %v, want accepted", err)
		}
		if a, b := chordOf(t, r, who, "composer.send"), chordOf(t, r, who, "nav.focus"); a != "Ctrl+K" || b != "Ctrl+K" {
			t.Errorf("composer.send = %s, nav.focus = %s; want Ctrl+K for both", a, b)
		}
	})
}

func TestParseChord(t *testing.T) {
	for in, want := range map[string]keys.Chord{
		"ctrl+k": "Ctrl+K", "Shift+Ctrl+Enter": "Ctrl+Shift+Enter", "cmd+/": "Meta+/", "Control+Option+1": "Ctrl+Alt+1",
		"esc": "Escape", " Alt + ArrowUp ": "Alt+ArrowUp", "Enter": "Enter", "shift+enter": "Shift+Enter",
	} {
		if got, err := keys.ParseChord(in); err != nil || got != want {
			t.Errorf("ParseChord(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "Ctrl+", "+", "Ctrl+Ctrl+K", "Hyper+K", "Ctrl+KK", "Ctrl++",
		"Ctrl+T", "ctrl+w", "Tab", "shift+tab", "Cmd+Q", "Alt+F4"} {
		if got, err := keys.ParseChord(in); !errors.Is(err, keys.ErrInvalid) {
			t.Errorf("ParseChord(%q) = %q, %v; want %s", in, got, err, keys.ReasonInvalid)
		}
	}
}

// Registration refuses a malformed command, a second id and a default another
// command of the scope has (naming it); removing a command frees its chord.
func TestRegistrationChecks(t *testing.T) {
	r, _ := registry(t)
	remove, err := r.Add(keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "ctrl+k", Scope: keys.ScopeGlobal})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Commands(); len(got) != 1 || got[0].Default != "Ctrl+K" {
		t.Errorf("Commands = %v, want nav.focus on Ctrl+K", got)
	}
	for _, c := range []keys.Command{
		{ID: "Nav", Label: msg.KeysNavFocus, Scope: keys.ScopeGlobal},
		{ID: "nav.other", Label: msg.KeysNavFocus, Scope: "Bad Scope"},
		{ID: "nav.other", Label: "keys.not-in-the-catalogue", Scope: keys.ScopeGlobal},
		{ID: "nav.other", Label: msg.KeysNavFocus, Default: "Ctrl+W", Scope: keys.ScopeGlobal},
	} {
		if _, err := r.Add(c); !errors.Is(err, keys.ErrInvalid) {
			t.Errorf("Add(%+v) = %v, want %s", c, err, keys.ReasonInvalid)
		}
	}
	if _, err := r.Add(keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Scope: "composer"}); !errors.Is(err, keys.ErrConflict) {
		t.Errorf("a second nav.focus = %v, want %s", err, keys.ReasonConflict)
	}
	_, err = r.Add(keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+K", Scope: keys.ScopeGlobal})
	var ce *keys.ConflictError
	if !errors.As(err, &ce) || ce.Owner != "nav.focus" {
		t.Errorf("an overlapping default = %v, want a conflict naming nav.focus", err)
	}
	if _, err := r.Add(keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+K", Scope: "composer"}); err != nil {
		t.Errorf("the same default in another scope = %v, want accepted", err)
	}
	remove()
	remove()
	if _, err := r.Add(keys.Command{ID: "nav.other", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal}); err != nil {
		t.Errorf("Ctrl+K after nav.focus was removed = %v, want accepted", err)
	}
}

// Rebindings are per principal; moving a command off its chord frees it for
// another command of the scope (whatever their id order); rebinding to the
// default, Reset and an empty form chord drop the rebinding.
func TestKeymapPerPrincipal(t *testing.T) {
	r, km := registry(t,
		keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
		keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal})
	owner, guest := access.OwnerPrincipal(), access.Principal{Kind: "guest", ID: "g1"}
	if err := r.Rebind(bg, owner, "nav.focus", "Ctrl+J"); err != nil {
		t.Fatal(err)
	}
	if err := r.Rebind(bg, owner, "composer.send", "Ctrl+K"); err != nil {
		t.Fatalf("Ctrl+K freed by nav.focus's move = %v, want accepted", err)
	}
	if a, b := chordOf(t, r, owner, "composer.send"), chordOf(t, r, owner, "nav.focus"); a != "Ctrl+K" || b != "Ctrl+J" {
		t.Errorf("owner: composer.send = %s, nav.focus = %s; want Ctrl+K, Ctrl+J", a, b)
	}
	if a, b := chordOf(t, r, guest, "composer.send"), chordOf(t, r, guest, "nav.focus"); a != "Ctrl+Enter" || b != "Ctrl+K" {
		t.Errorf("guest: composer.send = %s, nav.focus = %s; want the defaults", a, b)
	}
	if err := r.Rebind(bg, guest, "composer.send", "Ctrl+K"); !errors.Is(err, keys.ErrConflict) {
		t.Errorf("guest's Ctrl+K = %v, want %s: the owner's keymap is not the guest's", err, keys.ReasonConflict)
	}
	if err := r.Rebind(bg, owner, "nav.focus", "Ctrl+K"); !errors.Is(err, keys.ErrConflict) {
		t.Errorf("nav.focus back to Ctrl+K while composer.send has it = %v, want %s", err, keys.ReasonConflict)
	}
	if err := r.RebindForm(bg, owner, url.Values{keys.FieldCommand: {"composer.send"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Rebind(bg, owner, "nav.focus", "Ctrl+K"); err != nil {
		t.Fatal(err)
	}
	if err := r.Reset(bg, owner, "composer.send"); err != nil {
		t.Fatal(err)
	}
	if stored := km.Get(bg, owner); len(stored) != 0 {
		t.Errorf("stored keymap = %v, want empty: every command is back on its default", stored)
	}
	for _, c := range []struct {
		form url.Values
		want error
	}{
		{url.Values{keys.FieldCommand: {"nav.missing"}, keys.FieldChord: {"Ctrl+M"}}, keys.ErrUnknown},
		{url.Values{keys.FieldChord: {"Ctrl+M"}}, keys.ErrInvalid},
		{url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+Nope"}}, keys.ErrInvalid},
		{url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+T"}}, keys.ErrInvalid},
	} {
		if err := r.RebindForm(bg, owner, c.form); !errors.Is(err, c.want) {
			t.Errorf("RebindForm(%v) = %v, want %v", c.form, err, c.want)
		}
	}
	if err := keys.New(prefs.Pref[keys.Keymap]{}).Rebind(bg, owner, "nav.focus", "Ctrl+J"); err == nil {
		t.Error("a registry without a keymap preference stored a rebinding")
	}
}

// Rebindings that swap or rotate chords of one scope resolve as stored, however
// they were reached: each request passes the holder check, and every later read
// (Bindings, the JSON) shows the stored chords, not the defaults.
func TestSwapsAndCyclesResolveAsStored(t *testing.T) {
	who := access.OwnerPrincipal()
	t.Run("swap", func(t *testing.T) {
		r, km := registry(t,
			keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
			keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal})
		for _, s := range [][2]string{{"nav.focus", "Ctrl+J"}, {"composer.send", "Ctrl+K"}, {"nav.focus", "Ctrl+Enter"}} {
			if err := r.Rebind(bg, who, s[0], s[1]); err != nil {
				t.Fatalf("Rebind(%s, %s) = %v", s[0], s[1], err)
			}
		}
		for range 2 {
			if a, b := chordOf(t, r, who, "nav.focus"), chordOf(t, r, who, "composer.send"); a != "Ctrl+Enter" || b != "Ctrl+K" {
				t.Fatalf("nav.focus = %s, composer.send = %s; want the swap Ctrl+Enter, Ctrl+K", a, b)
			}
		}
		raw, err := r.JSON(bg, who)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"id":"nav.focus","scope":"global","chord":"Ctrl+Enter"`, `"id":"composer.send","scope":"global","chord":"Ctrl+K"`} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("JSON = %s, want %s", raw, want)
			}
		}
		if stored := km.Get(bg, who); len(stored) != 2 || stored["nav.focus"] != "Ctrl+Enter" || stored["composer.send"] != "Ctrl+K" {
			t.Errorf("stored keymap = %v, want both rebindings", stored)
		}
		if err := r.Rebind(bg, who, "composer.send", "Ctrl+J"); err != nil {
			t.Errorf("Ctrl+J, free after the swap = %v, want accepted", err)
		}
	})
	t.Run("rotation of three", func(t *testing.T) {
		r, _ := registry(t,
			keys.Command{ID: "nav.a", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
			keys.Command{ID: "nav.b", Label: msg.KeysNavFocus, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal},
			keys.Command{ID: "nav.c", Label: msg.KeysNavFocus, Default: "Ctrl+L", Scope: keys.ScopeGlobal})
		for _, s := range [][2]string{{"nav.a", "Ctrl+J"}, {"nav.c", "Ctrl+K"}, {"nav.b", "Ctrl+L"}, {"nav.a", "Ctrl+Enter"}} {
			if err := r.Rebind(bg, who, s[0], s[1]); err != nil {
				t.Fatalf("Rebind(%s, %s) = %v", s[0], s[1], err)
			}
		}
		for id, want := range map[string]keys.Chord{"nav.a": "Ctrl+Enter", "nav.b": "Ctrl+L", "nav.c": "Ctrl+K"} {
			if got := chordOf(t, r, who, id); got != want {
				t.Errorf("%s = %s, want %s", id, got, want)
			}
		}
	})
}

// Resetting a command whose default another command of the scope was rebound
// onto is refused naming that command, by Reset and by the form's empty chord,
// and the stored keymap is unchanged; once the holder moves off, it succeeds.
func TestResetOntoAHeldDefaultRefused(t *testing.T) {
	who := access.OwnerPrincipal()
	r, km := registry(t,
		keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
		keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal})
	for _, s := range [][2]string{{"nav.focus", "Ctrl+J"}, {"composer.send", "Ctrl+K"}} {
		if err := r.Rebind(bg, who, s[0], s[1]); err != nil {
			t.Fatal(err)
		}
	}
	var ce *keys.ConflictError
	if err := r.Reset(bg, who, "nav.focus"); !errors.As(err, &ce) || ce.Owner != "composer.send" || ce.Chord != "Ctrl+K" {
		t.Errorf("Reset(nav.focus) = %v, want a conflict naming composer.send", err)
	}
	if err := r.RebindForm(bg, who, url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {""}}); !errors.As(err, &ce) || ce.Owner != "composer.send" {
		t.Errorf("the empty-chord form = %v, want a conflict naming composer.send", err)
	}
	if stored := km.Get(bg, who); len(stored) != 2 || stored["nav.focus"] != "Ctrl+J" || stored["composer.send"] != "Ctrl+K" {
		t.Errorf("stored keymap = %v after the refused resets, want both rebindings", stored)
	}
	if a, b := chordOf(t, r, who, "nav.focus"), chordOf(t, r, who, "composer.send"); a != "Ctrl+J" || b != "Ctrl+K" {
		t.Errorf("nav.focus = %s, composer.send = %s; want Ctrl+J, Ctrl+K", a, b)
	}
	if err := r.Reset(bg, who, "composer.send"); err != nil {
		t.Fatal(err)
	}
	if err := r.Reset(bg, who, "nav.focus"); err != nil {
		t.Errorf("Reset(nav.focus) once Ctrl+K is free = %v, want accepted", err)
	}
	if stored := km.Get(bg, who); len(stored) != 0 {
		t.Errorf("stored keymap = %v, want empty", stored)
	}
}

// A stored rebinding whose chord a later command of the scope takes by default
// is skipped: the scope never has one chord twice.
func TestStaleRebindingIsSkipped(t *testing.T) {
	r, _ := registry(t, keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal})
	who := access.OwnerPrincipal()
	if err := r.Rebind(bg, who, "nav.focus", "Ctrl+J"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Add(keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+J", Scope: keys.ScopeGlobal}); err != nil {
		t.Fatal(err)
	}
	if a, b := chordOf(t, r, who, "nav.focus"), chordOf(t, r, who, "composer.send"); a != "Ctrl+K" || b != "Ctrl+J" {
		t.Errorf("nav.focus = %s, composer.send = %s; want Ctrl+K, Ctrl+J", a, b)
	}
}

// Two rebindings racing for one chord of a scope: exactly one wins.
func TestConcurrentRebindingsCannotShareAChord(t *testing.T) {
	for range 50 {
		r, _ := registry(t,
			keys.Command{ID: "nav.focus", Label: msg.KeysNavFocus, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
			keys.Command{ID: "composer.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal})
		who := access.OwnerPrincipal()
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, id := range []string{"nav.focus", "composer.send"} {
			wg.Go(func() { errs[i] = r.Rebind(bg, who, id, "Ctrl+M") })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("both or neither rebinding won: %v, %v", errs[0], errs[1])
		}
		if a, b := chordOf(t, r, who, "nav.focus"), chordOf(t, r, who, "composer.send"); a == b {
			t.Fatalf("both commands are on %s", a)
		}
	}
}

// pageKeys is the text of #ui-keys in a rendered page, unescaped.
func pageKeys(t *testing.T, page string) string {
	t.Helper()
	const open = `<div id="ui-keys" hidden>`
	_, rest, ok := strings.Cut(page, open)
	inner, _, ok2 := strings.Cut(rest, "</div>")
	if !ok || !ok2 {
		t.Fatalf("no #ui-keys in the page:\n%s", page)
	}
	return html.UnescapeString(inner)
}

// mounted is ui.keys composed over ui.prefs, ui.shell and a host.web table whose
// every request comes from the peer its X-Peer header names (peers).
type mounted struct {
	sh     shell.Shell
	routes *web.Routes
	reg    *keys.Registry
}

// peer is a signed-in listener peer with a form token.
type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.Kind + ":" + p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return bg }
func (p peer) FormToken() string           { return "form-" + p.ID() }

var peers = map[string]peer{"owner": {access.OwnerPrincipal()}, "guest": {access.Principal{Kind: "guest", ID: "g1"}}}

func mount(t *testing.T) mounted {
	t.Helper()
	root, sh := testkit.Tree(t), shell.New(shell.WithTabIDs(func() string { return "tab" }))
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" },
		Peer: func(req *http.Request) (listen.Peer, bool) {
			p, ok := peers[req.Header.Get("X-Peer")]
			return p, ok
		}})
	if _, err := shell.Key.Provide(root, sh); err != nil {
		t.Fatal(err)
	}
	// ui.shell declares its landmarks, shell.head among them, on mount.
	if err := sh.Declare(root, shell.Region{Name: shell.RegionHead, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Key.Provide(root, routes); err != nil {
		t.Fatal(err)
	}
	if _, err := prefs.Key.Provide(root, prefs.NewMemory(prefs.OnChange(func(string) { sh.Refresh() }))); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(keys.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	r, err := keys.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	return mounted{sh: sh, routes: routes, reg: r}
}

// The default registry, composed as ui.keys over ui.prefs and ui.shell, fills
// the page's #ui-keys with the table pinned in keys.golden; a rebinding redraws
// the shell and changes only the principal's table.
//
//dsh:test DH-T-UICORE-10
func TestKeymapJSONPinned(t *testing.T) {
	m := mount(t)
	sh, r := m.sh, m.reg
	owner := access.OwnerPrincipal()
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: owner.Kind, ID: owner.ID}}
	render := func() string {
		t.Helper()
		var b bytes.Buffer
		if err := sh.Render(bg, &b, rq, shell.Page{}); err != nil {
			t.Fatal(err)
		}
		return pageKeys(t, b.String())
	}
	got := render()
	golden.Assert(t, "keys", got+"\n")

	changed := sh.Changed()
	if err := r.Rebind(bg, owner, "nav.focus", "Ctrl+J"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Error("a rebinding did not refresh the shell")
	}
	if after := render(); !strings.Contains(after, `"id":"nav.focus","scope":"global","chord":"Ctrl+J"`) {
		t.Errorf("#ui-keys after the rebinding = %s, want nav.focus on Ctrl+J", after)
	}
	guest := ui.Req{Lang: "en", Principal: ui.Principal{Kind: "guest", ID: "g1"}}
	var b bytes.Buffer
	if err := sh.Render(bg, &b, guest, shell.Page{}); err != nil {
		t.Fatal(err)
	}
	if g := pageKeys(t, b.String()); g != got {
		t.Errorf("the guest's #ui-keys = %s, want the defaults %s", g, got)
	}
}
