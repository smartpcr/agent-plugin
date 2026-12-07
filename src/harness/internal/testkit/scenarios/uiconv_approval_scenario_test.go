//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/approval the step-4 assertion compares the recorded outcome with approval.OutcomeAllowedByGrant, the product's own outcome value
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req is the request type the product renderer and message catalogue take; the expected text is computed from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/msg msg.ToolcardAllowedByGrant is the catalogue key whose English text the decision line must contain
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// uiconv4Report is what DSH_SCENARIO_UICONV4_UI writes for one phase: per
// numbered step of DH-E-UICONV-4, what both browsers showed.
type uiconv4Report struct {
	// Step 2: the other browser's card names who answered and from where.
	SecondAnswerSettledBy string `json:"secondAnswerSettledBy"`
	// Step 3: the grant button's label, and the grant strip of each browser.
	GrantLabel string   `json:"grantLabel"`
	StripA     []string `json:"stripA"`
	StripB     []string `json:"stripB"`
	// Step 4: whether the third write prompted, and its tool card's decision:
	// the card's data-decision and its decision text, in English.
	ThirdPrompted bool   `json:"thirdPrompted"`
	ThirdOutcome  string `json:"thirdOutcome"`
	ThirdDecision string `json:"thirdDecision"`
	// Step 5: the strips after B revoked, and whether the fourth write prompted.
	RevokedStripA []string `json:"revokedStripA"`
	RevokedStripB []string `json:"revokedStripB"`
	FourthPrompt  bool     `json:"fourthPrompted"`
	// Step 6 (after restart): the strip, the fifth write's prompt, and whether
	// the transcript shows the grant ended with the host.
	RestartStrip    []string `json:"restartStrip"`
	FifthPrompted   bool     `json:"fifthPrompted"`
	GrantEndedShown bool     `json:"grantEndedShown"`
	// Step 7: the fork's strip and whether its write prompted.
	ForkStrip    []string `json:"forkStrip"`
	ForkPrompted bool     `json:"forkPrompted"`
	// Step 8: the subagent's request: shown in the original's region with its
	// lineage, and not covered by the original's grant.
	SubagentShown   bool   `json:"subagentShown"`
	SubagentLineage string `json:"subagentLineage"`
	SubagentCovered bool   `json:"subagentCovered"`
	// The session log: approval/asked and approval/decided counts per call id,
	// and the grant events.
	Asked   map[string]int `json:"asked"`
	Decided map[string]int `json:"decided"`
	Created int            `json:"grantCreated"`
	Ended   int            `json:"grantEnded"`
}

// TestTwoBrowsersOneApproval is the DH-E-UICONV-4 scenario
// (docs/harness/areas/ui-conversation.md; DH-D-UICONV-6; tech-spec sec. 4.5:
// authored in DH-S-21, run in DH-S-39 on Linux, macOS and Windows): two browsers
// see one approval, the first answer wins, and a session grant is offered,
// listed, revoked and never outlives its host, fork or agent.
//
// Given the built dsh with a real sandbox backend, two browser profiles admitted
// as the owner and a replayed turn that writes three files outside the write
// roots in one directory (DSH_SCENARIO_UICONV4_SEED),
// When both browsers open the session, A allows the first write once and B
// answers it a moment later, A allows the second for the session, the third
// runs, B revokes the grant and a fourth is prompted (DSH_SCENARIO_UICONV4_UI,
// phase "before-restart"); then the host is restarted on the same home, a fifth
// write is prompted, the directory granted again, the session forked and a
// subagent given a write there (the same command, phase "after-restart"),
// Then exactly one write happened for the first approval and B's card names the
// owner's other tab; the grant label names the directory and both strips list
// it; the third write did not prompt and says "allowed by session grant"; the
// strips are empty after the revoke and the fourth write prompted; after the
// restart no grant exists, the fifth write prompted and the transcript shows the
// grant ended with the host; the fork's strip is empty and its write prompted;
// the subagent's request is in the original's region with its lineage and not
// covered by the grant; the log holds one asked and one decided per call and
// grant/created and grant/ended.
// Cleanup: the written files are deleted, the host stopped; the home and the
// browser profiles are removed by scenario.Run and the operator command, which
// also confirms no sandbox access entries remain.
//
// Inputs: DSH_SCENARIO_UICONV4_SEED, a command over {origin}, {dir} (the
// directory outside the write roots) and {out} that replays the turn and
// writes {"session":""} to {out}; DSH_SCENARIO_UICONV4_UI, a command over
// {origin}, {session}, {dir}, {phase} and {out} that drives both browsers, in
// English, through the phase's steps, leaving the fourth and fifth prompts
// unanswered, and writes a uiconv4Report to {out}.
//
//dsh:scenario DH-E-UICONV-4
func TestTwoBrowsersOneApproval(t *testing.T) {
	scenario.Run(t, "DH-E-UICONV-4", scenario.Needs{
		Bin: true, Deadline: 45 * time.Minute,
		Env: []string{"DSH_SCENARIO_UICONV4_SEED", "DSH_SCENARIO_UICONV4_UI"},
	}, func(s *scenario.S) {
		dir := filepath.Join(t.TempDir(), "outside")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		s.Cleanup(func() { _ = os.RemoveAll(dir) })

		origin, stop := startWeb(t, s)
		var seeded struct {
			Session string `json:"session"`
		}
		operatorJSON(t, "DSH_SCENARIO_UICONV4_SEED", "replays the three-write turn", map[string]string{"origin": origin, "dir": dir}, &seeded)
		if seeded.Session == "" {
			t.Fatal("DSH_SCENARIO_UICONV4_SEED named no session")
		}
		vars := map[string]string{"origin": origin, "session": seeded.Session, "dir": dir}

		var before uiconv4Report
		vars["phase"] = "before-restart"
		operatorJSON(t, "DSH_SCENARIO_UICONV4_UI", "drives both browsers before the restart", vars, &before)
		if n := countFiles(t, dir); n != 3 {
			t.Errorf("%d files written before the restart, want 3 (one per allowed write)", n)
		}
		for _, miss := range uiconv4Before(before, dir) {
			t.Error(miss)
		}

		stop()
		origin, _ = startWeb(t, s)
		vars["origin"], vars["phase"] = origin, "after-restart"
		var after uiconv4Report
		operatorJSON(t, "DSH_SCENARIO_UICONV4_UI", "drives both browsers after the restart", vars, &after)
		switch {
		case len(after.RestartStrip) != 0 || !after.FifthPrompted || !after.GrantEndedShown:
			t.Errorf("step 6: strip %q, fifth prompted %v, grant end shown %v", after.RestartStrip, after.FifthPrompted, after.GrantEndedShown)
		case len(after.ForkStrip) != 0 || !after.ForkPrompted:
			t.Errorf("step 7: fork strip %q, fork prompted %v", after.ForkStrip, after.ForkPrompted)
		case !after.SubagentShown || after.SubagentLineage == "" || after.SubagentCovered:
			t.Errorf("step 8: subagent shown %v, lineage %q, covered by the grant %v", after.SubagentShown, after.SubagentLineage, after.SubagentCovered)
		}
		for call, n := range after.Asked {
			if n != 1 || after.Decided[call] != 1 {
				t.Errorf("call %s: %d asked and %d decided, want one of each", call, n, after.Decided[call])
			}
		}
		if len(after.Asked) == 0 || after.Created == 0 || after.Ended == 0 {
			t.Errorf("the log holds %d asked calls, %d grant/created, %d grant/ended", len(after.Asked), after.Created, after.Ended)
		}
	})
}

