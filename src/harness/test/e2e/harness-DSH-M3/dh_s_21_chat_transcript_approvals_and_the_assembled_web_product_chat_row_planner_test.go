//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_chat_row_planner.feature:
// C78, ui.chat -- the chat row planner (TC-13a). Proofs: the committed recorded
// transcript internal/ui/chat/testdata/transcript.jsonl (the rows a real driver
// run on the testkit/model replay transport folds to; internal/ui/chat
// TestRecordingIsTheReplay keeps it so) and the committed golden
// internal/ui/chat/testdata/plan.golden; the streamed insert is in-process,
// the planner being a pure function. Nothing is skipped.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

var crpOuterT *testing.T

var crpAllPrefs = []chat.Prefs{
	{},
	{WorkDetails: chat.Folded, FoldedReplies: chat.FinalReplies},
	{WorkDetails: chat.Verbose, FoldedReplies: chat.AllReplies},
	{WorkDetails: chat.Verbose, FoldedReplies: chat.FinalReplies},
}

type crpState struct {
	nodes []transcript.Row

	first, second []chat.Row

	// before and after are the plans, per preference of crpAllPrefs, of the
	// planned turn and of it with the node inserted at the tail.
	before, after [][]chat.Row
	inserted      transcript.Row
}

func crpModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the e2e package")
		}
		dir = parent
	}
}

func crpRead(rel string) ([]byte, error) {
	mod, err := crpModuleRoot()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
}

