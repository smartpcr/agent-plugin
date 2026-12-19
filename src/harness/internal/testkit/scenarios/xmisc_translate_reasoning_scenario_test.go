//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// TestModelTranslatesReasoning: a real model translates reasoning, and the log
// shows the request before the outcome (areas/x-recommendations-misc.md
// DH-E-XMISC-1; DH-D-XMISC-1, DH-D-XMISC-3). Authored in Stage 10.2, executed in
// Stage 11.6 (58.17).
//
// Given the built dsh, a fresh home, profile web, the signed-in Claude Code
// route (service:model-route-claude-code) on a model that returns reasoning,
// and a layer that turns on the reasoning-translation bundle with provider
// model and target language zh,
// When (1) a prompt produces English reasoning and its block is translated
// through translate.view's routes; (2) the viewer switches to the original and
// back; (3) the block is drawn again; (4) a second turn leaves one block
// untranslated, the host is stopped and started, both blocks are drawn
// without the session being resumed, and the second is then translated,
// Then (1) each paragraph has exactly one translation/request, holding the
// instruction and that paragraph only, committed before its translation/outcome,
// and no assistant/message changed; (2) and (3) add no request; (4) the saved
// translation shows, the untranslated block is offered for translation, and
// translating it in the session nobody drives (U-K2-13) files its requests
// before their outcomes and changes no assistant/message.
//
// Preflight (TEC-3): one tiny completion on the route on a home of its own; a
// failure is the row's reason "preflight: service:model-route-claude-code: ...".
// Cleanup: the host stops and scenario.Run deletes the home; the session export
// is kept on failure (keepDir).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} that registers the route; DSH_SCENARIO_XMISC1_LAYER,
// a web layer over {route}, {model} and {workspace} turning on
// reasoning-translation (translate.view provider model, targetLanguage zh);
// DSH_SCENARIO_XMISC1_PROMPT, a prompt the model reasons about in English over
// several paragraphs.
//
//dsh:scenario DH-E-XMISC-1
func TestModelTranslatesReasoning(t *testing.T) {
	scenario.Run(t, "DH-E-XMISC-1", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_XMISC1_LAYER", "DSH_SCENARIO_XMISC1_PROMPT"},
	}, func(s *scenario.S) {
		model := claudeCodeRoute.model(t)
		xmisc1Preflight(t, s.Bin, model)
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC1_LAYER", "a web layer turning on reasoning-translation with provider model and target zh",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace}))
		prompt := need(t, "DSH_SCENARIO_XMISC1_PROMPT", "a prompt answered with English reasoning")
		e := &extHost{t: t, s: s, layer: layer, route: claudeCodeRoute.ID, model: model}
		e.start()
		xmiscCleanup(t, s, e.session)

		// (1)
		first := xmiscTurn(e, prompt)
		before := storedHistory(t, s, s.Home, e.session)
		if d := xmiscBlock(e, http.MethodPost, first, "translation"); d.State != "translated" || d.Show != "translation" {
			t.Fatalf("(1) translating block %v drew %+v, want translated and shown", first, d)
		}
		after := storedHistory(t, s, s.Home, e.session)
		reqs := xmiscRequests(t, after, first)
		if len(reqs) == 0 {
			t.Fatalf("(1) no translation/request for block %v", first)
		}
		seen := map[string]bool{}
		for _, r := range reqs {
			key := fmt.Sprintf("%d/%d", r.Fragment.Para, r.Piece)
			switch {
			case seen[key]:
				t.Errorf("(1) paragraph %s was requested twice", key)
			case r.Provider != "model" || r.Target != "zh" || r.System == "":
				t.Errorf("(1) request %d is %+v, want provider model, target zh and the instruction", r.seq, r)
			case !strings.Contains(first.text, strings.TrimSpace(r.Text)):
				t.Errorf("(1) request %d holds %q, not a paragraph of the block", r.seq, r.Text)
			case r.outcome == 0 || r.outcome < r.seq:
				t.Errorf("(1) request %d has outcome at %d, want one after it", r.seq, r.outcome)
			case r.result != "ok":
				t.Errorf("(1) request %d settled %q, want ok", r.seq, r.result)
			}
			seen[key] = true
		}
		if xmiscMessages(before) != xmiscMessages(after) {
			t.Error("(1) translating changed an assistant/message")
		}

		// (2) and (3)
		for _, step := range []struct{ method, action, show string }{
			{http.MethodPost, "original", "original"},
			{http.MethodPost, "translation", "translation"},
			{http.MethodGet, "", "translation"},
		} {
			if d := xmiscBlock(e, step.method, first, step.action); d.State != "translated" || d.Show != step.show {
				t.Errorf("(2/3) %s %q drew %+v, want translated showing %s", step.method, step.action, d, step.show)
			}
		}
		if n := len(xmiscRequests(t, storedHistory(t, s, s.Home, e.session), first)); n != len(reqs) {
			t.Errorf("(2/3) switching and drawing again made %d requests, want none", n-len(reqs))
		}

		// (4)
		second := xmiscTurn(e, prompt)
		_ = terminate(t, e.h)
		e.h.await(time.Minute)
		e.h, e.c = xmiscRestart(t, s, nil, layer)
		if d := xmiscBlock(e, http.MethodGet, first, ""); d.State != "translated" {
			t.Errorf("(4) the translated block drew %+v after the restart, want translated", d)
		}
		if d := xmiscBlock(e, http.MethodGet, second, ""); d.State != "idle" || d.Show != "original" {
			t.Errorf("(4) the untranslated block drew %+v, want idle showing the original", d)
		}
		idle := storedHistory(t, s, s.Home, e.session)
		if n := len(xmiscRequests(t, idle, first)); n != len(reqs) {
			t.Errorf("(4) drawing after the restart made %d requests, want none", n-len(reqs))
		}
		if n := len(xmiscRequests(t, idle, second)); n != 0 {
			t.Errorf("(4) drawing the untranslated block made %d requests, want none", n)
		}
		if d := xmiscBlock(e, http.MethodPost, second, "translation"); d.State != "translated" || d.Show != "translation" {
			t.Errorf("(4) translating block %v in the idle session drew %+v, want translated and shown", second, d)
		}
		last := storedHistory(t, s, s.Home, e.session)
		for _, r := range xmiscRequests(t, last, second) {
			if r.outcome == 0 || r.outcome < r.seq || r.result != "ok" {
				t.Errorf("(4) request %d settled %q at %d, want ok after it", r.seq, r.result, r.outcome)
			}
		}
		if len(xmiscRequests(t, last, second)) == 0 {
			t.Errorf("(4) no translation/request for block %v", second)
		}
		if xmiscMessages(idle) != xmiscMessages(last) {
			t.Error("(4) translating the idle session changed an assistant/message")
		}
		t.Logf("evidence: session %s, block %v, %d requests", e.session, first, len(reqs))
	})
}

