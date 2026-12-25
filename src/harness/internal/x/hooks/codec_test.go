package hooks

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDecodeMapsTheProtocol(t *testing.T) {
	specific := func(p Point, body string) string {
		return `{"hookSpecificOutput":{"hookEventName":"` + string(p) + `",` + body + `}}`
	}
	for _, c := range []struct {
		name   string
		point  Point
		code   int
		stdout string
		stderr string
		want   Output
	}{
		{"exit 2 blocks with standard error", PreToolUse, 2, `{"decision":"x"}`, " no rm \n", Output{Decision: Deny, Reason: "no rm"}},
		{"exit 2 without a reason still blocks", UserPromptSubmit, 2, "", "", Output{Decision: Deny, Reason: "the hook gave no reason"}},
		{"exit 2 at an observing point", SessionEnd, 2, "", "no", Output{}},
		{"any other code does not block", PreToolUse, 7, `{"decision":"block"}`, "broke", Output{Detail: "exit code 7: do not block"}},
		{"block", PostToolUse, 0, `{"decision":"block","reason":"tests fail"}`, "", Output{Decision: Deny, Reason: "tests fail"}},
		{"block at an observing point", SubagentStop, 0, `{"decision":"block","reason":"r"}`, "", Output{}},
		{"permission deny", PreToolUse, 0, specific(PreToolUse, `"permissionDecision":"deny","permissionDecisionReason":"p"`), "", Output{Decision: Deny, Reason: "p"}},
		{"permission ask", PreToolUse, 0, specific(PreToolUse, `"permissionDecision":"ask","permissionDecisionReason":"p"`), "", Output{Decision: Ask, Reason: "p"}},
		{"allow decides nothing", PreToolUse, 0, specific(PreToolUse, `"permissionDecision":"allow","updatedInput":{"a":1}`), "", Output{}},
		{"allow does not lift a block", PreToolUse, 0, `{"decision":"block","reason":"b","hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}`, "", Output{Decision: Deny, Reason: "b"}},
		{"a permission elsewhere is not read", UserPromptSubmit, 0, specific(UserPromptSubmit, `"permissionDecision":"deny"`), "", Output{}},
		{"a block for another event is ignored", PreToolUse, 0, specific(Stop, `"permissionDecision":"deny"`), "", Output{Detail: `hookSpecificOutput names "Stop", not PreToolUse`}},
		{"unknown permission", PreToolUse, 0, specific(PreToolUse, `"permissionDecision":"maybe"`), "", Output{Detail: `permissionDecision "maybe" is unknown`}},
		{"context", PostToolUse, 0, specific(PostToolUse, `"additionalContext":"c"`), "", Output{Context: "c"}},
		{"no context at Stop", Stop, 0, specific(Stop, `"additionalContext":"c"`), "", Output{}},
		{"halt", PreToolUse, 0, `{"continue":false,"stopReason":"enough","systemMessage":"hi"}`, "", Output{Halt: true, HaltReason: "enough", Notice: "hi"}},
		{"a wrong field costs only itself", PreToolUse, 0, `{"continue":"no","stopReason":4,"decision":"block","reason":"r","hookSpecificOutput":[]}`, "",
			Output{Decision: Deny, Reason: "r", Detail: "continue is not a boolean; stopReason is not a string; hookSpecificOutput is not an object"}},
		{"plain text is context at a prompt", UserPromptSubmit, 0, " today is Monday\n", "", Output{Context: "today is Monday"}},
		{"plain text is context at the start", SessionStart, 0, `{"broken`, "", Output{Context: `{"broken`}},
		{"plain text is ignored elsewhere", PreToolUse, 0, "fine", "", Output{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Decode(c.point, c.code, []byte(c.stdout), []byte(c.stderr))
			if got.Exit == nil || *got.Exit != c.code || got.Stderr != strings.TrimSpace(c.stderr) {
				t.Fatalf("exit %v, stderr %q", got.Exit, got.Stderr)
			}
			got.Exit, got.Stderr = nil, ""
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// DH-ADR-XHOOKS-2 (c): at every point, each failure under each policy.
func TestAFailureDeniesOnlyAtTheGatingPoints(t *testing.T) {
	for _, p := range Points {
		for _, f := range []Failure{FailureStart, FailureTimeout, FailureKilled, FailureOversize} {
			for _, on := range []OnFailure{"", FailDeny, FailProceed} {
				m := Merge(p, []Answered{{Hook: "guard", OnFailure: on, Output: Output{Failure: f, Detail: "why"}}}, 0)
				deny := (p == UserPromptSubmit || p == PreToolUse) && on != FailProceed
				if (m.Decision == Deny) != deny {
					t.Fatalf("%s %s onFailure %q: %s", p, f, on, m.Decision)
				}
				if want := `hook "guard": could not answer: ` + string(f) + ": why"; deny && m.Reason != want {
					t.Fatalf("reason %q, want %q", m.Reason, want)
				}
			}
		}
	}
}

func TestMergeIsTheStrictestInAnyOrder(t *testing.T) {
	ask := Answered{Hook: "a", Output: Output{Decision: Ask, Reason: "sure?", Context: "one"}}
	deny := Answered{Hook: "d", Output: Output{Decision: Deny, Reason: "no", Context: "two", Halt: true, HaltReason: "first", Notice: "n"}}
	none := Answered{Hook: "n", Output: Output{Halt: true, HaltReason: "second"}}
	for _, as := range [][]Answered{{ask, deny, none}, {deny, none, ask}} {
		if m := Merge(PreToolUse, as, 0); m.Decision != Deny || m.Reason != `hook "d": no` || m.HaltReason != "first" || len(m.Notices) != 1 {
			t.Fatalf("%+v", m)
		}
	}
	if m := Merge(PreToolUse, []Answered{ask, none, ask}, 0); m.Decision != Ask || m.Reason != "hook \"a\": sure?\nhook \"a\": sure?" || m.Decision.String() != "ask" {
		t.Fatalf("%+v", m)
	}
	if m := Merge(PreToolUse, []Answered{ask, deny}, 5); m.Context != "one\nt" {
		t.Fatalf("context %q", m.Context)
	}
	if got := cut("aé", 2); got != "a" {
		t.Fatalf("cut inside a rune: %q", got)
	}
}

// A hook's output is a program's: whatever it writes decodes to a bounded set of
// answers, and only a deny or an ask restricts.
func FuzzDecode(f *testing.F) {
	f.Add(uint8(2), 0, []byte(`{"decision":"block"}`), []byte("e"))
	f.Add(uint8(1), 0, []byte("\xff{"), []byte("\xff"))
	f.Add(uint8(5), 2, []byte(`{"hookSpecificOutput":null}`), []byte(nil))
	f.Fuzz(func(t *testing.T, at uint8, code int, stdout, stderr []byte) {
		p := Points[int(at)%len(Points)]
		o := Decode(p, code, stdout, stderr)
		switch {
		case o.Decision != None && !p.blocks():
			t.Fatalf("%s decided %s", p, o.Decision)
		case o.Decision == Ask && p != PreToolUse:
			t.Fatalf("an ask at %s", p)
		case code != 0 && code != 2 && (o.Decision != None || o.Halt || o.Context != ""):
			t.Fatalf("exit %d had an effect: %+v", code, o)
		case o.Decision != None && o.Reason == "":
			t.Fatal("a decision without a reason")
		case !utf8.ValidString(o.Context + o.Reason + o.Stderr):
			t.Fatal("invalid UTF-8 passed")
		}
	})
}
