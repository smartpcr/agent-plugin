package plan

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// DH-T-JOBS-26: a step adds one plan notice only when the plan state differs
// from the one the last request header described.
// dsh:test DH-T-JOBS-26
func TestPlanTransitionNotice(t *testing.T) {
	ctx := context.Background()
	c, s := newController(t)
	ref := agent.Ref{Session: s.ID()}
	step := func(t *testing.T) []vocab.Message {
		t.Helper()
		var got []vocab.Message
		_, err := c.Notice(nil, agent.PreStepRequest{Ctx: ctx, Agent: ref}, func(r agent.PreStepRequest) (agent.PreStepDecision, error) {
			got = r.Messages
			return agent.Enter{Messages: r.Messages}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	header := func(t *testing.T, plan bool) {
		t.Helper()
		hp := event.RequestHeaderPayload{Route: "r", Fingerprint: "sha256:x", Manifest: []event.ManifestEntry{{Name: "base", Owner: "p"}}}
		if plan {
			hp.Manifest = append(hp.Manifest, event.ManifestEntry{Name: SectionName, Owner: Name})
		}
		d, err := event.RequestHeader.Draft(hp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	notice := func(t *testing.T, ms []vocab.Message, want string) {
		t.Helper()
		if len(ms) != 1 {
			t.Fatalf("batch = %v, want one plan notice", ms)
		}
		src, ok := ms[0].Source()
		bs := ms[0].Blocks()
		if !ok || src.Kind != NoticeSource || len(bs) != 1 || bs[0].Text == nil || !strings.Contains(bs[0].Text.Text, want) {
			t.Fatalf("notice = %v, want source %s containing %q", ms[0], NoticeSource, want)
		}
	}
	set := func(t *testing.T, m Mode) {
		t.Helper()
		if _, err := c.Set(ctx, s.ID(), m); err != nil {
			t.Fatal(err)
		}
	}

	set(t, Mode{Active: true, By: ByCommand})
	if ms := step(t); len(ms) != 0 {
		t.Fatalf("no header yet: batch = %v, want none (the first request carries the section)", ms)
	}
	header(t, false)
	first := step(t)
	notice(t, first, "Plan mode is now active")
	header(t, true)
	if ms := step(t); len(ms) != 0 {
		t.Fatalf("header describes plan mode: batch = %v, want no notice", ms)
	}
	if ms := step(t); len(ms) != 0 {
		t.Fatalf("again: batch = %v, want no notice on every request", ms)
	}
	set(t, Mode{Active: false, By: ByCommand})
	ended := step(t)
	notice(t, ended, "Plan mode has ended")
	if ended[0].ID() == first[0].ID() {
		t.Fatalf("notices share id %s", first[0].ID())
	}
	header(t, false)
	if ms := step(t); len(ms) != 0 {
		t.Fatalf("header describes plan mode off: batch = %v, want no notice", ms)
	}

	t.Run("a header naming no assembly describes neither state", func(t *testing.T) {
		set(t, Mode{Active: true, By: ByCommand})
		d, err := event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "r"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Append(ctx, d); err != nil {
			t.Fatal(err)
		}
		if ms := step(t); len(ms) != 0 {
			t.Fatalf("batch = %v, want none", ms)
		}
	})
	t.Run("a session not live here adds nothing", func(t *testing.T) {
		if _, _, ok := c.Described(session.ID("gone")); ok {
			t.Fatal("Described ok for a session not live here")
		}
	})
}
