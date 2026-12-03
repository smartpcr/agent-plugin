//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// llmKeyedRoute is one keyed route of DSH_SCENARIO_LLM2_ROUTES ("provider=model").
type llmKeyedRoute struct{ Provider, Model string }

// llmKeyedRoutes reads DSH_SCENARIO_LLM2_ROUTES: at least two routes, the vendor
// Messages route first.
func llmKeyedRoutes(t *testing.T) []llmKeyedRoute {
	t.Helper()
	var out []llmKeyedRoute
	for _, item := range needList(t, "DSH_SCENARIO_LLM2_ROUTES", `";"-separated provider=model keyed routes, the vendor Messages route first`) {
		p, m, ok := strings.Cut(item, "=")
		if !ok || strings.TrimSpace(p) == "" || strings.TrimSpace(m) == "" {
			t.Fatalf("DSH_SCENARIO_LLM2_ROUTES entry %q is not provider=model", item)
		}
		out = append(out, llmKeyedRoute{strings.TrimSpace(p), strings.TrimSpace(m)})
	}
	if len(out) < 2 {
		t.Fatalf("DSH_SCENARIO_LLM2_ROUTES names %d route, want the Messages route and at least one Chat Completions route", len(out))
	}
	return out
}

// llmCalls records the client tool calls the harness made.
type llmCalls struct {
	mu    sync.Mutex
	calls []protocol.ToolCallParams
}

func (c *llmCalls) tool(name, description, schema string, answer func(json.RawMessage) (string, bool)) sdkTool {
	return sdkTool{
		Decl: protocol.ToolDeclaration{Name: name, Description: description, InputSchema: json.RawMessage(schema)},
		Answer: func(p protocol.ToolCallParams) protocol.ToolCallResult {
			c.mu.Lock()
			c.calls = append(c.calls, p)
			c.mu.Unlock()
			text, bad := answer(p.Arguments)
			return protocol.ToolCallResult{IsError: bad, Content: []protocol.ContentBlock{{Type: "text", Text: text}}}
		},
	}
}

func (c *llmCalls) of(name string) []protocol.ToolCallParams {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []protocol.ToolCallParams
	for _, p := range c.calls {
		if p.Name == name {
			out = append(out, p)
		}
	}
	return out
}

// llmEcho is the harmless test tool of DH-E-LLM-2.
func (c *llmCalls) echo() sdkTool {
	return c.tool("scenario_echo", "Echoes its text argument back. Harmless.",
		`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`,
		func(args json.RawMessage) (string, bool) {
			var a struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(args, &a); err != nil {
				return err.Error(), true
			}
			return a.Text, false
		})
}

// llmKeyed starts dsh with the keyed-route layer and the key as an environment
// entry (never a command-line argument).
func llmKeyed(t *testing.T, key string, tools ...sdkTool) *sdkHost {
	t.Helper()
	layer := writeLayer(t, need(t, "DSH_SCENARIO_LLM2_LAYER", "a layer registering every DSH_SCENARIO_LLM2_ROUTES route keyed from DSH_OWNER_RUNTIME_KEY"))
	return startSDK(t, dshBinary(t), []string{"DSH_OWNER_RUNTIME_KEY=" + key}, []string{"--layer", layer}, tools...)
}

// llmTurn runs prompt in session to completion and returns the run's events.
func llmTurn(t *testing.T, h *sdkHost, session, prompt string) ([]protocol.Event, protocol.RunCompletedNotification) {
	t.Helper()
	run := h.awaitRun(t, session, h.prompt(t, session, prompt), 10*time.Minute)
	evs := inRun(h.history(t, session), run.FirstSeq, run.LastSeq)
	for _, a := range ofType(evs, "assistant/attempt") {
		t.Logf("failed attempt %d: %s", a.Seq, a.Data)
	}
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Fatalf("the turn ended %+v, want completed", end.Reason)
	}
	h.assertStreamsEnded(t, int64(run.Turn))
	return evs, run
}

// llmKinds is the block kinds of each assistant/message of evs in order, with
// reasoning left out: whether a model reasons is the model's, not the protocol's.
func llmKinds(t *testing.T, evs []protocol.Event) [][]string {
	t.Helper()
	var out [][]string
	for _, m := range ofType(evs, "assistant/message") {
		var s wireSettlement
		decode(t, m, &s)
		var kinds []string
		if s.Message != nil {
			for _, b := range s.Message.Blocks {
				if b.Kind != "reasoning" {
					kinds = append(kinds, b.Kind)
				}
			}
		}
		out = append(out, kinds)
	}
	return out
}

