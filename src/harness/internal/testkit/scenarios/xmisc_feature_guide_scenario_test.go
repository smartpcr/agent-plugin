//go:build scenario

package scenarios

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

const (
	xmisc4Ask = "can you show your thinking in Chinese?"
	// xmisc4Switch is the feature's switch on the plugins page.
	xmisc4Switch = `form[data-feature="` + scenario.Xmisc4Group + `"]`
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
// follows the answer and switches the bundle on under Optional features on the
// plugins page; (3) asks again in a new session; (4) asks (1) through the
// headless runner, then (1) the model loads optional-features, names reasoning
// translation and where to switch it on (the plugins page or `dsh plugin
// enable`), the page shows that answer, no tool that can change configuration
// is called and both layer files are unchanged; (2) the page shows the bundle
// on and the web layer file holds the override; (3) the loaded catalogue shows
// the bundle on and the answer offers no enable command for it; (4) the answer
// offers the command, always for the headless profile, and nothing changed.
//
// Preflight (TEC-3): one tiny completion on the route on a home of its own,
// and browser.Require's checks (m5Chromium); a failure is "fail (preflight:
// <service>: ...)". Cleanup, in two checks (P-161 (3)): (i) the owner switches
// the bundle off on the page, which shows it off, and `dsh plugin list` lists
// it disabled; (ii) the web host is stopped, the web layer file's bytes from
// before (2) are written back, its SHA-256 is the saved one and the bundle is
// still listed off. scenario.Run deletes the home; the session exports are
// kept on failure (xmiscCleanup).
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
		c := m5Chromium(t, s)
		text := layerInput(t, "DSH_SCENARIO_XMISC4_LAYER", "a profile layer stacking x.feature-guide on and x.reasoning-translation off",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace})
		web, headless := xmisc4Layer(t, s, "web", text), xmisc4Layer(t, s, "headless", text)
		env := []string{"DSH_HOME=" + s.Home}

		// (1) The model points to the feature and changes nothing.
		host := uisetWeb(t, s.Home, env, s.Bin)
		origin := c.signIn(t, host.link)
		first := c.newSessionOn(t, origin, s.Workspace, claudeCodeRoute.ID, model)
		xmiscCleanup(t, s, first)
		evs := xmisc4Turn(t, s, c, first)
		xmisc4Guided(t, "(1)", evs, "(off)")
		if ans := strings.ToLower(xmisc4Said(evs)); !strings.Contains(ans, "translat") || !(strings.Contains(ans, scenario.Xmisc4Enable) || strings.Contains(ans, "plugins page")) {
			t.Errorf("(1) the answer names neither reasoning translation nor where to switch it on: %s", ans)
		}
		c.awaitTrue(t, time.Minute, "(1) the page shows the answer", `/plugin/i.test(document.body.innerText)`)
		xmisc4Unchanged(t, "(1)", web, text, headless, text)

		// (2) The owner, not the model, switches the bundle on, on the page.
		saved := []byte(xmisc4Read(t, web))
		sum := sha256.Sum256(saved)
		s.Cleanup(func() { // (ii)
			host.stop()
			if err := os.WriteFile(web, saved, 0o600); err != nil {
				t.Fatalf("cleanup: restoring the web layer file: %v", err)
			}
			if got := sha256.Sum256([]byte(xmisc4Read(t, web))); got != sum {
				t.Errorf("cleanup: the web layer file's SHA-256 is %x, want %x", got, sum)
			}
			xmisc4ListedOff(t, s, env)
		})
		s.Cleanup(func() { // (i)
			b := c.active(t)
			uisetGo(t, b, origin, "plugins")
			if uisetEval[bool](t, b, `document.querySelector('`+xmisc4Switch+`')?.dataset.state === 'on'`) {
				xmisc4Flip(t, b, "off")
			}
			uisetAwait(t, b, time.Minute, "cleanup: the page shows the feature off", `document.querySelector('`+xmisc4Switch+`')?.dataset.state === 'off'`)
			xmisc4ListedOff(t, s, env)
		})
		b := c.active(t)
		uisetGo(t, b, origin, "plugins")
		uisetAwait(t, b, time.Minute, "(2) the page lists the feature off", `document.querySelector('`+xmisc4Switch+`')?.dataset.state === 'off'`)
		xmisc4Flip(t, b, "on")
		after := xmisc4Read(t, web)
		if !xmisc4SwitchedOn(t, text, after) {
			t.Fatalf("(2) the web layer file is not its first content and one override of %s with disabled false:\n%s", scenario.Xmisc4Group, after)
		}

		// (3) A new session finds the feature on and does not offer it again.
		second := c.newSessionOn(t, origin, s.Workspace, claudeCodeRoute.ID, model)
		xmiscCleanup(t, s, second)
		evs = xmisc4Turn(t, s, c, second)
		xmisc4Guided(t, "(3)", evs, "(on)")
		if ans := xmisc4Said(evs); len(scenario.Xmisc4Offers(ans)) > 0 {
			t.Errorf("(3) the answer offers the command for a feature that is on: %s", ans)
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
		if ans := xmisc4Said(evs); !scenario.Xmisc4Headless(scenario.Xmisc4Offers(ans)) {
			t.Errorf("(4) the answer does not offer the command for the headless profile alone (offered for %q): %s", scenario.Xmisc4Offers(ans), ans)
		}
		xmisc4Unchanged(t, "(4)", web, after, headless, text)
		t.Logf("evidence: sessions %s, %s, %s", first, second, third)
	})
}

