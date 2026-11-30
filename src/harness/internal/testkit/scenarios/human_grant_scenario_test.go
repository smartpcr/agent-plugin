//go:build scenario

package scenarios

import "testing"

// TestDirectoryGrantLifecycle: a directory granted for the session from a
// second tab is used, listed, revoked, and not restored after a restart, with a
// real model (areas/human.md and interaction-credentials.md DH-E-HUMAN-7; impl.md
// step 22.10, TC-24s; INV-8). Authored in DH-S-22 (Stage 5.9); requires the web
// UI (DH-S-21).
//
// Given the setup of DH-E-HUMAN-1 (grantRig: the signed-in claude-code route,
// profile web, workspace W with siblings S and O, preset workspace-write, tabs A
// and B), each write prompted in A's composer (DSH_SCENARIO_HUMAN7_PROMPT over
// {path}), when:
//
//	(1) a write in S asks and tab B chooses "allow for this session": the write
//	    happens and the log has one grant/created naming the owner and channel ui;
//	(2) a second write in S is allowed-by-grant with no prompt rendered in either
//	    tab, while a write in O renders a prompt (denied in B);
//	(3) the grants panel lists exactly that grant; revoking it in tab B leaves
//	    none, and the log has one grant/ended with reason revoked;
//	(4) a third write in S prompts;
//	(5) the host stops and starts, the session is resumed: the next write in S
//	    prompts again (grants are never restored).
//
// The record names the real route and model id (M3-C-6). Inputs: those of
// DH-E-HUMAN-1 with DSH_SCENARIO_HUMAN7_PROMPT for its prompt.
//
//dsh:scenario DH-E-HUMAN-7
func TestDirectoryGrantLifecycle(t *testing.T) {
	g := newGrantRig(t, "DSH_SCENARIO_HUMAN7_PROMPT")
	g.route.evidence(t)

	// (1) Allow for this session, in tab B.
	first := g.write(t, g.s, "human7-1.txt")
	ask := g.asked(t, g.tabB, first)
	g.decide(t, g.tabB, ask, "allowed-session")
	g.lands(t, first)
	dec := g.decision(t, ask.Call)
	grant := dec.Grant
	if grant == "" {
		t.Fatalf("the allow-for-session decision names no grant (%s %s)", dec.Outcome, dec.Detail)
	}
	created := g.log(t).Created
	if len(created) != 1 || created[0].ID != grant || created[0].Principal != "owner" || created[0].Channel != "ui" {
		t.Errorf("grant/created records %+v, want one, %s by owner on ui", created, grant)
	}

	// (2) In S by the grant, no prompt; outside S, a prompt.
	g.byGrant(t, g.s, "human7-2.txt", grant)
	outside := g.write(t, g.o, "human7-o.txt")
	g.decide(t, g.tabB, g.asked(t, g.tabB, outside), "denied")
	g.absent(t, outside)

	// (3) The grants panel lists one grant; revoke leaves none.
	listed := g.grants(t, g.tabB)
	if len(listed) != 1 || listed[0].ID != grant || !listed[0].over(g.s) {
		t.Fatalf("the grants panel lists %+v, want only %s over %s", listed, grant, g.s)
	}
	g.revoke(t, g.tabB, grant)
	if listed = g.grants(t, g.tabB); len(listed) != 0 {
		t.Errorf("after the revoke the grants panel lists %+v, want none", listed)
	}
	g.strips(t)
	ended := g.log(t).Ended
	if len(ended) != 1 || ended[0].ID != grant || ended[0].Reason != "revoked" || ended[0].Principal != "owner" {
		t.Errorf("grant/ended records %+v, want one, %s revoked by owner", ended, grant)
	}

	// (4) A third write in S prompts.
	third := g.write(t, g.s, "human7-3.txt")
	g.decide(t, g.tabB, g.asked(t, g.tabB, third), "denied")
	g.absent(t, third)

	// (5) Stop, start, resume: the next write in S prompts again.
	g.restart(t, g.bound/2)
	g.asked(t, g.tabA, g.write(t, g.s, "human7-5.txt"))
	if listed = g.grants(t, g.tabA); len(listed) != 0 {
		t.Errorf("after the restart the grants panel lists %+v, want none", listed)
	}
	g.finish(t)
}
