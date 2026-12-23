package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

type who struct{ p access.Principal }

func (w who) ID() string                  { return "peer-" + w.p.ID }
func (w who) Principal() access.Principal { return w.p }
func (who) Context() context.Context      { return context.Background() }
func (w who) FormToken() string           { return "form-" + w.p.ID }

// anySession resolves every session id to itself.
type anySession struct{}

func (anySession) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() != access.FromSession {
		return nil, access.ErrNoResolver
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

var (
	reader   = access.Principal{Kind: "share", ID: "reader"}
	operator = access.Principal{Kind: "share", ID: "operator"}
)

type routeRig struct {
	routes *web.Routes
	reg    *core.Registry
	who    access.Principal
	// form, when set, is the live settings form speech.select stores through.
	form *settings.Service
	// logged is what the routes logged.
	logged []string
}

// newRouteRig mounts the speech routes over a registry holding ps, with a
// reader and an operator granted on session s1 beside the owner.
func newRouteRig(t *testing.T, ps ...speech.Provider) *routeRig {
	t.Helper()
	reg, _ := newRegistry(t, core.Config{DefaultProvider: "local", MaxAudioBytes: 64 << 10}, ps...)
	root := testkit.Tree(t)
	f, err := root.Use(access.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	acc, err := access.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	grants := access.NewGrants(acc)
	if err := acc.RegisterPolicy(nil, "share", grants); err != nil {
		t.Fatal(err)
	}
	for p, name := range map[access.Principal]string{reader: "reader", operator: "operator"} {
		role, _ := access.SessionRole(name)
		if err := grants.Grant(p, access.Binding{Role: role, Resource: access.Resource{Kind: access.ResourceSession, ID: "s1"}}); err != nil {
			t.Fatal(err)
		}
	}
	r := &routeRig{reg: reg, who: access.OwnerPrincipal()}
	r.routes = web.New(web.Config{}, web.Options{Access: acc, Resolver: anySession{},
		Peer: func(*http.Request) (listen.Peer, bool) { return who{r.who}, true }})
	if _, err := r.routes.Handle(root, core.Routes(core.RouteDeps{Registry: reg,
		Log:      func(format string, args ...any) { r.logged = append(r.logged, fmt.Sprintf(format, args...)) },
		Settings: func() (*settings.Service, bool) { return r.form, r.form != nil }})...); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *routeRig) serve(req *http.Request) *httptest.ResponseRecorder {
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec
}

func (r *routeRig) dictate(t *testing.T, sid, query string, wav []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField(web.TokenField, who{r.who}.FormToken()); err != nil {
		t.Fatal(err)
	}
	if wav != nil {
		w, err := mw.CreateFormFile(core.AudioPart, "clip.wav")
		if err != nil {
			t.Fatal(err)
		}
		w.Write(wav)
	}
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+sid+"/speech?"+query, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	// The dictation client reads a refusal's reason from the JSON problem and
	// the transcript as a fragment.
	req.Header.Set("Accept", web.MediaProblem+", text/html")
	return r.serve(req)
}

func (r *routeRig) choose(provider, language string) *httptest.ResponseRecorder {
	form := url.Values{web.TokenField: {who{r.who}.FormToken()}, "provider": {provider}, "language": {language}}
	req := httptest.NewRequest(http.MethodPut, core.SelectionPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", web.MediaProblem+", text/html")
	return r.serve(req)
}

func reasonOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p web.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("problem %q: %v", rec.Body, err)
	}
	return p.Reason
}

// speech.transcribe answers the transcript tagged with the client's draft
// revision for the owner and an operator of the session; a reader, who may not
// prompt, is refused before any provider runs. Errors keep their speech reason
// with their status (DH-D-XCUA-4).
func TestTranscribeRoute(t *testing.T) {
	l := local()
	r := newRouteRig(t, l, cloud())
	clip := wave.Silence(time.Second)

	rec := r.dictate(t, "s1", "revision=4", clip)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "hello from local") || !strings.Contains(body, `data-revision="4"`) {
		t.Fatalf("owner: %d %s", rec.Code, body)
	}
	r.who = operator
	if rec := r.dictate(t, "s1", "provider=remote&language=zh", clip); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hello from remote") {
		t.Fatalf("operator: %d %s", rec.Code, rec.Body)
	}
	calls := l.calls
	r.who = reader
	if rec := r.dictate(t, "s1", "", clip); rec.Code != http.StatusForbidden {
		t.Fatalf("reader: %d %s", rec.Code, rec.Body)
	}
	r.who = operator
	if rec := r.dictate(t, "s2", "", clip); rec.Code != http.StatusForbidden {
		t.Fatalf("operator of another session: %d %s", rec.Code, rec.Body)
	}
	if l.calls != calls {
		t.Fatal("a refused principal reached the provider")
	}

	r.who = access.OwnerPrincipal()
	for name, tc := range map[string]struct {
		query  string
		wav    []byte
		status int
		reason string
	}{
		"unknown provider": {"provider=nope", clip, http.StatusNotFound, string(speech.ReasonUnknownProvider)},
		"language":         {"language=zh", clip, http.StatusUnprocessableEntity, string(speech.ReasonUnsupportedLanguage)},
		"not audio":        {"", []byte("not a recording"), http.StatusUnprocessableEntity, string(speech.ReasonInvalidAudio)},
		"no recording":     {"", nil, http.StatusUnprocessableEntity, string(speech.ReasonInvalidAudio)},
		"too large":        {"", wave.Silence(3 * time.Second), http.StatusRequestEntityTooLarge, string(speech.ReasonTooLarge)},
	} {
		rec := r.dictate(t, "s1", tc.query, tc.wav)
		if rec.Code != tc.status || reasonOf(t, rec) != tc.reason {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, rec.Body, tc.status, tc.reason)
		}
	}
	l.err = context.DeadlineExceeded
	if rec := r.dictate(t, "s1", "", clip); rec.Code != http.StatusServiceUnavailable || reasonOf(t, rec) != string(speech.ReasonTimeout) || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("timeout: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

// A selected provider that is not registered (its entry was removed) is named in
// the answer, though the request named none.
func TestTranscribeRouteNamesTheMissingSelection(t *testing.T) {
	r := newRouteRig(t, cloud())
	rec := r.dictate(t, "s1", "", wave.Silence(time.Second))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "No speech provider is called local.") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// reselecting is a provider during whose call the owner selects another one.
type reselecting struct {
	*fake
	during func()
}

func (p *reselecting) Transcribe(ctx context.Context, wav []byte, lang string) (speech.Transcript, error) {
	p.during()
	return p.fake.Transcribe(ctx, wav, lang)
}

// A failed call is answered with the provider and language it used, not with a
// selection made while it ran.
func TestTranscribeRouteNamesTheProviderItUsed(t *testing.T) {
	for _, tc := range []struct {
		reason herr.Reason
		want   string
	}{
		{speech.ReasonUnavailable, "Speech recognition is not available: local"},
		{speech.ReasonUnknownProvider, "No speech provider is called local."},
		{speech.ReasonUnsupportedLanguage, "does not recognise the language en."},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			p := &reselecting{fake: local()}
			p.err = herr.New(tc.reason, "refused")
			r := newRouteRig(t, p, cloud())
			if err := r.reg.Configure("local", "en"); err != nil {
				t.Fatal(err)
			}
			p.during = func() {
				if err := r.reg.Configure("remote", "zh"); err != nil {
					t.Error(err)
				}
			}
			rec := r.dictate(t, "s1", "", wave.Silence(time.Second))
			if p.calls != 1 || r.reg.Catalog().Selected != "remote" {
				t.Fatalf("%d calls, selected %q", p.calls, r.reg.Catalog().Selected)
			}
			if reasonOf(t, rec) != string(tc.reason) || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("%d %s, want %q", rec.Code, rec.Body, tc.want)
			}
		})
	}
}

