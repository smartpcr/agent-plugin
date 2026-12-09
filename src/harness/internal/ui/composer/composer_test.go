package composer_test

import (
	"context"
	"errors"
	"html/template"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/modelpicker"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var bg = context.Background()

var (
	owner = access.Principal{Kind: "owner", ID: "me"}
	guest = access.Principal{Kind: "peer", ID: "p1"}
)

const sid = session.ID("s1")

func openDB(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	return db
}

// A save that read revision 3 after another tab saved at 3 is refused with
// that tab's text, and the row keeps it (TC-13s), across a reopen of storage.db.
func TestStaleDraftRefused(t *testing.T) {
	path := temphome.New(t).DB()
	db := openDB(t, path)
	s, err := composer.Open(bg, db)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(bg, owner, sid)
	if err != nil || d.Rev != 1 {
		t.Fatalf("open: %+v %v, want rev 1", d, err)
	}
	for rev := uint64(1); rev < 3; rev++ {
		if d, err = s.Save(bg, owner, sid, "draft", rev, d.RequestID); err != nil {
			t.Fatal(err)
		}
	}
	if d.Rev != 3 {
		t.Fatalf("draft at rev %d, want 3", d.Rev)
	}
	a, err := s.Save(bg, owner, sid, "from tab A", 3, d.RequestID)
	if err != nil || a.Rev != 4 {
		t.Fatalf("tab A: %+v %v, want rev 4", a, err)
	}
	// Tab B saves through its own handle on the database, as another process would.
	other, err := composer.Open(bg, db)
	if err != nil {
		t.Fatal(err)
	}
	_, err = other.Save(bg, owner, sid, "from tab B", 3, "")
	var stale *composer.StaleError
	if !errors.As(err, &stale) || !errors.Is(err, composer.ErrStale) || stale.Draft.Text != "from tab A" || stale.Draft.Rev != 4 {
		t.Fatalf("tab B: %v, want stale carrying tab A's text at rev 4", err)
	}
	if err := db.Close(bg); err != nil {
		t.Fatal(err)
	}
	s, err = composer.Open(bg, openDB(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(bg, owner, sid); err != nil || got.Text != "from tab A" || got.Rev != 4 || got.RequestID != a.RequestID {
		t.Fatalf("stored after reopen: %+v %v, want tab A's draft", got, err)
	}
}

// Each fresh draft mints its own request id, and a reloaded draft keeps it
// (TC-13a); drafts are per principal and session; Clear empties only the draft
// whose id and revision were sent, and the next draft mints a new id at a
// later revision.
func TestRequestIDMintedPerDraft(t *testing.T) {
	s := composer.NewMemory()
	a, err := s.Get(bg, owner, sid)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Get(bg, guest, sid)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Get(bg, owner, "s2")
	if err != nil {
		t.Fatal(err)
	}
	if a.RequestID == "" || a.RequestID == b.RequestID || a.RequestID == c.RequestID || b.RequestID == c.RequestID {
		t.Fatalf("request ids %q %q %q, want three distinct", a.RequestID, b.RequestID, c.RequestID)
	}
	if again, _ := s.Get(bg, owner, sid); again.RequestID != a.RequestID {
		t.Fatalf("reloaded id %q, want %q", again.RequestID, a.RequestID)
	}
	hi, err := s.Save(bg, owner, sid, "hi", a.Rev, a.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Clear(bg, owner, sid, "another-id", hi.Rev); ok || err != nil {
		t.Fatalf("Clear with another id = %v %v, want the draft kept", ok, err)
	}
	if ok, err := s.Clear(bg, owner, sid, a.RequestID, hi.Rev); !ok || err != nil {
		t.Fatalf("Clear = %v %v, want the draft emptied", ok, err)
	}
	if _, err := s.Save(bg, owner, sid, "late", hi.Rev, ""); !errors.Is(err, composer.ErrStale) {
		t.Fatalf("save over a sent draft = %v, want stale", err)
	}
	next, _ := s.Get(bg, owner, sid)
	if next.RequestID == a.RequestID || next.Text != "" || next.Rev <= hi.Rev {
		t.Fatalf("after the send %+v, want a new empty draft past rev %d", next, hi.Rev)
	}
}

// A send read at an older revision than another tab's later save keeps that
// tab's text, under a new request id, through the send's acceptance and its
// duplicate retry; the newer draft's own send then empties it.
func TestNewerEditsSurviveAnOlderSend(t *testing.T) {
	s := composer.NewMemory()
	h := composer.Hook{S: s}
	d, _ := s.Get(bg, owner, sid)
	a, err := s.Save(bg, owner, sid, "tab A sends this", d.Rev, d.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Save(bg, owner, sid, "tab B wrote this later", a.Rev, a.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Attached(bg, owner, sid, "att-b", "b.txt"); err != nil {
		t.Fatal(err)
	}
	for _, try := range []string{"accepted", "duplicate retry"} {
		if err := h.Sent(bg, owner, sid, a.RequestID, a.Rev); err != nil {
			t.Fatal(err)
		}
		got, _ := s.Get(bg, owner, sid)
		if got.Text != b.Text || len(got.Attachments) != 1 || got.RequestID == a.RequestID || got.Rev <= b.Rev {
			t.Fatalf("after A's send (%s): %+v, want B's text and upload under a new request id", try, got)
		}
	}
	got, _ := s.Get(bg, owner, sid)
	if err := h.Sent(bg, owner, sid, got.RequestID, got.Rev); err != nil {
		t.Fatal(err)
	}
	if after, _ := s.Get(bg, owner, sid); after.Text != "" || after.Attachments != nil || after.RequestID == got.RequestID {
		t.Fatalf("after B's send: %+v, want an empty draft with a new request id", after)
	}
}

// Revisions never repeat across drafts: once a draft is sent, a tab still
// holding it is refused (409) at its old revision even after the next draft
// is opened and saved, and at any revision while it names the sent request id.
func TestOldTabCannotWriteIntoTheNextDraft(t *testing.T) {
	s := composer.NewMemory()
	d, _ := s.Get(bg, owner, sid)
	sent, err := s.Save(bg, owner, sid, "sent", d.Rev, d.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Clear(bg, owner, sid, sent.RequestID, sent.Rev); !ok || err != nil {
		t.Fatalf("Clear = %v %v", ok, err)
	}
	next, _ := s.Get(bg, owner, sid)
	saved, err := s.Save(bg, owner, sid, "the next message", next.Rev, next.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []uint64{d.Rev, sent.Rev, saved.Rev} {
		_, err := s.Save(bg, owner, sid, "old tab", rev, sent.RequestID)
		var stale *composer.StaleError
		if !errors.As(err, &stale) || stale.Draft.Text != "the next message" {
			t.Fatalf("old tab's save at rev %d = %v, want 409 carrying the next draft", rev, err)
		}
	}
	if got, _ := s.Get(bg, owner, sid); got.Text != "the next message" || got.Rev != saved.Rev {
		t.Fatalf("stored %+v, want the next draft untouched", got)
	}
}

// Attachments are listed on the draft by reference, once each.
func TestAttachmentsListedByReference(t *testing.T) {
	s := composer.NewMemory()
	h := composer.Hook{S: s}
	for _, ref := range []string{"att-1", "att-2", "att-1"} {
		if err := h.Attached(bg, owner, sid, ref, ref+".txt"); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := s.Get(bg, owner, sid)
	if len(d.Attachments) != 2 || d.Attachments[0].Ref != "att-1" || d.Attachments[1].Ref != "att-2" {
		t.Fatalf("attachments %+v, want att-1 and att-2", d.Attachments)
	}
	if d, _ = s.Detach(bg, owner, sid, "att-1", d.Rev); len(d.Attachments) != 1 || d.Attachments[0].Ref != "att-2" {
		t.Fatalf("after detach %+v, want att-2", d.Attachments)
	}
}

// Taking an attachment's chip out of the text takes it off the draft in the
// same save, so a reload lists it no more; what the draft lists is staged for
// a send only at the draft's own request id and revision.
//
//dsh:test DH-T-UICHAT-2
func TestChipRemovalDetachesOnSave(t *testing.T) {
	s := composer.NewMemory()
	h := composer.Hook{S: s}
	for _, ref := range []string{"file:a", "file:b"} {
		if err := h.Attached(bg, owner, sid, ref, ref); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := s.Get(bg, owner, sid)
	d, err := s.Save(bg, owner, sid, "only [b](dsh-attachment:file:b)", d.Rev, d.RequestID, "file:a")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(bg, owner, sid); len(got.Attachments) != 1 || got.Attachments[0].Ref != "file:b" || got.Rev != d.Rev {
		t.Fatalf("after the save %+v, want file:b alone at rev %d", got, d.Rev)
	}
	staged, err := h.Staged(bg, owner, sid, d.RequestID, d.Rev)
	if err != nil || len(staged) != 1 || staged[0].Ref != "file:b" {
		t.Fatalf("staged %+v, %v; want file:b", staged, err)
	}
	if staged, _ := h.Staged(bg, owner, sid, d.RequestID, d.Rev-1); len(staged) != 0 {
		t.Fatalf("staged at an older revision: %+v", staged)
	}
}

// The composer is plain forms that work without script (TC-08g): a multipart
// form to /sessions/{sid}/prompt with _token and the draft's request id and,
// while a turn runs, the waiting message and a cancel form.
func TestComposerGoldens(t *testing.T) {
	draft := composer.Draft{Session: sid, Text: "half-written <b>", RequestID: "r1", Rev: 3,
		Attachments: []composer.Attachment{{Ref: "att-1", Name: "notes.txt"}}}
	for _, lang := range ui.Langs {
		for _, c := range []struct {
			name string
			form composer.Form
		}{
			{"idle", composer.Form{Session: sid, Token: "tok", Draft: draft, ContinueID: "c1"}},
			{"running", composer.Form{Session: sid, Token: "tok", Draft: composer.Draft{Session: sid, RequestID: "r2", Rev: 1},
				Running: true, Waiting: "explain <this>"}},
		} {
			out, err := composer.HTML(ui.Req{Lang: lang}, c.form)
			if err != nil {
				t.Fatalf("%s %s: %v", c.name, lang, err)
			}
			html := out.String()
			if err := kit.Lint(html); err != nil {
				t.Errorf("%s %s: %v", c.name, lang, err)
			}
			for _, want := range []string{`action="/sessions/s1/prompt" enctype="multipart/form-data"`, `name="_token" value="tok"`, `data-key-scope="composer"`} {
				if !strings.Contains(html, want) {
					t.Errorf("%s %s: no %s", c.name, lang, want)
				}
			}
			if strings.Contains(html, "<script") || strings.Contains(html, "<this>") || strings.Contains(html, "<b>") {
				t.Errorf("%s %s: script or unescaped text in %s", c.name, lang, html)
			}
			if running := strings.Contains(html, `action="/sessions/s1/cancel"`); running != c.form.Running {
				t.Errorf("%s %s: cancel form drawn = %v", c.name, lang, running)
			}
			golden.Assert(t, c.name+"-"+lang, html+"\n")
		}
	}
}

type unreadable struct{}

func (unreadable) OpenRead(context.Context, session.ID) (session.ReadSession, func(), error) {
	return nil, nil, errors.New("unreadable")
}

// A page draws the model picker in composer.controls, so it asks for nothing
// once loaded (DH-ADR-WEBAPP-7); a picker that cannot be drawn is loaded.
func TestComposerDrawsTheModelPickerInPlace(t *testing.T) {
	cat, err := llm.NewCatalogue("m1", llm.Entry{ID: "m1", Route: "r", Model: "m1", Wire: llm.WireAnthropic, DisplayName: "Model One", ContextWindow: 1000})
	if err != nil {
		t.Fatal(err)
	}
	d := modelpicker.Deps{Catalogue: func() (*llm.Catalogue, bool) { return cat, true }}
	env := ui.Req{Lang: ui.Langs[0]}
	f := composer.Form{Session: sid, Token: "tok"}
	f.Controls = composer.Picker(d)(context.Background(), env, sid, "tok")
	out, err := composer.HTML(env, f)
	if err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if strings.Contains(html, `hx-trigger="load"`) || !strings.Contains(html, `id="model-picker"`) || !strings.Contains(html, "Model One") {
		t.Errorf("picker not drawn in place: %s", html)
	}
	fail := composer.Picker(modelpicker.Deps{Sessions: func() (modelpicker.Reader, bool) { return unreadable{}, true }})
	if h := fail(context.Background(), env, sid, "tok"); !h.IsZero() {
		t.Errorf("unreadable selection drawn: %s", h)
	}
	f.Controls = ui.SafeHTML{}
	out, err = composer.HTML(env, f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `hx-get="/sessions/s1/model" hx-trigger="load"`) {
		t.Errorf("no picker load without controls: %s", out)
	}
}

var laterView = ui.Register[string]("composer.test.later", template.Must(ui.Template("composer.test").Parse(
	`{{define "composer.test.later"}}<span class="later-control" data-session="{{.}}"></span>{{end}}`)))

// composer.controls is a List region the composer declares (P-35): the model
// picker is its entry at Order 10 and another component's control is drawn
// after it, for the composer's session; a picker that cannot be drawn is left
// to load in its place, ahead of the other controls.
//
//dsh:test DH-T-UICHAT-1
func TestComposerControlsRegion(t *testing.T) {
	cat, err := llm.NewCatalogue("m1", llm.Entry{ID: "m1", Route: "r", Model: "m1", Wire: llm.WireAnthropic, DisplayName: "Model One", ContextWindow: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		deps  modelpicker.Deps
		first string
	}{
		{"drawn", modelpicker.Deps{Catalogue: func() (*llm.Catalogue, bool) { return cat, true }}, `id="model-picker"`},
		{"left to load", modelpicker.Deps{Sessions: func() (modelpicker.Reader, bool) { return unreadable{}, true }}, `hx-get="/sessions/s1/model" hx-trigger="load" hx-swap="outerHTML"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			sh := shell.New()
			f, err := testkit.Tree(t).Apply("composer", func(ctx *cordis.Context) error {
				if err := composer.DeclareControls(ctx, sh); err != nil {
					return err
				}
				if err := sh.Contribute(ctx, composer.PickerSeat(c.deps)); err != nil {
					return err
				}
				return sh.Contribute(ctx, shell.Contribution{Region: composer.RegionControls, ID: "test.later", Order: 50,
					Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
						return laterView.HTML(rq, sc.Session)
					}})
			})
			if err != nil || f.Wait() != nil {
				t.Fatal(err, f.Wait())
			}
			var kind shell.Kind = -1
			for _, r := range sh.Regions() {
				if r.Name == composer.RegionControls {
					kind = r.Kind
				}
			}
			if kind != shell.List {
				t.Fatalf("composer.controls declared as kind %d, want List", kind)
			}
			env := ui.Req{Lang: ui.Langs[0]}
			form := composer.Form{Session: sid, Token: "tok"}
			form.Controls = composer.RegionOf(sh)(bg, env, sid, "tok")
			out, err := composer.HTML(env, form)
			if err != nil {
				t.Fatal(err)
			}
			html := out.String()
			region := html[strings.Index(html, `data-region="composer.controls"`):]
			first, later := strings.Index(region, c.first), strings.Index(region, `<span class="later-control" data-session="s1">`)
			if first < 0 || later < 0 || later < first {
				t.Fatalf("composer.controls draws the picker at %d and the later control at %d: %s", first, later, region)
			}
		})
	}
}
