package builtin_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// DH-D-LLM-4 (impl.md 23.1): a layer that inserts a keyed route item over the
// test's loopback fake provider, with the key a secret reference human.secrets
// resolves from the home's file store, answers one headless turn. The fake gets
// exactly one POST on the wire's path, the key travels only in the wire's auth
// header, and the output never shows it. With no layer no shipped profile mounts
// the item (TestReleaseProfilesMountNoModelRoute), so nothing leaves the machine
// by default.
func TestReleaseKeyedRouteAnswersThroughALayer(t *testing.T) {
	for _, c := range []struct {
		item, route, model, path, header string
		reply                            model.Response
	}{
		{builtin.OpenAIChatName, "openai-chat", "gpt-test", "/v1/chat/completions", "Authorization", model.ChatText("pong")},
		{builtin.OpenAIResponsesName, "openai-responses", "gpt-test", "/v1/responses", "Authorization", model.RespText("pong")},
		{builtin.GeminiName, "gemini", "gemini-test", "/v1/models/gemini-test:streamGenerateContent", "X-Goog-Api-Key", model.GeminiText("pong")},
	} {
		t.Run(c.route, func(t *testing.T) {
			const key = "dshtest-keyed-key-value"
			p := model.NewProvider(t, c.reply)
			root := t.TempDir()
			layer := filepath.Join(root, "keyed.yml")
			writeFile(t, layer, fmt.Sprintf(`- insert:
    - id: keyed
      name: %[2]s
      config:
        baseURL: %[1]s
        key: secret://dshtest/keyed-key
        models: [%[4]s]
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
    route: %[3]s
    model: %[4]s
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, jsonQuote(t, p.URL+"/v1"), c.item, c.route, c.model))
			workdir := filepath.Join(root, "work")
			writeFile(t, filepath.Join(workdir, "README.md"), "x\n")
			ref, err := secret.Parse("secret://dshtest/keyed-key")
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
			code, out := headlessRun(t, workdir, layer, releaseHome(root), "ping")
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if !strings.Contains(out, `"text":"pong"`) {
				t.Errorf("the run did not return the scripted text:\n%s", out)
			}
			seen := p.Seen()
			if len(seen) != 1 || seen[0].Method != "POST" || seen[0].Path != c.path {
				t.Errorf("provider requests = %+v, want one POST %s", seen, c.path)
			}
			if at := p.KeyAt(key); !slices.Equal(at, []string{c.header}) {
				t.Errorf("the key travelled in %v, want only %s", at, c.header)
			}
			if strings.Contains(out, key) {
				t.Errorf("the run's output shows the key:\n%s", out)
			}
		})
	}
}

// Two routes of one protocol, added by the settings page (each with its entry id
// as its route id and its own key), mount side by side in a real runtime:
// neither is refused as a duplicate, and the headless run reaches the one it
// names, with that route's key. Both go to the one consented model-request
// endpoint; the egress permit names no other.
func TestReleaseKeyedRoutesOfOneProtocolStayDistinct(t *testing.T) {
	p := model.NewProvider(t, model.ChatText("pong"))
	root := t.TempDir()
	layer := filepath.Join(root, "keyed.yml")
	writeFile(t, layer, fmt.Sprintf(`- insert:
    - id: work
      name: %[2]s
      config:
        route: work
        baseURL: %[1]s
        key: secret://work/api-key
        models: [gpt-test]
    - id: home
      name: %[2]s
      config:
        route: home
        baseURL: %[1]s
        key: secret://home/api-key
        models: [gpt-test]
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
    route: home
    model: gpt-test
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, jsonQuote(t, p.URL+"/v1"), builtin.OpenAIChatName))
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "x\n")
	layout := home.New(filepath.Join(root, "dsh_home"))
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	store := secret.NewStore(file.New(layout.Secrets(), file.Options{}))
	for _, id := range []string{"work", "home"} {
		ref, err := secret.Parse("secret://" + id + "/api-key")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Set(context.Background(), ref, secret.NewValue("dshtest-"+id+"-key"), ""); err != nil {
			t.Fatal(err)
		}
	}
	code, out := headlessRun(t, workdir, layer, releaseHome(root), "ping")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, `"text":"pong"`) {
		t.Errorf("the run did not answer through route home:\n%s", out)
	}
	if n := len(p.Seen()); n != 1 {
		t.Errorf("the provider got %d requests, want 1", n)
	}
	if at := p.KeyAt("dshtest-home-key"); !slices.Equal(at, []string{"Authorization"}) {
		t.Errorf("route home's key travelled in %v, want only Authorization", at)
	}
	if at := p.KeyAt("dshtest-work-key"); len(at) != 0 {
		t.Errorf("route work's key travelled in %v on a run of route home", at)
	}
}
