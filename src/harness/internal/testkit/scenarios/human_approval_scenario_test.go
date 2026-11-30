//go:build scenario

package scenarios

import (
	"net/http"
	"testing"
)

// TestRealModelApprovalsAndSessionGrants: a real model's writes outside the
// workspace are approved, refused and granted for the session from two Chromium
// tabs, and the grant is gone after a restart (areas/human.md DH-E-HUMAN-1;
// impl.md step 22.9, TC-24s, flow F4; INV-8: grants are never restored).
// Authored in DH-S-22 (Stage 5.9); requires the web UI (DH-S-21).
//
// Given the built dsh, a fresh temporary home, the signed-in claude-code route
// as a new session's route (no API key anywhere), profile web, a temporary
// workspace W with sibling directories S and O, preset workspace-write and two
// tabs A and B of one Chromium on the session's page, when, each write prompted
// in A's composer (DSH_SCENARIO_HUMAN1_PROMPT over {path}):
//
//	(1) a write in S asks, and tab A rejects: the file is absent and the call's
//	    result is approval/rejected;
//	(2) the write is prompted again, tab B allows it once, then tab A submits
//	    the same answer: the write happens, A is told the item was settled (409
//	    interaction/settled), and the decision names the owner and channel ui;
//	(3) a second write in S asks again; B allows it for this session: the write
//	    happens and both tabs' grant strips list the one grant;
//	(4) a third write in S runs with no prompt in either tab, allowed-by-grant;
//	(5) a write in O asks, and B denies it: the file is absent;
//	(6) the host is killed and started on the same home and the session resumed:
//	    the strip is empty, no grant is listed, and the next write in S asks.
//
// The record names the real route and model id (M3-C-6): replay evidence never
// closes this row. Cleanup: the hosts are stopped and the home and workspace
// deleted with the test's temporary directories.
//
// Inputs: DSH_SCENARIO_HUMAN6_LAYER (the web layer over {route} and {model} that
// makes the client route a new session's route), DSH_SCENARIO_CLAUDE_CODE_MODEL,
// DSH_SCENARIO_HUMAN6_BOUND (each wait), DSH_SCENARIO_HUMAN2_LOG (over {home}
// and {session}: the scenario driver's human2-log, the session's decisions and
// grants), DSH_SCENARIO_HUMAN1_PROMPT and DSH_BROWSER.
//
//dsh:scenario DH-E-HUMAN-1
func TestRealModelApprovalsAndSessionGrants(t *testing.T) {
	g := newGrantRig(t, "DSH_SCENARIO_HUMAN1_PROMPT")
	g.route.evidence(t)

	// (1) Tab A rejects.
	a1 := g.write(t, g.s, "human1-a.txt")
	ask := g.asked(t, g.tabA, a1)
	if ask.Mode != "workspace-write" {
		t.Errorf("the approval's sandbox mode is %q, want workspace-write", ask.Mode)
	}
	g.decide(t, g.tabA, ask, "denied")
	g.card(t, ask.Call, "denied", "rejected", "approval/rejected")
	g.absent(t, a1)

	// (2) Tab B allows once; tab A's same answer finds it settled.
	ask = g.asked(t, g.tabB, g.write(t, g.s, "human1-a.txt"))
	g.decide(t, g.tabB, ask, "allowed-once")
	if got := g.again(t, g.tabA, ask, "allowed-once"); got.Status != http.StatusConflict || got.Code != "interaction/settled" {
		t.Errorf("tab A's same answer answered %+v, want 409 interaction/settled", got)
	}
	g.lands(t, a1)
	d := g.decision(t, ask.Call)
	if d.Outcome != "allowed-once" || d.Principal != "owner" || d.Channel != "ui" || d.Grant != "" {
		t.Errorf("the allow-once decision is %+v, want allowed-once by owner on ui with no grant", d)
	}

	// (3) A second write asks; tab B allows it for the session.
	b1 := g.write(t, g.s, "human1-b.txt")
	ask = g.asked(t, g.tabB, b1)
	g.decide(t, g.tabB, ask, "allowed-session")
	g.lands(t, b1)
	dec := g.decision(t, ask.Call)
	grant := dec.Grant
	if grant == "" {
		t.Fatalf("the allow-for-session decision names no grant (%s %s)", dec.Outcome, dec.Detail)
	}
	g.strips(t, grant)

	// (4) A third write in S runs by the grant, no prompt in either tab.
	g.byGrant(t, g.s, "human1-c.txt", grant)

	// (5) A write in O asks; tab B denies.
	o1 := g.write(t, g.o, "human1-o.txt")
	g.decide(t, g.tabB, g.asked(t, g.tabB, o1), "denied")
	g.absent(t, o1)

	// (6) Restart and resume: no grant survives, the next write asks again.
	g.restart(t, 0)
	g.asked(t, g.tabA, g.write(t, g.s, "human1-e.txt"))
	g.strips(t)
	if live := g.grants(t, g.tabA); len(live) != 0 {
		t.Errorf("after the restart the session lists grants %+v, want none", live)
	}
	g.finish(t)
}
