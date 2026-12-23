package sdkchild

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

func prepare(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
	return sandbox.Launch{}, nil
}

// asking is a RunRequest whose Ask records each question and answers with the
// next of answers; an answer with no outcome fails the ask.
func asking(answers ...human.Answer) (subagent.RunRequest, *[]subagent.Question) {
	var asked []subagent.Question
	return subagent.RunRequest{Ask: func(_ context.Context, q subagent.Question) (human.Answer, error) {
		asked = append(asked, q)
		a := answers[0]
		answers = answers[1:]
		if a.Outcome == "" {
			return human.Answer{}, errors.New("no answerer")
		}
		return a, nil
	}}, &asked
}

// New refuses a configuration with no usable home or no sandbox seam, and
// fills the defaults of the rest.
func TestNewValidatesItsConfiguration(t *testing.T) {
	abs := t.TempDir()
	for _, tc := range []struct {
		name string
		o    Options
		want string
	}{
		{"same with no host home", Options{Config: Config{Home: HomeSame}, Prepare: prepare}, "host's home is unknown"},
		{"no home", Options{Prepare: prepare}, "a home is required"},
		{"relative home", Options{Config: Config{Home: "rel"}, Prepare: prepare}, "not same or an absolute path"},
		{"no seam", Options{Config: Config{Home: abs}}, "no sandbox seam"},
	} {
		if r, err := New(tc.o); err == nil || r != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v %v, want %q", tc.name, r, err, tc.want)
		}
	}
	r, err := New(Options{Config: Config{Name: "mine", Binary: "dsh", Profile: "p", Home: abs}, Prepare: prepare})
	if err != nil {
		t.Fatal(err)
	}
	if r.Provider() != "mine" || r.home != abs || r.o.Config.Binary != "dsh" || r.o.Config.Profile != "p" {
		t.Fatalf("runner %+v", r)
	}
}

// A sandbox that cannot plan the child fails the start before any process.
func TestStartFailsWhenTheSandboxRefuses(t *testing.T) {
	refused := errors.New("refused")
	var gotMode sandbox.Mode
	var gotArgv []string
	r, err := New(Options{Config: Config{Binary: "dsh", Home: t.TempDir()},
		Prepare: func(_ context.Context, q subagent.RunRequest, argv []string) (sandbox.Launch, error) {
			gotMode, gotArgv = q.Sandbox, argv
			return sandbox.Launch{}, refused
		}})
	if err != nil {
		t.Fatal(err)
	}
	x, err := r.Start(t.Context(), subagent.RunRequest{Sandbox: "read-only"})
	if !errors.Is(err, refused) || x != nil {
		t.Fatalf("start %v %v", x, err)
	}
	if gotMode != "read-only" || !reflect.DeepEqual(gotArgv, []string{"dsh", "--home", r.home, "--profile", "sdk"}) {
		t.Fatalf("planned %q %q", gotMode, gotArgv)
	}
}

// A child whose output ends before the SDK handshake broke its protocol.
func TestDriveFailsOnAChildThatNeverConnects(t *testing.T) {
	r := &Runner{}
	var sink strings.Builder
	_, err := r.drive(subagent.RunRequest{})(t.Context(), external.Conn{In: &sink, Out: strings.NewReader(""), OnStop: func(func(context.Context) error) {}})
	if !errors.Is(err, external.ErrProtocol) {
		t.Fatalf("drive %v", err)
	}
	if err := (input{&sink}).Close(); err != nil {
		t.Fatalf("close %v", err)
	}
}

// approve forwards the child's approval with its prompt and fails closed.
func TestApproveFailsClosed(t *testing.T) {
	a := protocol.ApprovalRequest{ToolName: "edit", CallID: "c1", Origin: "model", Reason: "why"}
	for _, tc := range []struct {
		ans  human.Answer
		want string
	}{
		{human.Answer{Outcome: human.OutcomeAllowedOnce}, "allowed-once"},
		{human.Answer{Outcome: human.OutcomeAllowedSession}, "allowed-once"},
		{human.Answer{Outcome: human.OutcomeCancelled}, "cancelled"},
		{human.Answer{Outcome: human.OutcomeDenied}, "rejected"},
		{human.Answer{}, "rejected"},
	} {
		req, asked := asking(tc.ans)
		if got := approve(t.Context(), req, a); got.Outcome != tc.want {
			t.Errorf("%q: %q, want %q", tc.ans.Outcome, got.Outcome, tc.want)
		}
		want := subagent.Question{Kind: human.KindApproval, Call: "c1", Payload: approval.Prompt{Tool: "edit", Call: "c1", Origin: "model", Reason: "why"}}
		if len(*asked) != 1 || !reflect.DeepEqual((*asked)[0], want) {
			t.Errorf("%q: asked %+v", tc.ans.Outcome, *asked)
		}
	}
}

// answer forwards each question in turn, maps a chosen label to its option,
// keeps a custom text where allowed, and dismisses all on any unanswered one.
func TestAnswerForwardsEachQuestion(t *testing.T) {
	color := protocol.Question{ID: "q1", Text: "Color?", Options: []protocol.QuestionOption{{ID: "r", Label: "Red"}, {ID: "b", Label: "Blue"}}}
	name := protocol.Question{ID: "q2", Text: "Name?", AllowCustom: true}
	req, asked := asking(human.Answer{Outcome: human.OutcomeAnswered, Text: "Blue"}, human.Answer{Outcome: human.OutcomeAnswered, Text: "Ada"})
	got := answer(t.Context(), req, protocol.QuestionRequest{Questions: []protocol.Question{color, name}})
	want := protocol.QuestionResult{Answers: []protocol.Answer{{ID: "q1", Selected: []string{"b"}}, {ID: "q2", Selected: []string{}, Custom: "Ada"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("answers %+v, want %+v", got, want)
	}
	wantAsked := []subagent.Question{
		{Kind: human.KindQuestion, Payload: question.Prompt{Question: "Color?", Choices: []string{"Red", "Blue"}}},
		{Kind: human.KindQuestion, Payload: question.Prompt{Question: "Name?", Choices: []string{}}},
	}
	if !reflect.DeepEqual(*asked, wantAsked) {
		t.Fatalf("asked %+v", *asked)
	}

	for _, tc := range []struct {
		name    string
		answers []human.Answer
		asks    int
	}{
		{"a text no option names", []human.Answer{{Outcome: human.OutcomeAnswered, Text: "Green"}}, 1},
		{"a denied first question", []human.Answer{{Outcome: human.OutcomeDenied}}, 1},
		{"a failed ask", []human.Answer{{}}, 1},
		{"a denied second question", []human.Answer{{Outcome: human.OutcomeAnswered, Text: "Red"}, {Outcome: human.OutcomeDenied}}, 2},
	} {
		req, asked := asking(tc.answers...)
		got := answer(t.Context(), req, protocol.QuestionRequest{Questions: []protocol.Question{color, name}})
		if !got.Dismissed || got.Answers != nil || len(*asked) != tc.asks {
			t.Errorf("%s: %+v after %d asks", tc.name, got, len(*asked))
		}
	}
}