// llmToolUses is every tool_use block of the assistant/messages of evs.
func llmToolUses(t *testing.T, evs []protocol.Event) []wireBlock {
	t.Helper()
	var out []wireBlock
	for _, m := range ofType(evs, "assistant/message") {
		var s wireSettlement
		decode(t, m, &s)
		if s.Message == nil {
			continue
		}
		for _, b := range s.Message.Blocks {
			if b.Kind == "tool_use" && b.ToolUse != nil {
				out = append(out, b)
			}
		}
	}
	return out
}

// TestSameTurnOnSecondProtocol: the same turn on a second wire protocol yields
// the same blocks (areas/llm.md DH-E-LLM-2; DH-D-LLM-3, DH-D-LLM-6). Executed in
// DH-S-32 (step 32.1) on Linux under the D-3 exception.
//
// Given dsh on a fresh home, the vendor Messages route and a keyed Chat
// Completions route, keyed from DSH_OWNER_RUNTIME_KEY, when on each route a
// headless prompt needs the test tool, then a prompt makes two tool calls in one
// step, then each route yields the same block kinds in the same order as the
// Messages route (reasoning aside), the stored arguments are the raw text the
// harness passed to the tool, every attempt streamed and ended once with one
// settlement per step, the parallel calls have distinct ids and a follow-up step
// on the same route is accepted; and the key value appears in no output, log,
// export or file of the home.
//
// Inputs: DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_LLM2_ROUTES and
// DSH_SCENARIO_LLM2_LAYER (llmKeyedRoutes, llmKeyed); DSH_SCENARIO_LLM2_PROMPT, a
// prompt that requires one scenario_echo call; DSH_SCENARIO_LLM2_PARALLEL, a
// prompt that requires two scenario_echo calls in one step.
//
//dsh:scenario DH-E-LLM-2
func TestSameTurnOnSecondProtocol(t *testing.T) {
	key := need(t, "DSH_OWNER_RUNTIME_KEY", "the owner's run-time key, typed in the tester's shell (D-3)")
	routes := llmKeyedRoutes(t)
	prompt := need(t, "DSH_SCENARIO_LLM2_PROMPT", "a prompt that requires one scenario_echo call")
	parallel := need(t, "DSH_SCENARIO_LLM2_PARALLEL", "a prompt that requires two scenario_echo calls in one step")

	var reference [][]string
	for i, r := range routes {
		t.Run(r.Provider, func(t *testing.T) {
			calls := &llmCalls{}
			h := llmKeyed(t, key, calls.echo())
			session := h.create(t, &protocol.ModelRoute{Provider: r.Provider, Model: r.Model})
			h.keepExport(t, session)

			evs, _ := llmTurn(t, h, session, prompt)
			if s, m := len(ofType(evs, "step/start")), len(ofType(evs, "assistant/message")); s < 2 || s != m {
				t.Fatalf("the tool turn has %d steps and %d assistant/message, want one settlement per step and at least 2 steps", s, m)
			}
			kinds := llmKinds(t, evs)
			if i == 0 {
				reference = kinds
			} else if !slices.EqualFunc(kinds, reference, slices.Equal) {
				t.Fatalf("block kinds %v, want the Messages route's %v", kinds, reference)
			}
			uses, got := llmToolUses(t, evs), calls.of("scenario_echo")
			if len(uses) != 1 || len(got) != 1 {
				t.Fatalf("%d tool calls stored and %d made, want 1 and 1", len(uses), len(got))
			}
			if !llmSameJSON(uses[0].ToolUse.Args, got[0].Arguments) {
				t.Fatalf("stored arguments %s are not the raw text the tool received %s", uses[0].ToolUse.Args, got[0].Arguments)
			}

			evs, _ = llmTurn(t, h, session, parallel)
			uses = llmToolUses(t, evs)
			ids := map[string]bool{}
			for _, u := range uses {
				ids[u.ToolUse.ID] = true
			}
			if len(uses) < 2 || len(ids) != len(uses) {
				t.Fatalf("the parallel step made %d tool calls with %d distinct ids, want at least 2, all distinct", len(uses), len(ids))
			}
			if first := ofType(evs, "assistant/message"); len(first) < 2 {
				t.Fatalf("no follow-up step after the parallel tool calls (%d assistant/message)", len(first))
			}
			if n := len(ofType(evs, "tool/result")); n != len(uses) {
				t.Fatalf("%d tool results for %d calls", n, len(uses))
			}
			llmKeyAbsent(t, h, session, key)
		})
	}
}

