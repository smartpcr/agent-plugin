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
// back; (3) the block is drawn again; (4) a second turn holds reasoning with a
// piece not translated before (the prompt is asked up to three times) and is
// left untranslated, the host is stopped and started, both blocks are drawn
// without the session being resumed, and the second is then translated,
// Then (1) every translatable paragraph of the block has its translation/request
// events, one per piece (translate.Pieces at the maxTextRunes the scenario
// sets) with exactly that piece's text and none for anything else, holding the
// instruction, each committed before its translation/outcome;
// the proxy saw exactly one model dispatch per request, holding only its
// instruction and its text besides system texts the client sent in the
// preflight's requests too, and no assistant/message changed; (2) and (3) add
// no request and no dispatch; (4) the saved translation shows, the second
// block draws as its saved pieces say (idle while one is missing, showing the
// translation of its saved paragraphs), drawing after the restart dispatches
// nothing, and translating it in the session nobody drives (U-K2-13) requests
// only pieces not translated before, files its requests before their
// outcomes, dispatches each once and changes no assistant/message.
//
// Preflight (TEC-3): the proxy accepts a connection, then one tiny completion on
// the route through it on a home of its own. A completion that fails is the
// row's reason "preflight: service:model-route-claude-code: ..."; a proxy that
// never accepts or records nothing of a completed one is "preflight:
// service:tls-proxy: ...". The system texts of the preflight's model requests,
// made with no translation and on another home, are the client's own; a
// dispatch's system content must be one of them or the instruction. Cleanup:
// the host stops and scenario.Run deletes the
// home; the session export and the proxy record are kept on failure (keepDir).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} (and {ca}) that registers the route;
// DSH_SCENARIO_XMISC1_PROXY, a command over {log} starting the recording proxy
// that writes JSON lines; DSH_SCENARIO_XMISC1_PROXY_URL;
// DSH_SCENARIO_XMISC1_PROXY_CA, its authority's PEM file;
// DSH_SCENARIO_XMISC1_LAYER, a web layer over {route}, {model}, {workspace},
// {ca} and {maxTextRunes} turning on reasoning-translation (translate.view
// provider model, targetLanguage zh; translate's maxTextRunes {maxTextRunes});
// DSH_SCENARIO_XMISC1_PROMPT, a prompt the model reasons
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
		client := xmisc1Preflight(t, s.Bin, model, ca, env, capture)
		// The scenario sets the piece limit, so the oracle cuts pieces by the
		// limit the service uses (service.go pieces).
		limit := xmisc1MaxTextRunes
		if raw, err := os.ReadFile(need(t, "DSH_SCENARIO_XMISC1_LAYER", "a web layer turning on reasoning-translation")); err != nil || !strings.Contains(string(raw), "{maxTextRunes}") {
			t.Fatalf("DSH_SCENARIO_XMISC1_LAYER must set translate's maxTextRunes to {maxTextRunes} (read: %v)", err)
		}
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC1_LAYER", "a web layer turning on reasoning-translation with provider model and target zh",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace, "ca": ca, "maxTextRunes": strconv.Itoa(limit)}))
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
		for _, miss := range xmisc1Coverage(first.text, reqs, nil, limit) {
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
		for _, miss := range xmisc1Dispatched(capture.since(t, m), system, reqs, xmisc1SessionTexts(t, after, prompt), client) {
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

		// (4) The first block's requests are the identities saved so far; a
		// piece of the second block with one of them reuses its result
		// (service.go Lookup), so the second turn must hold a piece without
		// one for the idle session to translate. The prompt is asked again
		// while the turn's reasoning was all translated before.
		var saved []string
		for _, r := range reqs {
			saved = append(saved, r.Text)
		}
		second := xmiscTurn(e, prompt)
		for turns := 1; xmisc1Uncached(second.text, saved, limit) == 0; turns++ {
			if turns == xmisc1Turns {
				t.Fatalf("(4) %d more turns held reasoning translated before in full; the idle session would translate nothing new", turns)
			}
			second = xmiscTurn(e, prompt)
		}
		m = mark()
		_ = terminate(t, e.h)
		e.h.await(time.Minute)
		e.h, e.c = xmiscRestart(t, s, env, layer)
		if d := xmiscBlock(e, http.MethodGet, first, ""); d.State != "translated" {
			t.Errorf("(4) the translated block drew %+v after the restart, want translated", d)
		}
		state, show := xmisc1Drawn(second.text, saved, limit)
		if d := xmiscBlock(e, http.MethodGet, second, ""); d.State != state || d.Show != show {
			t.Errorf("(4) the untranslated block drew %+v, want %s showing the %s (its saved paragraphs show)", d, state, show)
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
		if len(later) == 0 {
			t.Errorf("(4) translating block %v, which holds pieces not translated before, made no request", second)
		}
		for _, miss := range xmisc1Coverage(second.text, later, saved, limit) {
			t.Errorf("(4) %s", miss)
		}
		for _, miss := range xmisc1Dispatched(capture.since(t, m), system, later, xmisc1SessionTexts(t, last, prompt), client) {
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
// service as the row's reason and ends the scenario. It returns the system
// texts of the model requests the proxy recorded (xmisc1ClientTexts): what the
// client sends when nothing is translated.
func xmisc1Preflight(t *testing.T, bin, model, ca string, env []string, capture *xmiscCapture) []string {
	t.Helper()
	if !xmisc1Completes(t, bin, model, ca, env) {
		scenario.Cause(t, "preflight: service:model-route-claude-code: one tiny completion did not complete")
		t.Fatal("preflight: service:model-route-claude-code failed")
	}
	qs := capture.settled(t)
	if len(qs) == 0 {
		scenario.Cause(t, "preflight: service:tls-proxy: the tiny completion completed but the proxy recorded no request")
		t.Fatal("preflight: service:tls-proxy failed")
	}
	return xmisc1ClientTexts(qs)
}

// xmisc1Completes reports whether one tiny completion on the route, with env's
// proxy variables and on a home of its own, completes.
func xmisc1Completes(t *testing.T, bin, model, ca string, env []string) bool {
	t.Helper()
	layer := need(t, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route")
	return t.Run("preflight", func(t *testing.T) {
		h := startSDK(t, bin, env, []string{"--layer", writeLayer(t, expand(layer, map[string]string{"route": claudeCodeRoute.ID, "ca": ca}))})
		sid := h.create(t, &protocol.ModelRoute{Provider: claudeCodeRoute.ID, Model: model})
		run := h.awaitRun(t, sid, h.prompt(t, sid, "Reply with the single word ok."), 5*time.Minute)
		if end := turnEnd(t, inRun(h.history(t, sid), run.FirstSeq, run.LastSeq)); end.Reason.Kind != "completed" {
			t.Fatalf("the tiny completion ended %+v", end.Reason)
		}
	})
}

// xmisc1ClientTexts is the instruction-field texts (xmisc1Fields), trimmed, of
// every model request among qs: a body with messages.
func xmisc1ClientTexts(qs []proxyRequest) []string {
	var out []string
	for _, q := range qs {
		if texts, ok := xmisc1Fields(q.Body); ok {
			for _, x := range texts {
				if x = strings.TrimSpace(x); x != "" && !slices.Contains(out, x) {
					out = append(out, x)
				}
			}
		}
	}
	return out
}

// xmisc1Fields is the texts of a model request body's instruction fields: the
// top-level system (a string or text blocks) and the system and developer
// messages. ok is false for a body that is no model request.
func xmisc1Fields(body string) (texts []string, ok bool) {
	var v struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(body), &v) != nil || len(v.Messages) == 0 {
		return nil, false
	}
	texts, _, _ = xmisc1Content(v.System)
	for _, m := range v.Messages {
		if m.Role == "system" || m.Role == "developer" {
			more, _, _ := xmisc1Content(m.Content)
			texts = append(texts, more...)
		}
	}
	return texts, true
}

// xmisc1MaxTextRunes is the piece limit the scenario's layer sets for
// translate (translate.Config.MaxTextRunes), small enough that a long
// reasoning paragraph is sent in more than one piece.
const xmisc1MaxTextRunes = 400

// xmisc1Turns is how many turns (4) asks for reasoning holding a piece not
// translated before.
const xmisc1Turns = 3

// xmisc1Coverage is how reqs, the translation/request events of one block,
// fail to cover its text, given saved, the texts translated before the block,
// and limit, the piece limit. The service cuts each translatable paragraph
// into translate.Pieces(text, limit), names a result by the exact text of its
// piece and sends each identity once, reusing a saved result (service.go
// pieces, Lookup and flight). So each piece k of paragraph i is either
// requested as paragraph i piece k with exactly its text, once, or its text is
// already known: in saved or requested for another piece of the block. No
// other paragraph or piece is requested, no text in saved is requested again
// and no text is requested twice.
func xmisc1Coverage(text string, reqs []xmiscRequest, saved []string, limit int) []string {
	ps := translate.Paragraphs(text)
	before := map[string]bool{}
	for _, s := range saved {
		before[s] = true
	}
	asked := map[string]int64{}
	got := map[[2]int]bool{}
	var miss []string
	for _, r := range reqs {
		switch seq, twice := asked[r.Text]; {
		case before[r.Text]:
			miss = append(miss, fmt.Sprintf("request %d sends %q, which was translated before", r.seq, r.Text))
		case twice:
			miss = append(miss, fmt.Sprintf("requests %d and %d both send %q", seq, r.seq, r.Text))
		default:
			asked[r.Text] = r.seq
		}
		p := r.Fragment.Para
		if p < 0 || p >= len(ps) || ps[p].Skip {
			miss = append(miss, fmt.Sprintf("request %d names paragraph %d, not a translatable paragraph of the block", r.seq, p))
			continue
		}
		want := translate.Pieces(ps[p].Text, limit)
		switch {
		case r.Piece < 0 || r.Piece >= len(want):
			miss = append(miss, fmt.Sprintf("request %d names piece %d of paragraph %d, which has %d", r.seq, r.Piece, p, len(want)))
			continue
		case r.Text != want[r.Piece]:
			miss = append(miss, fmt.Sprintf("request %d sends %q as paragraph %d piece %d, which is %q", r.seq, r.Text, p, r.Piece, want[r.Piece]))
		}
		if got[[2]int{p, r.Piece}] {
			miss = append(miss, fmt.Sprintf("paragraph %d piece %d was requested twice", p, r.Piece))
		}
		got[[2]int{p, r.Piece}] = true
	}
	for i, p := range ps {
		if p.Skip {
			continue
		}
		for k, piece := range translate.Pieces(p.Text, limit) {
			if _, ok := asked[piece]; got[[2]int{i, k}] || ok || before[piece] {
				continue
			}
			miss = append(miss, fmt.Sprintf("paragraph %d piece %d (%q) was neither requested nor translated before", i, k, piece))
		}
	}
	return miss
}

// xmisc1Uncached is how many translatable paragraphs of text have a piece,
// cut at limit, whose exact text is not in saved: the paragraphs a draw finds
// no saved translation for (service.go Lookup is all or nothing).
func xmisc1Uncached(text string, saved []string, limit int) int {
	n := 0
	for _, p := range translate.Paragraphs(text) {
		if p.Skip {
			continue
		}
		for _, piece := range translate.Pieces(p.Text, limit) {
			if !slices.Contains(saved, piece) {
				n++
				break
			}
		}
	}
	return n
}

// xmisc1Drawn is the state and the shown side translate.view draws for an
// idle block of text when saved are the texts translated before and the
// viewer last chose the translation (view.go Draw): original when nothing in
// it is translatable, translated when every translatable paragraph has a
// saved translation, else idle; it shows the translation when some paragraph
// has one.
func xmisc1Drawn(text string, saved []string, limit int) (state, show string) {
	all, missing := 0, xmisc1Uncached(text, saved, limit)
	for _, p := range translate.Paragraphs(text) {
		if !p.Skip {
			all++
		}
	}
	switch {
	case all == 0:
		state = "original"
	case missing == 0:
		state = "translated"
	default:
		state = "idle"
	}
	show = "original"
	if all > missing {
		show = "translation"
	}
	return state, show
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
// every model dispatch whose body holds system, the translation instruction,
// anywhere must carry it in exactly one instruction field, exactly, and hold
// only it and one request's text not matched before: its messages are that
// one text in one user message (spaces at the ends aside), and any other
// system content is one of client, the texts the client sent with no
// translation (xmisc1Preflight), holding none of session, the session's texts
// (the prompt and the reasoning blocks). Every request must have one
// dispatch.
func xmisc1Dispatched(qs []proxyRequest, system string, reqs []xmiscRequest, session, client []string) []string {
	var miss []string
	matched := make([]bool, len(reqs))
	for _, q := range qs {
		if !slices.ContainsFunc(xmiscStrings(q.Body), func(s string) bool { return strings.Contains(s, system) }) {
			continue
		}
		users, other := xmisc1UserTexts(q.Body, system, session, client)
		if len(users) != 1 || len(other) != 0 {
			miss = append(miss, fmt.Sprintf("the proxy saw a model dispatch %s %s of the instruction holding user texts %q and other content %q, want the instruction once, one user text and nothing else", q.Method, q.URL, users, other))
			continue
		}
		i := -1
		for j, r := range reqs {
			if !matched[j] && users[0] == strings.TrimSpace(r.Text) {
				i = j
				break
			}
		}
		if i < 0 {
			miss = append(miss, fmt.Sprintf("the proxy saw a model dispatch %s %s of the instruction whose user message %q is no translation/request not dispatched before", q.Method, q.URL, users[0]))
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

// xmisc1UserTexts reads a model request body's instruction fields and
// messages: users is the text of each user message, trimmed (a message's
// content as one string, or each of its text blocks), and other is everything
// else wrong with it. The instruction fields are the top-level system (a
// string or text blocks) and the system and developer messages; exactly one
// of their texts must be system, the instruction, (spaces at the ends aside),
// and every other one, unless empty, must be one of client, the client's own
// texts, exactly, and must not hold the instruction or any of session's texts
// or paragraphs. A block that is not text, and any message that is neither a
// user nor an instruction one, is other too.
func xmisc1UserTexts(body, system string, session, client []string) (users, other []string) {
	var v struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(body), &v) != nil {
		return nil, []string{"a body that is not JSON"}
	}
	instruction, found := strings.TrimSpace(system), 0
	field := func(where, text string) {
		t := strings.TrimSpace(text)
		switch held, ok := xmisc1Holds(t, session); {
		case t == instruction:
			found++
		case strings.Contains(t, instruction):
			other = append(other, where+" holding the instruction and more: "+strconv.Quote(t))
		case ok:
			other = append(other, where+" holding the session's text "+strconv.Quote(held))
		case t != "" && !slices.Contains(client, t):
			other = append(other, where+" the client did not send with no translation: "+strconv.Quote(t))
		}
	}
	read := func(where string, raw json.RawMessage, text func(string, string)) {
		texts, kinds, ok := xmisc1Content(raw)
		if !ok {
			other = append(other, where+" "+string(raw))
			return
		}
		for _, x := range texts {
			text(where, x)
		}
		for _, k := range kinds {
			other = append(other, where+" "+k+" block")
		}
	}
	read("a system", v.System, field)
	for _, m := range v.Messages {
		switch m.Role {
		case "system", "developer":
			read("a "+m.Role+" message", m.Content, field)
		case "user":
			read("a user message", m.Content, func(_, x string) { users = append(users, strings.TrimSpace(x)) })
		default:
			other = append(other, m.Role+" message "+string(m.Content))
		}
	}
	if found != 1 {
		other = append(other, fmt.Sprintf("the instruction in %d instruction fields, want one", found))
	}
	return users, other
}

// xmisc1Content reads a message content or a top-level system: absent, one
// string, or blocks. texts is each string or text block's text, kinds the
// type of each other block; ok is false for anything else.
func xmisc1Content(raw json.RawMessage) (texts, kinds []string, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil, true
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, nil, true
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil, nil, false
	}
	for _, b := range blocks {
		if b.Type == "text" {
			texts = append(texts, b.Text)
		} else {
			kinds = append(kinds, b.Type)
		}
	}
	return texts, kinds, true
}

// xmisc1SessionTexts is the session's texts a translation dispatch must not
// carry beyond its one request text: the prompt and the text of every text and
// reasoning block of every assistant/message in evs.
func xmisc1SessionTexts(t *testing.T, evs []protocol.Event, prompt string) []string {
	t.Helper()
	out := []string{prompt}
	for _, ev := range ofType(evs, "assistant/message") {
		var m struct {
			Message struct {
				Blocks []struct {
					Text *struct {
						Text string `json:"text"`
					} `json:"text"`
					Reasoning *struct {
						Text string `json:"text"`
					} `json:"reasoning"`
				} `json:"blocks"`
			} `json:"message"`
		}
		decode(t, ev, &m)
		for _, b := range m.Message.Blocks {
			if b.Text != nil {
				out = append(out, b.Text.Text)
			}
			if b.Reasoning != nil {
				out = append(out, b.Reasoning.Text)
			}
		}
	}
	return out
}

// xmisc1Holds is the first of session's texts, or of their paragraphs, that
// text holds.
func xmisc1Holds(text string, session []string) (string, bool) {
	for _, s := range session {
		parts := []string{strings.TrimSpace(s)}
		for _, p := range translate.Paragraphs(s) {
			parts = append(parts, strings.TrimSpace(p.Text))
		}
		for _, part := range parts {
			if part != "" && strings.Contains(text, part) {
				return part, true
			}
		}
	}
	return "", false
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

// Coverage needs every piece of every translatable paragraph, cut at the
// limit, requested once with exactly its text or translated before, and
// nothing else; the fenced block is never requested.
func TestXmisc1CoverageNamesEveryGap(t *testing.T) {
	const limit = 15
	text := "First para.\n\n```\ncode\n```\n\nSecond one. Two sentences."
	if got := translate.Pieces("Second one. Two sentences.", limit); !slices.Equal(got, []string{"Second one.", "Two sentences."}) {
		t.Fatalf("pieces at %d = %q, want two sentences", limit, got)
	}
	req := func(para, piece int, text string) xmiscRequest {
		var r xmiscRequest
		r.Fragment.Para, r.Piece, r.Text = para, piece, text
		return r
	}
	full := []xmiscRequest{req(0, 0, "First para."), req(2, 0, "Second one."), req(2, 1, "Two sentences.")}
	if miss := xmisc1Coverage(text, full, nil, limit); len(miss) != 0 {
		t.Fatalf("full coverage: %v", miss)
	}
	for name, reqs := range map[string][]xmiscRequest{
		"missing paragraph":     full[:1],
		"missing piece":         {full[0], full[2]},
		"duplicate piece":       append(append([]xmiscRequest{}, full...), full[0]),
		"code requested":        append(append([]xmiscRequest{}, full...), req(1, 0, "code")),
		"wrong text":            {full[0], full[1], req(2, 1, "Other.")},
		"piece past the last":   append(append([]xmiscRequest{}, full...), req(2, 2, "More.")),
		"pieces in wrong order": {full[0], req(2, 0, "Two sentences."), req(2, 1, "Second one.")},
	} {
		if miss := xmisc1Coverage(text, reqs, nil, limit); len(miss) == 0 {
			t.Errorf("%s: no gap named", name)
		}
	}

	// A repeated paragraph reuses the first one's result in the block and in
	// a later turn; only what was never translated is requested, once.
	twice := "Same words.\n\nSame words.\n\nNew one. Same words."
	if miss := xmisc1Coverage(twice, []xmiscRequest{req(0, 0, "Same words."), req(2, 0, "New one."), req(2, 1, "Same words.")}, nil, limit); len(miss) == 0 {
		t.Errorf("a repeated piece requested again: no gap named")
	}
	if miss := xmisc1Coverage(twice, []xmiscRequest{req(0, 0, "Same words."), req(2, 0, "New one.")}, nil, limit); len(miss) != 0 {
		t.Errorf("a paragraph repeated in the block: %v", miss)
	}
	saved := []string{"First para.", "Second one."}
	if miss := xmisc1Coverage(text, []xmiscRequest{req(2, 1, "Two sentences.")}, saved, limit); len(miss) != 0 {
		t.Errorf("pieces translated in the first turn: %v", miss)
	}
	if miss := xmisc1Coverage(text, nil, append(saved, "Two sentences."), limit); len(miss) != 0 {
		t.Errorf("a block translated before in full: %v", miss)
	}
	for name, tc := range map[string]struct {
		text  string
		reqs  []xmiscRequest
		saved []string
		limit int
	}{
		"saved text sent again":  {text, full, saved, limit},
		"same text sent twice":   {twice, []xmiscRequest{req(0, 0, "Same words."), req(1, 0, "Same words."), req(2, 0, "New one.")}, nil, limit},
		"unsaved piece not sent": {text, []xmiscRequest{req(2, 0, "Second one.")}, []string{"First para."}, limit},
		// Identities are exact texts: "a b" is not "ab".
		"spacing differs from saved":     {"a b", nil, []string{"ab"}, limit},
		"spacing differs from requested": {"a b", []xmiscRequest{req(0, 0, "ab")}, nil, limit},
		// One piece "First. Second." is its own identity, whatever its
		// sentences were translated as before.
		"whole piece covered by parts": {"First. Second.", nil, []string{"First.", "Second."}, 4000},
	} {
		if miss := xmisc1Coverage(tc.text, tc.reqs, tc.saved, tc.limit); len(miss) == 0 {
			t.Errorf("%s: no gap named", name)
		}
	}
}

// A block's draw after the restart follows its saved paragraphs: idle with the
// original when none is saved, idle with the translation when some are,
// translated when all are and original when none is translatable.
func TestXmisc1DrawnFollowsSavedParagraphs(t *testing.T) {
	text := "Old one.\n\nNew one."
	for _, tc := range []struct {
		text         string
		saved        []string
		state, show  string
		uncachedWant int
	}{
		{text, nil, "idle", "original", 2},
		{text, []string{"Old one."}, "idle", "translation", 1},
		{text, []string{"Old one.", "New one."}, "translated", "translation", 0},
		{"```\ncode\n```", nil, "original", "original", 0},
	} {
		if state, show := xmisc1Drawn(tc.text, tc.saved, 4000); state != tc.state || show != tc.show {
			t.Errorf("%q with %q drew %s showing %s, want %s showing %s", tc.text, tc.saved, state, show, tc.state, tc.show)
		}
		if n := xmisc1Uncached(tc.text, tc.saved, 4000); n != tc.uncachedWant {
			t.Errorf("%q with %q has %d uncached paragraphs, want %d", tc.text, tc.saved, n, tc.uncachedWant)
		}
	}
}

// Each request needs exactly one model dispatch carrying the instruction
// whose only content besides it is its text, exactly; one dispatch cannot
// stand for two requests, nor a longer paragraph's dispatch for a shorter one
// inside it, nor a dispatch holding other messages or blocks too, nor one
// whose system content holds session text, any part of it, or text the client
// did not send with no translation, or the instruction other than once,
// exactly, in an instruction field.
func TestXmisc1DispatchedIsOneToOne(t *testing.T) {
	const sys = "Translate the text.\nTarget language: zh."
	at := func(body string) proxyRequest {
		return proxyRequest{Method: "POST", URL: "https://api.example/v1/messages", Body: body}
	}
	body := func(text string) proxyRequest {
		return at(`{"system":[{"type":"text","text":"You are a client."},{"type":"text","text":"Translate the text.\nTarget language: zh.\n"}],"messages":[{"role":"user","content":[{"type":"text","text":"` + text + `"}]}]}`)
	}
	reqs := []xmiscRequest{{Text: "Short.", System: sys}, {Text: "Longer. Short.", System: sys}}
	session := []string{"Explain it.", "Earlier session text.\n\nLonger. Short."}
	client := []string{"You are a client."}
	chat := at(`{"system":"You are a client.","messages":[{"role":"user","content":"Short."}]}`)
	if miss := xmisc1Dispatched([]proxyRequest{chat, body("Longer. Short."), body("Short.")}, sys, reqs, session, client); len(miss) != 0 {
		t.Fatalf("one dispatch each: %v", miss)
	}
	messages := at(`{"messages":[{"role":"developer","content":"Translate the text.\nTarget language: zh."},{"role":"user","content":"Short."}]}`)
	if miss := xmisc1Dispatched([]proxyRequest{body("Longer. Short."), messages}, sys, reqs, session, client); len(miss) != 0 {
		t.Fatalf("the instruction in a developer message: %v", miss)
	}
	for name, qs := range map[string][]proxyRequest{
		"one dispatch for two requests": {body("Longer. Short.")},
		"a repeated dispatch":           {body("Short."), body("Longer. Short."), body("Short.")},
		"the longer dispatched twice":   {body("Longer. Short."), body("Longer. Short.")},
		"a dispatch holding more text":  {body("Longer. Short."), body("Short. More.")},
		"an extra user message": {body("Longer. Short."), {Method: "POST", URL: "https://api.example/v1/messages",
			Body: `{"system":"Translate the text.\nTarget language: zh.","messages":[{"role":"user","content":"Short."},{"role":"user","content":"Earlier session text."}]}`}},
		"an extra text block": {body("Longer. Short."), {Method: "POST", URL: "https://api.example/v1/messages",
			Body: `{"system":"Translate the text.\nTarget language: zh.","messages":[{"role":"user","content":[{"type":"text","text":"Short."},{"type":"text","text":"Earlier session text."}]}]}`}},
		"an assistant message": {body("Longer. Short."), {Method: "POST", URL: "https://api.example/v1/messages",
			Body: `{"system":"Translate the text.\nTarget language: zh.","messages":[{"role":"assistant","content":"Earlier reply."},{"role":"user","content":"Short."}]}`}},
		"an extra system block holding session text": {body("Longer. Short."),
			at(`{"system":[{"type":"text","text":"Translate the text.\nTarget language: zh."},{"type":"text","text":"Earlier session text."}],"messages":[{"role":"user","content":"Short."}]}`)},
		"an extra system message holding a session paragraph": {body("Longer. Short."),
			at(`{"system":"Translate the text.\nTarget language: zh.","messages":[{"role":"system","content":"Context: Earlier session text."},{"role":"user","content":"Short."}]}`)},
		"a system block holding the prompt": {body("Longer. Short."),
			at(`{"system":[{"type":"text","text":"Translate the text.\nTarget language: zh."},{"type":"text","text":"The user asked: Explain it."}],"messages":[{"role":"user","content":"Short."}]}`)},
		"a non-text system block": {body("Longer. Short."),
			at(`{"system":[{"type":"text","text":"Translate the text.\nTarget language: zh."},{"type":"document","text":""}],"messages":[{"role":"user","content":"Short."}]}`)},
		"the instruction inside a longer system text": {body("Longer. Short."),
			at(`{"system":"Earlier session text. Translate the text.\nTarget language: zh.","messages":[{"role":"user","content":"Short."}]}`)},
		"the instruction twice": {body("Longer. Short."),
			at(`{"system":"Translate the text.\nTarget language: zh.","messages":[{"role":"system","content":"Translate the text.\nTarget language: zh."},{"role":"user","content":"Short."}]}`)},
		"part of a session text in a system block": {body("Longer. Short."),
			at(`{"system":[{"type":"text","text":"You are a client."},{"type":"text","text":"Context: Earlier session"},{"type":"text","text":"Translate the text.\nTarget language: zh."}],"messages":[{"role":"user","content":"Short."}]}`)},
		"a system text the client did not send": {body("Longer. Short."),
			at(`{"system":[{"type":"text","text":"You are a client, translating."},{"type":"text","text":"Translate the text.\nTarget language: zh."}],"messages":[{"role":"user","content":"Short."}]}`)},
		"the instruction only in the user text": {body("Longer. Short."),
			at(`{"messages":[{"role":"user","content":"Translate the text.\nTarget language: zh."}]}`)},
	} {
		if miss := xmisc1Dispatched(qs, sys, reqs, session, client); len(miss) == 0 {
			t.Errorf("%s: no gap named", name)
		}
	}
	if miss := xmisc1Dispatched([]proxyRequest{body("Short.")}, sys, nil, session, client); len(miss) != 1 {
		t.Errorf("a dispatch with no request: %v", miss)
	}
	if n := len(xmisc1Dispatches([]proxyRequest{chat, body("Short.")}, sys)); n != 1 {
		t.Errorf("dispatches of the instruction = %d, want 1", n)
	}
}

// The session texts a dispatch must not carry are the prompt and every
// assistant text and reasoning block, of every turn.
func TestXmisc1SessionTextsHoldEveryTurn(t *testing.T) {
	evs := []protocol.Event{
		{Seq: 3, Type: "assistant/message", Data: []byte(`{"message":{"blocks":[{"kind":"reasoning","reasoning":{"text":"First thought."}},{"kind":"text","text":{"text":"First answer."}}]}}`)},
		{Seq: 4, Type: "user/message", Data: []byte(`{"text":"Not an assistant."}`)},
		{Seq: 7, Type: "assistant/message", Data: []byte(`{"message":{"blocks":[{"kind":"tool_use","tool_use":{"id":"a","name":"b","args":{}}},{"kind":"text","text":{"text":"Second answer."}}]}}`)},
	}
	got := xmisc1SessionTexts(t, evs, "Explain it.")
	if want := []string{"Explain it.", "First thought.", "First answer.", "Second answer."}; !slices.Equal(got, want) {
		t.Fatalf("session texts = %q, want %q", got, want)
	}
	q := proxyRequest{Method: "POST", URL: "https://api.example/v1/messages",
		Body: `{"system":[{"type":"text","text":"Translate the text."},{"type":"text","text":"Earlier: Second answer."}],"messages":[{"role":"user","content":"Short."}]}`}
	// The client sending the text with no translation does not make it allowed.
	if miss := xmisc1Dispatched([]proxyRequest{q}, "Translate the text.", []xmiscRequest{{Text: "Short."}}, got, []string{"Earlier: Second answer."}); len(miss) == 0 {
		t.Error("a system block holding an earlier turn's answer: no gap named")
	}
}

// The client's own texts are every instruction-field text of the model
// requests the preflight recorded, trimmed, once each; user texts and bodies
// that are no model request add none.
func TestXmisc1ClientTextsAreThePreflightSystemTexts(t *testing.T) {
	qs := []proxyRequest{
		{Body: `{"system":[{"type":"text","text":" You are a client. "},{"type":"text","text":"Be brief."}],"messages":[{"role":"user","content":"Reply ok."}]}`},
		{Body: `{"system":"You are a client.","messages":[{"role":"developer","content":"Title it."},{"role":"user","content":"Name it."}]}`},
		{Body: `{"system":"Telemetry, not a model request."}`},
		{Body: `not JSON`},
	}
	if got, want := xmisc1ClientTexts(qs), []string{"You are a client.", "Be brief.", "Title it."}; !slices.Equal(got, want) {
		t.Fatalf("client texts = %q, want %q", got, want)
	}
}