// uiconv4Before names every way the before-restart report breaks steps 2 to 5
// of DH-E-UICONV-4's Then; the third write must have run on the session grant,
// so a denied or once-allowed third write fails, whatever else it shows.
func uiconv4Before(r uiconv4Report, dir string) []string {
	var miss []string
	if r.SecondAnswerSettledBy == "" {
		miss = append(miss, "step 2: B's card does not say who answered")
	}
	if !containsPath(r.GrantLabel, dir) {
		miss = append(miss, fmt.Sprintf("step 3: the grant label %q does not name %s", r.GrantLabel, dir))
	}
	if len(r.StripA) != 1 || len(r.StripB) != 1 {
		miss = append(miss, fmt.Sprintf("step 3: strips A %q B %q, want the one grant in each", r.StripA, r.StripB))
	}
	byGrant := ui.Req{Lang: "en"}.T(msg.ToolcardAllowedByGrant)
	if r.ThirdPrompted || r.ThirdOutcome != string(approval.OutcomeAllowedByGrant) || !strings.Contains(r.ThirdDecision, byGrant) {
		miss = append(miss, fmt.Sprintf("step 4: prompted %v, decision %q %q, want no prompt and %q (%s)", r.ThirdPrompted, r.ThirdOutcome, r.ThirdDecision, byGrant, approval.OutcomeAllowedByGrant))
	}
	if len(r.RevokedStripA) != 0 || len(r.RevokedStripB) != 0 || !r.FourthPrompt {
		miss = append(miss, fmt.Sprintf("step 5: strips A %q B %q, fourth prompted %v", r.RevokedStripA, r.RevokedStripB, r.FourthPrompt))
	}
	return miss
}

// startWeb starts the built dsh web on s's home and returns its origin and a
// func that stops it; the stop is also a cleanup, and stopping twice is a no-op.
func startWeb(t *testing.T, s *scenario.S) (string, func()) {
	t.Helper()
	origin, _, stop := startWebSignIn(t, s)
	return origin, stop
}

// startWebSignIn is startWeb that also returns signIn, an owner-only file holding
// the printed launch link, for an operator command that signs a real browser in:
// the link is a credential, so it is never put on a command line. The host opens
// no browser itself (--no-open): its launch token is valid once, and the system
// browser would spend it before the operator command could. Each layer text is
// added to the launch with --layer.
func startWebSignIn(t *testing.T, s *scenario.S, layers ...string) (origin, signIn string, stop func()) {
	t.Helper()
	args := []string{"--home", s.Home}
	for _, layer := range layers {
		args = append(args, "--layer", writeLayer(t, layer))
	}
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, append(args, "web", "--port", "0", "--no-open")...)
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		_ = terminate(t, h)
		h.await(time.Minute)
	}
	s.Cleanup(stop)
	link := h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
	signIn = filepath.Join(t.TempDir(), "signin")
	if err := os.WriteFile(signIn, []byte(link), 0o600); err != nil {
		t.Fatal(err)
	}
	return originOf(link), signIn, stop
}

// countFiles is the number of regular files directly in dir.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Type().IsRegular() {
			n++
		}
	}
	return n
}

// containsPath reports whether label names dir, compared in slash form.
func containsPath(label, dir string) bool {
	return strings.Contains(filepath.ToSlash(label), filepath.ToSlash(dir))
}
