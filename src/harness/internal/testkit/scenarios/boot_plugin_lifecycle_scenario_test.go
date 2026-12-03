//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// stubPluginPackage is the service:stub-plugin fixture the plugin directory runs.
const stubPluginPackage = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin/cmd/stub-plugin"

// boot3Wait bounds each wait for the host to reconcile a profile change.
const boot3Wait = 2 * time.Minute

// boot3Digest is the digest line dsh plugin inspect prints.
var boot3Digest = regexp.MustCompile(`(?m)^digest (sha256:[0-9a-f]+)$`)

// TestPluginDirectoryLifecycle is the DH-E-BOOT-3 scenario
// (docs/harness/areas/boot.md; DH-D-BOOT-9, DH-ADR-BOOT-10, DH-ADR-BOOT-12;
// implementation-plan Stage 6.4, guarded batch 34.9 on the WSL lane).
//
// Given the built dsh on Linux with its real sandbox backend, profile web on an
// empty home, and a plugin directory outside the home whose manifest requests
// tools.offer (the tool greet) and tools.call (the tool relay, which only calls
// a host tool), and a second version of it,
// When (1) inspect; (2) add granting tools.offer; (3) list; (4) the model calls
// greet and relay; (5) disable, enable; (6) the directory becomes version 2 and
// the entry restarts; (7) the replacement digest is approved and the entry
// restarts, list; (8) remove --purge; (9) add again, stop the host, start it
// with --safe,
// Then as boot.md's Then says; the one deviation is that step 7 approves the
// replacement with dsh plugin grant (the command this stage ships for a new
// digest) where the scenario text says add.
//
// Inputs: DSH_SCENARIO_BOOT3_LAYER, a layer over {endpoint} registering
// DSH_SCENARIO_BOOT3_ROUTE on the scripted endpoint {endpoint} with a
// scenario-local key and letting the session's tool calls run without asking;
// DSH_SCENARIO_BOOT3_MODEL, a model of that route.
//
//dsh:scenario DH-E-BOOT-3
func TestPluginDirectoryLifecycle(t *testing.T) {
	scenario.Run(t, "DH-E-BOOT-3", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_BOOT3_LAYER", "DSH_SCENARIO_BOOT3_ROUTE", "DSH_SCENARIO_BOOT3_MODEL"},
	}, func(s *scenario.S) {
		route, model := os.Getenv("DSH_SCENARIO_BOOT3_ROUTE"), os.Getenv("DSH_SCENARIO_BOOT3_MODEL")
		m := startScriptedModel(t)
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_BOOT3_LAYER", "a layer over {endpoint} on the scripted endpoint", map[string]string{"endpoint": m.URL}))
		env := []string{"DSH_HOME=" + s.Home}
		dsh := func(args ...string) dshRun { return dshIn(t, s, 2*time.Minute, env, args...) }
		must := func(step string, args ...string) dshRun {
			r := dsh(args...)
			if r.code != 0 {
				t.Fatalf("(%s) dsh %v exited %d:\n%s%s", step, args, r.code, r.stdout, r.stderr)
			}
			return r
		}
		dir := filepath.Join(s.TempDir(), "stub")
		stubBin := launcher.Build(t, ".", stubPluginPackage)
		boot3Version(t, dir, stubBin, "1.0.0")
		copyRoot := filepath.Join(s.Home, "plugins", "stub")

		// (1) Inspect: both capabilities, no process.
		r := must("1", "plugin", "inspect", dir)
		if !strings.Contains(r.stdout, "requests tools.offer") || !strings.Contains(r.stdout, "requests tools.call") {
			t.Errorf("(1) inspect does not print both requested capabilities:\n%s", r.stdout)
		}
		if p := boot3Procs(t, s.Home, 0); len(p) != 0 {
			t.Errorf("(1) inspect started plugin processes %v", p)
		}
		digest1 := boot3DigestOf(t, r.stdout)

		web := func(extra ...string) (*dshHost, *storageClient) {
			args := append([]string{"--home", s.Home, "--layer", layer}, extra...)
			h := startDshOnTerminal(t, env, s.Bin, append(args, "web", "--port", "0", "--no-open")...)
			t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
			return h, storageSignIn(t, t.Context(), storageLaunchLink(t, h, boot3Wait))
		}
		h, c := web()
		hostPid := h.pid()
		var ws struct {
			ID string `json:"id"`
		}
		s19JSON(t, c, "/workspaces", url.Values{"path": {s.Workspace}}, &ws)
		var created struct {
			Session string `json:"session"`
		}
		s19JSON(t, c, "/sessions", url.Values{"workspace": {ws.ID}, "route": {route}, "model": {model}, "requestId": {"boot3"}}, &created)
		turns := 0
		call := func(step string) map[string]string {
			turns++
			return boot3Turn(t, c, m, "/sessions/"+url.PathEscape(created.Session), strconv.Itoa(turns),
				scriptedCall{Name: "plugin__stub__greet", Args: map[string]any{}, Tag: step + " greet"},
				scriptedCall{Name: "plugin__stub__relay", Args: map[string]any{}, Tag: step + " relay"})
		}
		running := func(step string, not []int) []int {
			var got []int
			waitUntil(t, boot3Wait, "("+step+") a new plugin process under the host", func() bool {
				got = boot3Procs(t, s.Home, hostPid)
				return len(got) > 0 && !slices.ContainsFunc(got, func(p int) bool { return slices.Contains(not, p) })
			})
			return got
		}
		gone := func(step string, under int) {
			waitUntil(t, boot3Wait, "("+step+") no plugin process", func() bool { return len(boot3Procs(t, s.Home, under)) == 0 })
		}

		// (2) Add granting one capability: one entry with digest and one grant,
		// the approved copy, and a child process of the host.
		must("2", "plugin", "add", "--profile", "web", "--digest", digest1, "--grant", plugin3Offer, dir)
		pl := boot3Layer(t, s.Home)
		if strings.Count(pl, "stub") == 0 || !strings.Contains(pl, digest1) || !strings.Contains(pl, plugin3Offer) || strings.Contains(pl, "tools.call") {
			t.Errorf("(2) the profile layer does not hold one entry with the digest and the one grant:\n%s", pl)
		}
		if _, err := os.Stat(copyRoot); err != nil {
			t.Errorf("(2) no approved copy: %v", err)
		}
		first := running("2", nil)

		// (3) List.
		if r := must("3", "plugin", "list", "--profile", "web"); !strings.Contains(r.stdout, "plugins:stub") {
			t.Errorf("(3) list does not show plugins:stub:\n%s", r.stdout)
		}

		// (4) The granted tool answers; the other is denied.
		res := call("4")
		if !strings.Contains(res["plugin__stub__greet"], "greeting 1.0.0") {
			t.Errorf("(4) greet answered %q", res["plugin__stub__greet"])
		}
		if relay := res["plugin__stub__relay"]; !strings.Contains(relay, "capability-denied") {
			t.Errorf("(4) relay without tools.call answered %q, want a denial", relay)
		}

		// (5) Disable stops the process, enable starts one; the host never restarts.
		must("5", "plugin", "disable", "--profile", "web", "plugins:stub")
		gone("5", hostPid)
		must("5", "plugin", "enable", "--profile", "web", "plugins:stub")
		second := running("5", first)
		if h.pid() != hostPid || !pidAlive(t, hostPid) {
			t.Errorf("(5) the host restarted: pid %d, was %d", h.pid(), hostPid)
		}

		// (6) Version 2 in the directory and a restart: the approved copy, version 1, runs.
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		boot3Version(t, dir, stubBin, "2.0.0")
		placed := boot3Tree(t, dir)
		must("6", "plugin", "restart", "--profile", "web", "plugins:stub")
		third := running("6", second)
		if got := call("6")["plugin__stub__greet"]; !strings.Contains(got, "greeting 1.0.0") {
			t.Errorf("(6) after the restart greet answered %q, want the approved version 1", got)
		}

		// (7) Approve the replacement and restart: the second digest is served.
		digest2 := boot3DigestOf(t, must("7", "plugin", "inspect", dir).stdout)
		must("7", "plugin", "grant", "--profile", "web", "--digest", digest2, "--grant", plugin3Offer, "plugins:stub")
		must("7", "plugin", "restart", "--profile", "web", "plugins:stub")
		running("7", third)
		if pl := boot3Layer(t, s.Home); !strings.Contains(pl, digest2) {
			t.Errorf("(7) the entry does not hold the second digest:\n%s", pl)
		}
		must("7", "plugin", "list", "--profile", "web")
		if got := call("7")["plugin__stub__greet"]; !strings.Contains(got, "greeting 2.0.0") {
			t.Errorf("(7) greet answered %q, want version 2", got)
		}

		// (8) remove --purge: no process, no entry, no copy; the directory unchanged.
		// A purge the running host still owned is retried with dsh plugin purge.
		if r := dsh("plugin", "remove", "--purge", "--profile", "web", "plugins:stub"); r.code != 0 {
			t.Logf("(8) remove --purge exited %d (the host still owned the copy):\n%s", r.code, r.stderr)
			if strings.Contains(boot3Layer(t, s.Home), digest2) {
				t.Fatalf("(8) remove --purge left the entry:\n%s", r.stderr)
			}
			waitUntil(t, boot3Wait, "(8) the purge retry", func() bool { return dsh("plugin", "purge", "--profile", "web", "stub").code == 0 })
		}
		gone("8", 0)
		if r := must("8", "plugin", "list", "--profile", "web"); strings.Contains(r.stdout, "plugins:stub") {
			t.Errorf("(8) list still shows plugins:stub:\n%s", r.stdout)
		}
		if _, err := os.Stat(copyRoot); !os.IsNotExist(err) {
			t.Errorf("(8) the approved copy remains: %v", err)
		}
		if now := boot3Tree(t, dir); !maps.EqualFunc(now, placed, bytes.Equal) {
			t.Error("(8) the operator's directory changed")
		}

		// (9) Add again, stop the host, start it with --safe: ready, no process,
		// and the entry still listed (off for the launch through the launcher layer).
		must("9", "plugin", "add", "--profile", "web", "--digest", digest2, "--grant", plugin3Offer, dir)
		running("9", nil)
		if err := terminate(t, h); err != nil || !h.await(time.Minute) {
			t.Fatalf("(9) stopping the host: %v", err)
		}
		gone("9", 0)
		safe, _ := web("--safe")
		<-time.After(5 * time.Second)
		if p := boot3Procs(t, s.Home, safe.pid()); len(p) != 0 {
			t.Errorf("(9) the safe launch started plugin processes %v", p)
		}
		if r := must("9", "plugin", "list", "--profile", "web"); !strings.Contains(r.stdout, "plugins:stub") {
			t.Errorf("(9) list does not show the installed entry:\n%s", r.stdout)
		}
	})
}