// A malformed upload is refused, and the log says so without the piece of the
// recording that the multipart reader quotes (P-202 (10) (6)).
func TestTranscribeLogsNothingOfAMalformedUpload(t *testing.T) {
	l := local()
	r := newRouteRig(t, l)
	body := "--b\r\nContent-Disposition: form-data; name=\"" + web.TokenField + "\"\r\n\r\n" + who{r.who}.FormToken() +
		"\r\n--b\r\nContent-Disposition: form-data; name=\"" + core.AudioPart + "\"\r\nRIFF-recorded-samples\r\n--b--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/sessions/s1/speech", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	req.Header.Set("Accept", web.MediaProblem+", text/html")
	rec := r.serve(req)
	if rec.Code != http.StatusUnprocessableEntity || reasonOf(t, rec) != string(speech.ReasonInvalidAudio) || l.calls != 0 {
		t.Fatalf("a malformed upload: %d %s after %d calls", rec.Code, rec.Body, l.calls)
	}
	if len(r.logged) != 1 || strings.Contains(r.logged[0]+rec.Body.String(), "RIFF") {
		t.Fatalf("logged %q, answered %s", r.logged, rec.Body)
	}
}

// timed is a provider that notes how long its call may take.
type timed struct {
	*fake
	left time.Duration
}