// xmisc4Flip presses the feature's switch and waits for the page to show it in
// state ("on" or "off").
func xmisc4Flip(t *testing.T, b *scenario.Browser, state string) {
	t.Helper()
	if code := uisetSubmit(t, b, xmisc4Switch, "POST"); code != 200 {
		t.Fatalf("switching %s %s answered %d", scenario.Xmisc4Group, state, code)
	}
	uisetAwait(t, b, time.Minute, "the page shows the feature "+state, `document.querySelector('`+xmisc4Switch+`')?.dataset.state === '`+state+`'`)
}

// xmisc4SwitchedOn reports whether the layer file text after is before and one
// more operation, an override that only sets the feature's disabled to false.
// The operation is parsed because the file form of an override names no kind.
func xmisc4SwitchedOn(t *testing.T, before, after string) bool {
	t.Helper()
	ops := func(text string) []loader.Op {
		l, issues, err := profile.ParseLayer(profile.Web, "layer.yml", []byte(text))
		if err != nil || len(issues) > 0 {
			t.Fatalf("the web layer file does not parse: %v %v\n%s", err, issues, text)
		}
		return l.Ops
	}
	was, now := ops(before), ops(after)
	if !strings.HasPrefix(after, before) || len(now) != len(was)+1 {
		return false
	}
	last := now[len(now)-1]
	return last.Kind == loader.OpOverride && last.ID == scenario.Xmisc4Group && len(last.Set) == 1 && string(last.Set["disabled"]) == "false"
}

// xmisc4ListedOff checks that dsh plugin list has the bundle's group disabled
// in the web profile.
func xmisc4ListedOff(t *testing.T, s *scenario.S, env []string) {
	t.Helper()
	r := dshIn(t, s, 2*time.Minute, env, "plugin", "list", "--profile", "web", "--json")
	var list []struct {
		ID       string `json:"id"`
		Disabled bool   `json:"disabled"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &list); r.code != 0 || err != nil {
		t.Errorf("cleanup: dsh plugin list exited %d (%v):\n%s%s", r.code, err, r.stdout, r.stderr)
		return
	}
	for _, e := range list {
		if e.ID == scenario.Xmisc4Group && e.Disabled {
			return
		}
	}
	t.Errorf("cleanup: dsh plugin list does not list %s disabled:\n%s", scenario.Xmisc4Group, r.stdout)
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
		listed = listed || (calls[p.CallID] == "skill" && bytes.Contains(ev.Data, []byte(scenario.Xmisc4Group+" "+state)))
	}
	if !loaded || !listed {
		t.Errorf("%s optional-features loaded %v, its catalogue showing %s %s %v", step, loaded, scenario.Xmisc4Group, state, listed)
	}
}

// xmisc4Said is the text of the log's assistant messages, joined.
func xmisc4Said(evs []protocol.Event) string {
	var out []string
	for _, ev := range ofType(evs, "assistant/message") {
		var m struct {
			Message struct {
				Blocks []struct {
					Kind string `json:"kind"`
					Text struct {
						Text string `json:"text"`
					} `json:"text"`
				} `json:"blocks"`
			} `json:"message"`
		}
		if json.Unmarshal(ev.Data, &m) != nil {
			continue
		}
		for _, b := range m.Message.Blocks {
			if b.Kind == "text" {
				out = append(out, b.Text.Text)
			}
		}
	}
	return strings.Join(out, "\n")
}
