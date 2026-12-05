//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

var uisetDigestRE = regexp.MustCompile(`id="plugin-report" data-digest="(sha256:[0-9a-f]+)"`)

// TestSettingsPluginAddRunsOnlyTheApprovedCopy is the process-backed proof of
// the settings page's plugin add flow (DH-S-43 step 43.5, DH-D-UISET-6): the
// built dsh serves its assembled web routes on a scratch home; the page
// inspects a stub-plugin directory outside the home and runs nothing; the add,
// granting tools.offer alone at the inspected digest, starts the approved
// copy (never the operator's directory) as a process of the running host on
// Linux, and on Windows, whose backend cannot enforce the confinement, runs
// nothing; the page lists it with that one grant; remove stops it and leaves the
// operator's directory byte-identical. Its row is DH-S-43-plugin-add, not a
// guarded DH-E record: it is a further form of DH-E-UISET-4's add flow.
//
//dsh:scenario-form DH-E-UISET-4
func TestSettingsPluginAddRunsOnlyTheApprovedCopy(t *testing.T) {
	scenario.Run(t, "DH-S-43-plugin-add", scenario.Needs{
		Bin: true, OS: []string{"linux", "windows"}, Deadline: 15 * time.Minute,
	}, func(s *scenario.S) {
		// A version unique to this run tells this run's stub processes from any other.
		version := fmt.Sprintf("1.0.%d", time.Now().UnixNano()%1_000_000)
		dir := filepath.Join(s.TempDir(), "uiset-src")
		uisetStub(t, dir, launcher.Build(t, ".", stubPluginPackage), version)
		placed := boot3Tree(t, dir)
		procs := func() map[int]string {
			p, err := extProcs("stub-plugin", "-version", version)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}

		env := []string{"DSH_HOME=" + s.Home}
		layer := writeLayer(t, s19NoOpen)
		h := startDshOnTerminal(t, env, s.Bin, "--home", s.Home, "--layer", layer, "web", "--port", "0", "--no-open")
		var stopped sync.Once
		stop := func() { stopped.Do(func() { _ = terminate(t, h); h.await(time.Minute) }) }
		t.Cleanup(stop)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("host output:\n%s", h.output())
			}
		})
		c := storageSignIn(t, t.Context(), storageLaunchLink(t, h, boot3Wait))
		html := func(step, method, path string, form url.Values) string {
			code, body := c.send(method, path, form, "text/html")
			if code != http.StatusOK {
				t.Fatalf("(%s) %s %s = %d:\n%s", step, method, path, code, body)
			}
			return string(body)
		}

		// (1) Inspect: the report, both requests unticked, no process.
		page := html("1", http.MethodPost, "/plugins/inspect", url.Values{"dir": {dir}})
		m := uisetDigestRE.FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("(1) inspect drew no report:\n%s", page)
		}
		for _, want := range []string{`name="grant" value="tools.offer"`, `name="grant" value="tools.call"`} {
			if !strings.Contains(page, want) {
				t.Errorf("(1) the report does not offer %s:\n%s", want, page)
			}
		}
		if strings.Contains(page, "checked") {
			t.Errorf("(1) the report ticks a request before the owner does:\n%s", page)
		}
		<-time.After(3 * time.Second)
		if p := procs(); len(p) != 0 {
			t.Fatalf("(1) inspect started the plugin: %v", p)
		}
		if _, err := os.Stat(filepath.Join(s.Home, "plugins", "stub")); !os.IsNotExist(err) {
			t.Errorf("(1) inspect copied the directory into the home: %v", err)
		}

		// (2) Add granting tools.offer at the inspected digest: on Linux the
		// approved copy runs under the host. On Windows the backend cannot
		// enforce the plugin's confinement, so without an accepted unenforced
		// start (DH-E-EXT-1 (4), which this page does not offer) it never runs.
		page = html("2", http.MethodPost, "/plugins", url.Values{"dir": {dir}, "digest": {m[1]}, "grant": {"tools.offer"}})
		if !strings.Contains(page, `data-outcome="added"`) {
			t.Fatalf("(2) the add did not answer added:\n%s", page)
		}
		if pl := boot3Layer(t, s.Home); !strings.Contains(pl, m[1]) || !strings.Contains(pl, "tools.offer") || strings.Contains(pl, "tools.call") {
			t.Errorf("(2) the profile layer does not hold one entry with the digest and the one grant:\n%s", pl)
		}
		if _, err := os.Stat(filepath.Join(s.Home, "plugins", "stub")); err != nil {
			t.Errorf("(2) no approved copy in the home: %v", err)
		}
		if runtime.GOOS == "windows" {
			<-time.After(20 * time.Second)
			if p := procs(); len(p) != 0 {
				t.Errorf("(2) on Windows the plugin started though its confinement was not accepted unenforced: %v", p)
			}
		} else {
			var running map[int]string
			waitUntil(t, boot3Wait, "(2) the approved stub plugin running under the host", func() bool {
				running = procs()
				return len(running) > 0
			})
			for pid, cmd := range running {
				if strings.Contains(cmd, "uiset-src") {
					t.Errorf("(2) process %d runs the operator's directory, not the approved copy: %s", pid, cmd)
				}
			}
		}

		// (3) The page lists the plugin with the one grant.
		page = html("3", http.MethodGet, "/settings?section=plugins", nil)
		grants := regexp.MustCompile(`id="plugin-stub-grants">[^<]*(.*?)</p>`).FindStringSubmatch(page)
		if grants == nil || !strings.Contains(grants[1], "tools.offer") || strings.Contains(grants[1], "tools.call") {
			t.Errorf("(3) the page does not list stub with tools.offer alone:\n%s", page)
		}

		// (4) Remove: the process stops; the operator's directory is unchanged.
		page = html("4", http.MethodPost, "/plugins/stub/remove", url.Values{})
		if !strings.Contains(page, `data-outcome="removed"`) {
			t.Errorf("(4) remove did not answer removed:\n%s", page)
		}
		waitUntil(t, boot3Wait, "(4) no stub plugin process", func() bool { return len(procs()) == 0 })
		if now := boot3Tree(t, dir); !maps.EqualFunc(now, placed, bytes.Equal) {
			t.Error("(4) the operator's directory changed")
		}
		if !pidAlive(t, h.pid()) {
			t.Error("the host exited")
		}
		// Stopped here, before the scenario removes its home: Windows cannot
		// delete the database the host still holds open.
		stop()
	})
}

// uisetStub lays out the stub plugin directory at version v, its command named
// as the platform runs it.
func uisetStub(t *testing.T, dir, bin, v string) {
	t.Helper()
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	exe := "stub-plugin"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	manifest := map[string]any{"manifest": 1, "name": "stub", "version": v, "protocol": "plugin", "protocolVersions": []int{1},
		"run": map[string]any{"command": "./" + exe, "args": []string{"-name", "stub", "-version", v, "-text-file", "greeting.txt", "-relay", "plugin_manager"}},
		"capabilities": []map[string]any{{"name": "tools.offer", "reason": "offers greet"},
			{"name": "tools.call", "parameters": map[string]any{"tools": []string{"plugin_manager"}}, "reason": "relay calls a host tool"}}}
	raw, _ := json.Marshal(manifest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{exe: data, "greeting.txt": []byte("greeting " + v), "dsh-plugin.json": raw} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}
