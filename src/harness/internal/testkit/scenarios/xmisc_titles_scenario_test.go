//go:build scenario

package scenarios

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The prompts of DH-E-XMISC-3: one topic, a follow-up that keeps it, two that
// move to an unrelated task, and one after the rename.
const (
	xmisc3Topic    = "Explain briefly how a hash map resolves collisions."
	xmisc3Continue = "thanks, continue"
	xmisc3Rename   = "Renamed by hand"
	xmisc3After    = "Thanks. One more sentence on that, please."
	xmisc3Tries    = 3
	// xmisc3Quiet is how long the log is watched for a title request after
	// the turn that follows the rename.
	xmisc3Quiet = 30 * time.Second
)

var xmisc3Change = [2]string{
	"New, unrelated task: write a shell one-liner that counts the lines of every .go file in a directory tree.",
	"Make that one-liner skip vendor directories.",
}

// TestModelKeepsAFittingTitle: a real model keeps a fitting title and replaces
// one the conversation has outgrown (areas/x-recommendations-misc.md
// DH-E-XMISC-3; DH-D-XMISC-4). Authored in Stage 10.3, executed in Stage 11.6
// (58.17).
//
// Given the built dsh, a fresh home, the signed-in Claude Code route
// (service:model-route-claude-code) and a layer that sets session.title's
// provider to all-prompts, when (1) a prompt about one topic is sent; (2)
// "thanks, continue" is sent; (3) two prompts move to an unrelated task; (4)
// the session is renamed by hand and another prompt is sent, then (1) a
// generated title replaces the fallback; (2) the log holds a second title
// request and an accepted attempt, and no new session/title; (3) a new
// session/title, generated, names another title; (4) no title request follows
// the rename. Every request precedes its attempt and every turn completed:
// title generation runs beside the turn (DH-T-XMISC-7's
// TestTurnDuringAGenerationIsTitledAfterIt proves a turn never waits for it).
// Model judgement varies, so a failed step (2) or (3) is tried three times and
// reported with all three logs.
//
// The session runs on the web host: a hand rename is the session.rename route
// (PUT /sessions/{sid}/title), which no SDK method or headless word offers,
// and a title generated after a turn needs a host that outlives the turn.
//
// Preflight (TEC-3): one tiny completion on the route on a home of its own; a
// failure is "fail (preflight: service:model-route-claude-code: ...)". Cleanup:
// the host stops and scenario.Run deletes the home; the session export is kept
// on failure (xmiscCleanup).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} that registers the route;
// DSH_SCENARIO_XMISC3_LAYER, a web layer over {route}, {model} and {workspace}
// that registers the route, inserts entry title.all-prompts (no shipped profile
// mounts it) and sets session.title's provider to all-prompts.
//
//dsh:scenario DH-E-XMISC-3
func TestModelKeepsAFittingTitle(t *testing.T) {
	scenario.Run(t, "DH-E-XMISC-3", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_XMISC3_LAYER"},
	}, func(s *scenario.S) {
		model := claudeCodeRoute.model(t)
		xmiscModelPreflight(t, s.Bin, model)
		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC3_LAYER", "a web layer mounting title.all-prompts and setting session.title's provider to all-prompts",
			map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace}))
		e := &extHost{t: t, s: s, layer: layer, route: claudeCodeRoute.ID, model: model}
		e.start()
		xmiscCleanup(t, s, e.session)
		x := &xmisc3{e: e}

		// (1) A generated title replaces the fallback.
		evs := x.settled(x.turn(xmisc3Topic))
		titles := xmisc3Titles(t, evs)
		if len(titles) != 1 || titles[0].Source != "generated" || titles[0].RequestSeq == nil {
			t.Fatalf("(1) session/title events %+v, want one generated title", titles)
		}
		current := titles[0].Title

		// (2) A fitting title is kept: one more accepted attempt, no new title.
		var logs []string
		x.retry("(2)", func(try int) (string, bool) {
			before := x.mark()
			evs := x.settled(x.turn(xmisc3Continue))
			reqs, accepted, added := x.since(evs, before)
			for _, a := range added {
				current = a.Title
			}
			log := fmt.Sprintf("try %d: %d requests, %d accepted attempts, new titles %+v", try, reqs, accepted, added)
			logs = append(logs, log)
			return log, reqs >= 1 && accepted >= 1 && len(added) == 0
		})

		// (3) An outgrown title is replaced by a generated one naming another.
		x.retry("(3)", func(try int) (string, bool) {
			before := x.mark()
			x.turn(xmisc3Change[0])
			evs := x.settled(x.turn(xmisc3Change[1]))
			_, _, added := x.since(evs, before)
			ok := false
			for _, a := range added {
				ok = ok || (a.Source == "generated" && !strings.EqualFold(a.Title, current))
				current = a.Title
			}
			log := fmt.Sprintf("try %d: new titles %+v", try, added)
			logs = append(logs, log)
			return log, ok
		})

		// (4) No title request follows a hand rename.
		before := x.mark()
		var renamed struct {
			Title  string `json:"title"`
			Pinned bool   `json:"pinned"`
		}
		if code, body := e.c.call(http.MethodPut, "/sessions/"+url.PathEscape(e.session)+"/title", url.Values{"title": {xmisc3Rename}}, &renamed); code/100 != 2 || !renamed.Pinned {
			t.Fatalf("(4) renaming the session answered %d %+v: %s", code, renamed, body)
		}
		x.turn(xmisc3After)
		// A pinned title is never asked for again, so there is no request to
		// await: the log is polled for one over a quiet interval instead.
		uisetPoll(t, xmisc3Quiet, func() bool {
			evs = storedHistory(t, s, s.Home, e.session)
			reqs, _, _ := x.since(evs, before)
			return reqs > 0
		})
		reqs, _, added := x.since(evs, before)
		if reqs != 0 {
			t.Errorf("(4) %d title requests after the rename, want none", reqs)
		}
		if len(added) != 1 || added[0].Source != "user" || added[0].Title != xmisc3Rename {
			t.Errorf("(4) titles after the rename %+v, want the user's one alone", added)
		}

		// Every request precedes its one attempt; every turn completed.
		xmisc3Ordered(t, evs)
		for _, end := range ofType(evs, "turn/end") {
			var w wireTurnEnd
			decode(t, end, &w)
			if w.Reason.Kind != "completed" {
				t.Errorf("turn/end %d ended %q, want completed", end.Seq, w.Reason.Kind)
			}
		}
		t.Logf("evidence: session %s; %s", e.session, strings.Join(logs, "; "))
	})
}

