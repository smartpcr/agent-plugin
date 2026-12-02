//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req is the request type the product renderer and message catalogue take; the expected text is computed from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/msg msg.ToolcardReturnedLater and msg.ToolcardReturnedFailed are the catalogue keys whose text the late-return cards must show
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/toolcard toolcard.Failed, Finished and OutcomeUnknown are the product's card states the assertions compare against
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
)

// uiconv5Card is one tool card as the browser showed it: its call, kind (the
// role the replay gave it: command, edit, script, nested, hung), the state
// attribute (data-state), its parent call (data-parent), its late return
// (data-late: "", "ok" or "failed"), its visible text, whether coloured runs
// were drawn, and for the edit card the added and removed counts its diff
// header shows.
type uiconv5Card struct {
	Call    string `json:"call"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Parent  string `json:"parent"`
	Late    string `json:"late"`
	Text    string `json:"text"`
	Colours bool   `json:"colours"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// uiconv5Edited is the file the replayed turn edits, under {work}, and the
// text the scenario writes there first; the diff the card must show is the one
// between this text and the file after the turn.
const (
	uiconv5Edited   = "notes.txt"
	uiconv5Original = "alpha\nbeta\ngamma\ndelta\n"
)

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
// workspace holding notes.txt, uiconv5Original, which the turn edits) and {out}
// that replays the turn and writes {"session":""} to {out};
// DSH_SCENARIO_UICONV5_UI, a command over {origin}, {session} and {out} that
// drives the browser, in English, and writes a uiconv5Report to {out};
// DSH_SCENARIO_UICONV5_CHILDREN, a command over {home} and {out}, run after the
// host stopped, that writes {"children":[]} to {out}, listing every process the
// turn started that still runs.
//
//dsh:scenario DH-E-UICONV-5
func TestToolCardsTellTheTruth(t *testing.T) {
	scenario.Run(t, "DH-E-UICONV-5", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_UICONV5_SEED", "DSH_SCENARIO_UICONV5_UI", "DSH_SCENARIO_UICONV5_CHILDREN"},
	}, func(s *scenario.S) {
		work := filepath.Join(t.TempDir(), "work")
		edited := filepath.Join(work, uiconv5Edited)
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(edited, []byte(uiconv5Original), 0o600); err != nil {
			t.Fatal(err)
		}
		s.Cleanup(func() { _ = os.WriteFile(edited, []byte(uiconv5Original), 0o600) })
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
		after, err := os.ReadFile(edited)
		if err != nil {
			t.Fatal(err)
		}
		for _, miss := range untruthful(got, uiconv5Original, string(after)) {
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

// untruthful names every way the report's cards break DH-E-UICONV-5's Then;
// before and after are the edited file's text around the turn, from which the
// edit card's diff and counts are checked.
func untruthful(r uiconv5Report, before, after string) []string {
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
	if edit := need(r.Returned, "returned", "edit"); edit.State != string(toolcard.Finished) {
		miss = append(miss, "the edit card is not finished: "+edit.State)
	} else {
		miss = append(miss, diffMisses(edit, before, after)...)
	}
	script, nested := need(r.Returned, "returned", "script"), need(r.Returned, "returned", "nested")
	if nested.Parent == "" || nested.Parent != script.Call {
		miss = append(miss, "the nested call is not a child row of the script's card: parent "+nested.Parent+", script "+script.Call)
	}
	if hung := need(r.Detached, "detached", "hung"); hung.State != string(toolcard.OutcomeUnknown) {
		miss = append(miss, "the hung tool's card is not outcome-unknown while detached: "+hung.State)
	}
	if hung := need(r.Returned, "returned", "hung"); hung.State != string(toolcard.OutcomeUnknown) || (hung.Late != "ok" && hung.Late != "failed") ||
		!strings.Contains(hung.Text, lateText(hung.Late)) {
		miss = append(miss, "the hung tool's card does not say it returned later, with success or failure: "+hung.State+" "+hung.Late+" "+hung.Text)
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

// diffMisses names how the edit card's diff differs from the file's own: its
// header counts must equal the added and removed lines between before and
// after, the edit must have changed something, and every changed line must be
// on the card.
func diffMisses(edit uiconv5Card, before, after string) []string {
	added, removed := lineDiff(before, after)
	if len(added)+len(removed) == 0 {
		return []string{"the turn did not change " + uiconv5Edited + ", so no diff can be checked"}
	}
	var miss []string
	if edit.Added != len(added) || edit.Removed != len(removed) {
		miss = append(miss, fmt.Sprintf("the edit card counts +%d -%d, the file's diff is +%d -%d", edit.Added, edit.Removed, len(added), len(removed)))
	}
	for _, l := range append(added, removed...) {
		if !strings.Contains(edit.Text, l) {
			miss = append(miss, fmt.Sprintf("the edit card does not show the changed line %q", l))
		}
	}
	return miss
}

// lineDiff is the lines after adds to before and the lines it removes, by the
// longest common subsequence of their lines.
func lineDiff(before, after string) (added, removed []string) {
	a, b := strings.Split(strings.TrimSuffix(before, "\n"), "\n"), strings.Split(strings.TrimSuffix(after, "\n"), "\n")
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case j < len(b) && (i == len(a) || lcs[i][j+1] >= lcs[i+1][j]):
			added, j = append(added, b[j]), j+1
		default:
			removed, i = append(removed, a[i]), i+1
		}
	}
	return added, removed
}

// lateText is the English text a card shows for its data-late value.
func lateText(late string) string {
	en := ui.Req{Lang: "en"}
	switch late {
	case "ok":
		return en.T(msg.ToolcardReturnedLater)
	case "failed":
		return en.T(msg.ToolcardReturnedFailed)
	}
	return "\x00no late return"
}
