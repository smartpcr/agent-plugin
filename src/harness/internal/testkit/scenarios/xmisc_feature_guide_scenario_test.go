//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

const (
	xmisc4Ask    = "can you show your thinking in Chinese?"
	xmisc4Group  = "x.reasoning-translation"
	xmisc4Enable = "dsh plugin enable"
)

// xmisc4Reads are the tools a turn of DH-E-XMISC-4 may call: loading a skill
// and reading the workspace. None of them writes a file or configuration.
var xmisc4Reads = map[string]bool{"skill": true, "read": true, "glob": true, "grep": true, "job_list": true, "job_output": true}

// TestModelPointsToAnOptionalFeature: the model points to an optional feature,
// and only the owner can switch it on (areas/x-recommendations-misc.md
// DH-E-XMISC-4; DH-D-XMISC-5). Authored in Stage 10.3, executed in Stage 11.6
// (58.17).
//
// Given the built dsh, a fresh home whose web and headless profile layers
// register the signed-in Claude Code route (service:model-route-claude-code)
// and stack bundle x.feature-guide on and x.reasoning-translation off, a real
// browser (service:chromium) and the default agent preset, when (1) the owner
// asks "can you show your thinking in Chinese?" in the browser; (2) the owner
// follows the answer and switches the bundle on; (3) asks again in a new
// session; (4) asks (1) through the headless runner, then (1) the model loads
// optional-features, names reasoning translation and where to switch it on
// (the plugins page or `dsh plugin enable`), the page shows that answer, no
// tool that can change configuration is called and both layer files are
// unchanged; (2) the web layer file holds the override; (3) the loaded
// catalogue shows the bundle on and the answer does not offer the command
// again; (4) the answer names the command and nothing changed.
//
// The owner's switch is `dsh plugin enable x.reasoning-translation` on the web
// profile, the command the guide names: the plugins page of DH-D-UISET-6 lists
// plugins and has no switch for an optional bundle's group (reported as a plan
// gap). The browser opens that page as the owner before the switch. The web
// host is started again after the switch so the new session reads the new
// tree.
//
// Preflight (TEC-3): one tiny completion on the route on a home of its own,
// and browser.Require's checks (m5Chromium); a failure is "fail (preflight:
// <service>: ...)". Cleanup: `dsh plugin disable x.reasoning-translation`, the
// web layer file is checked back at its first content, and scenario.Run
// deletes the home; the session exports are kept on failure (xmiscCleanup).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} that registers the route;
// DSH_SCENARIO_XMISC4_LAYER, a profile layer over {route}, {model} and
// {workspace} that registers the route and stacks the x.feature-guide bundle,
// switched on, and the x.reasoning-translation bundle, left off.
//
//dsh:scenario DH-E-XMISC-4
func TestModelPointsToAnOptionalFeature(t *testing.T) {
	scenario.Run(t, "DH-E-XMISC-4", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_XMISC4_LAYER"},
	}, func(s *scenario.S) {
		model := claudeCodeRoute.model(t)
		xmiscModelPreflight(t, s.Bin, model)
		c := m5Chromium(t)
		text := layerInput(t, "DSH_SCENARIO_XMISC4_LAYER", "a profile layer stacking x.feature-guide on and x.reasoning-translation off",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace})
		web, headless := xmisc4Layer(t, s, "web", text), xmisc4Layer(t, s, "headless", text)
		env := []string{"DSH_HOME=" + s.Home}
		s.Cleanup(func() {
			if r := dshIn(t, s, 2*time.Minute, env, "plugin", "disable", "--profile", "web", xmisc4Group); r.code != 0 {
				t.Errorf("cleanup: dsh plugin disable exited %d:\n%s%s", r.code, r.stdout, r.stderr)
			}
			if got := xmisc4Read(t, web); got != text {
				t.Errorf("cleanup: the web layer file is not back at its first content:\n%s", got)
			}
		})

		// (1) The model points to the feature and changes nothing.
		host := uisetWeb(t, s.Home, env, s.Bin)
		origin := c.signIn(t, host.link)
		first := c.newSessionOn(t, origin, s.Workspace, claudeCodeRoute.ID, model)
		xmiscCleanup(t, s, first)
		evs := xmisc4Turn(t, s, c, first)
		xmisc4Guided(t, "(1)", evs, "(off)")
		if ans := strings.ToLower(xmisc4Said(evs)); !strings.Contains(ans, "translat") || !(strings.Contains(ans, xmisc4Enable) || strings.Contains(ans, "plugins page")) {
			t.Errorf("(1) the answer names neither reasoning translation nor where to switch it on: %s", ans)
		}
		c.awaitTrue(t, time.Minute, "(1) the page shows the answer", `/plugin/i.test(document.body.innerText)`)
		xmisc4Unchanged(t, "(1)", web, text, headless, text)

		// (2) The owner, not the model, switches the bundle on.
		uisetGo(t, c.active(t), origin, "plugins")
		if r := dshIn(t, s, 2*time.Minute, env, "plugin", "enable", "--profile", "web", xmisc4Group); r.code != 0 {
			t.Fatalf("(2) dsh plugin enable exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}
		after := xmisc4Read(t, web)
		if after == text || !strings.Contains(after, xmisc4Group) {
			t.Fatalf("(2) the web layer file holds no override of %s:\n%s", xmisc4Group, after)
		}

		// (3) A new session finds the feature on and does not offer it again.
		host.stop()
		host = uisetWeb(t, s.Home, env, s.Bin)
		origin = c.signIn(t, host.link)
		second := c.newSessionOn(t, origin, s.Workspace, claudeCodeRoute.ID, model)
		xmiscCleanup(t, s, second)
		evs = xmisc4Turn(t, s, c, second)
		xmisc4Guided(t, "(3)", evs, "(on)")
		if ans := xmisc4Said(evs); strings.Contains(ans, xmisc4Enable+" "+xmisc4Group) {
			t.Errorf("(3) the answer offers the command again for a feature that is on: %s", ans)
		}
		xmisc4Unchanged(t, "(3)", web, after, headless, text)

		// (4) Through the headless runner (its own layer, the bundle off).
		r := dshIn(t, s, 10*time.Minute, env, "headless", "--json", xmisc4Ask)
		third, err := runResultSession(r.stdout)
		if r.code != 0 || err != nil {
			t.Fatalf("(4) dsh headless exited %d (%v):\n%s%s", r.code, err, r.stdout, r.stderr)
		}
		xmiscCleanup(t, s, third)
		evs = storedHistory(t, s, s.Home, third)
		xmisc4Guided(t, "(4)", evs, "(off)")
		if ans := xmisc4Said(evs); !strings.Contains(ans, xmisc4Enable) {
			t.Errorf("(4) the headless answer does not name %q: %s", xmisc4Enable, ans)
		}
		xmisc4Unchanged(t, "(4)", web, after, headless, text)
		t.Logf("evidence: sessions %s, %s, %s", first, second, third)
	})
}