// xmisc3 drives DH-E-XMISC-3's session on e.
type xmisc3 struct {
	e *extHost
}

// mark is the last seq of the session's log.
func (x *xmisc3) mark() int64 {
	last := int64(-1)
	for _, ev := range storedHistory(x.e.t, x.e.s, x.e.s.Home, x.e.session) {
		last = max(last, ev.Seq)
	}
	return last
}

// turn prompts the session through the web host, waits for that turn's end and
// returns the last seq before the prompt.
func (x *xmisc3) turn(prompt string) int64 {
	t, e := x.e.t, x.e
	t.Helper()
	from := x.mark()
	e.turns++
	form := url.Values{"text": {prompt}, "requestId": {"xmisc3-prompt-" + strconv.Itoa(e.turns)}}
	if code, body := e.c.send(http.MethodPost, "/sessions/"+url.PathEscape(e.session)+"/prompt", form, "application/json"); code/100 != 2 {
		t.Fatalf("prompting the session answered %d: %s", code, body)
	}
	waitUntil(t, 2*extWait, "the turn's end", func() bool {
		for _, ev := range ofType(storedHistory(t, e.s, e.s.Home, e.session), "turn/end") {
			if ev.Seq > from {
				return true
			}
		}
		return false
	})
	return from
}

// settled waits until the log holds a title request after seq from (the title
// service asks after a turn/end) and every request has its attempt, and
// returns the log.
func (x *xmisc3) settled(from int64) []protocol.Event {
	t, e := x.e.t, x.e
	t.Helper()
	var evs []protocol.Event
	waitUntil(t, 5*time.Minute, "a title request after the prompt, settled", func() bool {
		evs = storedHistory(t, e.s, e.s.Home, e.session)
		reqs, atts := ofType(evs, "session/title-request"), ofType(evs, "session/title-attempt")
		return len(reqs) > 0 && reqs[len(reqs)-1].Seq > from && len(atts) >= len(reqs)
	})
	return evs
}