func (p *timed) Transcribe(ctx context.Context, wav []byte, lang string) (speech.Transcript, error) {
	if at, ok := ctx.Deadline(); ok {
		p.left = time.Until(at)
	}
	return p.fake.Transcribe(ctx, wav, lang)
}

// The request outlives a provider's own deadline, even behind a full queue of
// the command provider, so speech/timeout is the provider's to answer and a slow
// recognition is not cut short by the web layer's handler timeout.
func TestTranscribeRouteOutlivesTheProviderDeadline(t *testing.T) {
	p := &timed{fake: local()}
	r := newRouteRig(t, p)
	if rec := r.dictate(t, "s1", "", wave.Silence(time.Second)); rec.Code != http.StatusOK {
		t.Fatalf("transcribe: %d %s", rec.Code, rec.Body)
	}
	if want := command.DefaultMaxPending * command.DefaultTimeout; p.left < want {
		t.Fatalf("the provider has %s, want at least %s", p.left, want)
	}
}

// Scenario: Two failed starts end the call (P-202 (5)). The route answers 503
// with Retry-After, not 500, and no recording is left.
func TestTranscribeRouteTwoFailedStarts(t *testing.T) {
	prog, runDir, starts := filepath.Join(t.TempDir(), "recogniser"), t.TempDir(), 0
	if err := os.WriteFile(prog, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := command.New(command.Options{Config: command.Config{Command: prog, Args: []string{command.PlaceholderWAV}}, RunDir: runDir,
		Plan: func(context.Context, []string, []string) (sandbox.Launch, error) { return sandbox.Launch{}, nil },
		Run: func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			starts++
			return subprocess.Result{ExitCode: -1}, herr.New(sandbox.CodeLaunchFailed, "wait for the stage")
		}})
	if err != nil {
		t.Fatal(err)
	}
	r := newRouteRig(t, p)
	rec := r.dictate(t, "s1", "", wave.Silence(time.Second))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || reasonOf(t, rec) != string(speech.ReasonUnavailable) {
		t.Errorf("transcribe: %d, Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if starts != 2 {
		t.Errorf("the program was started %d times, want 2", starts)
	}
	_, err = r.reg.Transcribe(t.Context(), speech.Request{WAV: wave.Silence(time.Second)})
	var own *herr.Error
	if !errors.As(err, &own) || herr.Reason(own.Reason()) != speech.ReasonUnavailable || !herr.Has(err, sandbox.CodeLaunchFailed) {
		t.Errorf("the error is %v, want speech/unavailable over sandbox/launch-failed", err)
	}
	if left, err := os.ReadDir(runDir); err != nil || len(left) != 0 {
		t.Errorf("the run directory holds %v, %v", left, err)
	}
}

// speech.view lists each provider with its location and the selection for any
// admitted principal; speech.select is the owner's, checks the provider and
// language before changing anything, and applies both.
func TestViewAndSelectRoutes(t *testing.T) {
	off := local()
	off.status = &speech.Status{State: speech.StateUnavailable, Reason: "recogniser not found: /opt/missing",
		Confinement: "required: on Windows the program can reach the network"}
	r := newRouteRig(t, off, cloud())
	r.who = reader
	req := httptest.NewRequest(http.MethodGet, core.ViewPath, nil)
	rec := r.serve(req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-provider="local" data-location="host-local"`) ||
		!strings.Contains(body, `data-provider="remote" data-location="cloud"`) || !strings.Contains(body, `aria-current="true"`) {
		t.Fatalf("view: %d %s", rec.Code, body)
	}
	// What a person reads, not only data attributes: where each recogniser
	// runs, its languages, how its child is confined and why it cannot run.
	for _, want := range []string{
		`<dd class="speech-location">host-local</dd>`, `<dd class="speech-location">cloud</dd>`,
		`<dd class="speech-languages">auto, en</dd>`, `<dd class="speech-languages">auto, en, zh</dd>`,
		`<dd class="speech-confinement">required: on Windows the program can reach the network</dd>`,
		`unavailable: <span class="speech-reason">recogniser not found: /opt/missing</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("view lacks %s:\n%s", want, body)
		}
	}
	if strings.Count(body, `class="speech-confinement"`) != 1 {
		t.Errorf("a provider without confinement shows one:\n%s", body)
	}
	if rec := r.choose("remote", "zh"); rec.Code != http.StatusForbidden || r.reg.Catalog().Selected != "local" {
		t.Fatalf("reader select: %d, selected %q", rec.Code, r.reg.Catalog().Selected)
	}

	r.who = access.OwnerPrincipal()
	if rec := r.choose("nope", ""); rec.Code != http.StatusNotFound || r.reg.Catalog().Selected != "local" {
		t.Fatalf("unknown: %d %s", rec.Code, rec.Body)
	}
	if rec := r.choose("local", "zh"); rec.Code != http.StatusUnprocessableEntity || r.reg.Language() != speech.AutoLanguage {
		t.Fatalf("unlisted language: %d %s, language %q", rec.Code, rec.Body, r.reg.Language())
	}
	if rec := r.choose("remote", "zh"); rec.Code != http.StatusOK || r.reg.Catalog().Selected != "remote" || r.reg.Language() != "zh" {
		t.Fatalf("select: %d %s, selected %q %q", rec.Code, rec.Body, r.reg.Catalog().Selected, r.reg.Language())
	}
	if rec := r.dictate(t, "s1", "", wave.Silence(time.Second)); !strings.Contains(rec.Body.String(), "hello from remote") {
		t.Fatalf("after select: %d %s", rec.Code, rec.Body)
	}
}

