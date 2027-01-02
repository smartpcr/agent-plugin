package transcript

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var bg = context.Background()

// asOwner is the owner's request, the only one a gallery is drawn for.
var asOwner = ui.Req{Principal: ui.Principal{Kind: access.KindOwner}}

func ok[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// recorded is a session s1 on a sqlite store in a temp home: two turns, the
// first with a user message and a markdown reply carrying script.
type recorded struct {
	st    *sqlite.Store
	h     session.Handle
	q     *query.Service
	sh    shell.Shell
	warns []string
}

func record(t *testing.T) *recorded {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st := ok(sqlite.OpenHome(bg, temphome.New(t)))
	t.Cleanup(func() { _ = st.Close(bg) })
	svc := session.NewService(r, st, session.Config{})
	h := ok(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	return &recorded{st: st, h: h, q: query.New(st)}
}

func (r *recorded) append(t *testing.T) func(event.Draft, error) {
	return func(d event.Draft, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.h.Append(bg, d); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *recorded) user(t *testing.T, id, text string) {
	m := ok(vocab.RestoreMessage(id, vocab.RoleUser, nil, vocab.TextBlock(text)))
	r.append(t)(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
}

func (r *recorded) assistant(t *testing.T, id, text string) {
	m := ok(vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.TextBlock(text)))
	r.append(t)(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
}

func (r *recorded) turns(t *testing.T) {
	r.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	r.user(t, "u1", "**hi** <script>x</script>")
	r.assistant(t, "a1", "# Reply\n\nSome *markdown*.\n\n<script>alert(1)</script>")
	r.append(t)(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	r.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 2}))
	r.user(t, "u2", "again")
}

// svc is a Service over r's log, on db when given, with defs defined too; its
// warnings are kept in r.warns.
func (r *recorded) svc(db kv.DB, defs ...NodeDef) *Service {
	o := Options{
		Query: func() (*query.Service, bool) { return r.q, true },
		Warn:  func(format string, args ...any) { r.warns = append(r.warns, fmt.Sprintf(format, args...)) },
		Shell: r.sh,
	}
	if db != nil {
		o.DB = func() (kv.DB, bool) { return db, true }
	}
	s := New(o)
	for _, d := range defs {
		ok(s.Define(d))
	}
	return s
}

// dom is the htmx swap model the stream drives: the page's markup, with each
// fragment's out-of-band elements swapped in by id.
type dom struct{ root *html.Node }

func parse(t *testing.T, h ui.SafeHTML) []*html.Node {
	t.Helper()
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	ns, err := html.ParseFragment(strings.NewReader(h.String()), body)
	if err != nil {
		t.Fatal(err)
	}
	return ns
}

func newDOM(t *testing.T, h ui.SafeHTML) *dom {
	d := &dom{root: &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}}
	for _, n := range parse(t, h) {
		d.root.AppendChild(n)
	}
	return d
}

func attr(n *html.Node, key string) (string, int) {
	for i, a := range n.Attr {
		if a.Key == key {
			return a.Val, i
		}
	}
	return "", -1
}

func (d *dom) byID(id string) *html.Node {
	var find func(*html.Node) *html.Node
	find = func(n *html.Node) *html.Node {
		if v, i := attr(n, "id"); i >= 0 && v == id {
			return n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if f := find(c); f != nil {
				return f
			}
		}
		return nil
	}
	return find(d.root)
}

func (d *dom) swap(t *testing.T, h ui.SafeHTML) {
	t.Helper()
	for _, n := range parse(t, h) {
		if n.Type != html.ElementNode {
			continue
		}
		how, i := attr(n, "hx-swap-oob")
		if i < 0 {
			t.Fatalf("a stream fragment is not out of band: %s", h)
		}
		n.Attr = append(n.Attr[:i], n.Attr[i+1:]...)
		if sel, ok := strings.CutPrefix(how, "beforeend:#"); ok {
			target := d.byID(sel)
			if target == nil {
				t.Fatalf("no #%s for %s", sel, h)
			}
			for c := n.FirstChild; c != nil; c = n.FirstChild {
				n.RemoveChild(c)
				target.AppendChild(c)
			}
			continue
		}
		id, _ := attr(n, "id")
		old := d.byID(id)
		if how != "true" || old == nil {
			t.Fatalf("cannot swap %q into #%s", how, id)
		}
		old.Parent.InsertBefore(n, old)
		old.Parent.RemoveChild(old)
	}
}

func (d *dom) render(t *testing.T, id string) string {
	t.Helper()
	n := d.byID(id)
	if n == nil {
		t.Fatalf("no #%s", id)
	}
	var b bytes.Buffer
	if err := html.Render(&b, n); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// agree records script after drawing the empty page, swaps every event's
// fragments into that page and checks it against the page drawn after the
// script, both with defs defined; it returns the #transcript markup.
func agree(t *testing.T, script func(*recorded, *testing.T), defs ...NodeDef) string {
	t.Helper()
	return agreeOn(t, nil, script, defs...)
}

// agreeOn is agree with the services drawing regions on sh.
func agreeOn(t *testing.T, sh shell.Shell, script func(*recorded, *testing.T), defs ...NodeDef) string {
	t.Helper()
	r := record(t)
	r.sh = sh
	live := r.svc(nil, defs...)
	first := ok(live.Page(bg, asOwner, "s1"))
	if first.Cursor != 0 {
		t.Fatalf("empty session cursor %d", first.Cursor)
	}
	streamed := newDOM(t, first.Main)
	script(r, t)
	obs := ok(r.q.Observe(bg, "s1", query.Window{}))
	for _, rec := range obs.Events {
		streamed.swap(t, live.Events(asOwner, []stream.Event{{Name: "session", ID: fmt.Sprintf("s1:%d", rec.Seq), Record: rec}}))
	}
	final := ok(r.svc(nil, defs...).Page(bg, asOwner, "s1"))
	paged := newDOM(t, final.Main)
	got := paged.render(t, "transcript")
	if s := streamed.render(t, "transcript"); s != got {
		t.Errorf("stream:\n%s\npage:\n%s", s, got)
	}
	want := fmt.Sprintf(`data-after="%d"`, obs.Events[len(obs.Events)-1].Seq)
	for name, d := range map[string]*dom{"stream": streamed, "page": paged} {
		if c := d.render(t, "stream-cursor"); !strings.Contains(c, want) {
			t.Errorf("%s cursor %s, want %s", name, c, want)
		}
	}
	return got
}

// Page and stream agree (TC-12g): the page drawn before the session's events,
// with every event's fragments swapped in, is the page drawn after them.
func TestPageAndStreamAgree(t *testing.T) {
	got := agree(t, (*recorded).turns)
	golden.Assert(t, "transcript", strings.ReplaceAll(got, "</article>", "</article>\n"))
}

// rows is every projection row of sid and its fold position.
func rows(t *testing.T, b backend, sid string) (mark, []Row) {
	t.Helper()
	var m mark
	var out []Row
	if err := b.view(bg, sid, func(c cut) (err error) {
		if m, err = c.mark(); err != nil {
			return err
		}
		return c.asc(0, func(r Row) bool { out = append(out, r); return true })
	}); err != nil {
		t.Fatal(err)
	}
	return m, out
}

// Projection persists and reopens (TC-13s): the rows folded on storage.db are
// the same rows after the store is closed and reopened, and the page's
// #stream-cursor names the last folded seq.
func TestProjectionPersistsAndReopens(t *testing.T) {
	layout := temphome.New(t)
	st := ok(sqlite.OpenHome(bg, layout))
	r := &recorded{st: st, q: query.New(st)}
	cr := cordis.New()
	cr.Loggers().ClearExporters()
	t.Cleanup(cr.Dispose)
	r.h = ok(session.NewService(cr, st, session.Config{}).Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	r.turns(t)
	if err := r.h.Close(bg); err != nil {
		t.Fatal(err)
	}
	ok(r.svc(st).Page(bg, ui.Req{}, "s1"))
	at, before := rows(t, dbBackend{st}, "s1")
	if at.Next != 6 || len(before) != 5 {
		t.Fatalf("folded to %d with %d rows", at.Next, len(before))
	}
	if err := st.Close(bg); err != nil {
		t.Fatal(err)
	}

	st = ok(sqlite.OpenHome(bg, layout))
	t.Cleanup(func() { _ = st.Close(bg) })
	r = &recorded{st: st, q: query.New(st)}
	p := ok(r.svc(st).Page(bg, ui.Req{}, "s1"))
	again, after := rows(t, dbBackend{st}, "s1")
	if again != at || !reflect.DeepEqual(after, before) {
		t.Errorf("reopened at %+v with\n%+v\nwant %+v with\n%+v", again, after, at, before)
	}
	if !strings.Contains(p.Main.String(), `<div id="stream-cursor" hidden data-after="5">`) || p.Cursor != 6 {
		t.Errorf("cursor %d in %s", p.Cursor, p.Main)
	}
}

// User text stays plain (H-8; TC-11g): the sent text is escaped, never
// rendered as markdown or markup.
func TestUserTextStaysPlain(t *testing.T) {
	r := record(t)
	r.user(t, "u1", "**hi** <script>x</script>")
	h := ok(r.svc(nil).Page(bg, ui.Req{}, "s1")).Main.String()
	if !strings.Contains(h, `<div class="t-user">**hi** &lt;script&gt;x&lt;/script&gt;</div>`) {
		t.Errorf("user text not drawn escaped: %s", h)
	}
	for _, banned := range []string{"<strong>", "<script"} {
		if strings.Contains(h, banned) {
			t.Errorf("user text draws %q: %s", banned, h)
		}
	}
}

// Every node whose definition names its files gets the gallery after it
// (DH-D-UICHAT-9): a user message, an assistant message, and another kind's
// node (a tool card's result, here a definition over the assistant event)
// each draw their attachment chips' files on the session's byte route; a node
// with no chip, and a kind with no Files, draw none.
//
//dsh:test DH-T-UICHAT-17
func TestGalleryFollowsEveryNodeThatCarriesFiles(t *testing.T) {
	r := record(t)
	r.user(t, "u1", "see [in.png](dsh-attachment:image:aa)")
	r.assistant(t, "a1", "made [out.txt](dsh-attachment:file:bb) and ![remote](https://example.com/x.png)")
	r.assistant(t, "a2", "no files here")
	result := NodeDef{
		Kind:  "result",
		Types: []string{event.AssistantMessage.Name()},
		Match: seqID,
		Fold: func(_ State, ev event.Event) State {
			p := ok(event.AssistantMessage.As(ev))
			return encode(textState{Text: text(p.Message)})
		},
		View:  func(State, ui.Req) Node { return Node{} },
		Files: stateFiles,
	}
	h := ok(r.svc(nil, result).Page(bg, asOwner, "s1")).Main.String()
	for _, want := range []string{
		`<dsh-filedrag data-island="" class="fa-gallery" id="t-user_3a`,
		`href="/sessions/s1/attachments/image:aa" data-lightbox=`,
		`<dsh-filedrag data-island="" class="fa-gallery" id="t-assistant_3a`,
		`<dsh-filedrag data-island="" class="fa-gallery" id="t-result_3a`,
		`data-drag="/sessions/s1/attachments/file:bb"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("page lacks %s:\n%s", want, h)
		}
	}
	if n := strings.Count(h, `<dsh-filedrag `); n != 3 {
		t.Errorf("%d galleries, want 3 (user, assistant, result with a chip):\n%s", n, h)
	}
	// The remote image still waits for consent: never an <img> of its address.
	if strings.Contains(h, `src="https://example.com/x.png"`) {
		t.Errorf("a remote image is drawn without consent:\n%s", h)
	}
}

// A share viewer's page and stream carry no gallery (DH-T-XSHARE-4): a chip can
// name a ref the byte route refuses to it. The chip still names the file, and the
// owner of the same transcript has the controls.
func TestGalleryIsForTheOwnerOnly(t *testing.T) {
	r := record(t)
	r.user(t, "u1", "see [in.png](dsh-attachment:image:aa)")
	r.assistant(t, "a1", "made [out.txt](dsh-attachment:file:bb)")
	obs := ok(r.q.Observe(bg, "s1", query.Window{}))
	draw := func(env ui.Req) string {
		s := r.svc(nil)
		h := ok(s.Page(bg, env, "s1")).Main.String()
		for _, rec := range obs.Events {
			h += s.Events(env, []stream.Event{{Name: "session", ID: fmt.Sprintf("s1:%d", rec.Seq), Record: rec}}).String()
		}
		return h
	}
	if h := draw(asOwner); strings.Count(h, "/sessions/s1/attachments/file:bb") < 2 {
		t.Fatalf("the owner has no file controls:\n%s", h)
	}
	h := draw(ui.Req{Principal: ui.Principal{Kind: "share-viewer", ID: "sh1"}})
	if strings.Contains(h, "/attachments/") || strings.Contains(h, "<dsh-filedrag") {
		t.Errorf("a share viewer is offered file controls:\n%s", h)
	}
	if !strings.Contains(h, ">in.png<") || !strings.Contains(h, "out.txt") {
		t.Errorf("a share viewer does not see the files named:\n%s", h)
	}
}

// An image a user message carries as a block alone, as an imported one does, is
// drawn; one its text names by a chip too is drawn once, under the chip's name.
func TestGalleryDrawsAUserMessagesImages(t *testing.T) {
	r := record(t)
	m := ok(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.ImageBlock("image/png", "image:aa"),
		vocab.ImageBlock("image/png", "image:bb"), vocab.TextBlock("see [in.png](dsh-attachment:image:aa)")))
	r.append(t)(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
	h := ok(r.svc(nil).Page(bg, asOwner, "s1")).Main.String()
	for _, want := range []string{`src="/sessions/s1/attachments/image:aa" alt="in.png" loading`, `src="/sessions/s1/attachments/image:bb" alt="image.png" loading`} {
		if strings.Count(h, want) != 1 {
			t.Errorf("the page has %s %d times, want once:\n%s", want, strings.Count(h, want), h)
		}
	}
	if n := strings.Count(h, `class="fa-thumb"`); n != 2 {
		t.Errorf("%d images, want 2:\n%s", n, h)
	}
}

// The gallery masks a credential in a file's name as the message above it does
// (H-8), a key of the format table and a value the secret store released; the
// file keeps its address and its kind.
func TestGalleryMasksCredentialsInNames(t *testing.T) {
	apiKey := "sk-proj-" + strings.Repeat("Ab3x", 8)
	r := record(t)
	r.user(t, "u1", "see ["+apiKey+".png](dsh-attachment:image:aa) and [hunter2 notes.txt](dsh-attachment:file:bb)")
	s := New(Options{Query: func() (*query.Service, bool) { return r.q, true },
		Known: func(s string) string { return strings.ReplaceAll(s, "hunter2", mask.Redacted) }})
	h := ok(s.Page(bg, asOwner, "s1")).Main.String()
	if strings.Contains(h, apiKey) || strings.Contains(h, "hunter2") {
		t.Errorf("a credential in a file's name is drawn:\n%s", h)
	}
	for _, want := range []string{
		`data-name="` + mask.Redacted + `.png" data-ref="image:aa"`,
		`href="/sessions/s1/attachments/image:aa" data-lightbox=`,
		`data-name="` + mask.Redacted + ` notes.txt" data-ref="file:bb"`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("the gallery lacks %s:\n%s", want, h)
		}
	}
}

// Sent text masks credentials (TC-29, H-8 closed by step 41.10): a user
// message with a file mention, a session mention, an attachment chip, an
// API-key-shaped string and a value the secret store released is drawn by the
// user-text view, the mentions as the composer's chips and both credentials
// masked; the page and the stream draw it alike.
func TestSentTextMasksCredentials(t *testing.T) {
	apiKey := "sk-proj-" + strings.Repeat("Ab3x", 8)
	text := "compare @src/main.go with [the plan](dsh-session:s2), key " + apiKey +
		", password hunter2, see [notes.txt](dsh-attachment:file:abc) **not bold** <b>"
	got := agree(t, func(r *recorded, t *testing.T) { r.user(t, "u1", text) })
	if strings.Contains(got, apiKey) {
		t.Fatalf("the API key is drawn:\n%s", got)
	}
	r := record(t)
	r.user(t, "u1", text)
	s := New(Options{Query: func() (*query.Service, bool) { return r.q, true },
		Known: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[redacted]") }})
	for _, lang := range ui.Langs {
		h := ok(s.Page(bg, ui.Req{Lang: lang, Principal: asOwner.Principal}, "s1")).Main.String()
		if strings.Contains(h, apiKey) || strings.Contains(h, "hunter2") || strings.Contains(h, "data-held-open") {
			t.Errorf("%s: a credential or the H-8 notice is drawn:\n%s", lang, h)
		}
		if lang == "en" {
			start := strings.Index(h, `<div class="t-user">`)
			golden.Assert(t, "usertext", h[start:strings.Index(h[start:], "</article>")+start])
		}
	}
}
