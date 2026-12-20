package web_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/language"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// hit is one request an endpoint received.
type hit struct {
	method, uri, ctype, agent, cookie, body string
}

// endpoint is a fake translation endpoint that records every request and
// replies with reply, or with handle when set.
type endpoint struct {
	srv    *httptest.Server
	mu     sync.Mutex
	hits   []hit
	reply  string
	handle func(w http.ResponseWriter, r *http.Request)
}

func newEndpoint(t *testing.T, reply string) *endpoint {
	e := &endpoint{reply: reply}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.hits = append(e.hits, hit{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get("User-Agent"), r.Header.Get("Cookie"), string(body)})
		handle := e.handle
		e.mu.Unlock()
		if handle != nil {
			handle(w, r)
			return
		}
		_, _ = io.WriteString(w, e.reply)
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *endpoint) got() []hit {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]hit(nil), e.hits...)
}

const bingReply = `[{"translations":[{"text":"Hello, world.","to":"en"}]}]`
const googleReply = `[[["Hello, ","Bonjour, ",null],["world.","monde.",null]],null,"fr"]`

// rig is a session holding one reasoning paragraph, the translate service with
// both web providers, and a gate whose translation sender names bingEP.
type rig struct {
	s              *translate.Service
	h              session.Handle
	gate           *sharing.Gate
	seq            event.Seq
	bingEP, googEP *endpoint
}

func setup(t *testing.T, cfg web.Config, senderOn bool) *rig {
	t.Helper()
	r := &rig{bingEP: newEndpoint(t, bingReply), googEP: newEndpoint(t, googleReply)}
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	r.s = must(translate.New(reg, translate.Config{}))
	t.Cleanup(r.s.Close)
	r.gate = sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Translation: {Enabled: senderOn, Endpoint: r.bingEP.srv.URL},
	}}, nil)
	eg := egress.New(egress.Config{})
	cfg.BingEndpoint = r.bingEP.srv.URL + "/translate"
	cfg.GoogleEndpoint = r.googEP.srv.URL + "/translate_a/single"
	for _, id := range []string{web.Bing, web.Google} {
		must(r.s.Registry().Register(must(web.New(id, cfg, r.gate, eg, nil))))
	}
	r.h = must(session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = r.h.Close(bg) })
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("Bonjour, monde.\n\nSecond paragraph.", "", false)))
	r.seq = must(r.h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))).Seq
	must(r.h.Flush(bg))
	return r
}

func (r *rig) translate(provider string) (string, error) {
	sp := must(translate.ParseSpec(provider, "fr", "en"))
	return r.s.Translate(bg, r.h, translate.Fragment{Seq: r.seq, Block: 0, Para: 0}, sp)
}

func (r *rig) log(t *testing.T) (reqs int, outs []translate.OutcomePayload) {
	t.Helper()
	for _, ev := range must(r.h.Read(bg, 0, 0)) {
		if _, err := translate.RequestType.As(ev); err == nil {
			reqs++
		}
		if o, err := translate.OutcomeType.As(ev); err == nil {
			outs = append(outs, o)
		}
	}
	return reqs, outs
}

