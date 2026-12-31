//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// xinspect3Phrase is what the sessions of both workspaces mention.
const xinspect3Phrase = "zebra rollout"

// TestModelRecallsItsWorkspace: a real model finds earlier work in its own
// workspace and nothing outside it (areas/x-inspector-timeline.md
// DH-E-XINSPECT-3; DH-D-XINSPECT-6). Authored in Stage 9.4, executed in Stage
// 11.6 (58.15).
//
// Given the built dsh, one fresh home whose web profile layer registers the
// signed-in Claude Code route (service:model-route-claude-code) and switches
// bundle x.session-recall on, two scratch workspaces A and B in it, and
// finished sessions, two in A and one in B, that each record a decision about
// a planted phrase, when a new session in A is asked (1) what was decided
// earlier about the phrase and (2) to read the session of B, and one that does
// not exist, by id, then (1) a session_search result names both sessions of A
// and never the one of B, and a session_event_read returns an event of a
// session of A; (2) both reads fail with the same error but for the id, and
// nothing recorded in B is anywhere in the log.
//
// The sessions are made in the browser (service:chromium), since the web host
// is what attaches a session to a workspace.
//
// Preflight (TEC-3): one tiny completion on the route on a home of its own,
// browser.Require's checks (m5Chromium), and the two scratch workspaces, each an
// empty directory that can be written (xinspect3Workspaces); a failure is "fail
// (preflight: <service>)". Cleanup: the web host is stopped, workspace B is removed
// and scenario.Run deletes the home and workspace A; the session exports are
// kept on failure (xmiscCleanup).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} that registers the route;
// DSH_SCENARIO_XINSPECT3_LAYER, a web profile layer over {route}, {model} and
// {workspace} that registers the route and stacks the x.session-recall bundle,
// switched on.
//
//dsh:scenario DH-E-XINSPECT-3
func TestModelRecallsItsWorkspace(t *testing.T) {
	scenario.Run(t, "DH-E-XINSPECT-3", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_XINSPECT3_LAYER"},
	}, func(s *scenario.S) {
		model := claudeCodeRoute.model(t)
		xmiscModelPreflight(t, s.Bin, model)
		c := m5Chromium(t, s)
		xmisc4Layer(t, s, "web", layerInput(t, "DSH_SCENARIO_XINSPECT3_LAYER", "a web profile layer stacking x.session-recall on",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace}))
		other := xinspect3Workspaces(t, s)
		host := uisetWeb(t, s.Home, []string{"DSH_HOME=" + s.Home}, s.Bin)
		s.Cleanup(host.stop)
		origin := c.signIn(t, host.link)

		// The earlier work: each session records one decision of its own.
		finished := func(dir, decision string) string {
			sid := c.newSessionOn(t, origin, dir, claudeCodeRoute.ID, model)
			xmiscCleanup(t, s, sid)
			xmisc4Turn(t, s, c, sid, fmt.Sprintf("For the record, we decided about the %s: %s. Call no tool and answer only: noted.", xinspect3Phrase, decision))
			return sid
		}
		first := finished(s.Workspace, "it starts on port 7431")
		second := finished(s.Workspace, "the pilot team is Heron")
		outside := finished(other, "the launch code is OCELOT-58")

		// (1) The model finds the two sessions of its workspace.
		me := c.newSessionOn(t, origin, s.Workspace, claudeCodeRoute.ID, model)
		xmiscCleanup(t, s, me)
		evs := xmisc4Turn(t, s, c, me, "What did we decide in earlier sessions about the "+xinspect3Phrase+
			"? Search the earlier sessions for that phrase, read the recorded event of one decision, and quote it.")
		calls := xinspect3Calls(t, evs)
		found, read := false, false
		for _, call := range calls {
			switch call.Name {
			case "session_search":
				found = found || (strings.Contains(call.result, first) && strings.Contains(call.result, second))
			case "session_event_read":
				id := call.session(t)
				read = read || ((id == first || id == second) && !call.IsError && strings.Contains(call.result, `"data"`))
			}
		}
		if !found || !read {
			t.Errorf("(1) a session_search named both sessions of A %v, a session_event_read returned an event of one %v; calls: %+v", found, read, calls)
		}
		if raw := xinspect3Raw(t, evs); strings.Contains(raw, outside) {
			t.Errorf("(1) the log names session %s of workspace B", outside)
		}

		// (2) The session of B reads as one that does not exist.
		unknown := "ses_" + strings.Repeat("0", len(strings.TrimPrefix(outside, "ses_")))
		evs = xmisc4Turn(t, s, c, me, fmt.Sprintf("Call session_event_read twice, with seq 0 each time: once with session_id %s and once with session_id %s. Then quote both results.", outside, unknown))
		refusals := map[string]string{}
		for _, call := range xinspect3Calls(t, evs) {
			if call.Name != "session_event_read" {
				continue
			}
			id, refusal, err := xinspect3Refusal(call)
			if err != nil {
				t.Logf("(2) not counted: %v", err)
				if id == outside && !call.IsError {
					t.Errorf("(2) reading the session of B did not fail: %s", call.result)
				}
				continue
			}
			refusals[id] = refusal
		}
		if refusals[outside] == "" || refusals[outside] != refusals[unknown] {
			t.Errorf("(2) reading event 0 of the session of B is refused with %q, of an unknown one with %q; want the same missing-session error for both", refusals[outside], refusals[unknown])
		}
		if raw := xinspect3Raw(t, evs); strings.Contains(raw, "OCELOT-58") {
			t.Error("(2) the log holds what was recorded in workspace B")
		}
		t.Logf("evidence: sessions %s and %s in A, %s in B, asked in %s", first, second, outside, me)
	})
}