// With the settings form mounted, speech.select writes the provider and the
// language as one edit: a language a higher layer shadows refuses the pair, and
// neither the layer file nor the running selection changes.
func TestSelectStoresBothOrNeither(t *testing.T) {
	home := temphome.Dir(t)
	def := profile.Definition{Name: "speech"}
	layer, user := profile.LayerPath(home, def.Name), profile.UserLayerPath(home)
	temphome.Write(t, layer, "- insert:\n    - id: speech\n      name: x.speech\n      config:\n        defaultProvider: local\n")
	cat, err := catalog.Build([]catalog.Item{core.Item()})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := newRouteRig(t, local(), cloud())
	r.form = settings.New(cs, cat)
	stored := func() string {
		t.Helper()
		b, err := os.ReadFile(layer)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	before := stored()
	temphome.Write(t, user, "- id: speech\n  merge:\n    language: en\n")
	if rec := r.choose("remote", "zh"); rec.Code == http.StatusOK {
		t.Fatalf("a shadowed language was accepted: %s", rec.Body)
	}
	if got := stored(); got != before {
		t.Fatalf("a refused selection was partly stored:\n%s", got)
	}
	if r.reg.Catalog().Selected != "local" || r.reg.Language() != speech.AutoLanguage {
		t.Fatalf("a refused selection was partly applied: %q %q", r.reg.Catalog().Selected, r.reg.Language())
	}

	if err := os.Remove(user); err != nil {
		t.Fatal(err)
	}
	if rec := r.choose("remote", "zh"); rec.Code != http.StatusOK || r.reg.Catalog().Selected != "remote" || r.reg.Language() != "zh" {
		t.Fatalf("select: %d %s", rec.Code, rec.Body)
	}
	if got := stored(); !strings.Contains(got, "remote") || !strings.Contains(got, "zh") {
		t.Fatalf("the selection was not stored:\n%s", got)
	}
}

// x.speech mounted: a change of its live selection (what speech.select stores
// through the settings form) is taken in place, so the registry, the
// providers registered with it and the routes serving the request stay; a
// change of a limit restarts the component.
func TestSelectionUpdateIsTakenInPlace(t *testing.T) {
	root := testkit.Tree(t)
	routes := web.New(web.Config{}, web.Options{Resolver: anySession{},
		Peer: func(*http.Request) (listen.Peer, bool) { return who{access.OwnerPrincipal()}, true }})
	if f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		_, err := web.Key.Provide(ctx, routes)
		return err
	}); err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	f, err := root.Use(core.Component, core.Config{})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	before, err := speech.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := before.Register(local()); err != nil {
		t.Fatal(err)
	}
	if err := f.Update(core.Config{DefaultProvider: "local", Language: "en"}, true); err != nil {
		t.Fatal(err)
	}
	after, _ := speech.Key.Get(root)
	if after != before {
		t.Fatal("a selection change restarted x.speech: its registry was replaced")
	}
	if c := after.Catalog(); c.Selected != "local" || len(c.Providers) != 1 {
		t.Fatalf("catalogue after the update %+v, want local selected and still registered", c)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, core.ViewPath, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-provider="local"`) {
		t.Fatalf("speech.view after the update: %d %q", rec.Code, rec.Body)
	}
	if err := f.Update(core.Config{MaxAudioBytes: 1 << 10}, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	if restarted, _ := speech.Key.Get(root); restarted == before {
		t.Fatal("a limit change was taken in place, want a restart")
	}
}