// plugin3Offer is the one capability the scenario grants.
const plugin3Offer = "tools.offer"

// boot3Version lays out version v of the plugin directory: the stub binary, the
// greeting greet answers with and a manifest requesting tools.offer and tools.call.
func boot3Version(t *testing.T, dir, bin, v string) {
	t.Helper()
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{"manifest": 1, "name": "stub", "version": v, "protocol": "plugin", "protocolVersions": []int{1},
		"run": map[string]any{"command": "./stub-plugin", "args": []string{"-name", "stub", "-version", v, "-text-file", "greeting.txt", "-relay", "plugin_manager"}},
		"capabilities": []map[string]any{{"name": "tools.offer", "reason": "offers greet"},
			{"name": "tools.call", "parameters": map[string]any{"tools": []string{"plugin_manager"}}, "reason": "relay calls a host tool"}}}
	raw, _ := json.Marshal(manifest)
	for name, body := range map[string][]byte{"stub-plugin": data, "greeting.txt": []byte("greeting " + v), "dsh-plugin.json": raw} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func boot3DigestOf(t *testing.T, out string) string {
	t.Helper()
	m := boot3Digest.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("inspect printed no digest:\n%s", out)
	}
	return m[1]
}

// boot3Layer is the web profile layer's text ("" when there is none).
func boot3Layer(t *testing.T, home string) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(home, "config", "profiles", "web", "layer.yml"))
	return string(data)
}