// With the sender off, or web.Config.Enabled off, nothing is logged or sent;
// with both on and bing chosen, exactly one POST reaches bing's endpoint, its
// body is that paragraph and nothing else of the session, with no cookie and
// `User-Agent: dsh`; google's endpoint, not the sender's, receives nothing.
//
//dsh:test DH-T-XMISC-4
func TestWebSendsOneParagraphOnlyWithThePermit(t *testing.T) {
	for _, tc := range []struct {
		name             string
		enabled, permit  bool
		wantHits, wantRq int
	}{
		{"sender off", true, false, 0, 0},
		{"web disabled", false, true, 0, 0},
		{"both on", true, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setup(t, web.Config{Enabled: tc.enabled}, tc.permit)
			got, err := r.translate(web.Bing)
			if tc.wantHits == 0 {
				if herr.Kind(err) != translate.CodeUnavailable {
					t.Fatalf("err = %v, want %s", err, translate.CodeUnavailable)
				}
			} else if err != nil || got != "Hello, world." {
				t.Fatalf("Translate = %q, %v", got, err)
			}
			if !tc.enabled {
				// A disabled provider called directly sends nothing either,
				// though the gate would give the permit.
				p := must(web.New(web.Bing, web.Config{BingEndpoint: r.bingEP.srv.URL + "/translate"}, r.gate, egress.New(egress.Config{}), nil))
				rq := must(p.Prepare(translate.Input{Text: "Bonjour, monde.", Target: language.English}))
				rq.Text = "Bonjour, monde."
				if _, _, err := p.Send(bg, rq); herr.Kind(err) != translate.CodeUnavailable {
					t.Fatalf("Send of a disabled provider: err = %v, want %s", err, translate.CodeUnavailable)
				}
			}
			hits := r.bingEP.got()
			if len(hits) != tc.wantHits {
				t.Fatalf("bing received %d requests, want %d", len(hits), tc.wantHits)
			}
			if n := len(r.googEP.got()); n != 0 {
				t.Fatalf("google received %d requests", n)
			}
			if reqs, _ := r.log(t); reqs != tc.wantRq {
				t.Fatalf("%d translation/request events, want %d", reqs, tc.wantRq)
			}
			if tc.wantHits == 1 {
				h := hits[0]
				if h.method != http.MethodPost || h.body != `[{"Text":"Bonjour, monde."}]` || h.cookie != "" || h.agent != egress.UserAgent {
					t.Fatalf("request = %+v", h)
				}
			}
			if av, why := must(web.New(web.Google, web.Config{Enabled: true, GoogleEndpoint: r.googEP.srv.URL}, r.gate, nil, nil)).Available(bg); av {
				t.Fatalf("google available with the sender naming bing (%s)", why)
			}
		})
	}
}

// A redirect is not followed and a non-2xx is one failed outcome; the other
// endpoint is never tried.
//
//dsh:test DH-T-XMISC-4
func TestWebRefusesARedirectAndTriesNoOtherEndpoint(t *testing.T) {
	r := setup(t, web.Config{Enabled: true}, true)
	r.bingEP.handle = func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, r.googEP.srv.URL+"/translate_a/single", http.StatusFound)
	}
	if _, err := r.translate(web.Bing); herr.Kind(err) != web.CodeBadResponse {
		t.Fatalf("err = %v, want %s", err, web.CodeBadResponse)
	}
	if n := len(r.googEP.got()); n != 0 {
		t.Fatalf("the redirect target received %d requests", n)
	}
	if _, outs := r.log(t); len(outs) != 1 || outs[0].Outcome != translate.OutcomeFailed || outs[0].ErrorClass != string(web.CodeBadResponse) {
		t.Fatalf("outcomes = %+v", outs)
	}
}

// The off-switch cancels the request in flight (outcome cancelled), and the
// next translation sends nothing.
//
//dsh:test DH-T-XMISC-4
func TestWebOffSwitchCancelsInFlight(t *testing.T) {
	r := setup(t, web.Config{Enabled: true}, true)
	arrived := make(chan struct{})
	r.bingEP.handle = func(w http.ResponseWriter, req *http.Request) {
		close(arrived)
		<-req.Context().Done()
	}
	done := make(chan error, 1)
	exited := make(chan struct{})
	t.Cleanup(func() { r.gate.SetOff(true); <-exited })
	go func() { defer close(exited); _, err := r.translate(web.Bing); done <- err }()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the request never arrived")
	}
	r.gate.SetOff(true)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Translate succeeded after the off-switch")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the off-switch did not cancel the request in flight")
	}
	if _, outs := r.log(t); len(outs) != 1 || outs[0].Outcome != translate.OutcomeCancelled {
		t.Fatalf("outcomes = %+v, want one cancelled", outs)
	}
	if _, err := r.translate(web.Bing); herr.Kind(err) != translate.CodeUnavailable {
		t.Fatalf("after the off-switch err = %v, want %s", err, translate.CodeUnavailable)
	}
	if n := len(r.bingEP.got()); n != 1 {
		t.Fatalf("bing received %d requests, want 1", n)
	}
}

