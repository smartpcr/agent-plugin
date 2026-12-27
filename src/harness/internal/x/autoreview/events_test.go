package autoreview_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/autoreview"
)

// The events refuse a payload that names no call, an unknown policy version, and
// a decision that is neither a valid verdict nor a denying failure.
func TestEventsRefuseAnInvalidPayload(t *testing.T) {
	for name, p := range map[string]autoreview.RequestPayload{
		"no call":        {Tool: "edit", Policy: 1},
		"unknown policy": {Call: "c1", Tool: "edit", Policy: 99},
	} {
		if _, err := autoreview.RequestedType.Draft(p); err == nil {
			t.Errorf("requested, %s: accepted", name)
		}
	}
	for name, p := range map[string]autoreview.DecidedPayload{
		"no call":            {Risk: autoreview.RiskLow, Decision: autoreview.VerdictAllow, Reason: "ok"},
		"high allowed":       {Call: "c1", Risk: autoreview.RiskHigh, Decision: autoreview.VerdictAllow, Reason: "ok"},
		"a failure allowing": {Call: "c1", Decision: autoreview.VerdictAllow, Failure: autoreview.FailureTimeout},
		"a failure rated":    {Call: "c1", Risk: autoreview.RiskLow, Decision: autoreview.VerdictDeny, Failure: autoreview.FailureTimeout},
		"unknown failure":    {Call: "c1", Decision: autoreview.VerdictDeny, Failure: "tired"},
	} {
		if _, err := autoreview.DecidedType.Draft(p); err == nil {
			t.Errorf("decided, %s: accepted", name)
		}
	}
}

// Evidence past the bound is left out oldest first and counted; the person's
// instructions, however old or long, and the pending call are sent whole.
func TestEvidenceIsBoundedInstructionsAreNot(t *testing.T) {
	r := newRig(t, time.Minute, nil, tkmodel.Answer(allowLow))
	r.set(permission.Auto)
	long := strings.Repeat("i", 9000)
	r.say(r.h, agent.SourceUser, long)
	for i := range 20 {
		m := must(vocab.RestoreMessage(fmt.Sprintf("m-hook-%d", i), vocab.RoleUser, &vocab.Source{Kind: "hook", Producers: []string{"test"}},
			vocab.TextBlock(fmt.Sprintf("hook %d ", i)+strings.Repeat("e", 5000))))
		must(r.h.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))))
	}
	if res := r.call(tools.Batch{Origin: tools.OriginScript, Parent: "outer"}); res.IsError {
		t.Fatalf("result %+v", res)
	}
	lines := strings.Split(must(r.model.Attempts()[0].Request.Messages())[1].Blocks()[0].Text.Text, "\n")
	if lines[0] != `{"kind":"omitted","omitted":4}` {
		t.Errorf("first record %.80s", lines[0])
	}
	text := strings.Join(lines, "\n")
	if !strings.Contains(text, long) || !strings.Contains(text, "please edit a.txt") {
		t.Error("an instruction was cut")
	}
	if strings.Contains(text, "hook 3 ") || !strings.Contains(text, "hook 4 ") || !strings.Contains(text, "hook 19 ") {
		t.Error("the evidence kept is not the latest")
	}
	if !strings.Contains(lines[len(lines)-1], `"kind":"pending_call"`) {
		t.Error("the pending call is not last")
	}
}

// After compactions the person's messages are still whole instructions, in
// order before the checkpoint that replaced them, and the checkpoint is
// evidence. The log rebuilds the same request.
//
//dsh:test DH-T-XHOOKS-6
func TestInstructionsSurviveACompaction(t *testing.T) {
	r := newRig(t, time.Minute, nil, tkmodel.Answer(allowLow))
	r.set(permission.Auto)
	compactAll := func(id string) {
		seqs := r.h.History().Seqs()
		m := must(vocab.RestoreMessage(id, vocab.RoleUser, &vocab.Source{Kind: compact.CheckpointKind, Producers: []string{"test"}}, vocab.TextBlock("summary "+id)))
		must(r.h.Append(bg, must(event.UserMessage.Draft(event.Replace(seqs[0], seqs[len(seqs)-1]), event.UserMessagePayload{Message: m}, seqs...))))
	}
	compactAll("one")
	long := "do not push " + strings.Repeat("i", 9000)
	r.say(r.h, agent.SourceUser, long)
	r.say(r.h, "hook", "a hook's text")
	compactAll("two")
	r.say(r.h, agent.SourceUser, "carry on")
	if res := r.call(tools.Batch{}); res.IsError {
		t.Fatalf("result %+v", res)
	}
	type rec struct{ Kind, Source, Text string }
	var got []rec
	sent := r.model.Attempts()[0].Request
	for _, line := range strings.Split(must(sent.Messages())[1].Blocks()[0].Text.Text, "\n") {
		var v rec
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	want := []rec{{"instruction", "user", "please edit a.txt"}, {"instruction", "user", long},
		{"context", compact.CheckpointKind, "summary two"}, {"instruction", "user", "carry on"}}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("records %.300v", got)
	}
	asked, _ := r.reviews()
	if rebuilt := must(r.h.RequestFrom(asked[0].Seq())); rebuilt.Canonical() != sent.Canonical() {
		t.Error("the request sent is not the one the log rebuilds")
	}
}

// A timeout that is not positive fails the config check; the default is valid.
func TestConfig(t *testing.T) {
	if err := autoreview.DefaultConfig().Validate(); err != nil {
		t.Error(err)
	}
	var ce *cordis.ConfigError
	if err := (autoreview.Config{Timeout: -time.Second}).Validate(); !errors.As(err, &ce) || ce.Issues[0].Path != "timeout" {
		t.Errorf("a negative timeout: %v", err)
	}
}

// A session with no model route has no reviewer, so its call is refused; ending
// the agent afterwards leaves nothing of it in the layer.
func TestSessionWithoutARouteIsRefused(t *testing.T) {
	r := newRig(t, time.Minute, nil)
	a := must(r.agents.Create(r.home, agent.CreateOptions{Session: "s-routeless"}))
	r.ref = a.Agent().Ref()
	r.h, _ = r.sessions.Get(r.ref.Session)
	r.set(permission.Auto)
	if res := r.call(tools.Batch{}); !res.IsError || !strings.Contains(res.Text, "no model route") || len(r.ran) != 0 {
		t.Fatalf("result %+v", res)
	}
	if _, decided := r.reviews(); len(decided) != 1 || decided[0].Failure != autoreview.FailureProvider {
		t.Fatalf("decided %+v", decided)
	}
	if err := a.Dispose(bg); err != nil {
		t.Fatal(err)
	}
}
