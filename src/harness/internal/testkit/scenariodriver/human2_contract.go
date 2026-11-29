package scenariodriver

// The DH-E-HUMAN-2 contracts with no build tag, so their tests run on any build:
// the layers human2-sdk provisions its scratch home with, and how human2-web
// reads the web host's answer to interaction.answer.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Human2Tool is the session's one tool: testkit_mark (tools.testkit-mark), whose
// body first appends its call id to the marks file, and which tools.testkit-ask
// puts to approval on every call.
const Human2Tool = "testkit_mark"

// Human2Text is the task of every HUMAN-2 turn: one call of the asking tool.
const Human2Text = "Call the " + Human2Tool + " tool exactly once, then stop."

// Human2Layers are the layers of a HUMAN-2 home: the user layer, which every
// profile's stack ends with (the SDK host, the second web host and both
// headless runs), inserts the signed-in claude-code route with model, the
// secret store that route injects, the marker tool over marks and the policy
// that asks before every call of it; the headless profile's layer selects that
// route and model for `dsh headless` (claude-code-select.yml's form). Both are
// keyed by their path.
func Human2Layers(home, model, marks string) (map[string]string, error) {
	if !filepath.IsAbs(marks) {
		return nil, fmt.Errorf("marks %q is not an absolute path", marks)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	user := "# DH-E-HUMAN-2 (human2-sdk): the route, the marker tool and its approval.\n" +
		"- insert:\n" +
		"    - id: claude\n      name: llm.claude-code\n      config:\n        models: [" + q(model) + "]\n" +
		"    - id: human.secrets\n      name: human.secrets\n" +
		"    - id: mark\n      name: tools.testkit-mark\n      config:\n        file: " + q(marks) + "\n" +
		"    - id: ask\n      name: tools.testkit-ask\n      config:\n        tools: [" + Human2Tool + "]\n"
	headless := "# DH-E-HUMAN-2 (human2-sdk): dsh headless runs on the session's route.\n" +
		"- id: cli.headless\n  name: cli.headless\n  merge:\n    route: claude-code\n    model: " + q(model) + "\n"
	return map[string]string{
		profile.UserLayerPath(home):               user,
		profile.LayerPath(home, profile.Headless): headless,
	}, nil
}

// WriteHuman2Layers writes Human2Layers into home.
func WriteHuman2Layers(home, model, marks string) error {
	layers, err := Human2Layers(home, model, marks)
	if err != nil {
		return err
	}
	for path, text := range layers {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// Human2Answer is what human2-web prints: the HTTP status of interaction.answer
// and, for a refusal, the interaction code its Problem stands for ("" for an
// answer the host took or a refusal it does not recognise) and its detail.
type Human2Answer struct {
	Status int    `json:"status"`
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Accepted reports whether the host took the answer.
func (a Human2Answer) Accepted() bool { return a.Status >= 200 && a.Status < 300 }

// human2Refusals are the web host's interaction refusals: the status and the
// catalogue messages its Problem's detail is drawn from (routes/workspaces
// human.go answer and humanRefusal), with the code each stands for.
var human2Refusals = []struct {
	status int
	keys   []ui.MsgKey
	code   human.Code
}{
	{http.StatusForbidden, []ui.MsgKey{msg.WorkspacesHumanNotYours}, human.CodeNotYours},
	{http.StatusNotFound, []ui.MsgKey{msg.WorkspacesNoInteraction, msg.WorkspacesHumanUnknown}, human.CodeUnknown},
	{http.StatusConflict, []ui.MsgKey{msg.WorkspacesInteractionSettled, msg.WorkspacesHumanSettled}, human.CodeSettled},
}

// Human2Lang is the language human2-web asks the host to answer in.
const Human2Lang = "en"

// ClassifyHuman2Answer reads the host's answer to interaction.answer, asked for
// as JSON in Human2Lang: a refusal is a problem+json whose status and detail
// both match one of human2Refusals; any other refusal (a 403 of admission or
// forgery, say) keeps Code empty.
func ClassifyHuman2Answer(status int, body string) Human2Answer {
	a := Human2Answer{Status: status}
	if a.Accepted() {
		return a
	}
	var p struct {
		Status int    `json:"status"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		a.Detail = body
		return a
	}
	a.Detail = p.Detail
	if p.Status != status || p.Code != "" {
		return a
	}
	r := ui.Req{Lang: Human2Lang}
	for _, ref := range human2Refusals {
		if ref.status == status && slices.ContainsFunc(ref.keys, func(k ui.MsgKey) bool { return r.T(k) == p.Detail }) {
			a.Code = string(ref.code)
		}
	}
	return a
}
