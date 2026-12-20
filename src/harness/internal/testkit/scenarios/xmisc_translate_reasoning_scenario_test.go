//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport translation/request names its paragraph as an index into translate.Paragraphs of the logged text (DH-D-XMISC-1), so the coverage oracle must split the text by that rule; a copy here could drift from it. It reads logged text only and reaches no runtime state
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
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
// reached through a TLS-intercepting recording proxy (service:tls-proxy) set in
// the proxy variables, and a layer that turns on the reasoning-translation
// bundle with provider model and target language zh,
// When (1) a prompt produces English reasoning and its block is translated
// through translate.view's routes; (2) the viewer switches to the original and
// back; (3) the block is drawn again; (4) a second turn leaves one block
// untranslated, the host is stopped and started, both blocks are drawn
// without the session being resumed, and the second is then translated,
// Then (1) every translatable paragraph of the block has its translation/request
// events, one per piece and none for anything else, holding the instruction and
// together exactly that paragraph, each committed before its translation/outcome;
// the proxy saw exactly one model dispatch per request, carrying its instruction
// and its text, and no assistant/message changed; (2) and (3) add no request
// and no dispatch; (4) the saved translation shows, the untranslated block is
// offered for translation, drawing after the restart dispatches nothing, and
// translating it in the session nobody drives (U-K2-13) files its requests
// before their outcomes, dispatches each once and changes no assistant/message.
//
// Preflight (TEC-3): the proxy accepts a connection, then one tiny completion on
// the route through it on a home of its own. A completion that fails is the
// row's reason "preflight: service:model-route-claude-code: ..."; a proxy that
// never accepts or records nothing of a completed one is "preflight:
// service:tls-proxy: ...". Cleanup: the host stops and scenario.Run deletes the
// home; the session export and the proxy record are kept on failure (keepDir).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} (and {ca}) that registers the route;
// DSH_SCENARIO_XMISC1_PROXY, a command over {log} starting the recording proxy
// that writes JSON lines; DSH_SCENARIO_XMISC1_PROXY_URL;
// DSH_SCENARIO_XMISC1_PROXY_CA, its authority's PEM file;
// DSH_SCENARIO_XMISC1_LAYER, a web layer over {route}, {model}, {workspace} and
// {ca} turning on reasoning-translation (translate.view provider model,
// targetLanguage zh); DSH_SCENARIO_XMISC1_PROMPT, a prompt the model reasons
// about in English over several paragraphs.
//
//dsh:scenario DH-E-XMISC-1
func TestModelTranslatesReasoning(t *testing.T) {
	scenario.Run(t, "DH-E-XMISC-1", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_XMISC1_PROXY", "DSH_SCENARIO_XMISC1_PROXY_URL",
			"DSH_SCENARIO_XMISC1_PROXY_CA", "DSH_SCENARIO_XMISC1_LAYER", "DSH_SCENARIO_XMISC1_PROMPT"},
	}, func(s *scenario.S) {
		model := claudeCodeRoute.model(t)
		log := filepath.Join(t.TempDir(), "proxy.log")
		proxy := need(t, "DSH_SCENARIO_XMISC1_PROXY_URL", "the proxy's address")
		ca := need(t, "DSH_SCENARIO_XMISC1_PROXY_CA", "the proxy authority's PEM file")
		xmiscProxyStart(t, "DSH_SCENARIO_XMISC1_PROXY", proxy, log)
		capture := newXmiscCapture(log)
		// The route's own client trusts the proxy's authority too.
		env := []string{"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NO_PROXY=127.0.0.1,localhost", "NODE_EXTRA_CA_CERTS=" + ca}
		xmisc1Preflight(t, s.Bin, model, ca, env, capture)
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC1_LAYER", "a web layer turning on reasoning-translation with provider model and target zh",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace, "ca": ca}))
		prompt := need(t, "DSH_SCENARIO_XMISC1_PROMPT", "a prompt answered with English reasoning")
		e := &extHost{t: t, s: s, layer: layer, route: claudeCodeRoute.ID, model: model, env: env}
		e.start()
		xmiscCleanup(t, s, e.session, log)
		mark := func() int { return capture.mark(t) }

		// (1)
		first := xmiscTurn(e, prompt)
		before := storedHistory(t, s, s.Home, e.session)
		m := mark()
		if d := xmiscBlock(e, http.MethodPost, first, "translation"); d.State != "translated" || d.Show != "translation" {
			t.Fatalf("(1) translating block %v drew %+v, want translated and shown", first, d)
		}
		after := storedHistory(t, s, s.Home, e.session)
		reqs := xmiscRequests(t, after, first)
		if len(reqs) == 0 {
			t.Fatalf("(1) no translation/request for block %v", first)
		}
		system := reqs[0].System
		for _, miss := range xmisc1Coverage(first.text, reqs, nil) {
			t.Errorf("(1) %s", miss)
		}
		for _, r := range reqs {
			switch {
			case r.Provider != "model" || r.Target != "zh" || r.System == "" || r.System != system:
				t.Errorf("(1) request %d is %+v, want provider model, target zh and the instruction", r.seq, r)
			case r.outcome == 0 || r.outcome < r.seq:
				t.Errorf("(1) request %d has outcome at %d, want one after it", r.seq, r.outcome)
			case r.result != "ok":
				t.Errorf("(1) request %d settled %q, want ok", r.seq, r.result)
			}
		}
		for _, miss := range xmisc1Dispatched(capture.since(t, m), system, reqs) {
			t.Errorf("(1) %s", miss)
		}
		if xmiscMessages(before) != xmiscMessages(after) {
			t.Error("(1) translating changed an assistant/message")
		}

		// (2) and (3)
		m = mark()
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
		if n := len(xmisc1Dispatches(capture.since(t, m), system)); n != 0 {
			t.Errorf("(2/3) switching and drawing again dispatched %d translations to the model, want none", n)
		}

		// (4)
		second := xmiscTurn(e, prompt)
		m = mark()
		_ = terminate(t, e.h)
		e.h.await(time.Minute)
		e.h, e.c = xmiscRestart(t, s, env, layer)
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
		if n := len(xmisc1Dispatches(capture.since(t, m), system)); n != 0 {
			t.Errorf("(4) reopening and drawing dispatched %d translations to the model, want none", n)
		}
		m = mark()
		if d := xmiscBlock(e, http.MethodPost, second, "translation"); d.State != "translated" || d.Show != "translation" {
			t.Errorf("(4) translating block %v in the idle session drew %+v, want translated and shown", second, d)
		}
		last := storedHistory(t, s, s.Home, e.session)
		later := xmiscRequests(t, last, second)
		for _, r := range later {
			if r.outcome == 0 || r.outcome < r.seq || r.result != "ok" || r.System != system {
				t.Errorf("(4) request %d settled %q at %d with instruction %q, want ok after it with the first block's instruction", r.seq, r.result, r.outcome, r.System)
			}
		}
		// A piece the first block translated is the same identity, so its
		// saved result is reused and it is neither requested nor dispatched.
		var saved []string
		for _, r := range reqs {
			saved = append(saved, r.Text)
		}
		for _, miss := range xmisc1Coverage(second.text, later, saved) {
			t.Errorf("(4) %s", miss)
		}
		for _, miss := range xmisc1Dispatched(capture.since(t, m), system, later) {
			t.Errorf("(4) %s", miss)
		}
		if xmiscMessages(idle) != xmiscMessages(last) {
			t.Error("(4) translating the idle session changed an assistant/message")
		}
		t.Logf("evidence: session %s, block %v, %d requests, proxy record %s", e.session, first, len(reqs), log)
	})
}

