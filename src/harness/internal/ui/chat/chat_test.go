package chat

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// recorded is the committed transcript testdata/transcript.jsonl: the node
// rows the recording of replay_test.go folds to, which
// TestRecordingIsTheReplay checks it still is (and rewrites under -update).
// Two turns, three tool calls, one approval, two answers in turn 2 and the
// hidden system prompt; tool and approval nodes carry the kinds C80 and C81
// key them by.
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

func lines(t *testing.T, nodes []transcript.Row) string {
	t.Helper()
	var b strings.Builder
	for _, n := range nodes {
		line, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

var allPrefs = []Prefs{{}, {Folded, FinalReplies}, {Verbose, AllReplies}, {Verbose, FinalReplies}}

// The committed recording is what the replay folds to (TC-13a): the planner
// tests read the transcript of a real run on the testkit/model transport.
// go test -update rewrites it.
func TestRecordingIsTheReplay(t *testing.T) {
	r := replay(t)
	nodes := r.rows(t, r.head)
	got := lines(t, nodes)
	file := filepath.Join("testdata", "transcript.jsonl")
	if f := flag.Lookup("update"); f != nil && f.Value.String() == "true" {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI")
		}
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatalf("%s is not the replay (go test -update rewrites it):\n%s", file, golden.Diff(string(want), got))
	}
	kinds, ended := map[string]int{}, 0
	for _, n := range nodes {
		kinds[n.Kind]++
		if transcript.Ended(n) {
			ended++
		}
	}
	if kinds[transcript.KindTurn] != 2 || ended != 2 || kinds["tool"] != 3 || kinds["approval"] != 1 {
		t.Fatalf("the replay has kinds %v with %d turns ended, want two ended turns, three tools, one approval", kinds, ended)
	}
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
	replies, work := 0, map[string]int{}
	for i, r := range first {
		if r.Seq != nodes[i].Seq || r.Turn != nodes[i].Turn || r.Kind != nodes[i].Kind {
			t.Errorf("row %d %+v is not node %+v", i, r, nodes[i])
		}
		switch r.Pos {
		case Reply:
			replies++
			fallthrough
		case Input:
			if r.Hidden != (r.Kind == KindSystem) || r.Group != "" {
				t.Errorf("input or answer row %+v is grouped, or hidden other than a system prompt", r)
			}
		case Process:
			work[r.Kind]++
			if r.Hidden || r.Group == "" {
				t.Errorf("work row %+v not visible in a group", r)
			}
			if groups[r.Turn] == nil {
				groups[r.Turn] = map[string]bool{}
			}
			groups[r.Turn][r.Group] = true
		}
	}
	if replies != 3 || work["tool"] != 3 || work["approval"] != 1 || len(groups) != 2 {
		t.Fatalf("recording plans %d replies and work %v over %d turns", replies, work, len(groups))
	}
	for turn, gs := range groups {
		if len(gs) != 1 || !gs[Group(turn)] {
			t.Errorf("turn %d's work is in groups %v, want only %q", turn, gs, Group(turn))
		}
	}
}

// The preferences over the recorded transcript: verbose folds nothing; the
// final answer only keeps each ended turn's last reply outside its group,
// whether the turn has one answer (turn 1) or two (turn 2); and no preference
// moves a row or changes what is hidden.
func TestPlanPrefs(t *testing.T) {
	nodes := recorded(t)
	base := Plan(nodes, Prefs{})
	final := map[int]int{}
	for i, r := range base {
		if r.Pos == Reply {
			final[r.Turn] = i
		}
	}
	for _, tc := range []struct {
		name  string
		p     Prefs
		group func(i int, r Row) string
	}{
		{"folded all", Prefs{Folded, AllReplies}, func(_ int, r Row) string {
			if r.Pos == Process {
				return Group(r.Turn)
			}
			return ""
		}},
		{"folded final", Prefs{Folded, FinalReplies}, func(i int, r Row) string {
			if r.Pos == Process || r.Pos == Reply && final[r.Turn] != i {
				return Group(r.Turn)
			}
			return ""
		}},
		{"verbose all", Prefs{Verbose, AllReplies}, func(int, Row) string { return "" }},
		{"verbose final", Prefs{Verbose, FinalReplies}, func(int, Row) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := Plan(nodes, tc.p)
			shown := map[int]int{}
			for i, r := range rows {
				if r.Pos != base[i].Pos || r.Hidden != base[i].Hidden || r.Seq != base[i].Seq {
					t.Errorf("row %d %+v: a preference moved it from %+v", i, r, base[i])
				}
				if want := tc.group(i, r); r.Group != want {
					t.Errorf("row %d %+v: group %q, want %q", i, r, r.Group, want)
				}
				if hidden := r.Kind == KindSystem; r.Hidden != hidden {
					t.Errorf("row %d %+v: hidden %v", i, r, r.Hidden)
				}
				if r.Pos == Reply && r.Group == "" {
					shown[r.Turn]++
				}
			}
			if tc.p.WorkDetails == Folded && tc.p.FoldedReplies == FinalReplies && (shown[1] != 1 || shown[2] != 1) {
				t.Errorf("answers outside the group by turn %v, want the final one of each", shown)
			}
			if tc.p.FoldedReplies == AllReplies && (shown[1] != 1 || shown[2] != 2) {
				t.Errorf("answers outside the group by turn %v, want all of them", shown)
			}
		})
	}
}

