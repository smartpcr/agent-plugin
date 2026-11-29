package chat

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// recorded is the committed transcript testdata/transcript.jsonl: the node
// rows of a session driven by the testkit/model replay transport in the shape
// of agent's f2 run (testdata/f2_log.golden there), with two turns, three tool
// calls, one approval, a reasoning node and the hidden system prompt of each
// step. Tool, approval and reasoning nodes carry the kinds C80 and C81 key
// them by; the planner reads only seq, turn and kind.
func recorded(t *testing.T) []transcript.Row {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "transcript.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var nodes []transcript.Row
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var n transcript.Row
		if err := json.Unmarshal(sc.Bytes(), &n); err != nil {
			t.Fatalf("transcript.jsonl line %d: %v", len(nodes)+1, err)
		}
		nodes = append(nodes, n)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return nodes
}

func format(rows []Row) string {
	var b strings.Builder
	for _, r := range rows {
		vis := "visible"
		if r.Hidden {
			vis = "hidden"
		}
		g := r.Group
		if g == "" {
			g = "-"
		}
		fmt.Fprintf(&b, "%d\tturn=%d\t%s\t%s\t%s\tgroup=%s\n", r.Seq, r.Turn, r.Pos, r.Kind, vis, g)
	}
	return b.String()
}

// Planner is deterministic (TC-13a): two runs over the recorded transcript are
// equal and match plan.golden row for row; answers are visible and outside
// any group, and each turn's work is in that turn's one group.
func TestPlanIsDeterministic(t *testing.T) {
	nodes := recorded(t)
	first, second := Plan(nodes, Prefs{}), Plan(nodes, Prefs{})
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two runs differ:\n%s\n%s", format(first), format(second))
	}
	golden.Assert(t, "plan", format(first))

	if len(first) != len(nodes) {
		t.Fatalf("%d rows for %d nodes", len(first), len(nodes))
	}
	groups := map[int]map[string]bool{}
	tools := 0
	for i, r := range first {
		if r.Seq != nodes[i].Seq || r.Turn != nodes[i].Turn || r.Kind != nodes[i].Kind {
			t.Errorf("row %d %+v is not node %+v", i, r, nodes[i])
		}
		switch r.Kind {
		case transcript.KindAssistant, transcript.KindUser:
			if r.Hidden || r.Group != "" {
				t.Errorf("answer row %+v is hidden or grouped", r)
			}
		case "tool", "approval", "reasoning":
			if r.Kind == "tool" {
				tools++
			}
			if r.Pos != Process || r.Hidden || r.Group == "" {
				t.Errorf("work row %+v not a visible process row in a group", r)
			}
			if groups[r.Turn] == nil {
				groups[r.Turn] = map[string]bool{}
			}
			groups[r.Turn][r.Group] = true
		}
	}
	if tools != 3 || len(groups) != 2 {
		t.Fatalf("recording has %d tool rows over %d turns", tools, len(groups))
	}
	for turn, gs := range groups {
		if len(gs) != 1 || !gs[Group(turn)] {
			t.Errorf("turn %d's work is in groups %v, want only %q", turn, gs, Group(turn))
		}
	}
}

// The preferences over the recorded transcript: verbose folds nothing, final
// lets replies join their turn's group, and a hidden row keeps its place.
func TestPlanPrefs(t *testing.T) {
	nodes := recorded(t)
	for _, tc := range []struct {
		name  string
		p     Prefs
		group func(r Row) string
	}{
		{"folded all", Prefs{Folded, AllReplies}, func(r Row) string {
			if r.Pos == Process {
				return Group(r.Turn)
			}
			return ""
		}},
		{"folded final", Prefs{Folded, FinalReplies}, func(r Row) string {
			if r.Pos == Process || r.Pos == Reply {
				return Group(r.Turn)
			}
			return ""
		}},
		{"verbose all", Prefs{Verbose, AllReplies}, func(Row) string { return "" }},
		{"verbose final", Prefs{Verbose, FinalReplies}, func(Row) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := Plan(nodes, tc.p)
			base := Plan(nodes, Prefs{})
			for i, r := range rows {
				if r.Pos != base[i].Pos || r.Hidden != base[i].Hidden || r.Seq != base[i].Seq {
					t.Errorf("row %d %+v: a preference moved it from %+v", i, r, base[i])
				}
				if want := tc.group(r); r.Group != want {
					t.Errorf("row %d %+v: group %q, want %q", i, r, r.Group, want)
				}
				if hidden := r.Kind == KindSystem; r.Hidden != hidden {
					t.Errorf("row %d %+v: hidden %v", i, r, r.Hidden)
				}
			}
		})
	}
}

// Streamed insert keeps positions (TC-13a): a node appended at the tail adds
// one row and leaves every earlier row as it was, at every point of the
// recording, under every preference, and for a node of a turn still open.
func TestStreamedInsertKeepsPositions(t *testing.T) {
	nodes := recorded(t)
	open := transcript.Row{Session: "s1", NodeKey: "turn:3", Kind: transcript.KindTurn, Seq: 40, Last: 40, Turn: 3}
	live := transcript.Row{Session: "s1", NodeKey: "tool:call-4", Kind: "tool", Seq: 44, Last: 44, Turn: 3}
	nodes = append(nodes, open, live)
	for _, p := range []Prefs{{}, {Folded, FinalReplies}, {Verbose, AllReplies}} {
		for k := range nodes {
			before := Plan(nodes[:k], p)
			after := Plan(nodes[:k+1], p)
			if len(after) != k+1 {
				t.Fatalf("%+v: %d rows after inserting node %d", p, len(after), k)
			}
			if !reflect.DeepEqual(after[:k], before) {
				t.Errorf("%+v: inserting %s moved earlier rows:\n%s\nwas\n%s", p, nodes[k].NodeKey, format(after[:k]), format(before))
			}
			if got := after[k]; got != Step(nodes[k], p) {
				t.Errorf("%+v: inserted row %+v, want Step's %+v", p, got, Step(nodes[k], p))
			}
		}
	}
}
