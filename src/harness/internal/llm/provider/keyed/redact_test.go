package keyed_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// reply answers every request with status, a Request-Id and a body quoting the
// request's key, the shape of a provider that echoes what it was sent.
func reply(status int) rtFunc {
	return func(r *http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("Request-Id", "req-1")
		return &http.Response{StatusCode: status, Header: h, Request: r,
			Body: io.NopCloser(strings.NewReader("echo " + r.Header.Get("X-Key")))}, nil
	}
}

func attempt(t *testing.T, ctx context.Context, w keyed.Wire, c keyed.Config) ([]vocab.Chunk, []error) {
	t.Helper()
	r, err := keyed.Route(w, c)
	if err != nil {
		t.Fatal(err)
	}
	call, err := r.Adapter.Prepare(context.Background(), c.ID, "m", vocab.CallConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var chunks []vocab.Chunk
	var errs []error
	for ch, err := range call.Attempt(ctx, session.Request{}) {
		chunks, errs = append(chunks, ch), append(errs, err)
	}
	return chunks, errs
}

func failure(t *testing.T, err error) *vocab.Failure {
	t.Helper()
	var f *vocab.Failure
	if !errors.As(err, &f) {
		t.Fatalf("error = %v, want a *vocab.Failure", err)
	}
	return f
}

func wantMasked(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, key) || !strings.Contains(text, secret.Redacted) {
		t.Errorf("%s = %q, want the key masked", what, text)
	}
}

// A streamed Finish failure and a decode failure that quote the key are masked
// and take the response's request id; the stream stops at the decode failure.
func TestAttemptMasksStreamFailures(t *testing.T) {
	w := wire(nil)
	w.Decode = func(body io.Reader, _ transport.Classifier) iter.Seq2[vocab.Chunk, error] {
		b, _ := io.ReadAll(body)
		return func(yield func(vocab.Chunk, error) bool) {
			_ = yield(vocab.TextDelta{Text: "hi"}, nil) &&
				yield(vocab.Finish{Failure: transport.Fail(vocab.CodeServer, "%s", b)}, nil) &&
				yield(nil, transport.Fail(vocab.CodeMalformedResponse, "%s", b)) &&
				yield(vocab.TextDelta{Text: "after the failure"}, nil)
		}
	}
	c := config()
	c.Transport = transport.Over(reply(http.StatusOK), transport.Options{})
	chunks, errs := attempt(t, context.Background(), w, c)
	if len(chunks) != 3 {
		t.Fatalf("chunks = %#v, want the stream to stop at the decode failure", chunks)
	}
	if d, ok := chunks[0].(vocab.TextDelta); !ok || d.Text != "hi" || errs[0] != nil {
		t.Fatalf("first = %#v, %v", chunks[0], errs[0])
	}
	fin, ok := chunks[1].(vocab.Finish)
	if !ok || fin.Failure == nil || fin.Failure.RequestID != "req-1" {
		t.Fatalf("finish = %#v", chunks[1])
	}
	wantMasked(t, "finish failure", fin.Failure.Message)
	f := failure(t, errs[2])
	if f.Code != vocab.CodeMalformedResponse || f.RequestID != "req-1" {
		t.Fatalf("decode failure = %+v", f)
	}
	wantMasked(t, "decode failure", f.Message)
}

// An error response's classified message is masked before it settles.
func TestAttemptMasksClassifiedErrorBodies(t *testing.T) {
	w := wire(nil)
	w.Classify = func(status int, _ http.Header, body []byte) *vocab.Failure {
		f := transport.StatusFailure(status, nil, nil)
		f.Message += ": " + string(body)
		return f
	}
	c := config()
	c.Transport = transport.Over(reply(http.StatusUnauthorized), transport.Options{})
	_, errs := attempt(t, context.Background(), w, c)
	f := failure(t, errs[len(errs)-1])
	if f.Code != vocab.CodeAuth || f.Status != http.StatusUnauthorized {
		t.Fatalf("failure = %+v", f)
	}
	wantMasked(t, "classified failure", f.Message)
}

