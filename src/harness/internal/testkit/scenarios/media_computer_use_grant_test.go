//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// media5Bound bounds each wait of media5Grants.
const media5Bound = 3 * time.Minute

// media5Grants is DH-E-MEDIA-5's session grant and its revocation, answered
// as a person does, through the web client's approval cards and grant strip
// (the SDK's protocol.ApprovalResult cannot make a session grant). A dsh web
// host runs on the DH-E-MEDIA-5 layer (x.computer.mcp over the driver, the
// route on a scripted endpoint), with a session opened in two Chromium tabs:
//
//   - computer_list_apps lists appID;
//   - computer_list_windows on it asks for the application, and tab A allows it
//     for the session: the session's grants list exactly one application grant
//     for appID, shown in both tabs' grant strips;
//   - computer_snapshot of its window runs with no prompt in either tab, its
//     card finished and allowed-by-grant;
//   - the grant's revoke button is answered 204 (DELETE
//     /sessions/{sid}/grants/{gid}) and both strips are empty;
//   - the next computer_snapshot asks again; tab B denies it, and its card is
//     approval/rejected.
//
// Every wait is bounded by media5Bound. It needs Chromium (DSH_BROWSER, as
// the web scenarios do) besides media5ThroughDsh's inputs.
func media5Grants(t *testing.T, in cuaDsh, appID string) {
	t.Helper()
	m := startScriptedModel(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "W")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	layer := writeLayer(t, expand(in.layer, map[string]string{"endpoint": m.URL, "driver": filepath.ToSlash(in.driver)}))
	g := &grantRig{bound: media5Bound, drive: newChromium(t)}
	g.host = startDshOnTerminal(t, nil, in.bin, "--home", filepath.Join(dir, "home"),
		"--layer", layer, "--layer", writeLayer(t, s19NoOpen), "web")
	g.origin = g.drive.signIn(t, g.host.waitFor(t, g.bound, "readiness with a launch token", human6Link))
	g.session = g.drive.newSessionOn(t, g.origin, ws, in.route, in.model)
	g.tabA = g.drive.active(t)
	g.tabB = g.drive.tab(t)
	g.open(t, g.tabB)
	// turn waits for the previous turn to end, then prompts one in tab A's
	// composer in which the scripted model makes calls.
	turn := func(step string, calls ...scriptedCall) {
		t.Helper()
		g.settle(t)
		m.script(calls...)
		tcWait(t, g.tabA, "composer ready to type in", tcComposerReady)
		if err := g.tabA.SendKeys("#composer-text", "media5 grants: "+step); err != nil {
			t.Fatalf("typing the prompt: %v", err)
		}
		if err := g.tabA.Click("#composer-send"); err != nil {
			t.Fatalf("sending the prompt: %v", err)
		}
		g.sent++
		g.last = step
	}
	// result is the newest tool result the model was sent, once the turn ended.
	result := func(step string) string {
		t.Helper()
		g.settle(t)
		r := media5Results(m.requests())
		if len(r) == 0 {
			t.Fatalf("(%s) the model was sent no tool result; tool cards %+v", step, g.toolCards(t, g.tabA))
		}
		return r[len(r)-1]
	}

	turn("listing", media5Do("computer_list_apps", map[string]any{}))
	listing := result("listing")
	app := media5ListedID(listing, "("+appID+")")
	if app == "" {
		t.Fatalf("the web session's listing lacks %s:\n%s", appID, listing)
	}

	turn("grant", media5Do("computer_list_windows", map[string]any{"app": app}))
	g.decide(t, g.tabA, g.asked(t, g.tabA, appID), "allowed-session")
	windows := result("grant")
	win := media5ListedID(windows, `"`)
	if win == "" {
		t.Fatalf("no window of %s after the session grant:\n%s", appID, windows)
	}
	grants := media5AppGrants(t, g)
	if len(grants) != 1 || grants[0].Subject.Kind != "application" || !strings.Contains(grants[0].Subject.App, appID) {
		t.Fatalf("after allowing %s for the session the session lists grants %+v, want one application grant for it", appID, grants)
	}
	gid := grants[0].ID
	g.strips(t, gid)

	at := map[string]any{"app": app, "window": win}
	before := [2]int{len(g.approvals(t, g.tabA)), len(g.approvals(t, g.tabB))}
	seen := map[string]bool{}
	for _, c := range g.toolCards(t, g.tabA) {
		seen[c.Call] = true
	}
	turn("by grant", media5Do("computer_snapshot", at))
	g.settle(t)
	var fresh []string
	for _, c := range g.toolCards(t, g.tabA) {
		if !seen[c.Call] && !slices.Contains(fresh, c.Call) {
			fresh = append(fresh, c.Call)
		}
	}
	if len(fresh) != 1 {
		t.Fatalf("the turn by grant shows tool cards %v, want the one snapshot", fresh)
	}
	g.card(t, fresh[0], "finished", "allowed-by-grant", "")
	for i, b := range []*scenario.Browser{g.tabA, g.tabB} {
		if n := len(g.approvals(t, b)); n != before[i] {
			t.Errorf("tab %c shows %d approvals after the snapshot by grant, want %d (no prompt)", 'A'+i, n, before[i])
		}
	}

	g.revoke(t, g.tabA, gid)
	g.strips(t)
	if live := media5AppGrants(t, g); len(live) != 0 {
		t.Fatalf("after the revoke the session lists grants %+v, want none", live)
	}
	turn("after the revoke", media5Do("computer_snapshot", at))
	ask := g.asked(t, g.tabB, appID)
	g.decide(t, g.tabB, ask, "denied")
	g.card(t, ask.Call, "denied", "rejected", "approval/rejected")
	g.settle(t)
}

// media5Grant is one grant of the session's grants panel with its application
// subject.
type media5Grant struct {
	ID      string `json:"id"`
	Subject struct {
		Kind     string `json:"kind"`
		Provider string `json:"provider"`
		App      string `json:"app"`
	} `json:"subject"`
}

// media5AppGrants lists the session's grants (GET /sessions/{sid}/grants)
// from tab A.
func media5AppGrants(t *testing.T, g *grantRig) []media5Grant {
	t.Helper()
	var out []media5Grant
	evalIn(t, g.tabA, fmt.Sprintf(chromiumGrants, jsString("/sessions/"+g.session+"/grants")), &out)
	return out
}

// media5Results is the text of every tool_result block of the newest request
// body (of bodies, oldest first) that offers the model tools, in order: the
// tool results as the model reads them. A text block's parts are joined by
// newlines.
func media5Results(bodies []string) []string {
	for i := len(bodies) - 1; i >= 0; i-- {
		var req struct {
			Tools    []json.RawMessage `json:"tools"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if json.Unmarshal([]byte(bodies[i]), &req) != nil || len(req.Tools) == 0 {
			continue
		}
		var out []string
		for _, msg := range req.Messages {
			var blocks []struct {
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(msg.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type != "tool_result" {
					continue
				}
				var s string
				if json.Unmarshal(b.Content, &s) == nil {
					out = append(out, s)
					continue
				}
				var parts []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				_ = json.Unmarshal(b.Content, &parts)
				var texts []string
				for _, p := range parts {
					if p.Type == "text" {
						texts = append(texts, p.Text)
					}
				}
				out = append(out, strings.Join(texts, "\n"))
			}
		}
		return out
	}
	return nil
}
