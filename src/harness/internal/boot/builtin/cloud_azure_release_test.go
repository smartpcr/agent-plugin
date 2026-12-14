//go:build dsh_azure

package builtin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/azureentra"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/cloudcred"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

// Scenario (M5-TC-14, service:dsh-process; P-60 (c)): two launcher-started dsh
// processes built with dsh_azure share one temp home whose headless profile layer
// mounts llm.azure-entra, lists cloudcred's Entra authority under
// sharing.kinds.model-request.origins and trusts its CA through egress
// extraCACerts. The home's shared token is expired, and the test holds the store
// lock until both processes have started their turn, so both find it expired and
// contend for the refresh. The authority sees one token request and the model
// sees its token on both requests.
func TestReleaseEntraRefreshOnceAcrossDshProcesses(t *testing.T) {
	const tenant, client, deployment = "cloudcred-tenant", "cloudcred-client", "gpt-dep"
	bin := dshbin.Path(t, "dsh_azure")
	cc := cloudcred.New(t, cloudcred.Options{})

	var mu sync.Mutex
	var bearers []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		bearers = append(bearers, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}`+"\n\n"+
			`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`+"\n\n"+
			"data: [DONE]\n\n")
	}))
	t.Cleanup(model.Close)

	shared := launcher.SharedHome(t)
	root := shared.Home.Root()
	ca := filepath.Join(t.TempDir(), "entra-ca.pem")
	writeFile(t, ca, string(cc.EntraCertPEM()))
	writeFile(t, profile.LayerPath(root, profile.Headless), fmt.Sprintf(`- insert:
    - id: azure
      name: llm.azure-entra
      config:
        endpoint: %[1]s
        models: [%[4]s]
        credentialOrigins: [%[2]s]
- id: egress
  merge:
    extraCACerts: [%[3]s]
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
        origins: [%[2]s]
- id: cli.headless
  name: cli.headless
  merge:
    route: azure-entra
    model: %[4]s
`, jsonQuote(t, model.URL), jsonQuote(t, cc.EntraURL()), jsonQuote(t, ca), deployment))

	secrets := shared.Home.Secrets()
	stale, _ := json.Marshal(map[string]any{"token": "expired", "expiresOn": time.Now().Add(-time.Minute)})
	writeFile(t, azureentra.TokenPath(secrets, azureentra.Identity{TenantID: tenant, ClientID: client}), string(stale))
	lock, err := fsx.Lock(context.Background(), filepath.Join(secrets, file.LockFileName))
	if err != nil {
		t.Fatal(err)
	}
	locked := true
	t.Cleanup(func() {
		if locked {
			_ = lock.Unlock()
		}
	})

	env := releaseHome(t.TempDir(), "AZURE_TENANT_ID="+tenant, "AZURE_CLIENT_ID="+client, "AZURE_CLIENT_SECRET=cloudcred-secret",
		"AZURE_AUTHORITY_HOST="+cc.EntraURL()+"/")
	work := filepath.Join(t.TempDir(), "work")
	writeFile(t, filepath.Join(work, "README.md"), "x\n")
	var hosts []*launcher.Host
	for range 2 {
		hosts = append(hosts, shared.Spawn(t, launcher.Program{
			Argv: []string{bin, "headless", "--json", "say ok"}, Dir: work, Env: env, MaxOutput: 4 << 20,
		}))
	}
	// Each process prints its turn's first event before the route asks for the
	// bearer, which waits for the lock held here.
	started, cancel := context.WithTimeout(context.Background(), releaseWithin)
	defer cancel()
	if err := procwait.Poll(started, func() bool { return hosts[0].Stdout.String() != "" && hosts[1].Stdout.String() != "" }); err != nil {
		t.Fatalf("a process printed no event while the store lock was held (%v):\n%s\n%s", err, hosts[0].Stderr.String(), hosts[1].Stderr.String())
	}
	if cc.Requests(cloudcred.Entra) != 0 {
		t.Fatal("a process reached the authority while the store lock was held")
	}
	locked = false
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	for i, h := range hosts {
		if !h.Await(releaseWithin) {
			t.Fatalf("process %d did not exit:\n%s", i, h.Stderr.String())
		}
		out := h.Stdout.String() + h.Stderr.String()
		if code := h.Process.ExitCode(); code != 0 || !strings.Contains(h.Stdout.String(), "ok") {
			t.Fatalf("process %d exit %d:\n%s", i, code, out)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	issued := cc.EntraTokens()
	if n := cc.Requests(cloudcred.Entra); n != 1 || len(issued) != 1 || len(bearers) != 2 || bearers[0] != issued[0] || bearers[1] != issued[0] {
		t.Fatalf("Entra token requests %d, issued %v; the model saw bearers %v; want one token used by both processes", n, issued, bearers)
	}
}