// node is a synthetic node of turn 3 at seq, with body as its state.
func node(kind string, seq event.Seq, body string) transcript.Row {
	key := transcript.NodeKey(fmt.Sprintf("%s:%d", kind, seq))
	return transcript.Row{Session: replaySession, NodeKey: key, Kind: kind, Seq: seq, Last: seq, Turn: 3, Body: transcript.State(body)}
}

// Streamed insert keeps positions (TC-13a): folding the recording event by
// event, as the live stream does, each event adds at most one row at the tail
// and leaves every earlier row's Pos as it was, under every preference. The
// only change to an earlier row is the final-answer fold when a turn ends; a
// node inserted into a turn still open moves and changes no earlier row.
func TestStreamedInsertKeepsPositions(t *testing.T) {
	r := replay(t)
	prev := make([][]Row, len(allPrefs))
	var was []transcript.Row
	folds := 0
	for n := event.Seq(1); n <= r.head; n++ {
		nodes := r.rows(t, n)
		endedNow := map[int]bool{}
		for i, nd := range nodes {
			if transcript.Ended(nd) && (i >= len(was) || !transcript.Ended(was[i])) {
				endedNow[nd.Turn] = true
			}
		}
		for pi, p := range allPrefs {
			before, after := prev[pi], Plan(nodes, p)
			if d := len(after) - len(before); d < 0 || d > 1 {
				t.Fatalf("%+v at seq %d: %d rows after %d", p, n, len(after), len(before))
			}
			for i, b := range before {
				a := after[i]
				if a.Seq != b.Seq || a.Turn != b.Turn || a.Kind != b.Kind || a.Pos != b.Pos || a.Hidden != b.Hidden {
					t.Errorf("%+v at seq %d: row %+v moved to %+v", p, n, b, a)
				}
				if a.Group != b.Group {
					if p != (Prefs{Folded, FinalReplies}) || !endedNow[a.Turn] || a.Pos != Reply || b.Group != "" {
						t.Errorf("%+v at seq %d: row %+v regrouped to %q", p, n, b, a.Group)
					}
					folds++
				}
			}
			if len(after) > len(before) {
				if got, want := after[len(before)], Step(nodes[len(before)], p); got != want {
					t.Errorf("%+v at seq %d: inserted row %+v, want Step's %+v", p, n, got, want)
				}
			}
			prev[pi] = after
		}
		was = nodes
	}
	if folds != 1 {
		t.Errorf("%d replies folded at turn end, want turn 2's first answer only", folds)
	}

	// Turn 3 streams in after the recording: two answers around a tool call,
	// then a reasoning node (the C81 kind the replay transport cannot stream),
	// its turn still open, then its end.
	nodes := append(r.rows(t, r.head),
		node(transcript.KindTurn, 100, `{"Turn":3,"Reason":""}`),
		node(transcript.KindUser, 101, `{"text":"again"}`),
		node(transcript.KindAssistant, 102, `{"text":"First."}`),
		node("tool", 103, `"tool/call"`),
		node(transcript.KindAssistant, 104, `{"text":"Second."}`),
		node("reasoning", 105, `"reasoning"`))
	k0 := len(nodes) - 6
	for _, p := range allPrefs {
		for k := k0; k < len(nodes); k++ {
			before, after := Plan(nodes[:k], p), Plan(nodes[:k+1], p)
			if !reflect.DeepEqual(after[:k], before) {
				t.Errorf("%+v: inserting %s changed earlier rows:\n%s\nwas\n%s", p, nodes[k].NodeKey, format(after[:k]), format(before))
			}
		}
		open := Plan(nodes, p)
		if open[k0+2].Group != "" || open[k0+4].Group != "" {
			t.Errorf("%+v: an answer of the open turn is grouped: %+v %+v", p, open[k0+2], open[k0+4])
		}
		ended := slices.Clone(nodes)
		ended[k0].Body = transcript.State(`{"Turn":3,"Reason":"completed"}`)
		end := Plan(ended, p)
		for i := range end {
			if end[i].Pos != open[i].Pos || end[i].Seq != open[i].Seq {
				t.Errorf("%+v: the turn end moved row %+v to %+v", p, open[i], end[i])
			}
		}
		wantFirst, wantWork := "", ""
		if p == (Prefs{Folded, FinalReplies}) {
			wantFirst = Group(3)
		}
		if p.WorkDetails != Verbose {
			wantWork = Group(3)
		}
		for _, rows := range [][]Row{open, end} {
			if rr := rows[k0+5]; rr.Pos != Process || rr.Hidden || rr.Group != wantWork {
				t.Errorf("%+v: reasoning row %+v, want a visible process row in %q", p, rr, wantWork)
			}
		}
		if end[k0+2].Group != wantFirst || end[k0+4].Group != "" {
			t.Errorf("%+v: at turn end the answers are in %q and %q, want %q and none", p, end[k0+2].Group, end[k0+4].Group, wantFirst)
		}
	}
}