// crpFormat is the plan.golden line format of internal/ui/chat's tests.
func crpFormat(rows []chat.Row) string {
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

// --- Background: the recorded transcript ---

func (s *crpState) recorded(rel string) error {
	b, err := crpRead(rel)
	if err != nil {
		return fmt.Errorf("read the recorded transcript: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var n transcript.Row
		if err := json.Unmarshal(line, &n); err != nil {
			return fmt.Errorf("%s line %d: %w", rel, len(s.nodes)+1, err)
		}
		s.nodes = append(s.nodes, n)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	kinds, ended := map[string]int{}, map[int]bool{}
	for _, n := range s.nodes {
		kinds[n.Kind]++
		if transcript.Ended(n) {
			ended[n.Turn] = true
		}
	}
	if kinds[transcript.KindTurn] != 2 || len(ended) != 2 || kinds["tool"] != 3 || kinds["approval"] != 1 {
		return fmt.Errorf("%s has kinds %v and ended turns %v, want two ended turns, three tool calls and one approval", rel, kinds, ended)
	}
	return nil
}

// --- Scenario: Planner is deterministic ---

func (s *crpState) planTwice() error {
	s.first = chat.Plan(s.nodes, chat.Prefs{})
	s.second = chat.Plan(s.nodes, chat.Prefs{})
	return nil
}

func (s *crpState) bothEqual() error {
	if !reflect.DeepEqual(s.first, s.second) {
		return fmt.Errorf("two runs differ:\n%s\nand\n%s", crpFormat(s.first), crpFormat(s.second))
	}
	return nil
}

func (s *crpState) matchesGolden(rel string) error {
	b, err := crpRead(rel)
	if err != nil {
		return fmt.Errorf("read the committed golden: %w", err)
	}
	want := strings.Split(strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
	got := strings.Split(strings.TrimRight(crpFormat(s.first), "\n"), "\n")
	if len(got) != len(want) {
		return fmt.Errorf("%d rows planned, %s has %d:\n%s", len(got), rel, len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			return fmt.Errorf("row %d is %q, %s has %q", i+1, got[i], rel, want[i])
		}
	}
	if len(s.first) != len(s.nodes) {
		return fmt.Errorf("%d rows for %d nodes", len(s.first), len(s.nodes))
	}
	for i, r := range s.first {
		if n := s.nodes[i]; r.Seq != n.Seq || r.Turn != n.Turn || r.Kind != n.Kind {
			return fmt.Errorf("row %d %+v is not node %s", i, r, n.NodeKey)
		}
	}
	return nil
}

func (s *crpState) answersVisible() error {
	answers := map[int]int{}
	for _, r := range s.first {
		if r.Pos != chat.Reply {
			continue
		}
		if r.Hidden || r.Group != "" {
			return fmt.Errorf("answer row %+v is hidden or grouped", r)
		}
		answers[r.Turn]++
	}
	if answers[1] != 1 || answers[2] != 2 {
		return fmt.Errorf("visible answers by turn %v, want 1 in turn 1 and 2 in turn 2", answers)
	}
	return nil
}

func (s *crpState) toolsOneGroupPerTurn() error {
	groups := map[int]map[string]bool{}
	tools := 0
	for _, r := range s.first {
		if r.Kind != "tool" {
			continue
		}
		tools++
		if r.Pos != chat.Process || r.Hidden || r.Group == "" {
			return fmt.Errorf("tool row %+v is not a visible process row in a group", r)
		}
		if groups[r.Turn] == nil {
			groups[r.Turn] = map[string]bool{}
		}
		groups[r.Turn][r.Group] = true
	}
	if tools != 3 || len(groups) != 2 {
		return fmt.Errorf("%d tool rows over turns %v, want 3 over 2 turns", tools, groups)
	}
	for turn, gs := range groups {
		if len(gs) != 1 || !gs[chat.Group(turn)] {
			return fmt.Errorf("turn %d's tool rows are in groups %v, want only %q", turn, gs, chat.Group(turn))
		}
	}
	// The turn's other work (the approval, a tool-calls-only message) joins
	// that same group, so each turn has exactly one.
	for _, r := range s.first {
		if r.Pos == chat.Process && r.Group != chat.Group(r.Turn) {
			return fmt.Errorf("work row %+v is outside its turn's group %q", r, chat.Group(r.Turn))
		}
	}
	return nil
}

// --- Scenario: Streamed insert keeps positions ---

func crpNode(kind string, seq event.Seq, turn int, body string) transcript.Row {
	return transcript.Row{
		Session: "s-chat", NodeKey: transcript.NodeKey(fmt.Sprintf("%s:%d", kind, seq)),
		Kind: kind, Seq: seq, Last: seq, Turn: turn, Body: transcript.State(body),
	}
}

func (s *crpState) openTurn(turn int) error {
	last := s.nodes[len(s.nodes)-1].Seq
	s.nodes = append(s.nodes,
		crpNode(transcript.KindTurn, last+10, turn, fmt.Sprintf(`{"Turn":%d,"Reason":""}`, turn)),
		crpNode(transcript.KindUser, last+11, turn, `{"text":"again"}`),
		crpNode(transcript.KindAssistant, last+12, turn, `{"text":"Reading it again."}`),
	)
	for _, n := range s.nodes {
		if n.Turn == turn && transcript.Ended(n) {
			return fmt.Errorf("turn %d is not open: %s", turn, n.NodeKey)
		}
	}
	s.before = make([][]chat.Row, len(crpAllPrefs))
	for i, p := range crpAllPrefs {
		s.before[i] = chat.Plan(s.nodes, p)
		if len(s.before[i]) != len(s.nodes) {
			return fmt.Errorf("%+v: %d rows for %d nodes", p, len(s.before[i]), len(s.nodes))
		}
	}
	return nil
}

func (s *crpState) insertAtTail(kind string) error {
	tail := s.nodes[len(s.nodes)-1]
	s.inserted = crpNode(kind, tail.Seq+1, tail.Turn, `"tool/call"`)
	nodes := append(append([]transcript.Row(nil), s.nodes...), s.inserted)
	s.after = make([][]chat.Row, len(crpAllPrefs))
	for i, p := range crpAllPrefs {
		s.after[i] = chat.Plan(nodes, p)
	}
	return nil
}

func (s *crpState) earlierKeepPos() error {
	for i, p := range crpAllPrefs {
		before, after := s.before[i], s.after[i]
		if len(after) < len(before) {
			return fmt.Errorf("%+v: %d rows after the insert, %d before", p, len(after), len(before))
		}
		for j, b := range before {
			if a := after[j]; a.Pos != b.Pos || a.Seq != b.Seq {
				return fmt.Errorf("%+v: row %d %+v moved to %+v", p, j, b, a)
			}
		}
		if !reflect.DeepEqual(after[:len(before)], before) {
			return fmt.Errorf("%+v: the insert changed earlier rows:\n%s\nwas\n%s", p, crpFormat(after[:len(before)]), crpFormat(before))
		}
	}
	return nil
}

func (s *crpState) onlyNewAdded() error {
	for i, p := range crpAllPrefs {
		before, after := s.before[i], s.after[i]
		if len(after) != len(before)+1 {
			return fmt.Errorf("%+v: %d rows after the insert, want %d", p, len(after), len(before)+1)
		}
		got := after[len(before)]
		if want := chat.Step(s.inserted, p); got != want {
			return fmt.Errorf("%+v: the new row is %+v, want Step's %+v", p, got, want)
		}
		if got.Seq != s.inserted.Seq || got.Pos != chat.Process || got.Hidden {
			return fmt.Errorf("%+v: the new row %+v is not the inserted visible process row", p, got)
		}
		wantGroup := chat.Group(s.inserted.Turn)
		if p.WorkDetails == chat.Verbose {
			wantGroup = ""
		}
		if got.Group != wantGroup {
			return fmt.Errorf("%+v: the new row is in group %q, want %q", p, got.Group, wantGroup)
		}
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_chat_row_planner(ctx *godog.ScenarioContext) {
	s := &crpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if crpOuterT == nil {
			return c, errors.New("run through TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_chat_row_planner")
		}
		*s = crpState{}
		return c, nil
	})

	ctx.Step(`^the recorded transcript "([^"]*)" with two turns, three tool calls and one approval$`, s.recorded)
	ctx.Step(`^the planner runs twice with the default preferences$`, s.planTwice)
	ctx.Step(`^both results are equal$`, s.bothEqual)
	ctx.Step(`^the plan matches the committed golden "([^"]*)" row for row$`, s.matchesGolden)
	ctx.Step(`^every answer row is visible and in no group$`, s.answersVisible)
	ctx.Step(`^the tool rows are in one group per turn$`, s.toolsOneGroupPerTurn)

	ctx.Step(`^a planned turn (\d+) that is still open$`, s.openTurn)
	ctx.Step(`^a new "([^"]*)" node is inserted at the tail and the planner runs again$`, s.insertAtTail)
	ctx.Step(`^every earlier row keeps its Pos under every preference$`, s.earlierKeepPos)
	ctx.Step(`^only the new row is added under every preference$`, s.onlyNewAdded)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_chat_row_planner(t *testing.T) {
	crpOuterT = t
	t.Cleanup(func() { crpOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_chat_row_planner,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_chat_row_planner.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("chat row planner scenarios failed")
	}
}
