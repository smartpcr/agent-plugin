//go:build scenario

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/boot/profile names the writable layer file the lane seeds and reads back
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/dshbin builds the release dsh the plugin lane runs when no release candidate is named
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/stubplugin builds the stub plugin binary the lane lays out as a real plugin directory
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
)

// laneS48StubDir lays out a real plugin directory at dir: the stub plugin's
// program and a manifest of version v asking for two capabilities,
// tools.offer and tools.call.
func laneS48StubDir(t *testing.T, dir, v string) {
	t.Helper()
	data, err := os.ReadFile(stubplugin.Build(t))
	if err != nil {
		t.Fatal(err)
	}
	exe := "stub-plugin"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	raw, _ := json.Marshal(map[string]any{"manifest": 1, "name": "stub", "version": v, "protocol": "plugin", "protocolVersions": []int{1},
		"run": map[string]any{"command": "./" + exe, "args": []string{"-name", "stub", "-version", v, "-text-file", "greeting.txt"}},
		"capabilities": []map[string]any{{"name": "tools.offer", "reason": "offers greet"},
			{"name": "tools.call", "parameters": map[string]any{"tools": []string{"plugin_manager"}}, "reason": "relay calls a host tool"}}})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{exe: data, "greeting.txt": []byte("greeting " + v), "dsh-plugin.json": raw} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// laneS48StubPids is the pids of the processes, on Linux, whose command line
// runs the stub plugin of version v.
func laneS48StubPids(t *testing.T, v string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(string(bytes.TrimRight(cmd, "\x00")), "\x00")
		if strings.HasSuffix(args[0], "stub-plugin") && strings.Contains(strings.Join(args, " "), "-version "+v) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// TestLaneS48PluginCard is DH-E-HOST-6 (1) and (2) on the shipped plugins
// page: a real plugin directory whose manifest asks for two capabilities is
// inspected, which lists both unticked, and added with one granted; its card
// shows the manifest's name and version and the one grant. On Linux the card
// shows running; the plugin's process killed from the operating system, the
// open page shows the automatic restart and the last exit without a reload.
// On Windows, whose backend cannot enforce a plugin's confinement and whose
// page offers no unenforced start, the card never says running. It runs on
// the release build. No tripwire fires on the lane's page.
func TestLaneS48PluginCard(t *testing.T) {
	v := fmt.Sprintf("1.0.%d", time.Now().UnixNano()%1_000_000)
	dir := filepath.Join(t.TempDir(), "s48-plugin")
	laneS48StubDir(t, dir, v)
	if os.Getenv(LaneBinEnv) == "" {
		// The testhook lane's layer inserts entries of its own, and an add
		// re-applying it is refused (config/rejected: entry already exists),
		// so the lane drives the release build, as the acceptance does.
		t.Setenv(LaneBinEnv, dshbin.Path(t))
	}
	r := startLane(t)
	if err := r.b.Navigate(r.proxy.URL() + "/settings?section=plugins"); err != nil {
		t.Fatalf("open the plugins page: %v", err)
	}
	r.waitFor(t, "the plugins section's add form", laneReady+`!!document.querySelector('#plugin-inspect-form')?.['htmx-internal-data']`)

	if _, err := scenario.Eval[bool](r.b, `(() => { const f = document.querySelector('#plugin-inspect-form'); f.elements['dir'].value = `+jsStr(dir)+`; f.requestSubmit(); return true; })()`); err != nil {
		t.Fatalf("inspect %s: %v", dir, err)
	}
	r.waitFor(t, "the inspection: stub "+v+", both requests offered unticked",
		`(() => { const rep = document.querySelector('#plugin-report'); if (!rep || !rep.dataset.digest) return false;`+
			` const title = rep.querySelector('#plugin-report-title')?.textContent || ''; const boxes = [...rep.querySelectorAll('input[name="grant"]')];`+
			` return title.includes('stub') && title.includes(`+jsStr(v)+`) && boxes.map(b => b.value).sort().join(',') === 'tools.call,tools.offer' && boxes.every(b => !b.checked)`+
			// htmx has bound the swapped-in add form: a submit before would leave the page.
			` && !!document.querySelector('#plugin-add-form')?.['htmx-internal-data'] && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'); })()`)

	if _, err := scenario.Eval[bool](r.b, `(() => { const f = document.querySelector('#plugin-add-form'); f.querySelector('input[name="grant"][value="tools.offer"]').checked = true; f.requestSubmit(); return true; })()`); err != nil {
		t.Fatalf("add with tools.offer: %v", err)
	}
	card := `document.querySelector('#plugin-stub')`
	r.waitFor(t, "the added card: stub "+v+", granted tools.offer alone",
		`(() => { const c = `+card+`; if (!c || document.querySelector('#settings-plugins')?.dataset.outcome !== 'added') return false;`+
			` const g = [...c.querySelectorAll('#plugin-stub-grants code')].map(e => e.textContent.trim());`+
			` return c.querySelector('h2')?.textContent.includes('stub') && c.querySelector('h2 small')?.textContent.trim() === `+jsStr(v)+` && g.join(',') === 'tools.offer'; })()`)

	if runtime.GOOS == "windows" {
		<-time.After(10 * time.Second)
		if s, err := scenario.Eval[string](r.b, card+`.dataset.state`); err != nil || s == "running" {
			t.Errorf("on Windows the card says %q (%v); the backend runs no unconfined plugin", s, err)
		}
	} else {
		r.waitFor(t, "the card's state running", card+`?.dataset.state === 'running'`)
		var pids []int
		ctx, cancel := context.WithTimeout(t.Context(), laneWait)
		defer cancel()
		if scenario.Poll(ctx, func() bool { pids = laneS48StubPids(t, v); return len(pids) > 0 }) != nil {
			t.Fatalf("the card says running but no process runs stub plugin %s", v)
		}
		if _, err := scenario.Eval[bool](r.b, `window.__laneS48Kept = true`); err != nil {
			t.Fatal(err)
		}
		for _, pid := range pids {
			if p, err := os.FindProcess(pid); err == nil {
				if err := p.Kill(); err != nil {
					t.Logf("kill %d: %v", pid, err)
				}
			}
		}
		r.waitFor(t, "the restart and the last exit on the open page",
			`window.__laneS48Kept === true && (() => { const e = document.querySelector('#plugin-stub-exit'); return !!e && e.querySelector('code')?.textContent.trim() !== '' && /\b[1-9]\d* automatic restarts/.test(e.textContent); })()`)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// TestLaneOptionalFeatureSwitch is the browser proof of the plugins page's
// Optional features section (P-161 (3), P-47 part 3): the web profile's own
// layer stacks the committed x.reasoning-translation bundle, off; the owner
// turns it on and then off on the open page, which shows each new state
// without a reload, and the layer file keeps the bundle's operation and gains
// one override per click. No tripwire fires on the lane's page.
func TestLaneOptionalFeatureSwitch(t *testing.T) {
	const id = "x.reasoning-translation"
	bundle, err := os.ReadFile(filepath.Join("..", "..", "boot", "profile", "bundles", id+".yml"))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(LaneBinEnv) == "" {
		// The release build, for the reason TestLaneS48PluginCard gives.
		t.Setenv(LaneBinEnv, dshbin.Path(t))
	}
	var layer string
	r := startLaneSeeded(t, "", func(t *testing.T, root, _ string) {
		layer = profile.LayerPath(root, profile.Web)
		if err := os.MkdirAll(filepath.Dir(layer), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(layer, bundle, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	ops := func() []loader.Op {
		t.Helper()
		data, err := os.ReadFile(layer)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(data, bundle) {
			t.Fatalf("the layer file no longer starts with the seeded bundle:\n%s", data)
		}
		l, issues, err := profile.ParseLayer(profile.Web, layer, data)
		if err != nil || len(issues) > 0 {
			t.Fatalf("parse the layer file: %v %v\n%s", err, issues, data)
		}
		return l.Ops
	}
	seeded := len(ops())
	if err := r.b.Navigate(r.proxy.URL() + "/settings?section=plugins"); err != nil {
		t.Fatalf("open the plugins page: %v", err)
	}
	form := `document.querySelector('#optional-features form[data-feature="` + id + `"]')`
	shows := func(state string) string {
		return `(f => !!f && f.dataset.state === '` + state + `' && !!f['htmx-internal-data'])(` + form + `) && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	}
	r.waitFor(t, "the section listing "+id+" off", laneReady+shows("off"))
	if _, err := scenario.Eval[bool](r.b, `window.__laneFeatureKept = true`); err != nil {
		t.Fatal(err)
	}
	for i, state := range []string{"on", "off"} {
		if _, err := scenario.Eval[bool](r.b, form+`.querySelector('button[type="submit"]').click() === undefined`); err != nil {
			t.Fatalf("turn %s %s: %v", id, state, err)
		}
		r.waitFor(t, "the section showing "+id+" "+state+" on the same page",
			`window.__laneFeatureKept === true && document.querySelector('#settings-plugins')?.dataset.outcome === 'switched' && `+shows(state))
		got := ops()
		if len(got) != seeded+i+1 {
			t.Fatalf("after turning it %s the layer holds %d ops, want %d", state, len(got), seeded+i+1)
		}
		want := map[string]string{"on": "false", "off": "true"}[state]
		if op := got[len(got)-1]; op.Kind != loader.OpOverride || op.ID != id || len(op.Set) != 1 || string(op.Set["disabled"]) != want {
			t.Errorf("after turning it %s the last op is %+v, want override %s disabled %s", state, op, id, want)
		}
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
