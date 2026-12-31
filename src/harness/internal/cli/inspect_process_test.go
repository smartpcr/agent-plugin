package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

const refInspect = "secret://dshtest/inspect-model"

// inspectRow is one line of the page of outbound requests: its number, status,
// time and address.
var inspectRow = regexp.MustCompile(`<tr data-exchange="(\d+)" data-status="(\d+)"><td>(\d\d:\d\d:\d\d\.\d{3}Z)</td>.*?<a href="[^"]*">([^<]*)</a>`)

// Scenario "The built host lists its own keyed model request masked" (P-283 (6)):
// the built dsh web with x.inspect on has one turn on a keyed route to a server of
// this test, which is the witness that the key left the host unchanged, while
// neither the owner's page nor the request's detail holds it. No failure prints the
// key (uploadRun's redact) or the server's copy of it.
func TestInspectListsAKeyedLoopbackModelRequest(t *testing.T) {
	r := &uploadRun{t: t, home: procHome(t)}
	r.log = filepath.Join(r.home, "host.log")
	if err := home.Ensure(home.New(r.home)); err != nil {
		t.Fatal(err)
	}
	key := "inspect-" + rand.Text()
	var mu sync.Mutex
	var paths, sent []string
	answer := model.ChatText("noted").Body
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		_, _ = io.Copy(io.Discard, rq.Body)
		mu.Lock()
		paths, sent = append(paths, rq.URL.Path), append(sent, rq.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(provider.Close)
	r.set(refInspect, key)

	bundle, err := os.ReadFile(filepath.Join("..", "boot", "profile", "bundles", "x.inspect.yml"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := json.Marshal(r.log)
	if err != nil {
		t.Fatal(err)
	}
	temphome.UserLayer(t, r.home, string(bundle)+fmt.Sprintf(`- id: x.inspect
  disabled: false
- id: logging
  merge: {destination: file, level: debug, path: %[1]s}
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request: {enabled: true, endpoint: "%[2]s"}
- insert:
    - id: route-local
      name: llm.openai-chat
      config: {route: local, baseURL: "%[2]s", key: "%[3]s", models: [m-1]}
    - id: catalogue
      name: llm.catalogue
      config:
        default: local
        entries:
          - {id: local, route: local, model: m-1, wire: openai-chat, displayName: Local, contextWindow: 100000}
`, log, provider.URL+"/v1", refInspect))
	r.start(dshbin.Path(t))

	dir := filepath.Join(r.home, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var ws struct {
		ID string `json:"id"`
	}
	r.send(http.MethodPost, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	r.send(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "route": {"local"}, "model": {"m-1"}, "requestId": {"inspect"}}, &created)
	r.send(http.MethodPost, "/sessions/"+url.PathEscape(created.Session)+"/prompt", url.Values{"text": {"Say noted."}, "requestId": {"turn-1"}}, nil)

	// The rows of this server whose answer has come; the host may ask others.
	var page string
	var rows [][]string
	ctx, cancel := context.WithTimeout(t.Context(), uploadWithin)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		var code int
		if code, page = r.host.get(r.host.origin + "/debug/http"); code != http.StatusOK {
			r.fatalf("/debug/http answered %d\nhost log:\n%s", code, r.hostLog())
		}
		rows = slices.DeleteFunc(inspectRow.FindAllStringSubmatch(page, -1), func(m []string) bool {
			return !strings.HasPrefix(m[4], provider.URL+"/") || m[2] == "0"
		})
		return len(rows) > 0
	}); err != nil {
		r.fatalf("the page lists no answered request to %s: %v\n%s\nhost log:\n%s", provider.URL, err, page, r.hostLog())
	}
	if len(rows) != 1 || rows[0][2] != "200" || rows[0][4] != provider.URL+"/v1/chat/completions" {
		r.errorf("the page lists %q, want one request to %s/v1/chat/completions with status 200", rows, provider.URL)
	}
	code, detail := r.host.get(r.host.origin + "/debug/http?id=" + rows[0][1])
	if code != http.StatusOK || !strings.Contains(detail, `id="debug-exchange"`) || !strings.Contains(detail, "***") {
		r.errorf("the request's detail answered %d without the masked credential:\n%s", code, detail)
	}
	for name, body := range map[string]string{"page": page, "detail": detail} {
		if strings.Contains(body, key) {
			t.Errorf("the %s holds the key", name)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(paths, []string{"/v1/chat/completions"}) {
		t.Fatalf("the server received %q, want one model request", paths)
	}
	if sent[0] != "Bearer "+key {
		t.Error("the server received the request without the key unchanged")
	}
}