func TestAttemptSettlesBeforeSending(t *testing.T) {
	sent := false
	never := rtFunc(func(*http.Request) (*http.Response, error) { sent = true; return nil, errors.New("sent") })

	t.Run("encode failure", func(t *testing.T) {
		w := wire(nil)
		bad := transport.Fail(vocab.CodeInvalidRequest, "cannot encode")
		w.Encode = func(session.Request, string, vocab.CallConfig) ([]byte, []string, error) { return nil, nil, bad }
		c := config()
		c.Transport = transport.Over(never, transport.Options{})
		if _, errs := attempt(t, context.Background(), w, c); len(errs) != 1 || errs[0] != bad {
			t.Fatalf("errors = %v, want the encoder's", errs)
		}
	})
	t.Run("missing key", func(t *testing.T) {
		c := config()
		c.Secrets = secret.NewStore(secret.EnvSource(func(string) (string, bool) { return "", false }))
		c.Transport = transport.Over(never, transport.Options{})
		_, errs := attempt(t, context.Background(), wire(nil), c)
		if f := failure(t, errs[len(errs)-1]); f.Code != vocab.CodeMissingCredential {
			t.Fatalf("failure = %+v, want %s", f, vocab.CodeMissingCredential)
		}
	})
	if sent {
		t.Fatal("a request was sent")
	}
}

// A cancelled attempt returns the cancellation, not a transport failure.
func TestAttemptPassesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, errs := attempt(t, ctx, wire(nil), config())
	if len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("errors = %v, want context.Canceled", errs)
	}
}

func TestRedactorMasksWhatItWasGiven(t *testing.T) {
	var r keyed.Redactor
	if got := r.Mask("token tok-1"); got != "token tok-1" {
		t.Fatalf("zero redactor masked %q", got)
	}
	r.Add("tok-1", "", "session-2")
	if got, want := r.Mask("token tok-1 and session-2, tok-1 again"),
		"token "+secret.Redacted+" and "+secret.Redacted+", "+secret.Redacted+" again"; got != want {
		t.Fatalf("Mask = %q, want %q", got, want)
	}
}

func TestMaskedScrubsEverySettledText(t *testing.T) {
	var r keyed.Redactor
	r.Add("tok-1")
	plain := errors.New("no secret here")
	seq := func(yield func(vocab.Chunk, error) bool) {
		_ = yield(vocab.TextDelta{Text: "tok-1 is model text"}, nil) &&
			yield(nil, &vocab.Failure{Code: vocab.CodeAuth, Message: "bad tok-1", RequestID: "tok-1"}) &&
			yield(vocab.Finish{Failure: &vocab.Failure{Code: vocab.CodeServer, Message: "tok-1 failed"}}, nil) &&
			yield(nil, errors.New("dial with tok-1")) &&
			yield(nil, plain) &&
			yield(nil, context.Canceled)
	}
	var chunks []vocab.Chunk
	var errs []error
	for ch, err := range keyed.Masked("cloud", seq, r.Mask) {
		chunks, errs = append(chunks, ch), append(errs, err)
	}
	if len(errs) != 6 {
		t.Fatalf("got %d items, want 6", len(errs))
	}
	if d := chunks[0].(vocab.TextDelta); d.Text != "tok-1 is model text" {
		t.Errorf("model text was changed: %q", d.Text)
	}
	f := failure(t, errs[1])
	wantRedacted(t, "failure message", f.Message)
	wantRedacted(t, "failure request id", f.RequestID)
	wantRedacted(t, "finish failure", chunks[2].(vocab.Finish).Failure.Message)
	if f := failure(t, errs[3]); f.Code != vocab.CodeTransport || !strings.HasPrefix(f.Message, "cloud: ") {
		t.Errorf("masked plain error = %+v, want an llm/transport failure labelled cloud", f)
	} else {
		wantRedacted(t, "plain error", f.Message)
	}
	if errs[4] != plain || errs[5] != context.Canceled {
		t.Errorf("unchanged errors = %v, %v, want them passed as they are", errs[4], errs[5])
	}

	n := 0
	for range keyed.Masked("cloud", seq, r.Mask) {
		n++
		break
	}
	if n != 1 {
		t.Fatalf("Masked kept yielding after the consumer stopped")
	}
}

func wantRedacted(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, "tok-1") || !strings.Contains(text, secret.Redacted) {
		t.Errorf("%s = %q, want tok-1 masked", what, text)
	}
}
