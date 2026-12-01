package llm_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/gemini"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openaichat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openairesp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// keyedWire is one keyed wire under the loopback scenarios: its route
// constructor, its default route id and key reference, its recorded frames, the
// request path it posts to and the header that must carry the key.
type keyedWire struct {
	wire     llm.Wire
	route    func(keyed.Config) (llm.Route, error)
	id       vocab.RouteID
	key      secret.Ref
	toolCall func() model.Response
	text     func(string) model.Response
	limited  func(string) model.Response
	badKey   func(string) model.Response
	broken   func() model.Response
	path     string
	auth     string // canonical header name
	authVal  string // the header's value for fakeKey
	model    string // "" is keyedModel
}

const keyedModel = "test-model"

var keyedWires = []keyedWire{{
	wire: llm.WireOpenAIChat, route: openaichat.Route, id: openaichat.RouteID, key: openaichat.KeyRef,
	toolCall: model.ChatToolCallTurn, text: model.ChatText, limited: model.ChatRateLimited,
	badKey: model.ChatBadKey, broken: model.ChatStreamError,
	path: "/v1/chat/completions", auth: "Authorization", authVal: "Bearer " + fakeKey,
}, {
	wire: llm.WireGemini, route: gemini.Route, id: gemini.RouteID, key: gemini.KeyRef,
	toolCall: model.GeminiToolCallTurn, text: model.GeminiText, limited: model.GeminiRateLimited,
	badKey: model.GeminiBadKey, broken: model.GeminiStreamError,
	path: "/v1/models/" + keyedModel + ":streamGenerateContent", auth: "X-Goog-Api-Key", authVal: fakeKey,
}, {
	wire: llm.WireOpenAIResponses, route: openairesp.Route, id: openairesp.RouteID, key: openairesp.KeyRef,
	toolCall: model.RespToolCallTurn, text: model.RespText, limited: model.RespRateLimited,
	badKey: model.RespBadKey, broken: model.RespStreamError,
	path: "/v1/responses", auth: "Authorization", authVal: "Bearer " + fakeKey,
}, {
	// The Anthropic Messages wire's keyed route is DeepSeek's, whose model list
	// is its own catalogue.
	wire: llm.WireAnthropic, route: deepSeekRoute, id: deepseek.RouteID, key: deepseek.KeyRef, model: dsModel,
	toolCall: model.MsgToolCallTurn, text: model.MsgText, limited: model.MsgRateLimited,
	badKey: model.MsgBadKey, broken: model.MsgStreamError,
	path: "/v1/v1/messages", auth: "X-Api-Key", authVal: fakeKey,
}}

func deepSeekRoute(c keyed.Config) (llm.Route, error) {
	return deepseek.Route(deepseek.Config{BaseURL: c.BaseURL, Secrets: c.Secrets, Transport: c.Transport, Retry: c.Retry})
}

// modelName is the model the row's turns run on.
func (w keyedWire) modelName() string {
	if w.model != "" {
		return w.model
	}
	return keyedModel
}

func keyedStore(ref secret.Ref, key string) *secret.Store {
	return secret.NewStore(secret.EnvSource(func(name string) (string, bool) {
		return key, name == ref.EnvName() && key != ""
	}))
}

func keyedRuntime(t *testing.T, w keyedWire, p *model.Provider, keys *secret.Store) *llm.Runtime {
	t.Helper()
	route := must(w.route(keyed.Config{
		BaseURL: p.URL + "/v1", Secrets: keys, Transport: egressTransport(t, p.URL),
		Models: []llm.Model{{Name: keyedModel}},
		Retry:  llm.RetryPolicy{Mode: llm.RetryBounded, MaxRetries: 2, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond, Jitter: llm.NoJitter},
	}))
	if route.Wire != w.wire {
		t.Fatalf("route wire = %q, want %q", route.Wire, w.wire)
	}
	rt := llm.New()
	must(rt.Register(string(w.wire), route))
	return rt
}

// frames renders the normalized stream one chunk per line.
func frames(t *testing.T, chunks []vocab.Chunk) string {
	t.Helper()
	var b strings.Builder
	for _, c := range chunks {
		fmt.Fprintf(&b, "%T %s\n", c, must(json.Marshal(c)))
	}
	return b.String()
}

