package transcript

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// reasoned is turns with the first reply carrying a settled reasoning block
// (block 0) and a redacted one (block 1) before its text.
func reasoned(r *recorded, t *testing.T) {
	r.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	r.user(t, "u1", "**hi** <script>x</script>")
	m := ok(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil,
		vocab.ReasoningBlock("Plan <script>alert(2)</script> it.", "", false),
		vocab.ReasoningBlock("", "sig", true),
		vocab.TextBlock("# Reply\n\nSome *markdown*.\n\n<script>alert(1)</script>")))
	r.append(t)(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
	r.append(t)(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	r.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 2}))
	r.user(t, "u2", "again")
}

// regionShell is a shell where the transcript declared conversation.reasoning-body.
func regionShell(t *testing.T, root *cordis.Context) shell.Shell {
	t.Helper()
	sh := shell.New()
	f, err := root.Apply(Name, func(c *cordis.Context) error {
		return sh.Declare(c, shell.Region{Name: RegionReasoningBody, Kind: shell.Wrap})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	return sh
}

// translated contributes a layer that replaces each body with the reasoning
// partial over a stand-in translation of its text; disposing the fiber removes it.
func translated(t *testing.T, root *cordis.Context, sh shell.Shell) *cordis.Fiber {
	t.Helper()
	f, err := root.Apply("translate.view", func(c *cordis.Context) error {
		return sh.Contribute(c, shell.Contribution{Region: RegionReasoningBody, ID: "stand-in",
			Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				rb := sc.Data.(ReasoningBlock)
				return Reasoning(rq, "T["+sc.Key+"] "+strings.ToUpper(rb.Text))
			}})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	return f
}

// tail is the live tail of a reasoning stream still in flight, drawn by svc.
func tail(svc *Service) string {
	fs := []agent.StreamFrame{
		{Session: "s1", Turn: 2, Step: 1, Attempt: 1, Kind: agent.FrameStart},
		{Session: "s1", Turn: 2, Step: 1, Attempt: 1, Kind: agent.FrameChunk, Seq: 1, Reasoning: "still <i>thinking</i>"},
	}
	return svc.Live(ui.Req{Tab: "t1"}, "s1", stream.LiveTail{Session: "s1", Turn: 2, Step: 1, Attempt: 1, Frames: fs, Baseline: true}).String()
}

// Without a contribution the reasoning region draws nothing: a transcript with
// a settled reasoning block is byte for byte the existing transcript golden,
// with no shell, and with the region declared but nothing in it (P-43).
func TestReasoningRegionWithoutContribution(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for name, sh := range map[string]shell.Shell{"no shell": nil, "declared": regionShell(t, root)} {
		t.Run(name, func(t *testing.T) {
			got := agreeOn(t, sh, reasoned)
			golden.Assert(t, "transcript", strings.ReplaceAll(got, "</article>", "</article>\n"))
		})
	}
}

// With a contribution each settled, unredacted reasoning body sits inside
// conversation.reasoning-body, scoped to its seq and block and drawn by the
// reasoning partial as text; page and stream agree; the live tail stays
// outside and original; unloading the contributor restores the transcript.
func TestReasoningRegionWrapsSettledBlocksOnly(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	sh := regionShell(t, root)
	f := translated(t, root, sh)
	got := agreeOn(t, sh, reasoned)
	golden.Assert(t, "reasoning_region", strings.ReplaceAll(got, "</article>", "</article>\n"))
	if n := strings.Count(got, `class="t-reasoning"`); n != 1 {
		t.Fatalf("%d reasoning blocks drawn, want the one unredacted:\n%s", n, got)
	}
	if strings.Contains(got, "<script>alert(2)") || !strings.Contains(got, "T[2:0] PLAN &lt;SCRIPT&gt;") {
		t.Fatalf("the body is not the partial's escaped replacement:\n%s", got)
	}
	if strings.Contains(got, "still") {
		t.Fatalf("the live tail is inside the transcript:\n%s", got)
	}
	plain, wrapped := tail(New(Options{})), tail(New(Options{Shell: sh}))
	if plain != wrapped || !strings.Contains(wrapped, "still &lt;i&gt;thinking&lt;/i&gt;") || strings.Contains(wrapped, "T[") {
		t.Fatalf("live tail changed by the region:\nwithout %s\nwith    %s", plain, wrapped)
	}
	f.Dispose()
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	after := agreeOn(t, sh, reasoned)
	golden.Assert(t, "transcript", strings.ReplaceAll(after, "</article>", "</article>\n"))
}
