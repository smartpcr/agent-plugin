package builtin_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// deepSeekReply is one Anthropic Messages stream answering "pong".
const deepSeekReply = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"pong\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// K22 of DSH-M2-GAPS (context2-route-item A): a layer that inserts llm.deepseek
// over the test's own loopback Anthropic Messages server, with the key a secret
// reference human.secrets resolves from the home's file store, answers one headless
// turn: the server, not deepseek.BaseURL, gets exactly one POST /v1/messages
// and the one listing read, each carrying the resolved key.
//
// The plan names human.secrets' env backend, but the release component builds
// only the file store (interaction-credentials.md sec. 6 orders the launch
// environment after it). The operator approved this isolated encrypted-file
// fixture for the test (stale-plan-constraint-deepseek-secret-backend); the
// test seeds the store before the run.
func TestReleaseDeepSeekAnswersThroughALayer(t *testing.T) {
	const key = "dshtest-deepseek-key-value"
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" key="+r.Header.Get("x-api-key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, deepSeekReply)
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	layer := filepath.Join(root, "deepseek.yml")
	writeFile(t, layer, fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
        key: secret://dshtest/deepseek-key
    - id: human.secrets
      name: human.secrets
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
- id: cli.headless
  name: cli.headless
  merge:
    route: deepseek-official
    model: deepseek-chat
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, jsonQuote(t, srv.URL)))
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "x\n")
	env := releaseHome(root)
	ref, err := secret.Parse("secret://dshtest/deepseek-key")
	if err != nil {
		t.Fatal(err)
	}
	layout := home.New(filepath.Join(root, "dsh_home"))
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	store := secret.NewStore(file.New(layout.Secrets(), file.Options{}))
	if _, err := store.Set(context.Background(), ref, secret.NewValue(key), ""); err != nil {
		t.Fatal(err)
	}
	code, out := headlessRun(t, workdir, layer, env, "ping")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, `"text":"pong"`) {
		t.Errorf("the run did not return the scripted text:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	// The call is an access, so the route also reads its vendor listing once,
	// with the same key at the same origin (DH-D-LLM-5); nothing else is sent.
	got := slices.Sorted(slices.Values(calls))
	if want := []string{"GET /models key=" + key, "POST /v1/messages key=" + key}; !slices.Equal(got, want) {
		t.Errorf("server calls = %q, want %q", calls, want)
	}
	if strings.Contains(out, key) {
		t.Errorf("the run's output shows the key:\n%s", out)
	}
}