// Both wire shapes, request and reply, are golden; Chinese maps to each
// endpoint's own code.
//
//dsh:test DH-T-XMISC-5
func TestWebWireShapes(t *testing.T) {
	for _, id := range []string{web.Bing, web.Google} {
		t.Run(id, func(t *testing.T) {
			reply := bingReply
			if id == web.Google {
				reply = googleReply
			}
			ep := newEndpoint(t, reply)
			gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.Translation: {Enabled: true, Endpoint: ep.srv.URL}}}, nil)
			p := must(web.New(id, web.Config{Enabled: true, BingEndpoint: ep.srv.URL + "/translate", GoogleEndpoint: ep.srv.URL + "/translate_a/single"}, gate, egress.New(egress.Config{}), nil))
			var sb strings.Builder
			for _, pair := range [][2]string{{"fr", "zh"}, {"", "zh-Hant"}, {"zh-Hans", "en"}} {
				src := language.Und
				if pair[0] != "" {
					src = language.MustParse(pair[0])
				}
				rq := must(p.Prepare(translate.Input{Text: "Bonjour, <b>monde</b> & \"amis\".", Source: src, Target: language.MustParse(pair[1])}))
				rq.Text = "Bonjour, <b>monde</b> & \"amis\"."
				text, u, err := p.Send(bg, rq)
				if err != nil {
					t.Fatal(err)
				}
				h := ep.got()[len(ep.got())-1]
				from := pair[0]
				if from == "" {
					from = "und"
				}
				fmt.Fprintf(&sb, "# %s -> %s\n%s %s\nContent-Type: %s\nUser-Agent: %s\nCookie: %q\n\n%s\n\n=> %q (served by %s)\n\n",
					from, pair[1], h.method, h.uri, h.ctype, h.agent, h.cookie, h.body, text, u.ServedBy)
			}
			golden.Assert(t, "wire/"+id, sb.String())
		})
	}
}

// An invalid or oversized reply body is one classified error; so is a Google
// reply mixing a valid segment with one holding no text, which would
// otherwise pass for the whole paragraph's translation.
//
//dsh:test DH-T-XMISC-5
func TestWebBadReplyIsOneClassifiedError(t *testing.T) {
	for _, tc := range []struct{ id, reply string }{
		{web.Bing, `not json`},
		{web.Bing, `[{"translations":[]}]`},
		{web.Google, `{"x":1}`},
		{web.Google, `[[[null]]]`},
		{web.Google, `[[["Hello, ","Bonjour, "],[null,"monde."]]]`},
		{web.Google, `[[["Hello, ","Bonjour, "],[]]]`},
		{web.Google, `[[["Hello, ","Bonjour, "],[7,"monde."]]]`},
		{web.Bing, `[{"translations":[{"text":"` + strings.Repeat("x", 64) + `"}]}]`},
	} {
		ep := newEndpoint(t, tc.reply)
		gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.Translation: {Enabled: true, Endpoint: ep.srv.URL}}}, nil)
		p := must(web.New(tc.id, web.Config{Enabled: true, BingEndpoint: ep.srv.URL, GoogleEndpoint: ep.srv.URL, MaxResponseBytes: 64}, gate, egress.New(egress.Config{}), nil))
		rq := must(p.Prepare(translate.Input{Text: "x", Target: language.English}))
		rq.Text = "x"
		if _, _, err := p.Send(bg, rq); herr.Kind(err) != web.CodeBadResponse {
			t.Errorf("%s reply %.20q: err = %v, want %s", tc.id, tc.reply, err, web.CodeBadResponse)
		}
	}
}

// An endpoint that is plain HTTP off loopback, names credentials or carries a
// fragment is refused before any provider exists.
func TestWebRefusesABadEndpoint(t *testing.T) {
	for _, e := range []string{"http://example.com/t", "https://u:p@example.com/t", "https://example.com/t#x", "example.com"} {
		if err := (web.Config{BingEndpoint: e}).Validate(); herr.Kind(err) != translate.CodeInvalid {
			t.Errorf("endpoint %q: err = %v, want %s", e, err, translate.CodeInvalid)
		}
	}
	if err := (web.Config{}).Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
}
