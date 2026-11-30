//go:build scenario

package scenarios

import (
	"strings"
	"testing"
)

// TestUIConversationOraclesRefuseDishonestRuns: the DH-E-UICHAT-5 oracles pass
// a run that streamed and whose card went running then finished, and name each
// way a run breaks them.
func TestUIConversationOraclesRefuseDishonestRuns(t *testing.T) {
	streamed := func(n int) []uiconvTick {
		var ticks []uiconvTick
		for i := 1; i <= n; i++ {
			ticks = append(ticks, uiconvTick{Tail: i * 4})
		}
		return append(ticks, uiconvTick{Final: true})
	}
	if n, final := uiconvGrowthsBeforeFinal(streamed(7)); n != 7 || !final {
		t.Errorf("a streamed reply: %d growths, final %v, want 7 and true", n, final)
	}
	if n, _ := uiconvGrowthsBeforeFinal(append(streamed(2), uiconvTick{Tail: 99}, uiconvTick{Tail: 100})); n != 2 {
		t.Errorf("growth after the final node counted: %d, want 2", n)
	}
	// One text block drawn whole: the row grows once, however long it stays.
	if n, _ := uiconvGrowthsBeforeFinal([]uiconvTick{{Tail: 0}, {Tail: 200}, {Tail: 200}, {Tail: 200}, {Final: true}}); n >= uiconvGrowths {
		t.Errorf("a reply drawn at once grew %d times, want fewer than %d", n, uiconvGrowths)
	}
	if _, final := uiconvGrowthsBeforeFinal(streamed(9)[:9]); final {
		t.Error("a run that never showed its final node reports one")
	}

	states := uiconvCardStates([]uiconvTick{{}, {Card: "preparing"}, {Card: "running"}, {Card: "running"}, {Card: "finished"}, {Card: "finished"}})
	if strings.Join(states, ",") != "preparing,running,finished" {
		t.Errorf("card states %q", states)
	}
	for _, c := range []struct {
		states []string
		ok     bool
	}{
		{[]string{"running", "finished"}, true},
		{[]string{"preparing", "waiting-approval", "running", "finished"}, true},
		{[]string{"finished"}, false},                       // never shown running
		{[]string{"preparing", "running"}, false},           // never finished
		{[]string{"running", "finished", "running"}, false}, // back from settled
		{[]string{"running", "outcome-unknown"}, false},     // settled otherwise
		{[]string{"running", "preparing", "running", "finished"}, false},
		{nil, false},
	} {
		if err := uiconvHonest(c.states); (err == nil) != c.ok {
			t.Errorf("uiconvHonest(%q) = %v, want ok %v", c.states, err, c.ok)
		}
	}

	args := `{"command": "...; 'uiconv-gate-' + 'open'"}`
	for _, c := range []struct {
		name, output, args string
		ok                 bool
	}{
		{"output drawn", uiconvOutput + "\n", args, true},
		{"output region empty, token only in the card's text elsewhere", "", args + " " + uiconvOutput, false},
		{"output region empty", "", args, false},
		{"output lacks the token", "released", args, false},
		{"arguments hold the token literally", uiconvOutput, `{"command": "echo ` + uiconvOutput + `"}`, false},
	} {
		if err := uiconvOutputShown(c.output, c.args); (err == nil) != c.ok {
			t.Errorf("%s: uiconvOutputShown = %v, want ok %v", c.name, err, c.ok)
		}
	}
	// The shell commands themselves never hold the token, on either platform.
	if _, a := uiconvShell("gate"); strings.Contains(a, uiconvOutput) {
		t.Errorf("the shell arguments hold %q: %s", uiconvOutput, a)
	}
}
