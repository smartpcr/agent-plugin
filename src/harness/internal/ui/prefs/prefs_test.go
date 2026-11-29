package prefs_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

// Appearance is a closed set, refused by Validate outside it, as C2's will be.
type Appearance string

func (a Appearance) Validate() error {
	switch a {
	case "light", "dark", "system":
		return nil
	}
	return fmt.Errorf("appearance %q is not light, dark or system", string(a))
}

type layout struct {
	Width   int  `json:"width"`
	Compact bool `json:"compact"`
}

// logs records what a store reports.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) log(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logs) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.lines
	l.lines = nil
	return out
}

func openDB(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	return db
}

// rawPut writes a row the way another build, or a hand edit, would.
func rawPut(t *testing.T, db kv.DB, key, value string) {
	t.Helper()
	if err := db.WriteTx(bg, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(bg, `INSERT INTO kv (namespace, key, version, value, updated_at) VALUES (?, ?, 1, ?, 0)
			ON CONFLICT (namespace, key) DO UPDATE SET value = excluded.value`, prefs.Namespace, key, value)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

type handles struct {
	width      prefs.Pref[int]
	appearance prefs.Pref[Appearance]
	scroll     prefs.Keyed[int]
}

func declareAll(t *testing.T, s *prefs.Store) handles {
	t.Helper()
	return handles{
		width:      must(prefs.Define(s, "pane.nav.width", 240))(t),
		appearance: must(prefs.Define(s, "appearance", Appearance("system")))(t),
		scroll:     must(prefs.DefineKeyed(s, "scroll", 0))(t),
	}
}

// Preferences survive a store close and reopen, per principal; a stored value
// that is not a valid T reads the default and is reported once (TC-13s).
//
//dsh:test DH-T-UICORE-9
func TestPreferencesSurviveARestart(t *testing.T) {
	path := temphome.New(t).DB()
	p1, p2 := access.Principal{Kind: "peer", ID: "p1"}, access.Principal{Kind: "peer", ID: "p2"}

	db := openDB(t, path)
	s := must(prefs.Open(bg, db))(t)
	h := declareAll(t, s)
	if err := h.width.Set(bg, p1, 280); err != nil {
		t.Fatal(err)
	}
	if err := h.appearance.Set(bg, p1, "dark"); err != nil {
		t.Fatal(err)
	}
	if err := h.scroll.Set(bg, p1, "/w/a", 120); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := db.Close(bg); err != nil {
		t.Fatal(err)
	}

	var l logs
	db = openDB(t, path)
	s = must(prefs.Open(bg, db, prefs.WithLog(l.log)))(t)
	h = declareAll(t, s)
	if got := h.width.Get(bg, p1); got != 280 {
		t.Errorf("after reopen p1 pane.nav.width = %d, want 280", got)
	}
	if got := h.appearance.Get(bg, p1); got != "dark" {
		t.Errorf("after reopen p1 appearance = %q, want dark", got)
	}
	if got := h.scroll.Get(bg, p1, "/w/a"); got != 120 {
		t.Errorf("after reopen p1 scroll /w/a = %d, want 120", got)
	}
	if got := h.scroll.Get(bg, p1, "/w/b"); got != 0 {
		t.Errorf("p1 scroll /w/b = %d, want the default 0", got)
	}
	if w, a := h.width.Get(bg, p2), h.appearance.Get(bg, p2); w != 240 || a != "system" {
		t.Errorf("p2 reads %d %q, want the defaults 240 system", w, a)
	}
	if got := l.take(); len(got) != 0 {
		t.Errorf("valid rows were reported: %q", got)
	}
	s.Close()

	// Rows another build or a hand edit wrote: a string for an int, a value
	// Validate refuses.
	rawPut(t, db, prefs.RowKey(p1, "pane.nav.width", "", false), `"wide"`)
	rawPut(t, db, prefs.RowKey(p1, "appearance", "", false), `"neon"`)
	s = must(prefs.Open(bg, db, prefs.WithLog(l.log)))(t)
	h = declareAll(t, s)
	for range 2 {
		if got := h.width.Get(bg, p1); got != 240 {
			t.Errorf("a stored string for an int reads %d, want the default 240", got)
		}
		if got := h.appearance.Get(bg, p1); got != "system" {
			t.Errorf("a refused stored appearance reads %q, want the default system", got)
		}
	}
	got := l.take()
	if len(got) != 2 || !strings.Contains(got[0]+got[1], `"wide"`) || !strings.Contains(got[0]+got[1], `"neon"`) {
		t.Errorf("reports = %q, want one for each bad row", got)
	}
	if err := h.width.Set(bg, p1, 300); err != nil || h.width.Get(bg, p1) != 300 {
		t.Errorf("rewriting the bad row: %v, reads %d", err, h.width.Get(bg, p1))
	}
}

// A typed handle refuses a form value that is not a T, and the stored value is
// unchanged; a valid form value is stored (TC-09a).
//
//dsh:test DH-T-UICORE-9
func TestTypedHandlesRejectWrongTypes(t *testing.T) {
	s := prefs.NewMemory()
	who := access.OwnerPrincipal()
	collapsed := must(prefs.Define(s, "nav.collapsed", false))(t)
	if err := collapsed.Set(bg, who, true); err != nil {
		t.Fatal(err)
	}
	for _, form := range []url.Values{{"value": {"yes"}}, {"value": {""}}, {"value": {"true", "false"}}, {}} {
		if _, err := collapsed.Decode(form); !errors.Is(err, prefs.ErrInvalid) {
			t.Errorf("Decode(%v) = %v, want %s", form, err, prefs.ReasonInvalid)
		}
		if err := collapsed.SetForm(bg, who, form); !errors.Is(err, prefs.ErrInvalid) {
			t.Errorf("SetForm(%v) = %v, want %s", form, err, prefs.ReasonInvalid)
		}
		if !collapsed.Get(bg, who) {
			t.Errorf("a refused form %v changed the stored value", form)
		}
	}
	if err := collapsed.SetForm(bg, who, url.Values{"value": {"false"}, "_token": {"t"}}); err != nil || collapsed.Get(bg, who) {
		t.Errorf("SetForm(false) = %v, reads %v", err, collapsed.Get(bg, who))
	}
	if v, err := collapsed.Decode(url.Values{"value": {"on"}}); err != nil || !v {
		t.Errorf("a checkbox's on decodes %v %v, want true", v, err)
	}

	width := must(prefs.Define(s, "pane.nav.width", 240))(t)
	if v, err := width.Decode(url.Values{"value": {"280"}}); err != nil || v != 280 {
		t.Errorf("width 280 decodes %d %v", v, err)
	}
	if _, err := width.Decode(url.Values{"value": {"2.5"}}); !errors.Is(err, prefs.ErrInvalid) {
		t.Errorf("width 2.5 decodes %v, want %s", err, prefs.ReasonInvalid)
	}
	appearance := must(prefs.Define(s, "appearance", Appearance("system")))(t)
	if err := appearance.SetForm(bg, who, url.Values{"value": {"neon"}}); !errors.Is(err, prefs.ErrInvalid) || appearance.Get(bg, who) != "system" {
		t.Errorf("SetForm(neon) = %v, reads %q", err, appearance.Get(bg, who))
	}
	if err := appearance.Set(bg, who, "neon"); !errors.Is(err, prefs.ErrInvalid) {
		t.Errorf("Set(neon) = %v, want %s", err, prefs.ReasonInvalid)
	}
	pane := must(prefs.Define(s, "pane.layout", layout{Width: 240}))(t)
	if err := pane.SetForm(bg, who, url.Values{"value.width": {"320"}, "value.compact": {"on"}}); err != nil {
		t.Fatal(err)
	}
	if got := pane.Get(bg, who); got != (layout{Width: 320, Compact: true}) {
		t.Errorf("pane.layout = %+v", got)
	}
	if err := pane.SetForm(bg, who, url.Values{"value.width": {"x"}, "value.compact": {"on"}}); !errors.Is(err, prefs.ErrInvalid) {
		t.Errorf("a struct field of the wrong type: %v", err)
	}
	keyed := must(prefs.DefineKeyed(s, "scroll", 0))(t)
	if err := keyed.Set(bg, who, "", 5); !errors.Is(err, prefs.ErrInvalid) {
		t.Errorf("a keyed Set with no key = %v", err)
	}
}

// Declarations are checked: a malformed name, a second declaration of a name and
// an invalid default are refused; preferences are per principal and their rows
// cannot collide through the parts' text.
func TestDeclarationsAndRows(t *testing.T) {
	s := prefs.NewMemory()
	for _, name := range []string{"", "Nav", "nav..x", "nav/x", ".nav"} {
		if _, err := prefs.Define(s, name, 0); !errors.Is(err, prefs.ErrInvalid) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	must(prefs.Define(s, "density", "comfortable"))(t)
	if _, err := prefs.Define(s, "density", 1); !errors.Is(err, prefs.ErrInvalid) || !strings.Contains(err.Error(), "string") {
		t.Errorf("a second declaration: %v", err)
	}
	if _, err := prefs.Define(s, "appearance", Appearance("neon")); !errors.Is(err, prefs.ErrInvalid) {
		t.Errorf("an invalid default: %v", err)
	}
	if s.Declared("appearance") {
		t.Error("a refused declaration holds its name")
	}
	if r, ok := herr.ReasonOf(prefs.ErrUnknown); !ok || !r.Valid() || r.Domain() != "ui" || !prefs.ReasonInvalid.Valid() {
		t.Errorf("reasons are malformed: %q", r)
	}

	keymap := must(prefs.Define(s, "keymap", map[string]string{"nav.focus": "Ctrl+K"}))(t)
	a, b := access.Principal{Kind: "peer", ID: "a/b"}, access.Principal{Kind: "peer", ID: "a"}
	if err := keymap.Set(bg, a, map[string]string{"nav.focus": "Ctrl+J"}); err != nil {
		t.Fatal(err)
	}
	if got := keymap.Get(bg, b); got["nav.focus"] != "Ctrl+K" {
		t.Errorf("principal a reads a/b's keymap: %v", got)
	}
	got := keymap.Get(bg, b)
	got["nav.focus"] = "changed"
	if again := keymap.Get(bg, b); again["nav.focus"] != "Ctrl+K" || keymap.Default["nav.focus"] != "Ctrl+K" {
		t.Errorf("mutating a returned default changed it: %v %v", again, keymap.Default)
	}
	if r1, r2 := prefs.RowKey(a, "x", "", false), prefs.RowKey(b, "b/x", "", false); r1 == r2 {
		t.Errorf("rows collide: %q", r1)
	}
	var zero prefs.Pref[int]
	if err := zero.Set(bg, a, 1); !errors.Is(err, prefs.ErrUnknown) || zero.Get(bg, a) != 0 {
		t.Errorf("the zero Pref: %v", err)
	}
}

// ui.prefs opens the store over storage.db; a declaration ends with its owner,
// and every change refreshes the shell, whose source redraws on Changed.
func TestComponentRefreshesTheShellAndFollowsOwners(t *testing.T) {
	root, sh := testkit.Tree(t), shell.New()
	db := openDB(t, temphome.New(t).DB())
	if _, err := kv.DBKey.Provide(root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	if _, err := shell.Key.Provide(root, sh); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Key.Provide(root, web.New(web.Config{}, web.Options{})); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(prefs.Component, cordis.None{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	load := func(name string, out *prefs.Pref[bool]) *cordis.Fiber {
		t.Helper()
		f, err := root.Apply(name, func(c *cordis.Context) error {
			var err error
			*out, err = prefs.Declare(c, "nav.collapsed", false)
			return err
		}, prefs.Key.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatal(err)
		}
		return f
	}
	var first, second prefs.Pref[bool]
	owner := load("owner", &first)
	who := access.OwnerPrincipal()
	before, changed := sh.Epoch(), sh.Changed()
	if err := first.Set(bg, who, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("a stored change did not refresh the shell")
	}
	if sh.Epoch() <= before {
		t.Errorf("epoch %d did not move past %d", sh.Epoch(), before)
	}

	owner.Dispose()
	if err := first.Set(bg, who, false); !errors.Is(err, prefs.ErrUnknown) {
		t.Errorf("Set after the owner unloaded = %v, want %s", err, prefs.ReasonUnknown)
	}
	load("again", &second)
	if !second.Get(bg, who) {
		t.Error("the stored value did not outlive its declaration")
	}
	if err := first.Set(bg, who, false); !errors.Is(err, prefs.ErrUnknown) {
		t.Errorf("the ended handle wrote over the redeclared name: %v", err)
	}
}
