package skilltool_test

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

func userCand(name string, model bool) skill.Candidate {
	return skill.Candidate{Name: name, Description: name + ".", ModelInvocable: model, UserInvocable: true, Path: "/p/.dsh/skills/" + name + ".md"}
}

// ADR-CONTEXT-8: in plain text only a first-token /name invokes a skill, and
// a registered command of that name wins; the body, rendered as the tool
// renders it, enters directly after the user's message, once; a skill the
// user may not invoke is reported, prose that names no skill is not.
//
//dsh:test DH-T-CONTEXT-22
func TestUserInvokesASkillByFirstToken(t *testing.T) {
	r := newSkillRig(t, func(n string) bool { return n == "compact" },
		fakemodel.Reply("1"), fakemodel.Reply("2"), fakemodel.Reply("3"), fakemodel.Reply("4"), fakemodel.Reply("5"))
	tidy := cand("tidy", "Tidy.", "/p/.dsh/skills/tidy.md") // the model's only
	r.project.set(nil, userCand("review", true), userCand("compact", true), tidy)
	r.project.setBody("review", "REVIEW-BODY")
	r.project.setBody("compact", "COMPACT-BODY")
	r.project.setBody("tidy", "TIDY-BODY")

	all, kinds := r.run(t, "/review the diff")
	inv := ofKind(all, kinds, request.KindSkillInvocation)
	if len(inv) != 1 || !strings.Contains(inv[0], `<skill_content name="review" class="project" provider="test.project"`) || !strings.Contains(inv[0], "REVIEW-BODY") {
		t.Fatalf("invocations after /review = %q", inv)
	}
	for i, s := range all {
		if s == "/review the diff" && (i+1 >= len(all) || kinds[i+1] != request.KindSkillInvocation) {
			t.Fatalf("the body does not follow the user's message: %q", all)
		}
	}
	for _, text := range []string{"please /review", "/compact now", "/usr/bin is empty"} {
		all, kinds = r.run(t, text)
		if inv := ofKind(all, kinds, request.KindSkillInvocation); len(inv) != 1 {
			t.Fatalf("%q injected: %q", text, inv)
		}
	}
	if joined := strings.Join(all, "\n"); strings.Count(joined, "REVIEW-BODY") != 1 || strings.Contains(joined, "COMPACT-BODY") {
		t.Fatalf("bodies in the last request:\n%s", joined)
	}
	all, kinds = r.run(t, "/tidy")
	inv = ofKind(all, kinds, request.KindSkillInvocation)
	if len(inv) != 2 || !strings.Contains(inv[1], string(skill.CodeNotUserInvocable)) || strings.Contains(inv[1], "TIDY-BODY") {
		t.Fatalf("invocations after /tidy = %q, want a not-user-invocable notice", inv)
	}
}

// ADR-CONTEXT-8: a structured reference on the message invokes its skills,
// each reported when it cannot be loaded.
//
//dsh:test DH-T-CONTEXT-22
func TestUserInvokesASkillByReference(t *testing.T) {
	c := cordis.New()
	t.Cleanup(c.Dispose)
	reg := skill.New(skill.Default(), nil)
	def := skill.Definition{Entry: skill.Entry{Candidate: userCand("review", false)}, Body: skill.Body{Text: "REVIEW-BODY", Digest: "d1"}}
	must(reg.RegisterProvider(c, skill.Static(def), skill.ProviderOptions{Name: "test.user", Class: skill.ClassUser}))
	sk := must(skilltool.New(reg, func(agent.Ref) (string, error) { return "/p", nil }, skilltool.Default()))
	src := vocab.Source{Kind: "user", Producers: []string{"composer"}, Data: []byte(`{"skills":["review","nope","review"]}`)}
	m := must(vocab.RestoreMessage("u1", vocab.RoleUser, &src, vocab.TextBlock("look at this")))
	out := must(sk.Invocations(nil).Contribute(context.Background(), request.Input{Claimed: []vocab.Message{m}}))
	after := out.After["u1"]
	if len(after) != 2 {
		t.Fatalf("after u1: %d messages, want review and the nope notice", len(after))
	}
	if b := after[0].Blocks()[0].Text.Text; !strings.Contains(b, `<skill_content name="review" class="user"`) || !strings.Contains(b, "REVIEW-BODY") {
		t.Errorf("first = %q", b)
	}
	if b := after[1].Blocks()[0].Text.Text; !strings.Contains(b, `"nope"`) || !strings.Contains(b, string(skill.CodeNotFound)) {
		t.Errorf("second = %q", b)
	}
}

// ADR-CONTEXT-8 (skills.loaded): the digest of a loaded body is recorded --
// from the skill tool's result and from a user's invocation -- and a later
// change of that body is announced once, without the new body; the old body
// stays in history as it was, not duplicated.
//
//dsh:test DH-T-CONTEXT-22
func TestLoadedSkillChangeIsAnnouncedOnce(t *testing.T) {
	r := newSkillRig(t, nil,
		fakemodel.Reply("1"),
		fakemodel.Calls(fakemodel.Tool("c1", skilltool.ToolName, `{"name":"tidy"}`)), fakemodel.Reply("2"),
		fakemodel.Reply("3"), fakemodel.Reply("4"))
	r.project.set(nil, userCand("review", true), cand("tidy", "Tidy.", "/p/.dsh/skills/tidy.md"))
	r.project.setBody("review", "REVIEW-V1")
	r.project.setBody("tidy", "TIDY-V1")
	r.run(t, "/review")
	all, _ := r.run(t, "tidy up")
	if strings.Count(strings.Join(all, "\n"), "TIDY-V1") != 1 {
		t.Fatalf("the tool did not load tidy once: %q", all)
	}

	r.project.setBody("review", "REVIEW-V2")
	r.project.setBody("tidy", "TIDY-V2")
	for _, text := range []string{"again", "more"} {
		all, _ = r.run(t, text)
		joined := strings.Join(all, "\n")
		var notices []string
		for _, s := range all {
			if strings.Contains(s, "has changed since") {
				notices = append(notices, s)
			}
		}
		if len(notices) != 2 || !strings.Contains(notices[0], `"review"`) || !strings.Contains(notices[1], `"tidy"`) {
			t.Fatalf("%s: change notices = %q, want one for review and one for tidy", text, notices)
		}
		if strings.Count(joined, "REVIEW-V1") != 1 || strings.Count(joined, "TIDY-V1") != 1 || strings.Contains(joined, "-V2") {
			t.Fatalf("%s: history rewritten or duplicated:\n%s", text, joined)
		}
	}
}