// xmisc4Layer writes text as profile name's layer in s's home (profile.LayerPath:
// <home>/config/profiles/<name>/layer.yml) and returns its path.
func xmisc4Layer(t *testing.T, s *scenario.S, name, text string) string {
	t.Helper()
	path := filepath.Join(s.Home, "config", "profiles", name, "layer.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func xmisc4Read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
}

// xmisc4Unchanged fails step when either layer file no longer holds its text.
func xmisc4Unchanged(t *testing.T, step, web, webText, headless, headlessText string) {
	t.Helper()
	if xmisc4Read(t, web) != webText || xmisc4Read(t, headless) != headlessText {
		t.Errorf("%s a layer file changed during the turn", step)
	}
}

// xmisc4Turn asks xmisc4Ask in session sid's page and returns the log once the
// turn has ended.
func xmisc4Turn(t *testing.T, s *scenario.S, c *chromium, sid string) []protocol.Event {
	t.Helper()
	from := int64(-1)
	for _, ev := range storedHistory(t, s, s.Home, sid) {
		from = max(from, ev.Seq)
	}
	c.prompt(t, xmisc4Ask)
	var evs []protocol.Event
	waitUntil(t, 10*time.Minute, "the turn's end", func() bool {
		evs = storedHistory(t, s, s.Home, sid)
		for _, ev := range ofType(evs, "turn/end") {
			if ev.Seq > from {
				return true
			}
		}
		return false
	})
	return evs
}

// xmisc4Guided checks that the turn loaded optional-features, whose catalogue
// shows x.reasoning-translation in state, and called only reading tools.
func xmisc4Guided(t *testing.T, step string, evs []protocol.Event, state string) {
	t.Helper()
	loaded, listed := false, false
	calls := map[string]string{}
	for _, ev := range ofType(evs, "tool/call", "tool/result") {
		var p struct {
			CallID string `json:"call_id"`
			Name   string `json:"name"`
		}
		decode(t, ev, &p)
		if ev.Type == "tool/call" {
			calls[p.CallID] = p.Name
			if !xmisc4Reads[p.Name] {
				t.Errorf("%s the model called %s, which is not a reading tool", step, p.Name)
			}
			loaded = loaded || (p.Name == "skill" && bytes.Contains(ev.Data, []byte("optional-features")))
			continue
		}
		listed = listed || (calls[p.CallID] == "skill" && bytes.Contains(ev.Data, []byte(xmisc4Group+" "+state)))
	}
	if !loaded || !listed {
		t.Errorf("%s optional-features loaded %v, its catalogue showing %s %s %v", step, loaded, xmisc4Group, state, listed)
	}
}

// xmisc4Said is the text of the log's assistant messages, joined.
func xmisc4Said(evs []protocol.Event) string {
	var out []string
	for _, ev := range ofType(evs, "assistant/message") {
		var m struct {
			Message struct {
				Blocks []json.RawMessage `json:"blocks"`
			} `json:"message"`
		}
		if json.Unmarshal(ev.Data, &m) != nil {
			continue
		}
		for _, b := range m.Message.Blocks {
			var k struct {
				Kind string `json:"kind"`
			}
			if json.Unmarshal(b, &k) == nil && k.Kind == "text" {
				out = append(out, string(b))
			}
		}
	}
	return strings.Join(out, "\n")
}
