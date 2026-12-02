package subagent_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// exportTo writes session id's log in the export format llm.replay reads.
func exportTo(t *testing.T, e *env, id session.ID, path string) {
	t.Helper()
	rd, done := must2(e.sess.OpenRead(bg, id))
	defer done()
	lines := []string{fmt.Sprintf(`{"dsh_export":1,"inherited":%d}`, rd.Header().InheritedCount)}
	n := &fixture.Normalizer{}
	for _, ev := range must(rd.Read(bg, 0, 0)) {
		lines = append(lines, string(n.Normalize(must(json.Marshal(map[string]string{"type": ev.Type(), "data": ev.Raw()})))))
	}
	must(0, os.MkdirAll(filepath.Dir(path), 0o700))
	must(0, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
}

// requests renders the canonical requests each session of the tree sent, in
// tree order and attempt order, normalised: ids is each child's session id by
// replay.ChildKey, and runs and clock readings are tokens.
func requests(t *testing.T, ids map[string]session.ID, sent func(name string) []string) string {
	t.Helper()
	n := &fixture.Normalizer{Paths: map[string]string{}}
	names := []string{"lead"}
	for name, id := range ids {
		n.Paths[string(id)] = "child:" + name
		names = append(names, name)
	}
	slices.Sort(names[1:])
	run := regexp.MustCompile(`run_[0-9a-f]{16}`)
	var b strings.Builder
	for _, name := range names {
		for i, r := range sent(name) {
			fmt.Fprintf(&b, "%s %d %s\n", name, i, run.ReplaceAllString(string(n.Normalize([]byte(r))), "<run>"))
		}
	}
	return b.String()
}

// children maps the lead's children by replay.ChildKey, their start order in
// its ledger, to their session ids.
func children(t *testing.T, e *env) map[string]session.ID {
	t.Helper()
	rd, done := must2(e.sess.OpenRead(bg, "lead"))
	defer done()
	ids := map[string]session.ID{}
	seen := map[session.ID]bool{}
	for _, r := range must(subagent.ReadLedger(bg, rd)).Runs {
		if !seen[r.Child] {
			seen[r.Child] = true
			ids[replay.ChildKey(len(seen))] = r.Child
		}
	}
	return ids
}

// unnamed is name, or <id> for a child named by its own fresh session id.
func unnamed(name string, child session.ID) string {
	if name == string(child) {
		return "<id>"
	}
	return name
}

// stream renders the tree of root as the golden compares it: each session,
// the root first and then each child by ledger name and start order, and its
// events by type,
// with the model's text and tool calls and the runs' ends, free of ids and
// times.
func stream(t *testing.T, e *env, root session.ID) string {
	t.Helper()
	rd, done := must2(e.sess.OpenRead(bg, root))
	l := must(subagent.ReadLedger(bg, rd))
	done()
	type member struct {
		id   session.ID
		name string
	}
	tree := []member{{root, "lead"}}
	seen := map[session.ID]bool{}
	for _, r := range l.Runs {
		if !seen[r.Child] {
			seen[r.Child] = true
			tree = append(tree, member{r.Child, fmt.Sprintf("%s#%d", unnamed(r.Name, r.Child), len(seen))})
		}
	}
	var b strings.Builder
	for _, m := range tree {
		rd, done := must2(e.sess.OpenRead(bg, m.id))
		for _, ev := range must(rd.Read(bg, session.Offset(rd.Header().InheritedCount), 0)) {
			fmt.Fprintf(&b, "%s %s", m.name, ev.Type())
			switch ev.Type() {
			case "assistant/message":
				var p struct{ Message *vocab.Message }
				must(0, json.Unmarshal([]byte(ev.Raw()), &p))
				for _, bl := range p.Message.Blocks() {
					switch {
					case bl.Text != nil:
						fmt.Fprintf(&b, " text=%q", bl.Text.Text)
					case bl.ToolUse != nil:
						fmt.Fprintf(&b, " call=%s%s", bl.ToolUse.Name, bl.ToolUse.Args)
					}
				}
			case subagent.StartedType.Name():
				s := must(subagent.StartedType.As(ev))
				fmt.Fprintf(&b, " name=%s kind=%s depth=%d", unnamed(s.Name, s.Child), s.Kind, s.Depth)
			case subagent.SettledType.Name():
				s := must(subagent.SettledType.As(ev))
				fmt.Fprintf(&b, " stop=%s output=%q", s.Stop, s.Output)
			}
			b.WriteString("\n")
		}
		done()
	}
	return b.String()
}

// Step 29.7 (H-10, DH-D-UTIL-7): llm.replay reads lineage. A root that
// delegates to three children -- rev, a second rev once the first completed,
// and one left unnamed (named by its fresh id) -- is recorded with a scripted
// model and exported, the root as session.jsonl and each child, by its start
// order, as children/child-N.jsonl. A fresh composition with no model but llm.replay over
// that directory replays the tree keylessly: each attempt is served from the
// script of the session that sent it, each session sends the requests it
// sent when recorded (compared normalised, ids and runs as tokens), and the replayed event stream equals both the
// recorded one and testdata/replay/children.golden.
func TestReplayOfASessionWithChildren(t *testing.T) {
	reviewer := subagenttools.Config{Instance: "reviewer"}
	model, _, _, rec, lead := teamComposition(t, team.Config{}, reviewer,
		calls("c1", "subagent_reviewer", `{"description":"review","prompt":"review the diff","name":"rev","wait":true}`),
		fakemodel.Answer("looks good"),
		calls("c2", "subagent_reviewer", `{"description":"review again","prompt":"review the fix","name":"rev","wait":true}`),
		fakemodel.Answer("fix is good"),
		calls("c3", "subagent_reviewer", `{"description":"check","prompt":"check the tests","wait":true}`),
		fakemodel.Answer("tests pass"),
		fakemodel.Answer("done"))
	if r := lead(); r.Stop != subagent.StopCompleted || r.Output != "done" {
		t.Fatalf("recording: lead settled %+v; tool results %v", r, rec.toolResults("lead"))
	}
	dir := t.TempDir()
	exportTo(t, rec, "lead", filepath.Join(dir, replay.SessionFile))
	rd, done := must2(rec.sess.OpenRead(bg, "lead"))
	l := must(subagent.ReadLedger(bg, rd))
	done()
	recIDs := children(t, rec)
	if len(l.Runs) != 3 || len(recIDs) != 3 || l.Runs[0].Name != l.Runs[1].Name {
		t.Fatalf("recorded ledger %+v, want three children, two named rev", l.Runs)
	}
	byName := map[session.ID]string{"lead": "lead"}
	for key, id := range recIDs {
		exportTo(t, rec, id, filepath.Join(dir, replay.ChildrenDir, key+".jsonl"))
		byName[id] = key
	}
	recorded := stream(t, rec, "lead")
	recSent := requests(t, recIDs, func(name string) (out []string) {
		for _, a := range model.Attempts() {
			if byName[session.ID(a.Request.Meta().Session)] == name {
				out = append(out, a.Request.Canonical())
			}
		}
		return out
	})
	sentDir := t.TempDir()

	var fiber *cordis.Fiber
	_, _, play, lead := treeComposition(t, team.Config{}, reviewer, func(e *env) {
		must(0, must(e.root.Apply("runtime", func(c *cordis.Context) error {
			_, err := llm.RuntimeKey.Provide(c, e.models)
			return err
		})).Wait())
		fiber = must(e.root.Use(replay.Component, replay.Config{Scenario: dir, Route: string(teamRoute), Requests: sentDir}))
		must(0, fiber.Wait())
	})
	if r := lead(); r.Stop != subagent.StopCompleted || r.Output != "done" {
		t.Fatalf("replay: lead settled %+v; tool results %v", r, play.toolResults("lead"))
	}
	replayed := stream(t, play, "lead")
	if replayed != recorded {
		t.Fatalf("the replayed stream differs from the recorded one:\n--- recorded\n%s--- replayed\n%s", recorded, replayed)
	}
	playSent := requests(t, children(t, play), func(name string) (out []string) {
		prefix := ""
		if name != "lead" {
			prefix = name + "-"
		}
		for i := 0; ; i++ {
			b, err := os.ReadFile(filepath.Join(sentDir, fmt.Sprintf("%s%03d.json", prefix, i)))
			if err != nil {
				return out
			}
			out = append(out, strings.TrimSuffix(string(b), "\n"))
		}
	})
	if playSent != recSent {
		t.Fatalf("the replayed requests differ from the recorded ones:\n--- recorded\n%s--- replayed\n%s", recSent, playSent)
	}
	fiber.Dispose()
	golden := filepath.Join("testdata", "replay", "children.golden")
	// -update is the package's golden flag, declared by its internal tests.
	if f := flag.Lookup("update"); f != nil && f.Value.String() == "true" {
		must(0, os.MkdirAll(filepath.Dir(golden), 0o700))
		must(0, os.WriteFile(golden, []byte(replayed), 0o600))
	}
	if want := string(must(os.ReadFile(golden))); strings.ReplaceAll(want, "\r\n", "\n") != replayed {
		t.Fatalf("the replayed stream differs from %s (rerun with -args -update after review):\n%s", golden, replayed)
	}
}
