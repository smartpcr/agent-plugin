package builtin_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// toolUseReply is one Anthropic Messages stream calling tool name with input.
func toolUseReply(t *testing.T, name string, input any) string {
	t.Helper()
	args, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	partial, err := json.Marshal(string(args))
	if err != nil {
		t.Fatal(err)
	}
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_env\",\"name\":" + strconv.Quote(name) + ",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":" + string(partial) + "}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
}

// Scenario (Stage 6.5, INV-6): "Plain secret never in a child environment".
// The real testhook dsh runs on a temp home whose keychain is the
// directory-backed fake DSH_TESTHOOK_KEYCHAIN names. `dsh secret set` stores the
// DeepSeek key through human.secrets with backend keychain; a headless run then
// resolves it for llm.deepseek over a loopback vendor, which answers with one
// shell call dumping the child's environment to a file. The vendor got the key,
// the store file and the dump hold no byte of it, and the fake keychain holds
// exactly the store's data key.
func TestReleaseKeychainKeyNeverReachesAShellChild(t *testing.T) {
	const key = "dshtest-keychain-provider-key-7f3a"
	bin := dshbin.Path(t, "testhook")
	root := t.TempDir()
	ring := filepath.Join(root, "ring")
	dump := filepath.Join(root, "child-env.txt")
	env := releaseHome(root, keychain.TestHookEnv+"="+ring, "DSH_DEEPSEEK_API_KEY=", "DEEPSEEK_API_KEY=")

	shell, command := "bash", "env > "+shellQuote(dump, false)
	if runtime.GOOS == "windows" {
		shell = "pwsh"
		command = "Get-ChildItem env: | ForEach-Object { $_.Name + '=' + $_.Value } | Set-Content -LiteralPath " + shellQuote(dump, true)
	}

	var mu sync.Mutex
	var calls []string
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		n := len(calls)
		calls = append(calls, r.Method+" "+r.URL.Path+" key="+r.Header.Get("x-api-key"))
		bodies = append(bodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 0 {
			_, _ = io.WriteString(w, toolUseReply(t, shell, map[string]any{"command": command}))
			return
		}
		_, _ = io.WriteString(w, deepSeekReply)
	}))
	t.Cleanup(srv.Close)

	// Admin commands take no --layer: the admin profile's own layer in the home
	// moves its store's key into the keychain, as an operator would.
	layout := home.New(filepath.Join(root, "dsh_home"))
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	writeFile(t, profile.LayerPath(layout.Root(), profile.Admin), "- id: secrets\n  merge:\n    backend: keychain\n")
	set := exec.Command(bin, "secret", "set", "dshtest/deepseek-key")
	set.Env, set.Stdin = append(os.Environ(), env...), strings.NewReader(key)
	var setOut bytes.Buffer
	set.Stdout, set.Stderr = &setOut, &setOut
	if err := set.Run(); err != nil {
		t.Fatalf("dsh secret set: %v\n%s", err, setOut.String())
	}

	raw, err := os.ReadFile(filepath.Join(layout.Secrets(), file.StoreFileName))
	if err != nil {
		t.Fatalf("secret set wrote no store under the temp home: %v", err)
	}
	if bytes.Contains(raw, []byte(key)) {
		t.Fatal("the store file holds the plaintext key")
	}
	if _, err := os.Stat(filepath.Join(layout.Secrets(), file.KeyFileName)); err == nil {
		t.Fatal("backend keychain left a store.key beside the store")
	}
	items, _ := filepath.Glob(filepath.Join(ring, "*"))
	if len(items) != 1 {
		t.Fatalf("the fake keychain holds %d items, want the store's data key only", len(items))
	}

	layer := filepath.Join(root, "deepseek.yml")
	writeFile(t, layer, fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
        key: secret://dshtest/deepseek-key
    - id: human.secrets
      name: human.secrets
      config:
        backend: keychain
    - id: sandbox.local
      name: sandbox.local
      config:
        canaryDir: %[2]s
    - id: shells
      name: shellexec.testkit-shells
    - id: shellexec.tools
      name: shellexec.tools
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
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
      shellexec.tools: {}
      fs.tools: null
`, jsonQuote(t, srv.URL), jsonQuote(t, t.TempDir())))
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "x\n")
	h, err := launcher.Run(t, releaseWithin, launcher.Program{
		Argv: []string{bin, "--layer", layer, "headless", "--json", "dump the environment"},
		Dir:  workdir, Env: env, MaxOutput: 4 << 20,
	})
	out := h.Stdout.String() + h.Stderr.String()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if code := h.Process.ExitCode(); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}

	mu.Lock()
	defer mu.Unlock()
	want := "POST /v1/messages key=" + key
	if len(calls) != 2 || calls[0] != want || calls[1] != want {
		t.Fatalf("vendor calls = %q, want two %q (the key resolved through the keychain-wrapped store)", calls, want)
	}
	if !bytes.Contains(bodies[1], []byte("toolu_env")) {
		t.Errorf("the second request carries no result of the shell call:\n%s", bodies[1])
	}
	got, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("the shell child wrote no environment dump: %v\n%s", err, out)
	}
	if !bytes.Contains(bytes.ToUpper(got), []byte("PATH=")) {
		t.Fatalf("the dump is not an environment listing:\n%s", got)
	}
	if bytes.Contains(got, []byte(key)) {
		t.Errorf("the shell child's environment holds the provider key:\n%s", got)
	}
	if strings.Contains(out, key) {
		t.Errorf("the run's output shows the key:\n%s", out)
	}
}

// shellQuote quotes a literal path for pwsh or POSIX sh.
func shellQuote(s string, pwsh bool) string {
	if pwsh {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