// xmisc1Preflight is TEC-3's preflight for service:model-route-claude-code
// through service:tls-proxy: one tiny completion on a home of its own, with
// env's proxy variables, which the proxy must record. A failure names the
// service as the row's reason and ends the scenario.
func xmisc1Preflight(t *testing.T, bin, model, ca string, env []string, capture *xmiscCapture) {
	t.Helper()
	layer := need(t, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route")
	ok := t.Run("preflight", func(t *testing.T) {
		h := startSDK(t, bin, env, []string{"--layer", writeLayer(t, expand(layer, map[string]string{"route": claudeCodeRoute.ID, "ca": ca}))})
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
	if len(capture.settled(t)) == 0 {
		scenario.Cause(t, "preflight: service:tls-proxy: the tiny completion completed but the proxy recorded no request")
		t.Fatal("preflight: service:tls-proxy failed")
	}
}

// xmisc1Coverage is how reqs, the translation/request events of one block,
// fail to cover its text, given saved, the texts translated before the block.
// The service sends each identity once and reuses a saved result (service.go
// Lookup and flight), so each translatable paragraph must be its pieces in
// order (ignoring whitespace, where pieces were cut), each piece either
// requested as that paragraph's piece k, once, or a text already translated:
// one in saved or one requested elsewhere in the block. No other paragraph is
// requested, no text in saved is requested again and no text is requested
// twice.
func xmisc1Coverage(text string, reqs []xmiscRequest, saved []string) []string {
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	ps := translate.Paragraphs(text)
	pieces := map[int]map[int]string{}
	before := map[string]bool{}
	for _, s := range saved {
		before[squash(s)] = true
	}
	known := maps.Clone(before)
	asked := map[string]*int64{}
	var miss []string
	for _, r := range reqs {
		p, t := r.Fragment.Para, squash(r.Text)
		switch {
		case before[t]:
			miss = append(miss, fmt.Sprintf("request %d sends %q, which was translated before", r.seq, r.Text))
		case asked[t] != nil:
			miss = append(miss, fmt.Sprintf("requests %d and %d both send %q", *asked[t], r.seq, r.Text))
		}
		asked[t], known[t] = &r.seq, true
		switch {
		case p < 0 || p >= len(ps) || ps[p].Skip:
			miss = append(miss, fmt.Sprintf("request %d names paragraph %d, not a translatable paragraph of the block", r.seq, p))
			continue
		case pieces[p] == nil:
			pieces[p] = map[int]string{}
		}
		if _, dup := pieces[p][r.Piece]; dup {
			miss = append(miss, fmt.Sprintf("paragraph %d piece %d was requested twice", p, r.Piece))
		}
		pieces[p][r.Piece] = squash(r.Text)
	}
	for i, p := range ps {
		if p.Skip {
			continue
		}
		got, last := pieces[i], -1
		for k := range got {
			last = max(last, k)
		}
		// fill reports whether rest is pieces k, k+1, ... in order, using
		// every requested piece and filling the others with known texts.
		var fill func(k int, rest string) bool
		fill = func(k int, rest string) bool {
			if rest == "" {
				return k > last
			}
			if s, ok := got[k]; ok {
				return s != "" && strings.HasPrefix(rest, s) && fill(k+1, rest[len(s):])
			}
			for s := range known {
				if s != "" && strings.HasPrefix(rest, s) && fill(k+1, rest[len(s):]) {
					return true
				}
			}
			return false
		}
		switch {
		case fill(0, squash(p.Text)):
		case len(got) == 0:
			miss = append(miss, fmt.Sprintf("paragraph %d (%q) was neither requested nor translated before", i, p.Text))
		default:
			miss = append(miss, fmt.Sprintf("paragraph %d's requested pieces %v and the texts translated before do not make %q", i, slices.Sorted(maps.Keys(got)), p.Text))
		}
	}
	return miss
}

// xmisc1Dispatches is the proxied requests among qs that carry system, the
// translation instruction: the model dispatches of translations, each as the
// JSON strings its body holds.
func xmisc1Dispatches(qs []proxyRequest, system string) [][]string {
	var out [][]string
	for _, q := range qs {
		strs := xmiscStrings(q.Body)
		if slices.ContainsFunc(strs, func(s string) bool { return strings.Contains(s, system) }) {
			out = append(out, strs)
		}
	}
	return out
}

// xmisc1Dispatched is how the proxied requests qs fail to show reqs dispatched:
// every model dispatch carrying system, the translation instruction, must
// carry as one of its user message texts exactly one request's text not
// matched before (spaces at the ends aside), and every request must have one
// dispatch.
func xmisc1Dispatched(qs []proxyRequest, system string, reqs []xmiscRequest) []string {
	var miss []string
	matched := make([]bool, len(reqs))
	for _, q := range qs {
		if !slices.ContainsFunc(xmiscStrings(q.Body), func(s string) bool { return strings.Contains(s, system) }) {
			continue
		}
		users := xmisc1UserTexts(q.Body)
		i := -1
		for j, r := range reqs {
			if !matched[j] && slices.Contains(users, strings.TrimSpace(r.Text)) {
				i = j
				break
			}
		}
		if i < 0 {
			miss = append(miss, fmt.Sprintf("the proxy saw a model dispatch %s %s of the instruction whose user message %q is no translation/request not dispatched before", q.Method, q.URL, users))
			continue
		}
		matched[i] = true
	}
	for i, r := range reqs {
		if !matched[i] {
			miss = append(miss, fmt.Sprintf("translation/request %d (%q) has no model dispatch of its own in the proxy's record", r.seq, r.Text))
		}
	}
	return miss
}

// xmisc1UserTexts is the text of each user message of a model request body,
// trimmed: a message's content as one string, or each of its text blocks.
func xmisc1UserTexts(body string) []string {
	var v struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(body), &v) != nil {
		return nil
	}
	var out []string
	for _, m := range v.Messages {
		if m.Role != "user" {
			continue
		}
		var one string
		if json.Unmarshal(m.Content, &one) == nil {
			out = append(out, strings.TrimSpace(one))
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(m.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "text" {
				out = append(out, strings.TrimSpace(b.Text))
			}
		}
	}
	return out
}

// xmiscStrings is every JSON string in body, decoded, at any depth; a body
// that is not JSON is its one string.
func xmiscStrings(body string) []string {
	var v any
	if json.Unmarshal([]byte(body), &v) != nil {
		return []string{body}
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return out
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

// Coverage needs every translatable paragraph in contiguous pieces, each
// requested once or translated before, and nothing else; the fenced block is
// never requested.
func TestXmisc1CoverageNamesEveryGap(t *testing.T) {
	text := "First para.\n\n```\ncode\n```\n\nSecond one. Two sentences."
	req := func(para, piece int, text string) xmiscRequest {
		var r xmiscRequest
		r.Fragment.Para, r.Piece, r.Text = para, piece, text
		return r
	}
	full := []xmiscRequest{req(0, 0, "First para."), req(2, 0, "Second one."), req(2, 1, "Two sentences.")}
	if miss := xmisc1Coverage(text, full, nil); len(miss) != 0 {
		t.Fatalf("full coverage: %v", miss)
	}
	for name, reqs := range map[string][]xmiscRequest{
		"missing paragraph": full[:1],
		"missing piece":     {full[0], full[2]},
		"duplicate piece":   append(append([]xmiscRequest{}, full...), full[0]),
		"code requested":    append(append([]xmiscRequest{}, full...), req(1, 0, "code")),
		"wrong text":        {full[0], full[1], req(2, 1, "Other.")},
	} {
		if miss := xmisc1Coverage(text, reqs, nil); len(miss) == 0 {
			t.Errorf("%s: no gap named", name)
		}
	}

	// A repeated paragraph reuses the first one's result in the block and in
	// a later turn; only what was never translated is requested, once.
	twice := "Same words.\n\nSame words.\n\nNew one. Same words."
	if miss := xmisc1Coverage(twice, []xmiscRequest{req(0, 0, "Same words."), req(2, 0, "New one.")}, nil); len(miss) != 0 {
		t.Errorf("a paragraph repeated in the block: %v", miss)
	}
	saved := []string{"First para.", "Second one."}
	if miss := xmisc1Coverage(text, []xmiscRequest{req(2, 1, "Two sentences.")}, saved); len(miss) != 0 {
		t.Errorf("pieces translated in the first turn: %v", miss)
	}
	if miss := xmisc1Coverage(text, nil, append(saved, "Two sentences.")); len(miss) != 0 {
		t.Errorf("a block translated before in full: %v", miss)
	}
	for name, tc := range map[string]struct {
		text  string
		reqs  []xmiscRequest
		saved []string
	}{
		"saved text sent again":  {text, full, saved},
		"same text sent twice":   {twice, []xmiscRequest{req(0, 0, "Same words."), req(1, 0, "Same words."), req(2, 0, "New one.")}, nil},
		"unsaved piece not sent": {text, []xmiscRequest{req(2, 0, "Second one.")}, []string{"First para."}},
	} {
		if miss := xmisc1Coverage(tc.text, tc.reqs, tc.saved); len(miss) == 0 {
			t.Errorf("%s: no gap named", name)
		}
	}
}

// Each request needs exactly one model dispatch carrying the instruction
// whose user message is its text, exactly; one dispatch cannot stand for two
// requests, nor a longer paragraph's dispatch for a shorter one inside it.
func TestXmisc1DispatchedIsOneToOne(t *testing.T) {
	const sys = "Translate the text.\nTarget language: zh."
	body := func(text string) proxyRequest {
		return proxyRequest{Method: "POST", URL: "https://api.example/v1/messages",
			Body: `{"system":[{"type":"text","text":"preamble ` + "Translate the text.\\nTarget language: zh." + `"}],"messages":[{"role":"user","content":[{"type":"text","text":"` + text + `"}]}]}`}
	}
	reqs := []xmiscRequest{{Text: "Short.", System: sys}, {Text: "Longer. Short.", System: sys}}
	chat := proxyRequest{Method: "POST", URL: "https://api.example/v1/messages", Body: `{"messages":[{"role":"user","content":"Short."}]}`}
	if miss := xmisc1Dispatched([]proxyRequest{chat, body("Longer. Short."), body("Short.")}, sys, reqs); len(miss) != 0 {
		t.Fatalf("one dispatch each: %v", miss)
	}
	for name, qs := range map[string][]proxyRequest{
		"one dispatch for two requests": {body("Longer. Short.")},
		"a repeated dispatch":           {body("Short."), body("Longer. Short."), body("Short.")},
		"the longer dispatched twice":   {body("Longer. Short."), body("Longer. Short.")},
		"a dispatch holding more text":  {body("Longer. Short."), body("Short. More.")},
	} {
		if miss := xmisc1Dispatched(qs, sys, reqs); len(miss) == 0 {
			t.Errorf("%s: no gap named", name)
		}
	}
	if miss := xmisc1Dispatched([]proxyRequest{body("Short.")}, sys, nil); len(miss) != 1 {
		t.Errorf("a dispatch with no request: %v", miss)
	}
	if n := len(xmisc1Dispatches([]proxyRequest{chat, body("Short.")}, sys)); n != 1 {
		t.Errorf("dispatches of the instruction = %d, want 1", n)
	}
}