// xmisc1Preflight is TEC-3's preflight for service:model-route-claude-code:
// one tiny completion on a home of its own. A failure names the service as the
// row's reason and ends the scenario.
func xmisc1Preflight(t *testing.T, bin, model string) {
	t.Helper()
	layer := need(t, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route")
	ok := t.Run("preflight", func(t *testing.T) {
		h := startSDK(t, bin, nil, []string{"--layer", writeLayer(t, expand(layer, map[string]string{"route": claudeCodeRoute.ID}))})
		sid := h.create(t, &protocol.ModelRoute{Provider: claudeCodeRoute.ID, Model: model})
		run := h.awaitRun(t, sid, h.prompt(t, sid, "Reply with the single word ok."), 5*time.Minute)
		if end := turnEnd(t, inRun(h.history(t, sid), run.FirstSeq, run.LastSeq)); end.Reason.Kind != "completed" {
			t.Fatalf("the tiny completion ended %+v", end.Reason)
		}
	})
	if !ok {
		scenario.Cause(t, "preflight: service:model-route-claude-code: one tiny completion did not complete")
		t.Fatal("preflight: service:model-route-claude-code failed")
	}
}

// xmiscAt is one reasoning block: its assistant/message and block index, with
// its text.
type xmiscAt struct {
	seq   int64
	block int
	text  string
}

func (a xmiscAt) String() string { return fmt.Sprintf("%d/%d", a.seq, a.block) }

// xmiscTurn prompts e's session, waits for this turn's turn/end and returns
// the last reasoning block the turn's own assistant/message events hold: those
// after the last event before the prompt and before that turn/end. A turn
// without readable reasoning fails, whatever earlier turns hold.
func xmiscTurn(e *extHost, prompt string) xmiscAt {
	t := e.t
	t.Helper()
	from := int64(-1)
	for _, ev := range storedHistory(t, e.s, e.s.Home, e.session) {
		from = max(from, ev.Seq)
	}
	e.turns++
	form := url.Values{"text": {prompt}, "requestId": {"xmisc-prompt-" + strconv.Itoa(e.turns)}}
	if code, body := e.c.send(http.MethodPost, "/sessions/"+url.PathEscape(e.session)+"/prompt", form, "application/json"); code/100 != 2 {
		t.Fatalf("prompting the session answered %d: %s", code, body)
	}
	var evs []protocol.Event
	var end int64
	waitUntil(t, 2*extWait, "the turn's end", func() bool {
		evs = storedHistory(t, e.s, e.s.Home, e.session)
		for _, ev := range ofType(evs, "turn/end") {
			if ev.Seq > from {
				end = ev.Seq
				return true
			}
		}
		return false
	})
	var at *xmiscAt
	for _, ev := range ofType(evs, "assistant/message") {
		if ev.Seq <= from || ev.Seq > end {
			continue
		}
		var m struct {
			Message struct {
				Blocks []struct {
					Kind      string `json:"kind"`
					Reasoning *struct {
						Text     string `json:"text"`
						Redacted bool   `json:"redacted"`
					} `json:"reasoning"`
				} `json:"blocks"`
			} `json:"message"`
		}
		decode(t, ev, &m)
		for i, b := range m.Message.Blocks {
			if b.Kind == "reasoning" && b.Reasoning != nil && !b.Reasoning.Redacted && strings.TrimSpace(b.Reasoning.Text) != "" {
				at = &xmiscAt{seq: ev.Seq, block: i, text: b.Reasoning.Text}
			}
		}
	}
	if at == nil {
		t.Fatalf("the turn after seq %d, ending at seq %d, holds no readable reasoning block", from, end)
	}
	return *at
}

// xmiscDrawn is one block as translate.view drew it.
type xmiscDrawn struct {
	State, Show, HTML string
}

var xmiscAttrs = regexp.MustCompile(`data-state="([^"]*)" data-show="([^"]*)"`)

// xmiscBlock draws at through translate.view: GET draws, POST applies action.
func xmiscBlock(e *extHost, method string, at xmiscAt, action string) xmiscDrawn {
	t := e.t
	t.Helper()
	path := "/sessions/" + url.PathEscape(e.session) + "/events/" + strconv.FormatInt(at.seq, 10) + "/reasoning/" + strconv.Itoa(at.block) + "/translation"
	var form url.Values
	if method != http.MethodGet {
		form = url.Values{"action": {action}}
	}
	code, body := e.c.send(method, path, form, "text/html")
	if code != http.StatusOK {
		t.Fatalf("%s %s answered %d: %s", method, path, code, body)
	}
	m := xmiscAttrs.FindSubmatch(body)
	if m == nil {
		t.Fatalf("%s %s drew no block: %s", method, path, body)
	}
	return xmiscDrawn{State: string(m[1]), Show: string(m[2]), HTML: string(body)}
}

// xmiscRequest is one translation/request with where it settled.
type xmiscRequest struct {
	Provider string `json:"provider"`
	Target   string `json:"target"`
	Fragment struct {
		Seq   int64 `json:"seq"`
		Block int   `json:"block"`
		Para  int   `json:"para"`
	} `json:"fragment"`
	Piece    int    `json:"piece"`
	Text     string `json:"text"`
	System   string `json:"system"`
	Endpoint string `json:"endpoint"`

	seq, outcome int64
	result       string
}

// xmiscRequests is every translation/request of at in evs, each with its
// translation/outcome's seq and outcome (0 and "" while unsettled).
func xmiscRequests(t *testing.T, evs []protocol.Event, at xmiscAt) []xmiscRequest {
	t.Helper()
	settled := map[int64]protocol.Event{}
	for _, ev := range ofType(evs, "translation/outcome") {
		var o struct {
			RequestSeq int64 `json:"request_seq"`
		}
		decode(t, ev, &o)
		settled[o.RequestSeq] = ev
	}
	var out []xmiscRequest
	for _, ev := range ofType(evs, "translation/request") {
		var r xmiscRequest
		decode(t, ev, &r)
		if r.Fragment.Seq != at.seq || r.Fragment.Block != at.block {
			continue
		}
		r.seq = ev.Seq
		if o, ok := settled[ev.Seq]; ok {
			var v struct {
				Outcome string `json:"outcome"`
			}
			decode(t, o, &v)
			r.outcome, r.result = o.Seq, v.Outcome
		}
		out = append(out, r)
	}
	return out
}

// xmiscMessages is every assistant/message of evs, as recorded.
func xmiscMessages(evs []protocol.Event) string {
	var b strings.Builder
	for _, ev := range ofType(evs, "assistant/message") {
		data, _ := json.Marshal(ev)
		b.Write(data)
	}
	return b.String()
}

// xmiscCleanup keeps files and an export of session's log in a directory kept
// when t fails (keepDir), before scenario.Run deletes the home. It runs after
// s.Context has ended, so the export has a bounded context of its own; each
// file and the export are kept or reported on their own, so one failing never
// stops another.
func xmiscCleanup(t *testing.T, s *scenario.S, session string, files ...string) {
	t.Helper()
	keep := keepDir(t, s)
	s.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err == nil {
				err = os.WriteFile(filepath.Join(keep, filepath.Base(f)), b, 0o600)
			}
			if err != nil {
				t.Logf("keeping %s: %v", f, err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		evs, err := xmiscExport(ctx, s, session)
		var data []byte
		if err == nil {
			data, err = json.MarshalIndent(evs, "", " ")
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(keep, "session-"+session+".json"), data, 0o600)
		}
		if err != nil {
			t.Logf("keeping the export of session %s: %v", session, err)
		}
	})
}

