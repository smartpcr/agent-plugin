//go:build testhook && e2e

package scenariodriver

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
)

func TestRepliesGiveEachMemberItsOwnScript(t *testing.T) {
	root := filepath.Join(t.TempDir(), "home")
	sleep := [][]any{textReply("sleep")}
	if _, err := writeReplies(root, "p", [][]any{textReply("call"), textReply("Done.")}, sleep, sleep); err != nil {
		t.Fatal(err)
	}
	s, err := replay.LoadScenario(filepath.Join(StateDir(root), "p.replay", "script"))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Root) != 2 || len(s.Children) != 2 || len(s.Children["child-1"]) != 1 || len(s.Children["child-2"]) != 1 {
		t.Fatalf("root %d replies, children %v; want 2 and one reply for each of child-1 and child-2", len(s.Root), s.Children)
	}
}

func TestPtc4ServeAfterTheRunServesOnlyTheResume(t *testing.T) {
	root := filepath.Join(t.TempDir(), "home")
	replies, members, err := ptc4Replies(root, "ptc", "driver", "dsh")
	if err != nil || len(replies) != 1 || len(members) != 2 {
		t.Fatalf("before the run: %d replies, %d members, %v; want the workflow call and 2 members", len(replies), len(members), err)
	}
	if err := writeFile(ptc4Marker(root, "ptc"), []byte("ses")); err != nil {
		t.Fatal(err)
	}
	replies, members, err = ptc4Replies(root, "ptc", "driver", "dsh")
	if err != nil || len(members) != 0 || !reflect.DeepEqual(replies, [][]any{textReply(ptc4Resumed)}) {
		t.Fatalf("after the run: %v, %d members, %v; want only the resume's reply", replies, len(members), err)
	}
}