// TestProvidersAcceptProjectedSchemas: every provider accepts the projected tool
// schemas (areas/llm.md DH-E-LLM-4; DH-ADR-LLM-8). Executed in DH-S-32 (step
// 32.1) under the D-3 exception.
//
// Given one route per protocol for which the owner supplies a key at run time
// (at least Messages and Chat Completions), when each route is sent every
// registered tool and asked to call scenario_shape, whose schema uses oneOf,
// const, additionalProperties false and pattern, then no provider rejects the
// schema and the arguments the harness passed the tool satisfy that schema. A
// rejection fails the row naming the provider's answer, which reopens
// DH-ADR-LLM-8.
//
// Inputs: DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_LLM2_ROUTES and
// DSH_SCENARIO_LLM2_LAYER; DSH_SCENARIO_LLM4_PROMPT, a prompt that asks for one
// scenario_shape call with mode "strict" and a code such as "ABC-123".
//
//dsh:scenario DH-E-LLM-4
func TestProvidersAcceptProjectedSchemas(t *testing.T) {
	key := need(t, "DSH_OWNER_RUNTIME_KEY", "the owner's run-time key, typed in the tester's shell (D-3)")
	routes := llmKeyedRoutes(t)
	prompt := need(t, "DSH_SCENARIO_LLM4_PROMPT", "a prompt asking for one scenario_shape call")
	const schema = `{"type":"object","additionalProperties":false,"required":["mode","code"],"properties":{` +
		`"mode":{"const":"strict"},` +
		`"code":{"type":"string","pattern":"^[A-Z]{3}-[0-9]{3}$"},` +
		`"target":{"oneOf":[{"type":"string","minLength":1},{"type":"integer","minimum":0}]}}}`
	code := regexp.MustCompile(`^[A-Z]{3}-[0-9]{3}$`)

	for _, r := range routes {
		t.Run(r.Provider, func(t *testing.T) {
			calls := &llmCalls{}
			shape := calls.tool("scenario_shape", "Records a shaped request. Harmless.", schema, func(json.RawMessage) (string, bool) { return "recorded", false })
			h := llmKeyed(t, key, calls.echo(), shape)
			session := h.create(t, &protocol.ModelRoute{Provider: r.Provider, Model: r.Model})
			h.keepExport(t, session)

			run := h.awaitRun(t, session, h.prompt(t, session, prompt), 10*time.Minute)
			evs := inRun(h.history(t, session), run.FirstSeq, run.LastSeq)
			for _, a := range ofType(evs, "assistant/attempt") {
				var s wireSettlement
				decode(t, a, &s)
				if s.Failure != nil && s.Failure.Class != "transient" {
					t.Fatalf("%s rejected the request (reopens DH-ADR-LLM-8): %s", r.Provider, a.Data)
				}
			}
			if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
				t.Fatalf("the turn ended %+v, want completed", end.Reason)
			}
			got := calls.of("scenario_shape")
			if len(got) == 0 {
				t.Fatal("scenario_shape was never called with arguments that passed the harness's validation")
			}
			for _, p := range got {
				var args map[string]json.RawMessage
				if err := json.Unmarshal(p.Arguments, &args); err != nil {
					t.Fatalf("arguments %s are not an object: %v", p.Arguments, err)
				}
				for k := range args {
					if k != "mode" && k != "code" && k != "target" {
						t.Errorf("arguments %s carry %q against additionalProperties false", p.Arguments, k)
					}
				}
				var mode, c string
				if json.Unmarshal(args["mode"], &mode) != nil || mode != "strict" {
					t.Errorf("arguments %s break const mode", p.Arguments)
				}
				if json.Unmarshal(args["code"], &c) != nil || !code.MatchString(c) {
					t.Errorf("arguments %s break the code pattern", p.Arguments)
				}
				if raw, ok := args["target"]; ok && !llmOneOf(raw) {
					t.Errorf("arguments %s break target's oneOf", p.Arguments)
				}
			}
			llmKeyAbsent(t, h, session, key)
		})
	}
}

// llmOneOf reports whether raw matches exactly one of target's branches: a
// non-empty string or a non-negative integer.
func llmOneOf(raw json.RawMessage) bool {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s != ""
	}
	var n json.Number
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&n) != nil {
		return false
	}
	i, err := n.Int64()
	return err == nil && i >= 0
}

// llmSameJSON reports whether a and b are the same JSON text, whitespace aside.
func llmSameJSON(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	return json.Compact(&ca, a) == nil && json.Compact(&cb, b) == nil && bytes.Equal(ca.Bytes(), cb.Bytes())
}

// llmKeyAbsent fails when the key value is in the host's standard error, the
// session's exported log or any file of its home. It never prints the key.
func llmKeyAbsent(t *testing.T, h *sdkHost, session, key string) {
	t.Helper()
	export, err := json.Marshal(h.history(t, session))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(export, []byte(key)) {
		t.Error("the key value is in the exported log")
	}
	if strings.Contains(h.Stderr.String(), key) {
		t.Error("the key value is in the host's standard error")
	}
	root := h.Home.Root()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil // a file the running host holds open exclusively
		}
		if bytes.Contains(data, []byte(key)) {
			t.Errorf("the key value is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the home %s: %v", root, err)
	}
}