// xmiscExport reads every event of session in s's home as storedHistory does,
// but on ctx and returning its error instead of failing t.
func xmiscExport(ctx context.Context, s *scenario.S, session string) ([]protocol.Event, error) {
	cmd := exec.CommandContext(ctx, s.Bin, "--home", s.Home, "--profile", "sdk")
	cmd.Dir, cmd.Env = s.Workspace, append(os.Environ(), "DSH_HOME="+s.Home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("a history host on %s: %w", s.Home, err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	c := jsonrpc.Serve(ctx, stdout, stdin, jsonrpc.Options{})
	var init protocol.InitializeResult
	if err := c.Call(ctx, protocol.InitializeMethod, protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "dsh-scenario-export", Version: "1"}}, &init); err != nil {
		return nil, fmt.Errorf("initialize the history host: %w", err)
	}
	evs, err := historyPages(ctx, c.Call, session)
	_ = c.Call(ctx, "shutdown", protocol.Empty{}, nil)
	_ = stdin.Close()
	return evs, err
}

// xmiscRestart starts the web host again on s's home with layers and env and
// signs in, opening no session: a session it did not resume is not live here.
func xmiscRestart(t *testing.T, s *scenario.S, env []string, layers ...string) (*dshHost, *storageClient) {
	t.Helper()
	args := []string{"--home", s.Home}
	for _, l := range layers {
		args = append(args, "--layer", l)
	}
	h := startDshOnTerminal(t, append([]string{"DSH_HOME=" + s.Home}, env...), s.Bin, append(args, "web", "--port", "0", "--no-open")...)
	s.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	return h, storageSignIn(t, t.Context(), storageLaunchLink(t, h, extWait))
}
