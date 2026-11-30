package scenariodriver

// The DH-E-HUMAN-2 contracts with no build tag, so their tests run on any build:
// the layers human2-sdk provisions its scratch home with, and how human2-web
// reads the web host's answer to interaction.answer, and how human2-log folds a
// session's approvals and grants.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// Human2Create is the session human2-sdk creates: in workspace, on route, with
// no permission preset. The SDK carrier serves no presets (a named one is
// permission/unavailable); the always-ask guard is tools.testkit-ask, which
// puts every testkit_mark call to approval whatever the preset.
func Human2Create(workspace string, route *protocol.ModelRoute) sdk.CreateOptions {
	return sdk.CreateOptions{Cwd: workspace, Model: route}
}

// Human2Reply is what the creator does with one approval request.
type Human2Reply int

const (
	// Human2Allow answers allowed-once: turn 1's first request.
	Human2Allow Human2Reply = iota
	// Human2Withhold gives no reply until the turn is cancelled: turn 2's first.
	Human2Withhold
	// Human2Unexpected refuses a request no leg expects: a second one in a
	// turn, or one outside turns 1 and 2. The scenario fails on it.
	Human2Unexpected
)

// Human2Turns numbers the creator's turns and the approval requests within
// each, so a reply follows the turn the request came in rather than a count
// across turns. Begin(n) is called before turn n is sent; turn n+1 begins only
// after turn n's Run returned, so a request is never counted in the wrong turn.
type Human2Turns struct {
	mu   sync.Mutex
	turn int
	asks map[int]int
}

// Begin starts turn n.
func (t *Human2Turns) Begin(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turn = n
}

// Ask counts one approval request in the current turn and returns the turn
// and the reply it gets.
func (t *Human2Turns) Ask() (int, Human2Reply) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.asks == nil {
		t.asks = map[int]int{}
	}
	t.asks[t.turn]++
	switch {
	case t.asks[t.turn] > 1:
		return t.turn, Human2Unexpected
	case t.turn == 1:
		return t.turn, Human2Allow
	case t.turn == 2:
		return t.turn, Human2Withhold
	}
	return t.turn, Human2Unexpected
}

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

// Human2Decision is one approval/decided of a session, as human2-log prints it.
type Human2Decision struct {
	Call      string `json:"call"`
	Outcome   string `json:"outcome"`
	Channel   string `json:"channel"`
	Principal string `json:"principal,omitempty"`
	// Grant is the grant the decision created (allowed-session) or used
	// (allowed-by-grant); "" for none.
	Grant string `json:"grant,omitempty"`
	// Detail is the decision's detail: granted:<id>, grant-refused:<why>, ...
	Detail string `json:"detail,omitempty"`
}

// Human2Grant is one grant/created or grant/ended of a session, as human2-log
// prints it (DH-E-HUMAN-1, DH-E-HUMAN-7).
type Human2Grant struct {
	ID        string `json:"id"`
	Principal string `json:"principal,omitempty"`
	// Channel is grant/created's; grant/ended names no channel.
	Channel string `json:"channel,omitempty"`
	// Reason is grant/ended's (revoked, session-ended, host-stopped, ...).
	Reason string `json:"reason,omitempty"`
}

// Human2Log is what human2-log prints: the session's decisions, and the grants
// it created and ended, each in log order. Whether a call's body ran is the
// marks file's (tools.testkit-mark), not the log's: a body that ran and failed
// still marks.
type Human2Log struct {
	Decisions []Human2Decision `json:"decisions"`
	Created   []Human2Grant    `json:"grantsCreated"`
	Ended     []Human2Grant    `json:"grantsEnded"`
}

// human2Fold is Human2ReadLog over records already read. Each record is read
// through its own event declaration (internal/human/approval): approval/decided
// and grant/created name who acted as an object {principal, channel}, while
// grant/ended's by is the principal alone, with no channel.
func human2Fold(recs []event.Record) (Human2Log, error) {
	l := Human2Log{Decisions: []Human2Decision{}, Created: []Human2Grant{}, Ended: []Human2Grant{}}
	for _, r := range recs {
		switch r.Type {
		case approval.DecidedType.Name():
			d, err := approval.DecidedType.Decode(r)
			if err != nil {
				return Human2Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			l.Decisions = append(l.Decisions, Human2Decision{Call: d.Call, Outcome: string(d.Outcome), Channel: d.By.Channel, Principal: d.By.Principal, Grant: d.Grant, Detail: d.Detail})
		case approval.GrantCreatedType.Name():
			g, err := approval.GrantCreatedType.Decode(r)
			if err != nil {
				return Human2Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			l.Created = append(l.Created, Human2Grant{ID: g.ID, Principal: g.By.Principal, Channel: g.By.Channel})
		case approval.GrantEndedType.Name():
			g, err := approval.GrantEndedType.Decode(r)
			if err != nil {
				return Human2Log{}, fmt.Errorf("seq %d %s: %w", r.Seq, r.Type, err)
			}
			l.Ended = append(l.Ended, Human2Grant{ID: g.ID, Principal: g.By, Reason: g.Reason})
		}
	}
	return l, nil
}
