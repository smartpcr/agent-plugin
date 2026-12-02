package conversation_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// M3-C-10: each confirmed continuation failure code maps to its status, a
// retry hint and a detail key with en and zh text.
func TestFailureCodesMapToProblems(t *testing.T) {
	want := map[vocab.Code]int{
		vocab.CodeEmptyResponse: http.StatusServiceUnavailable,
		vocab.CodeRateLimit:     http.StatusTooManyRequests,
		vocab.CodeServer:        http.StatusServiceUnavailable,
		vocab.CodeTimeout:       http.StatusServiceUnavailable,
		vocab.CodeTransport:     http.StatusServiceUnavailable,
		vocab.CodeStreamClosed:  http.StatusServiceUnavailable,
	}
	if len(conversation.ContinuableCodes) != len(want) {
		t.Fatalf("continuable codes = %v, want the six", conversation.ContinuableCodes)
	}
	keys := map[string]bool{}
	for _, code := range conversation.ContinuableCodes {
		status, ok := want[code]
		if !ok {
			t.Errorf("unexpected continuable code %s", code)
			continue
		}
		err := fmt.Errorf("turn: %w", &vocab.Failure{Code: code, RetryAfter: 1500 * time.Millisecond})
		m := conversation.Map(err)
		if m.Status != status || m.Code != "" {
			t.Errorf("%s: status %d code %q, want %d and a bare status", code, m.Status, m.Code, status)
		}
		if m.RetryAfter != 2 {
			t.Errorf("%s: retry after %d, want 2", code, m.RetryAfter)
		}
		if m.Detail.Key == "" || keys[m.Detail.Key] {
			t.Errorf("%s: detail key %q is empty or shared", code, m.Detail.Key)
		}
		keys[m.Detail.Key] = true
		if m.Detail.En == "" || m.Detail.Zh == "" || m.Detail.En == m.Detail.Zh {
			t.Errorf("%s: detail %+v lacks an en and a zh text", code, m.Detail)
		}
		p := conversation.ProblemOf(err, "zh")
		if p.Detail != m.Detail.Zh || p.RetryAfter != 2 || p.Status != status {
			t.Errorf("%s: problem %+v", code, p)
		}
	}
	if m := conversation.Map(&vocab.Failure{Code: vocab.CodeServer}); m.RetryAfter != 1 {
		t.Errorf("retry after without a hint = %d, want 1", m.RetryAfter)
	}
}

func TestCommandErrorsMapToProblems(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{conversation.ErrInvalid, http.StatusBadRequest, "web/bad-request"},
		{conversation.ErrModelUnavailable, http.StatusUnprocessableEntity, "web/bad-request"},
		{fmt.Errorf("x: %w", &llm.UnknownRouteError{ID: "vendor/model-"}), http.StatusBadRequest, "web/bad-request"},
		{conversation.ErrNotContinuable, http.StatusConflict, ""},
		{fmt.Errorf("x: %w", store.ErrOwned), http.StatusConflict, "session/writer-held"},
		{store.ErrNotFound, http.StatusNotFound, ""},
		{&vocab.Failure{Code: vocab.CodeAuth}, http.StatusInternalServerError, "web/internal"},
	}
	for _, c := range cases {
		m := conversation.Map(c.err)
		if m.Status != c.status || m.Code != c.code || m.RetryAfter != 0 {
			t.Errorf("Map(%v) = %+v, want %d %q", c.err, m, c.status, c.code)
		}
	}
	if d := conversation.Map(conversation.ErrModelUnavailable).Detail; d != conversation.NotAvailable() {
		t.Errorf("model-unavailable detail = %+v, want not available yet", d)
	}
}