// boot3Tree is every file of dir by relative path.
func boot3Tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		files[strings.TrimPrefix(p, dir)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// boot3Procs lists the stub plugin processes the home's approved copy runs:
// processes whose command line names stub-plugin under home, and, when host is
// not 0, that descend from host.
func boot3Procs(t *testing.T, home string, host int) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !bytes.Contains(cmd, []byte("stub-plugin")) || !bytes.Contains(cmd, []byte(home)) {
			continue
		}
		if host == 0 || boot3Descends(pid, host) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// boot3Descends reports whether pid's ancestry reaches host.
func boot3Descends(pid, host int) bool {
	for i := 0; i < 64 && pid > 1; i++ {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(f) < 2 {
			return false
		}
		if pid, _ = strconv.Atoi(f[1]); pid == host {
			return true
		}
	}
	return false
}

// boot3Turn scripts calls, prompts the session once and returns each call's
// tool_result content by tool name, read from the turn's closing request.
func boot3Turn(t *testing.T, c *storageClient, m *scriptedModel, session, n string, calls ...scriptedCall) map[string]string {
	t.Helper()
	m.script(calls...)
	form := url.Values{"text": {"Call the scripted tools."}, "requestId": {"boot3-prompt-" + n}}
	if code, body := c.send(http.MethodPost, session+"/prompt", form, "application/json"); code/100 != 2 {
		t.Fatalf("prompting the session answered %d: %s", code, body)
	}
	var last string
	waitUntil(t, boot3Wait, "the turn's closing request", func() bool {
		m.mu.Lock()
		id := fmt.Sprintf("toolu_scenario_%06d", m.next)
		done := len(m.queue) == 0 && len(m.bodies) > 0 && strings.Contains(m.bodies[len(m.bodies)-1], `"tool_use_id":"`+id+`"`)
		if done {
			last = m.bodies[len(m.bodies)-1]
		}
		m.mu.Unlock()
		return done
	})
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(last), &req); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, msg := range req.Messages {
		var blocks []struct {
			Type    string          `json:"type"`
			ID      string          `json:"tool_use_id"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(msg.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if sc, ok := m.call(b.ID); ok && b.Type == "tool_result" {
				out[sc.Name] = string(b.Content)
			}
		}
	}
	return out
}
