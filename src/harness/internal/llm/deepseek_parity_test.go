package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

const (
	parityImageRef = "image:0000000000000000000000000000000000000000000000000000000000000001"
	parityImage    = "\x89PNG\r\n\x1a\nfake"
	parityListing  = `{"data":[
 {"id":"deepseek-v4","api_capabilities":{"anthropic_messages":{}},"input_modalities":["text","image"],"context_window":131072},
 {"id":"deepseek-chat","api_capabilities":{"anthropic_messages":{}},"input_modalities":["text"]}]}`
)

// frame is one exchange with the fake vendor, as the golden records it.
type frame struct {
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	Keyed      bool            `json:"keyed"`
	Status     int             `json:"status"`
	RetryAfter string          `json:"retryAfter,omitempty"`
	Body       json.RawMessage `json:"body,omitempty"`
}

// parityVendor serves the listing, rate-limits the first Messages request with
// Retry-After and answers the next from the success fixture.
type parityVendor struct {
	srv    *httptest.Server
	mu     sync.Mutex
	frames []frame
	posts  int
}

func newParityVendor(t *testing.T) *parityVendor {
	ok := loadFixture(t, "success")
	v := &parityVendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f := frame{Method: r.Method, Path: r.URL.Path, Keyed: r.Header.Get("x-api-key") == fakeKey}
		if len(body) > 0 {
			f.Body = body
		}
		v.mu.Lock()
		defer func() { v.frames = append(v.frames, f); v.mu.Unlock() }()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/models":
			f.Status = http.StatusOK
			_, _ = io.WriteString(w, parityListing)
		case r.Method == http.MethodPost && r.URL.Path == "/anthropic/v1/messages" && v.posts == 0:
			v.posts++
			f.Status, f.RetryAfter = http.StatusTooManyRequests, "2"
			w.Header().Set("retry-after", f.RetryAfter)
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(f.Status)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/anthropic/v1/messages":
			v.posts++
			f.Status = ok.status
			for k, vs := range ok.header {
				w.Header()[k] = vs
			}
			w.WriteHeader(ok.status)
			_, _ = w.Write(ok.body)
		default:
			f.Status = http.StatusNotFound
			w.WriteHeader(f.Status)
		}
	}))
	t.Cleanup(v.srv.Close)
	return v
}

func (v *parityVendor) seen() []frame {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]frame(nil), v.frames...)
}

// imageRequest is an auxiliary request on the deepseek route whose user
// message carries an image.
func imageRequest(t *testing.T) (session.Request, *recordingSink) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	svc := session.NewService(root, memstore.New(), session.Config{})
	h := must(svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	user := must(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("what is this?"), vocab.ImageBlock("image/png", parityImageRef)))
	must(h.AppendGroup(bg, []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: deepseek.RouteID})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	ask := must(h.Append(bg, must(summaryAsk.Draft(askPayload{Hint: "x"}))))
	return must(h.RequestFrom(ask.Seq)), &recordingSink{h: h}
}

// Stage 6.5 acceptance (DH-D-LLM-5): against a fake vendor the route reads the
// listing with the route's key, refuses an image for a model the listing
// declares text-only before any request, sends the image inline to a model
// that takes images, and backs off for the vendor's Retry-After on a 429
// before the retry succeeds. The exchanges are the recorded frames.
func TestDeepSeekVendorParityFrames(t *testing.T) {
	req, sink := imageRequest(t)
	assertImageParity(t, req, sink)
}

// assertImageParity sends req's image on the key route to a fake vendor, first
// to a text-only model and then to an image model, and asserts the recorded
// frames equal the llm/deepseek-image-backoff golden.
func assertImageParity(t *testing.T, req session.Request, sink *recordingSink) {
	t.Helper()
	v := newParityVendor(t)
	cfg := deepseek.Config{
		BaseURL: v.srv.URL + "/anthropic", Secrets: keyStore(),
		Transport: transport.Over(v.srv.Client().Transport, transport.Options{}),
		Images: func(_ context.Context, img vocab.Image) ([]byte, error) {
			if img.Ref != parityImageRef {
				return nil, errors.New("unknown image")
			}
			return []byte(parityImage), nil
		},
	}
	lister := must(deepseek.NewLister(cfg, deepseek.ListOptions{}))
	t.Cleanup(lister.Close)
	if _, err := lister.Refresh(bg); err != nil {
		t.Fatal(err)
	}
	cfg.Lister = lister
	vc := newVirtual()
	rt := llm.New(vc.options()...)
	must(rt.Register("deepseek", must(deepseek.Route(cfg))))

	_, err := rt.CompleteModel(bg, "deepseek-chat", req, sink)
	var f *vocab.Failure
	if !errors.As(err, &f) || f.Code != vocab.CodeUnsupportedContent {
		t.Fatalf("a text-only model's image: %v", err)
	}
	refused := len(v.seen())

	type result struct {
		m   vocab.Message
		err error
	}
	done := make(chan result, 1)
	go func() {
		m, err := rt.CompleteModel(bg, "deepseek-v4", req, sink)
		done <- result{m, err}
	}()
	if !vc.clk.BlockUntil(1, 5*time.Second) {
		t.Fatal("no back-off after the 429")
	}
	vc.clk.Advance(2 * time.Second)
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Complete never returned")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}

	frames := v.seen()
	if refused != 1 || len(frames) != 3 {
		t.Fatalf("frames %d after the refusal, %d in all", refused, len(frames))
	}
	if !strings.Contains(string(frames[2].Body), `"type":"image","source":{"type":"base64","media_type":"image/png"`) {
		t.Fatalf("the retry did not send the image inline: %s", frames[2].Body)
	}
	golden.Assert(t, "llm/deepseek-image-backoff", string(must(json.MarshalIndent(struct {
		Refused  string          `json:"refused"`
		Frames   []frame         `json:"frames"`
		Waits    []time.Duration `json:"waits"`
		Settled  []string        `json:"settled"`
		Finished string          `json:"finished"`
	}{string(f.Code), frames, vc.noted(), settledTypes(t, sink), string(r.m.Role())}, "", "  ")))+"\n")
}