// Scenario "Every keyed wire streams a tool call" (TC-01, service:loopback-http):
// each driver runs a recorded turn ending in tool calls against its fake; the
// normalized frames equal testdata/llm/<wire>-toolcall.golden and the fake saw
// the key only in the wire's auth header.
func TestKeyedWireStreamsToolCall(t *testing.T) {
	for _, w := range keyedWires {
		t.Run(string(w.wire), func(t *testing.T) {
			h, _ := routeSession(t, w.id)
			p := model.NewProvider(t, w.toolCall())
			rt := keyedRuntime(t, w, p, keyedStore(w.key, fakeKey))
			prep := must(rt.Prepare(bg, w.id, w.modelName(), vocab.Controls{}))
			sink := &recordingSink{h: h}
			chunks, fins := drain(prep.Stream(bg, must(h.NextRequest()), sink))
			if len(fins) != 1 || fins[0].Reason != vocab.FinishToolCalls || len(sink.records) != 1 || !sink.records[0].Succeeded() {
				t.Fatalf("finishes %+v, records %d", fins, len(sink.records))
			}
			golden.Assert(t, "llm/"+string(w.wire)+"-toolcall", frames(t, chunks))
			seen := p.Seen()
			if len(seen) != 1 || seen[0].Path != w.path || seen[0].Header.Get(w.auth) != w.authVal {
				t.Fatalf("fake saw %d requests, path %q", len(seen), seen[0].Path)
			}
			if at := p.KeyAt(fakeKey); !slices.Equal(at, []string{w.auth}) {
				t.Fatalf("the key reached %v, want only %s", at, w.auth)
			}
			if strings.Contains(must(sink.records[0].Draft()).Raw(), fakeKey) {
				t.Fatal("the key reached the settled record")
			}
		})
	}
}

// A retryable failure frame is retried on the same route: Complete settles the
// rate-limited attempt, waits and succeeds on the second.
func TestKeyedWireRetries(t *testing.T) {
	for _, w := range keyedWires {
		t.Run(string(w.wire), func(t *testing.T) {
			h, _ := routeSession(t, w.id)
			ask := must(h.Append(bg, must(summaryAsk.Draft(askPayload{Hint: "x"}))))
			p := model.NewProvider(t, w.limited("0"), w.text("ok"))
			rt := keyedRuntime(t, w, p, keyedStore(w.key, fakeKey))
			sink := &recordingSink{h: h}
			msg, err := rt.Complete(bg, must(h.RequestFrom(ask.Seq)), sink)
			if err != nil {
				t.Fatal(err)
			}
			if got := msg.Blocks(); len(got) != 1 || got[0].Text == nil || got[0].Text.Text != "ok" {
				t.Fatalf("message = %+v", got)
			}
			if len(sink.records) != 2 || len(p.Seen()) != 2 {
				t.Fatalf("records %d, requests %d; want 2 and 2", len(sink.records), len(p.Seen()))
			}
			if f := sink.records[0].Finish.Failure; f == nil || f.Code != vocab.CodeRateLimit || f.Class != vocab.Transient {
				t.Fatalf("first attempt = %+v, want a transient rate limit", f)
			}
		})
	}
}

// SP-11: a vendor echoing the key, an in-stream error and a missing key settle
// as failures that hold no key; a missing key sends nothing.
func TestKeyedWireFailuresHoldNoKey(t *testing.T) {
	for _, w := range keyedWires {
		t.Run(string(w.wire), func(t *testing.T) {
			for name, tc := range map[string]struct {
				Response model.Response
				code     vocab.Code
			}{
				"bad key":      {w.badKey(fakeKey), vocab.CodeAuth},
				"stream error": {w.broken(), vocab.CodeServer},
			} {
				h, _ := routeSession(t, w.id)
				p := model.NewProvider(t, tc.Response)
				a := settleOnce(t, keyedRuntime(t, w, p, keyedStore(w.key, fakeKey)), w, h)
				f := a.Finish.Failure
				if f == nil || f.Code != tc.code {
					t.Fatalf("%s: failure = %+v, want %s", name, f, tc.code)
				}
				if strings.Contains(must(a.Draft()).Raw(), fakeKey) || strings.Contains(f.Error(), fakeKey) {
					t.Fatalf("%s: the key leaked: %s", name, f.Message)
				}
			}
			h, _ := routeSession(t, w.id)
			p := model.NewProvider(t)
			a := settleOnce(t, keyedRuntime(t, w, p, keyedStore(w.key, "")), w, h)
			if f := a.Finish.Failure; f == nil || f.Code != vocab.CodeMissingCredential {
				t.Fatalf("missing key: failure = %+v", f)
			}
			if n := len(p.Seen()); n != 0 {
				t.Fatalf("a request without a key was sent (%d)", n)
			}
		})
	}
}

func settleOnce(t *testing.T, rt *llm.Runtime, w keyedWire, h session.Handle) llm.Attempt {
	t.Helper()
	prep := must(rt.Prepare(bg, w.id, w.modelName(), vocab.Controls{}))
	sink := &recordingSink{h: h}
	drain(prep.Stream(bg, must(h.NextRequest()), sink))
	if len(sink.records) != 1 {
		t.Fatalf("settlements = %d, want 1", len(sink.records))
	}
	return sink.records[0]
}
