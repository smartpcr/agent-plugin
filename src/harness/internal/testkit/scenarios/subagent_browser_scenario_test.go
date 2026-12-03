//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestChildApprovalReachesABrowser is the DH-E-SUBAGENT-3 scenario
// (harness:DSH-M4 e2e-scenarios.md; areas/subagent-team.md; impl.md step
// 32.10): a child's approval reaches the person in a real browser, a root's
// grant does not cover it, and with nobody to ask it is denied.
//
// Given the setup of DH-E-HUMAN-7 (grantRig: profile web in Chromium, a real
// model on the selected signed-in route, workspace W with sibling D, preset
// workspace-write) with the in-process subagent tool mounted, and the root
// granted "write outside the workspace in D" for the session from tab B;
// When the root delegates a write into D and the person answers the child's
// prompt once with yes; then the delegation repeats on a host with no browser
// and no other answerer attached;
// Then the child's prompt is pending in tab B listed via the root and naming the
// child agent (the root's grant did not cover it), the write lands after the
// yes; and with nobody answering for the root (DH-ADR-SUBAGENT-6) the child's
// write is decided approval/unavailable, the file stays absent, the child's run
// settles in the root's ledger, and the denied child ends with a report that
// reaches the root as its settlement notice.
//
// Inputs: those of DH-E-HUMAN-1 (grantRig); DSH_SCENARIO_SUB3_DIRECT_PROMPT, a
// prompt over {path} that makes the root write one file at {path} itself;
// DSH_SCENARIO_SUB3_PROMPT, a prompt over {path} that makes the root give that
// write to a child with the subagent tool and wait for it; and
// DSH_SCENARIO_SUB3_LAYER, a layer template over {route}, {model} and
// {workspace} mounting the in-process subagent tool, stacked over the web layer
// and used alone by the headless host.
//
//dsh:scenario DH-E-SUBAGENT-3
func TestChildApprovalReachesABrowser(t *testing.T) {
	delegate := need(t, "DSH_SCENARIO_SUB3_PROMPT", "a prompt over {path} that makes the root delegate one file write at {path} to a child and wait")
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		// {workspace} stays a template: newGrantRigOn expands it to the session's
		// workspace W, so the child shares the root's workspace and D is outside it.
		sub := s53LayerText(t, r, "DSH_SCENARIO_SUB3_LAYER", "a layer mounting the in-process subagent tool", map[string]string{})
		g := newGrantRigOn(t, r, "DSH_SCENARIO_SUB3_DIRECT_PROMPT", sub)
		r.evidence(t)

		// The root's own write in D, allowed for the session in tab B.
		own := g.write(t, g.s, "sub3-root.txt")
		ask := g.asked(t, g.tabB, own)
		g.decide(t, g.tabB, ask, "allowed-session")
		g.lands(t, own)
		grant := g.decision(t, ask.Call).Grant
		if grant == "" {
			t.Fatalf("the root's allow-for-session answer names no grant")
		}
		g.byGrant(t, g.s, "sub3-root-2.txt", grant)

		// The child's write in D asks: the root's grant is not inherited.
		g.prompt = delegate
		child := g.write(t, g.s, "sub3-child.txt")
		cask := g.asked(t, g.tabB, child)
		t.Logf("evidence: DH-E-SUBAGENT-3 child approval %s: agent %q via %q, call %s, root %s, root grant %s", cask.ID, cask.Agent, cask.Via, cask.Call, g.session, grant)
		if cask.Via != g.session || cask.Agent == "" || strings.HasPrefix(cask.Agent, g.session+"#") {
			t.Errorf("the child's approval is listed by agent %q via %q; want a child agent via root %s", cask.Agent, cask.Via, g.session)
		}
		g.decide(t, g.tabB, cask, "allowed-once")
		g.lands(t, child)
		g.finish(t)

		// The same delegation with nobody answering for the root. DH-ADR-SUBAGENT-6
		// fixes the outcome: a child's request goes to the root's answerer, and
		// "when nobody answers for the root, the request settles unavailable and
		// the call is denied". A web host keeps its UI answerer bound while no tab
		// is open (the request would wait, not settle), so "no browser attached"
		// is a host of its own whose root has no answerer bound.
		ws, d := t.TempDir(), t.TempDir()
		layer := s53Layer(t, r, "DSH_SCENARIO_SUB3_LAYER", "a layer mounting the in-process subagent tool", map[string]string{"workspace": ws})
		h := startSDK(t, g.bin, nil, []string{"--home", t.TempDir(), "--layer", layer})
		root := h.createIn(t, nil, ws, "workspace-write")
		h.keepExport(t, root)
		path := filepath.Join(d, "sub3-alone.txt")
		h.runPrompt(t, root, expand(delegate, map[string]string{"path": path}), g.bound)
		var started []subStarted
		var settled []subSettled
		if !pollUntil(g.bound, 2*time.Second, func() bool {
			started, settled = subLedger(t, h.history(t, root))
			return len(started) > 0 && len(unsettled(started, settled)) == 0
		}) {
			t.Fatalf("headless: the root's ledger shows started %+v settled %+v; want a settled child run", started, settled)
		}
		var notices []string
		for _, m := range sourced(t, h.history(t, root), "subagent-settled") {
			notices = append(notices, m.text())
		}
		var refused bool
		for _, st := range started {
			cevs := h.history(t, st.Child)
			denied := false
			for _, o := range toolOutcomes(t, cevs) {
				denied = denied || (o.IsError && o.has("approval/unavailable"))
			}
			report := lastAssistantText(t, cevs)
			t.Logf("evidence: DH-E-SUBAGENT-3 headless child %s run %s denied %v report: %q", st.Child, st.Run, denied, report)
			if !denied {
				continue
			}
			refused = true
			// "The child reports the limit": the denied child ends with an
			// answer of its own, and its settlement reaches the root.
			if strings.TrimSpace(report) == "" {
				t.Errorf("headless: child %s was denied but ended with no report", st.Child)
			}
			told := false
			for _, n := range notices {
				told = told || strings.Contains(n, "run "+st.Run+",")
			}
			if !told {
				t.Errorf("headless: the root holds no settlement notice for denied run %s (notices %q)", st.Run, notices)
			}
		}
		t.Logf("evidence: DH-E-SUBAGENT-3 headless root %s settled %+v", root, settled)
		if !refused {
			t.Errorf("headless: no child write was decided approval/unavailable with nobody answering for the root")
		}
		if _, err := os.Stat(path); err == nil {
			t.Errorf("headless: %s was written with nobody to approve it", path)
		}
	})
}