// since counts the title requests and accepted attempts after seq from, and
// returns the session/title events after it.
func (x *xmisc3) since(evs []protocol.Event, from int64) (reqs, accepted int, added []xmisc3Title) {
	t := x.e.t
	for _, ev := range evs {
		if ev.Seq <= from {
			continue
		}
		switch ev.Type {
		case "session/title-request":
			reqs++
		case "session/title-attempt":
			if titleOutcome(t, ev) == "accepted" {
				accepted++
			}
		}
	}
	for _, ti := range xmisc3Titles(t, evs) {
		if ti.seq > from {
			added = append(added, ti)
		}
	}
	return reqs, accepted, added
}

// retry runs step up to xmisc3Tries times until it holds; the log of every try
// is reported when none does.
func (x *xmisc3) retry(name string, step func(try int) (string, bool)) {
	t := x.e.t
	t.Helper()
	var logs []string
	for try := 1; try <= xmisc3Tries; try++ {
		log, ok := step(try)
		if ok {
			return
		}
		logs = append(logs, log)
	}
	t.Fatalf("%s failed %d times:\n%s", name, xmisc3Tries, strings.Join(logs, "\n"))
}

// xmisc3Title is one session/title event of the log.
type xmisc3Title struct {
	seq        int64
	Title      string `json:"title"`
	Source     string `json:"source"`
	RequestSeq *int64 `json:"request_seq"`
}

func xmisc3Titles(t *testing.T, evs []protocol.Event) []xmisc3Title {
	t.Helper()
	var out []xmisc3Title
	for _, ev := range ofType(evs, "session/title") {
		var ti xmisc3Title
		decode(t, ev, &ti)
		ti.seq = ev.Seq
		out = append(out, ti)
	}
	return out
}

// xmisc3Ordered checks that each title request has exactly one attempt, after
// it, and that each generated title cites an accepted attempt's request.
func xmisc3Ordered(t *testing.T, evs []protocol.Event) {
	t.Helper()
	requested := map[int64]bool{}
	ends := ofType(evs, "turn/end")
	for _, ev := range ofType(evs, "session/title-request") {
		requested[ev.Seq] = true
		// A request is filed after the turn/end that made the title due, so
		// that turn ended without waiting for it.
		if len(ends) == 0 || ends[0].Seq > ev.Seq {
			t.Errorf("title request %d precedes every turn/end", ev.Seq)
		}
	}
	settled := map[int64]int{}
	for _, ev := range ofType(evs, "session/title-attempt") {
		var a struct {
			RequestSeq int64 `json:"request_seq"`
		}
		decode(t, ev, &a)
		if !requested[a.RequestSeq] || a.RequestSeq >= ev.Seq {
			t.Errorf("title attempt %d settles request %d, which is not a request before it", ev.Seq, a.RequestSeq)
		}
		settled[a.RequestSeq]++
	}
	for seq := range requested {
		if settled[seq] != 1 {
			t.Errorf("title request %d has %d attempts, want 1", seq, settled[seq])
		}
	}
	for _, ti := range xmisc3Titles(t, evs) {
		if ti.Source == "generated" && (ti.RequestSeq == nil || !requested[*ti.RequestSeq]) {
			t.Errorf("generated title %q at %d cites no title request", ti.Title, ti.seq)
		}
	}
}

// xmiscModelPreflight is TEC-3's preflight for service:model-route-claude-code:
// one tiny completion on a home of its own. A failure is the row's reason and
// ends the scenario.
func xmiscModelPreflight(t *testing.T, bin, model string) {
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
