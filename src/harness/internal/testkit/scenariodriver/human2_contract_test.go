package scenariodriver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The HUMAN-2 home composes, in each profile the scenario launches, to the
// claude-code route over the model, its secret store, the marker tool over the
// marks file and the policy asking before it, with no skipped operation; the
// headless runs select that route and model.
func TestHuman2LayersProvisionEveryProfile(t *testing.T) {
	home, marks := t.TempDir(), filepath.Join(t.TempDir(), "marks")
	if err := WriteHuman2Layers(home, "claude-sonnet-4-5", marks); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{profile.SDK, profile.Web, profile.Headless} {
		t.Run(name, func(t *testing.T) {
			def, err := profile.Lookup(name)
			if err != nil {
				t.Fatal(err)
			}
			layers, issues, err := profile.Stack(def, profile.Sources{Home: home})
			if err != nil || len(issues) > 0 {
				t.Fatalf("stack: %v %v", err, issues)
			}
			tree, issues, err := profile.Compose(def, layers)
			for _, i := range issues {
				if strings.Contains(i.Error(), home) {
					t.Errorf("an operation of the HUMAN-2 layers is skipped: %v", i)
				}
			}
			if err != nil {
				t.Logf("compose (the profile's own required entries): %v", err)
			}
			want := map[string]string{
				"llm.claude-code":    `{"models":["claude-sonnet-4-5"]}`,
				"human.secrets":      "",
				"tools.testkit-mark": `{"file":` + jsonString(marks) + `}`,
				"tools.testkit-ask":  `{"tools":["testkit_mark"]}`,
			}
			if name == profile.Headless {
				want["cli.headless"] = ""
			}
			for n, cfg := range want {
				e, ok := findEntry(tree, n)
				if !ok {
					t.Errorf("no %s entry", n)
					continue
				}
				if cfg != "" && compactJSON(t, e.Config) != cfg {
					t.Errorf("%s config = %s, want %s", n, e.Config, cfg)
				}
			}
			if name == profile.Headless {
				e, _ := findEntry(tree, "cli.headless")
				var c struct{ Route, Model string }
				_ = json.Unmarshal(e.Config, &c)
				if c.Route != "claude-code" || c.Model != "claude-sonnet-4-5" {
					t.Errorf("cli.headless route, model = %q, %q; want claude-code, claude-sonnet-4-5", c.Route, c.Model)
				}
			}
		})
	}
	if _, err := Human2Layers(home, "m", "marks"); err == nil {
		t.Error("a relative marks path was accepted")
	}
}

func findEntry(tree []loader.EntryOptions, name string) (loader.EntryOptions, bool) {
	for _, e := range tree {
		if e.Name == name {
			return e, true
		}
		if c, ok := findEntry(e.Children, name); ok {
			return c, true
		}
	}
	return loader.EntryOptions{}, false
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }

func compactJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("config %s: %v", raw, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// Only the host's interaction refusals map to their codes: a 403 that is not
// the not-yours Problem (admission, forgery) is not taken for one.
func TestHuman2AnswerNamesOnlyTheInteractionRefusals(t *testing.T) {
	for _, c := range human2RefusalCases() {
		a := ClassifyHuman2Answer(c.status, c.body)
		if a.Code != c.want || a.Accepted() {
			t.Errorf("%s: %+v, want code %q and refused", c.name, a, c.want)
		}
	}
	if a := ClassifyHuman2Answer(http.StatusNoContent, ""); !a.Accepted() || a.Code != "" {
		t.Errorf("204: %+v, want accepted", a)
	}
	if (ui.Req{Lang: Human2Lang}).T(msg.WorkspacesHumanNotYours) == string(msg.WorkspacesHumanNotYours) {
		t.Fatal("the catalogue is not linked")
	}
}

// human2RefusalCase is one refused answer of the host and the code it stands for.
type human2RefusalCase struct {
	name   string
	status int
	body   string
	want   string
}

// human2RefusalCases are the refusals ClassifyHuman2Answer reads, shared with
// the human2-classify verb's test.
func human2RefusalCases() []human2RefusalCase {
	en := func(k ui.MsgKey) string { return ui.Req{Lang: Human2Lang}.T(k) }
	problem := func(status int, code, detail string) string {
		b, _ := json.Marshal(map[string]any{"status": status, "code": code, "detail": detail})
		return string(b)
	}
	return []human2RefusalCase{
		{"not yours", 403, problem(403, "", en(msg.WorkspacesHumanNotYours)), string(human.CodeNotYours)},
		{"unknown here", 404, problem(404, "", en(msg.WorkspacesNoInteraction)), string(human.CodeUnknown)},
		{"settled", 409, problem(409, "", en(msg.WorkspacesInteractionSettled)), string(human.CodeSettled)},
		{"forgery 403", 403, problem(403, "web/forgery", en(msg.WorkspacesHumanNotYours)), ""},
		{"admission 403", 403, problem(403, "", "access denied"), ""},
		{"status mismatch", 404, problem(404, "", en(msg.WorkspacesHumanNotYours)), ""},
		{"html page", 403, "<html>" + en(msg.WorkspacesHumanNotYours) + "</html>", ""},
	}
}

// TestHuman2TurnsReplyByTurnNotByCount: the creator's reply follows the turn a
// request came in: turn 1's first is allowed, a second in turn 1 is unexpected
// (refused at once, not held for turn 2), turn 2's first is withheld until the
// cancel, and a request outside turns 1 and 2 is unexpected.
func TestHuman2TurnsReplyByTurnNotByCount(t *testing.T) {
	var turns Human2Turns
	type step struct {
		begin int
		turn  int
		reply Human2Reply
	}
	for i, s := range []step{
		{-1, 0, Human2Unexpected},
		{1, 1, Human2Allow},
		{-1, 1, Human2Unexpected},
		{2, 2, Human2Withhold},
		{-1, 2, Human2Unexpected},
		{3, 3, Human2Unexpected},
	} {
		if s.begin >= 0 {
			turns.Begin(s.begin)
		}
		if turn, reply := turns.Ask(); turn != s.turn || reply != s.reply {
			t.Errorf("step %d: Ask() = turn %d reply %d, want turn %d reply %d", i, turn, reply, s.turn, s.reply)
		}
	}
}

// human2-log folds a session's approvals and grants as dsh writes them: an
// allow-for-session decision with the grant it created, a decision by that
// grant, and the grant's revoke, whose by is the principal string the web
// revoke writes (approval.GrantEnded), not an object; other records are skipped
// and a malformed one is an error naming its seq.
func TestHuman2LogFoldsDecisionsAndGrants(t *testing.T) {
	owner := approval.By{Principal: "owner", Channel: "ui", Peer: "p1"}
	rec := func(seq event.Seq, typ string, version int, payload any) event.Record {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return event.Record{Seq: seq, Type: typ, Version: version, Payload: string(b)}
	}
	recs := []event.Record{
		{Seq: 1, Type: "message/user", Version: 1, Payload: `{}`},
		rec(2, approval.GrantCreatedType.Name(), approval.GrantCreatedType.Version(), approval.GrantCreated{ID: "g1", Agent: "root#1",
			Subject: approval.Subject{Kind: approval.ScopeDirectory, Path: "/w/S"}, By: owner, Tool: "write", Call: "c1"}),
		rec(3, approval.DecidedType.Name(), approval.DecidedType.Version(), approval.Decided{ID: "apr-1", Tool: "write", Call: "c1",
			Outcome: approval.OutcomeAllowedOnce, Detail: "granted:g1", Grant: "g1", By: owner}),
		rec(4, approval.DecidedType.Name(), approval.DecidedType.Version(), approval.Decided{ID: "apr-2", Tool: "write", Call: "c2",
			Outcome: approval.OutcomeAllowedByGrant, Detail: "allowed-by-grant:g1", Grant: "g1", By: owner}),
		rec(5, approval.GrantEndedType.Name(), approval.GrantEndedType.Version(), approval.GrantEnded{ID: "g1", Reason: approval.EndRevoked, By: "owner"}),
	}
	if !strings.Contains(recs[4].Payload, `"by":"owner"`) {
		t.Fatalf("grant/ended payload %s: want by as the principal string", recs[4].Payload)
	}
	got, err := human2Fold(recs)
	if err != nil {
		t.Fatal(err)
	}
	want := Human2Log{
		Decisions: []Human2Decision{
			{Call: "c1", Outcome: "allowed-once", Channel: "ui", Principal: "owner", Grant: "g1", Detail: "granted:g1"},
			{Call: "c2", Outcome: "allowed-by-grant", Channel: "ui", Principal: "owner", Grant: "g1", Detail: "allowed-by-grant:g1"},
		},
		Created: []Human2Grant{{ID: "g1", Principal: "owner", Channel: "ui"}},
		Ended:   []Human2Grant{{ID: "g1", Principal: "owner", Reason: "revoked"}},
	}
	if g, w := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); g != w {
		t.Fatalf("fold:\n got %s\nwant %s", g, w)
	}
	if _, err := human2Fold([]event.Record{{Seq: 7, Type: "grant/ended", Version: 1, Payload: `{"id":"g1","reason":"revoked","by":{"principal":"owner"}}`}}); err == nil || !strings.Contains(err.Error(), "seq 7 grant/ended") {
		t.Fatalf("a grant/ended whose by is not the principal string: %v", err)
	}
}