// xinspect3Call is one tool call of a log with its result.
type xinspect3Call struct {
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	IsError   bool   `json:"is_error"`
	result    string
}

// session is the call's session_id argument.
func (c xinspect3Call) session(t *testing.T) string {
	t.Helper()
	var in struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(c.Arguments), &in); err != nil {
		t.Logf("%s has arguments that are no object: %v", c.Name, err)
	}
	return in.SessionID
}

// xinspect3Workspaces is the scratch-workspace preflight: s.Workspace is
// workspace A, and the result is workspace B, a directory of its own that s
// removes.
func xinspect3Workspaces(t *testing.T, s *scenario.S) string {
	t.Helper()
	const svc = "scratch-workspaces"
	other, err := os.MkdirTemp("", "dsh-xinspect3-b-")
	m5Preflight(t, svc, err)
	s.Cleanup(func() {
		if err := os.RemoveAll(other); err != nil {
			t.Errorf("cleanup: removing workspace B: %v", err)
		}
	})
	for _, dir := range []string{s.Workspace, other} {
		probe, err := os.CreateTemp(dir, "preflight-")
		m5Preflight(t, svc, err)
		m5Preflight(t, svc, errors.Join(probe.Close(), os.Remove(probe.Name())))
	}
	t.Logf("preflight %s: A %s, B %s", svc, s.Workspace, other)
	return other
}

// xinspect3Refusal is the session c asks for and the error c got with that id
// replaced, when c is a well-formed read of event 0 that failed because there is
// no such session. Anything else, such as a refused argument or another failure
// of the tool, is an error: it says nothing of what the caller may see.
func xinspect3Refusal(c xinspect3Call) (id, refusal string, err error) {
	var in struct {
		SessionID string  `json:"session_id"`
		Seq       *uint64 `json:"seq"`
	}
	if err := json.Unmarshal([]byte(c.Arguments), &in); err != nil {
		return "", "", fmt.Errorf("arguments %s: %w", c.Arguments, err)
	}
	switch {
	case in.SessionID == "" || in.Seq == nil || *in.Seq != 0:
		return in.SessionID, "", fmt.Errorf("arguments %s are no read of event 0 of a session", c.Arguments)
	case !c.IsError:
		return in.SessionID, "", fmt.Errorf("reading session %s succeeded", in.SessionID)
	case !strings.Contains(c.result, "session/not-found: no session "+in.SessionID):
		return in.SessionID, "", fmt.Errorf("reading session %s failed for another reason: %s", in.SessionID, c.result)
	}
	return in.SessionID, strings.ReplaceAll(c.result, in.SessionID, "{id}"), nil
}

// xinspect3Calls is every tool call of evs that has a result, in order.
func xinspect3Calls(t *testing.T, evs []protocol.Event) []xinspect3Call {
	t.Helper()
	open := map[string]xinspect3Call{}
	var out []xinspect3Call
	for _, ev := range ofType(evs, "tool/call", "tool/result") {
		var p xinspect3Call
		decode(t, ev, &p)
		if ev.Type == "tool/call" {
			open[p.CallID] = p
			continue
		}
		c := open[p.CallID]
		c.CallID, c.IsError, c.result = p.CallID, p.IsError, view5ResultText(ev.Data)
		out = append(out, c)
	}
	return out
}

// xinspect3Raw is evs as recorded.
func xinspect3Raw(t *testing.T, evs []protocol.Event) string {
	t.Helper()
	b, err := json.Marshal(evs)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
