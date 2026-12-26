package voiceinput_test

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

func catalogue(selected string, state speech.State) speech.Catalog {
	return speech.Catalog{Selected: selected, Providers: []speech.Entry{{
		Info:     speech.Info{ID: "local", Location: speech.HostLocal, Languages: []string{"auto"}},
		Status:   speech.Status{State: state},
		Selected: selected == "local",
	}}}
}

// The control is the <dsh-voice> island, with its limits, the session's
// transcribe address, the composer form and the labels in the request's
// language, only while the selected provider is ready; otherwise it is a link
// to the speech settings. Its island loads the manifest's voice.js.
//
//dsh:test DH-T-XCUA-10
func TestControlFragments(t *testing.T) {
	ready := voiceinput.For("s1", catalogue("local", speech.StateReady), voiceinput.Config{})
	for _, lang := range []string{"en", "zh"} {
		h, err := voiceinput.HTML(ui.Req{Lang: lang}, ready)
		if err != nil {
			t.Fatal(err)
		}
		s := h.String()
		for _, want := range []string{`<dsh-voice data-island="" for="composer-form" action="/sessions/s1/speech"`, `max-bytes="4194304"`, `max-seconds="120"`, `label-insert=`, `label-discard=`} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s: control lacks %s:\n%s", lang, want, s)
			}
		}
		golden.Assert(t, "control-"+lang, s)
	}
	for name, c := range map[string]speech.Catalog{
		"none selected":   catalogue("", speech.StateReady),
		"not ready":       catalogue("local", speech.StateUnavailable),
		"none registered": {Selected: "local"},
	} {
		h, err := voiceinput.HTML(ui.Req{Lang: "en"}, voiceinput.For("s1", c, voiceinput.Config{}))
		if err != nil {
			t.Fatal(err)
		}
		if s := h.String(); strings.Contains(s, "<dsh-voice") || !strings.Contains(s, `<a class="voice-setup" href="/speech">`) {
			t.Fatalf("%s: want the settings link alone:\n%s", name, s)
		}
	}
	is := voiceinput.Island()
	if is.Tag != voiceinput.Tag || is.Module.URL != assets.URL(assets.Voice) || is.Module.Integrity != assets.Integrity(assets.Voice) || len(is.Policy) != 0 {
		t.Fatalf("voice island %+v", is)
	}
}

// The island never sends: its module submits no form and clicks nothing, and
// inserts only into the revision it recorded over (C207).
func TestModuleNeverSends(t *testing.T) {
	b, err := fs.ReadFile(assets.Files(), assets.Voice)
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, banned := range []string{"submit", ".click(", "requestSubmit", "/prompt"} {
		if strings.Contains(js, banned) {
			t.Errorf("voice.js holds %q: the island must never send", banned)
		}
	}
	if !strings.Contains(js, "rev === form.dataset.rev") {
		t.Error("voice.js does not compare the transcript's revision with the draft's before inserting")
	}
	// Text reaches the composer only through dsh:insert-text or, unhandled,
	// composer.draft at the captured revision (P-35); the textarea is never
	// written.
	for _, want := range []string{"'dsh:insert-text'", "form.dispatchEvent(ev)", "form.dataset.draft", "method: 'PUT'", "form.dataset.view"} {
		if !strings.Contains(js, want) {
			t.Errorf("voice.js lacks %s", want)
		}
	}
	for _, banned := range []string{"setRangeText", "execCommand", "area.value =", "textarea.value =", "insertText"} {
		if strings.Contains(js, banned) {
			t.Errorf("voice.js holds %q: the island must not write into the textarea", banned)
		}
	}
}

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return context.Background() }
func (owner) FormToken() string           { return "form-p1" }

type anySession struct{}

func (anySession) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() != access.FromSession {
		return nil, access.ErrNoResolver
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// A transcript recorded over revision 4 of a draft now at revision 5 leaves
// the draft as it is, and nothing is sent: the island's insertion with no
// composer island to take it is composer.draft at the captured revision, which
// the moved draft refuses (409); the same insertion over the current revision
// appends the text at the next one (P-35).
//
//dsh:test DH-T-XCUA-10
func TestStaleTranscriptLeavesTheDraft(t *testing.T) {
	const sid = session.ID("s1")
	ctx := context.Background()
	who := access.OwnerPrincipal()
	store := composer.NewMemory()
	d, err := store.Get(ctx, who, sid)
	if err != nil {
		t.Fatal(err)
	}
	for d.Rev < 5 {
		if d, err = store.Save(ctx, who, sid, "typed "+strconv.FormatUint(d.Rev, 10), d.Rev, d.RequestID); err != nil {
			t.Fatal(err)
		}
	}
	routes := web.New(web.Config{}, web.Options{Resolver: anySession{}, Origin: func() string { return "http://dsh.test" },
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	f, err := testkit.Tree(t).Apply("routes", func(c *cordis.Context) error {
		if _, err := access.Key.Provide(c, access.NewService(c)); err != nil {
			return err
		}
		_, err := routes.Handle(c, composer.Routes(store, nil, nil, nil, t.Logf)...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	var sends atomic.Int32
	insert := func(rev uint64) int {
		t.Helper()
		body := url.Values{"_token": {"form-p1"}, "text": {d.Text + "hello world"}, "rev": {strconv.FormatUint(rev, 10)}, "requestId": {d.RequestID}}
		req := httptest.NewRequest(http.MethodPut, "http://dsh.test/sessions/s1/draft", strings.NewReader(body.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://dsh.test")
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/prompt") {
				sends.Add(1)
			}
			routes.ServeHTTP(w, r)
		}).ServeHTTP(rec, req)
		return rec.Code
	}

	if code := insert(4); code != http.StatusConflict {
		t.Fatalf("a revision-4 transcript over a revision-5 draft: %d, want 409", code)
	}
	if got, err := store.Get(ctx, who, sid); err != nil || got.Text != d.Text || got.Rev != 5 {
		t.Fatalf("the draft is %+v (%v), want %q at revision 5 unchanged", got, err, d.Text)
	}
	if code := insert(5); code != http.StatusOK {
		t.Fatalf("a revision-5 transcript over a revision-5 draft: %d, want 200", code)
	}
	if got, err := store.Get(ctx, who, sid); err != nil || got.Text != d.Text+"hello world" || got.Rev != 6 {
		t.Fatalf("the draft is %+v (%v), want the text appended at revision 6", got, err)
	}
	if n := sends.Load(); n != 0 {
		t.Fatalf("dictation sent %d times", n)
	}
}
