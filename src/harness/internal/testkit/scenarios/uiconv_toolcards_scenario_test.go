//go:build scenario

package scenarios

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
)

// uiconv5Card is one tool card as the browser showed it: its call, kind (the
// role the replay gave it: command, edit, script, nested, hung), the state
// attribute (data-state), its parent call (data-parent), its visible text, and
// whether coloured runs were drawn.
type uiconv5Card struct {
	Call    string `json:"call"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Parent  string `json:"parent"`
	Text    string `json:"text"`
	Colours bool   `json:"colours"`
}

// uiconv5Report is what DSH_SCENARIO_UICONV5_UI writes: the cards while the
// hung tool was detached, after it returned, and after a reload.
type uiconv5Report struct {
	Detached []uiconv5Card `json:"detached"`
	Returned []uiconv5Card `json:"returned"`
	Reloaded []uiconv5Card `json:"reloaded"`
}

// TestToolCardsTellTheTruth is the DH-E-UICONV-5 scenario
// (docs/harness/areas/ui-conversation.md; DH-D-UICONV-4; tech-spec sec. 4.5:
// authored in DH-S-21, run in DH-S-32): tool cards tell the truth for a real
// command, a real edit and a hung tool.
//
// Given the built dsh with the real shell and file tools under the operating
// system's sandbox, a real browser and a replayed turn
// (DSH_SCENARIO_UICONV5_SEED) that runs a command printing colour and a
// progress bar and exiting non-zero, edits a file, runs a script that calls a
// tool through the tool command line, and calls a test tool that ignores
// cancellation,
// When the browser watches the turn, opens each card, cancels during the hung
// tool, waits for the grace period, lets the test tool return and reloads the
// page (DSH_SCENARIO_UICONV5_UI),
// Then the command card is failed and shows the final progress line, colours and
// the exit code; the edit card shows the applied diff with counts; the script's
// nested call is a child row of the script's card; the hung tool's card reads
// outcome-unknown and, once it returned, "returned later"; and the reload draws
// the same cards.
// Cleanup: the file is restored and the host stopped; the operator command
// confirms no child process remains; the home is removed by scenario.Run.
//
// Inputs: DSH_SCENARIO_UICONV5_SEED, a command over {origin}, {work} (the
// workspace holding the file the turn edits) and {out} that replays the turn and
// writes {"session":""} to {out}; DSH_SCENARIO_UICONV5_UI, a command over
// {origin}, {session} and {out} that drives the browser and writes a
// uiconv5Report to {out}; DSH_SCENARIO_UICONV5_CHILDREN, a command over {home}
// and {out}, run after the host stopped, that writes {"children":[]} to {out},
// listing every process the turn started that still runs.
//
//dsh:scenario DH-E-UICONV-5
func TestToolCardsTellTheTruth(t *testing.T) {
	scenario.Run(t, "DH-E-UICONV-5", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_UICONV5_SEED", "DSH_SCENARIO_UICONV5_UI", "DSH_SCENARIO_UICONV5_CHILDREN"},
	}, func(s *scenario.S) {
		work := filepath.Join(t.TempDir(), "work")
		origin, stop := startWeb(t, s)
		var seeded struct {
			Session string `json:"session"`
		}
		operatorJSON(t, "DSH_SCENARIO_UICONV5_SEED", "replays the tool-card turn", map[string]string{"origin": origin, "work": work}, &seeded)
		if seeded.Session == "" {
			t.Fatal("DSH_SCENARIO_UICONV5_SEED named no session")
		}
		var got uiconv5Report
		operatorJSON(t, "DSH_SCENARIO_UICONV5_UI", "drives the browser over the tool-card turn", map[string]string{"origin": origin, "session": seeded.Session}, &got)
		for _, miss := range untruthful(got) {
			t.Error(miss)
		}

		stop()
		var left struct {
			Children []string `json:"children"`
		}
		operatorJSON(t, "DSH_SCENARIO_UICONV5_CHILDREN", "lists the processes the turn left", map[string]string{"home": s.Home}, &left)
		if len(left.Children) > 0 {
			t.Errorf("child processes remain after the host stopped: %q", left.Children)
		}
	})
}

// untruthful names every way the report's cards break DH-E-UICONV-5's Then.
func untruthful(r uiconv5Report) []string {
	var miss []string
	byKind := func(cards []uiconv5Card, kind string) (uiconv5Card, bool) {
		for _, c := range cards {
			if c.Kind == kind {
				return c, true
			}
		}
		return uiconv5Card{}, false
	}
	need := func(cards []uiconv5Card, phase, kind string) uiconv5Card {
		c, ok := byKind(cards, kind)
		if !ok {
			miss = append(miss, phase+": no "+kind+" card")
		}
		return c
	}
	cmd := need(r.Returned, "returned", "command")
	if cmd.State != string(toolcard.Failed) || !cmd.Colours || !strings.Contains(cmd.Text, "100%") || !strings.Contains(cmd.Text, "exit") {
		miss = append(miss, "the command card does not show a failed call with its final progress line, colours and exit code: "+cmd.State+" "+cmd.Text)
	}
	if edit := need(r.Returned, "returned", "edit"); edit.State != string(toolcard.Finished) || !strings.Contains(edit.Text, "+") || !strings.Contains(edit.Text, "-") {
		miss = append(miss, "the edit card does not show the applied diff with counts: "+edit.State+" "+edit.Text)
	}
	script, nested := need(r.Returned, "returned", "script"), need(r.Returned, "returned", "nested")
	if nested.Parent == "" || nested.Parent != script.Call {
		miss = append(miss, "the nested call is not a child row of the script's card: parent "+nested.Parent+", script "+script.Call)
	}
	if hung := need(r.Detached, "detached", "hung"); hung.State != string(toolcard.OutcomeUnknown) {
		miss = append(miss, "the hung tool's card is not outcome-unknown while detached: "+hung.State)
	}
	if hung := need(r.Returned, "returned", "hung"); hung.State != string(toolcard.OutcomeUnknown) || !strings.Contains(strings.ToLower(hung.Text), "returned later") {
		miss = append(miss, "the hung tool's card does not say it returned later: "+hung.State+" "+hung.Text)
	}
	if len(r.Reloaded) != len(r.Returned) {
		miss = append(miss, "the reload drew a different number of cards")
	}
	for _, c := range r.Returned {
		if d, ok := byKind(r.Reloaded, c.Kind); !ok || d != c {
			miss = append(miss, "the reload drew the "+c.Kind+" card differently")
		}
	}
	return miss
}
