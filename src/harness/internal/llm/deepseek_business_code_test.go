package llm_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/deepseek"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// Known limit D-7 (UP-DEBT-marker protocol.ts:245, M4-C-24): a fake vendor on
// loopback answers HTTP 200 with business code 40001, in either envelope. The
// turn ends with the generic provider error (llm/server) showing 40001 and no
// wording specific to the code, because the vendor publishes no code list.
func TestDeepSeekBusinessCodeIsGenericProviderError(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"error envelope", `{"error":{"message":"refused","type":"","code":40001}}`},
		{"business envelope", `{"code":0,"msg":"","data":{"biz_code":40001,"biz_msg":"refused","biz_data":null}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if r.Method != http.MethodPost || r.URL.Path != "/anthropic/v1/messages" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				posts++
				w.Header().Set("content-type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)

			h, _ := dsSession(t)
			rt := dsRuntime(t, transport.Over(srv.Client().Transport, transport.Options{}), srv.URL+"/anthropic", keyStore())
			f := attemptOnce(t, rt, h).records[0].Finish.Failure
			if posts != 1 {
				t.Fatalf("posts = %d, want 1", posts)
			}
			if f == nil || f.Code != vocab.CodeServer || f.Status != http.StatusOK {
				t.Fatalf("failure = %+v, want the generic %s on status 200", f, vocab.CodeServer)
			}
			if !strings.Contains(f.Message, "unknown vendor error \"40001\"") {
				t.Fatalf("message %q does not carry the business code", f.Message)
			}
			for k := range deepseek.BusinessCodes {
				if strings.Contains(f.Message, k) {
					t.Fatalf("message %q carries the code-specific text %q", f.Message, k)
				}
			}
		})
	}
}
