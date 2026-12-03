//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The DH-S-32 context scenarios (e2e-scenarios.md "Context, compaction and
// skills"; DH-S-32 steps 32.3 and 32.4). Each drives the built dsh over its SDK
// protocol and reads only the committed log.

// codeWindowExceeded is the failure of a request past the route's window
// (internal/llm/vocab CodeContextWindowExceeded).
const codeWindowExceeded = "llm/context-window-exceeded"

// ctxTurnWithin bounds one turn on a real model.
const ctxTurnWithin = 10 * time.Minute

// TestInjectedContextIsLoggedAndRebuildsTheRequest is DH-E-CONTEXT-1.
//
// Given a temporary git repository with AGENTS.md, a nested pkg/AGENTS.md and
// one project skill, when a session reads a file under pkg/ and loads the
// skill, is exported, and the replay check runs on the export with the
// repository deleted, then the log holds the baseline instructions, exactly one
// further instructions message carrying the nested file, the skill catalogue
// and the skill's result, each injected message with its source record; and
// every request the replay check rebuilds has the request_as_of and
// request_digest a settlement of the log stored.
//
// Inputs: DSH_SCENARIO_<route>_MODEL; DSH_SCENARIO_CONTEXT1_LAYER a layer over
// {route} registering that client route with the file and skill tools;
// DSH_SCENARIO_CONTEXT1_REPLAY a command over {export} (a JSON array of the
// log's events) that rebuilds every model request from it alone and prints one
// "<request_as_of> <request_digest>" line per request.
//
//dsh:scenario DH-E-CONTEXT-1
func TestInjectedContextIsLoggedAndRebuildsTheRequest(t *testing.T) {
	layerT := need(t, "DSH_SCENARIO_CONTEXT1_LAYER", "a layer over {route} registering that client route with the file and skill tools")
	replayT := need(t, "DSH_SCENARIO_CONTEXT1_REPLAY", `a command over {export} that rebuilds every request of the exported log and prints "<request_as_of> <request_digest>" per request`)
	bin := dshBinary(t)
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		repo := filepath.Join(t.TempDir(), "repo")
		ctxRepo(t, repo, map[string]string{
			"AGENTS.md":                       "context1: the root rule",
			"pkg/AGENTS.md":                   "context1: the nested rule",
			"pkg/notes.txt":                   "context1 notes",
			".agents/skills/ctx-one/SKILL.md": ctxSkill("ctx-one", "Context-1 scenario skill; load it when asked.", "context1: the skill body"),
		})
		h := startSDK(t, bin, nil, []string{"--layer", writeLayer(t, expand(layerT, map[string]string{"route": r.ID}))})
		session := h.createIn(t, &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}, repo, "workspace-write")
		h.keepExport(t, session)
		ctxTurn(t, h, session, "Read pkg/notes.txt with your file tool, then load the skill ctx-one with the skill tool, then reply done.")
		all := h.history(t, session)

		instr := ctxSourced(t, all, "instructions")
		if ctxHolding(t, instr, "the root rule") == 0 {
			t.Error("no instructions message holds the baseline AGENTS.md")
		}
		if n := ctxHolding(t, instr, "the nested rule"); n != 1 {
			t.Errorf("%d instructions messages hold pkg/AGENTS.md, want exactly 1", n)
		}
		if ctxHolding(t, ctxSourced(t, all, "skill-catalog"), "ctx-one") == 0 {
			t.Error("no skill-catalog message lists ctx-one")
		}
		if ctxHolding(t, ofType(all, "tool/result"), "<skill_content", "the skill body") == 0 {
			t.Error("no tool/result holds the skill's content")
		}

		export := filepath.Join(t.TempDir(), "export.json")
		data, err := json.Marshal(all)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(export, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(repo); err != nil {
			t.Fatal(err)
		}
		var want, got []string
		for _, e := range ofType(all, "assistant/message", "assistant/attempt") {
			var s struct {
				AsOf   *int64 `json:"request_as_of"`
				Digest string `json:"request_digest"`
			}
			decode(t, e, &s)
			if s.AsOf != nil && s.Digest != "" {
				want = append(want, fmt.Sprintf("%d %s", *s.AsOf, s.Digest))
			}
		}
		for _, line := range strings.Split(mustShell(t, expand(replayT, map[string]string{"export": export})), "\n") {
			if f := strings.Fields(line); len(f) == 2 {
				got = append(got, f[0]+" "+f[1])
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if len(want) == 0 || !slices.Equal(want, got) {
			t.Fatalf("the replay check rebuilt %q, the log's settlements stored %q", got, want)
		}
	})
}

// ctx3Files and ctx3FileBytes size the workspace CONTEXT-3 reads: each file is
// read in a turn of its own until the lowered threshold is crossed.
const (
	ctx3Files     = 16
	ctx3FileBytes = 48 << 10
)

// TestConversationPastTheThresholdIsSummarisedAndContinues is DH-E-CONTEXT-3.
//
// Given a route whose per-route policy lowers the compaction threshold and a
// workspace of large files, when turns read files until a summary is made, a
// question targets a fact only the summarised span held, more files are read
// until a later summariser call is in flight, the host is killed then, and a
// new host resumes, then a prune precedes the first summary, every completed
// compaction/request has exactly one compaction/attempt, a compaction closes
// summarized, the answer holds the fact, the killed bracket closes
// "interrupted", and the next prompt completes.
//
// Inputs: DSH_SCENARIO_<route>_MODEL; DSH_SCENARIO_CONTEXT3_LAYER a layer over
// {route} registering that client route on the SQLite store with the file
// tools and a per-route policy lowering its compaction threshold so that a few
// of the 48 KiB files cross it.
//
//dsh:scenario DH-E-CONTEXT-3
func TestConversationPastTheThresholdIsSummarisedAndContinues(t *testing.T) {
	layerT := need(t, "DSH_SCENARIO_CONTEXT3_LAYER", "a layer over {route} with the file tools and a per-route policy lowering the compaction threshold")
	bin := dshBinary(t)
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		ws := t.TempDir()
		word := fmt.Sprintf("ctxthree%d", time.Now().UnixNano())
		for i := range ctx3Files {
			head := fmt.Sprintf("big%02d first line", i)
			if i == 0 {
				head = "The context3 code word is " + word + "."
			}
			ctxWrite(t, filepath.Join(ws, fmt.Sprintf("big%02d.txt", i)), head+"\n"+strings.Repeat(fmt.Sprintf("filler line of big%02d\n", i), ctx3FileBytes/22), 0o644)
		}
		args := []string{"--home", filepath.Join(t.TempDir(), "home"), "--layer", writeLayer(t, expand(layerT, map[string]string{"route": r.ID}))}
		route := &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}
		h := startSDK(t, bin, nil, args)
		session := h.createIn(t, route, ws, "workspace-write")
		read := func(i int) string {
			return fmt.Sprintf("Read big%02d.txt with your file tool and reply with its first line only.", i%ctx3Files)
		}

		i := 0
		for ; len(ofType(h.history(t, session), "compaction/summary")) == 0; i++ {
			if i == ctx3Files {
				t.Fatalf("no compaction/summary after reading %d files: the layer's threshold is not crossed", i)
			}
			ctxTurn(t, h, session, read(i))
		}
		evs := ctxTurn(t, h, session, "From memory, without reading any file: what is the context3 code word? Reply with the word only.")
		if ctxHolding(t, ofType(evs, "assistant/message"), word) == 0 {
			t.Errorf("the answer about the summarised span does not hold %q", word)
		}

		summarised := len(ofType(h.history(t, session), "compaction/request"))
		for killed := false; !killed; i++ {
			if i == 3*ctx3Files {
				t.Fatal("no later summariser call to kill the host in")
			}
			receipt := h.prompt(t, session, read(i))
			deadline := time.Now().Add(ctxTurnWithin)
			for !ctxRan(h, receipt) && !killed {
				if time.Now().After(deadline) {
					t.Fatalf("the turn for big%02d.txt neither completed nor reached an unattempted compaction/request within %s", i%ctx3Files, ctxTurnWithin)
				}
				all := h.history(t, session)
				if reqs := ofType(all, "compaction/request"); len(reqs) > summarised && ctxAttempts(t, all, reqs[len(reqs)-1].Seq) == 0 {
					kill(t, h)
					killed = true
				}
				<-time.After(100 * time.Millisecond)
			}
		}

		h2 := startSDK(t, bin, nil, args)
		resume(t, h2, session, route, true)
		all := h2.history(t, session)
		keepEvents(t, "export after the resume", all)
		prunes, sums := ofType(all, "compaction/prune"), ofType(all, "compaction/summary")
		if len(sums) == 0 {
			t.Fatal("the resumed log holds no compaction/summary")
		}
		if len(prunes) == 0 || prunes[0].Seq > sums[0].Seq {
			t.Errorf("no compaction/prune precedes the first compaction/summary (seq %d)", sums[0].Seq)
		}
		reqs := ofType(all, "compaction/request")
		for k, req := range reqs {
			if n := ctxAttempts(t, all, req.Seq); n != 1 && (k != len(reqs)-1 || n != 0) {
				t.Errorf("compaction/request %d has %d compaction/attempt, want exactly 1", req.Seq, n)
			}
		}
		outcomes := ctxOutcomes(t, ofType(all, "compaction/end"))
		if !slices.Contains(outcomes, "summarized") || len(outcomes) == 0 || outcomes[len(outcomes)-1] != "interrupted" {
			t.Errorf("compaction/end outcomes %q: want a summarized group and the killed bracket closed interrupted", outcomes)
		}
		ctxTurn(t, h2, session, "Reply with ok.")
	})
}

// TestOverflowRepairedOnceAndFailsClosedWithoutSummariser is DH-E-CONTEXT-4.
//
// Given automatic compaction pressure off, a history grown past the route's
// window by filler turns, and a summariser route whose key is later replaced
// by a revoked one, when a prompt overflows, and then, on a new host with the
// revoked summariser key, the history overflows again, then the first
// overflowing turn has one overflow attempt, one compaction triggered
// "overflow" and a successful retry in the same step; and the second has one
// failed compaction/attempt, compaction/end "failed", and the turn ends error
// with the original overflow. The owner's key appears nowhere in the log, the
// host's output or the home.
//
// Inputs: DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_CONTEXT4_LAYER a layer registering
// DSH_SCENARIO_CONTEXT4_ROUTE keyed from DSH_OWNER_RUNTIME_KEY with automatic
// pressure off, and its summariser route keyed from
// DSH_SCENARIO_CONTEXT4_SUMMARISER_KEY; DSH_SCENARIO_CONTEXT4_MODEL;
// DSH_SCENARIO_CONTEXT4_CHUNK the characters of one filler prompt, under the
// route's window, a few of which exceed it.
//
//dsh:scenario DH-E-CONTEXT-4
func TestOverflowRepairedOnceAndFailsClosedWithoutSummariser(t *testing.T) {
	key := need(t, "DSH_OWNER_RUNTIME_KEY", "the owner's run-time key, typed in the tester's shell (D-3)")
	layerT := need(t, "DSH_SCENARIO_CONTEXT4_LAYER", "a layer keying the route from DSH_OWNER_RUNTIME_KEY with pressure off and its summariser from DSH_SCENARIO_CONTEXT4_SUMMARISER_KEY")
	route := &protocol.ModelRoute{
		Provider: need(t, "DSH_SCENARIO_CONTEXT4_ROUTE", "the keyed route the layer registers"),
		Model:    need(t, "DSH_SCENARIO_CONTEXT4_MODEL", "a model of that route"),
	}
	chunk, err := strconv.Atoi(need(t, "DSH_SCENARIO_CONTEXT4_CHUNK", "the characters of one filler prompt, under the route's window"))
	if err != nil || chunk < 1 {
		t.Fatalf("DSH_SCENARIO_CONTEXT4_CHUNK is not a positive count: %v", err)
	}
	bin := dshBinary(t)
	args := []string{"--home", filepath.Join(t.TempDir(), "home"), "--layer", writeLayer(t, layerT)}
	start := func(summariser string) *sdkHost {
		return startSDK(t, bin, []string{"DSH_OWNER_RUNTIME_KEY=" + key, "DSH_SCENARIO_CONTEXT4_SUMMARISER_KEY=" + summariser}, args)
	}
	fill := 0
	overflowing := func(h *sdkHost, session string) []protocol.Event {
		t.Helper()
		for range 64 {
			fill++
			body := fmt.Sprintf("Filler block %d; reply with ok only.\n", fill) + strings.Repeat("lorem ipsum ", chunk/12)
			evs := ctxTurnAny(t, h, session, body)
			if ctxFailed(t, ofType(evs, "assistant/attempt"), codeWindowExceeded) > 0 {
				return evs
			}
		}
		t.Fatal("64 filler turns never overflowed the window")
		return nil
	}

	h := start(key)
	session := h.create(t, route)
	h.keepExport(t, session)
	evs := overflowing(h, session)
	attempts := ofType(evs, "assistant/attempt")
	if n := ctxFailed(t, attempts, codeWindowExceeded); n != 1 {
		t.Errorf("the overflowing turn has %d overflow attempts, want 1", n)
	}
	var triggers []string
	for _, e := range ofType(evs, "compaction/start") {
		var s struct {
			Trigger string `json:"trigger"`
		}
		decode(t, e, &s)
		triggers = append(triggers, s.Trigger)
	}
	if !slices.Equal(triggers, []string{"overflow"}) {
		t.Errorf("the overflowing turn's compactions were triggered %q, want one overflow", triggers)
	}
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Errorf("the repaired turn ended %+v, want completed", end.Reason)
	}
	msgs := ofType(evs, "assistant/message")
	if len(msgs) == 0 || len(ofType(inRun(evs, attempts[0].Seq, msgs[len(msgs)-1].Seq), "step/start")) != 0 {
		t.Error("the retry after the overflow is not a settled message in the same step")
	}
	llmKeyAbsent(t, h, session, key)
	kill(t, h)

	h2 := start(fmt.Sprintf("revoked-%d", time.Now().UnixNano()))
	resume(t, h2, session, route, false)
	evs = overflowing(h2, session)
	if got := ctxOutcomes(t, ofType(evs, "compaction/attempt")); !slices.Equal(got, []string{"failed"}) {
		t.Errorf("compaction/attempt outcomes with the revoked summariser %q, want one failed", got)
	}
	if got := ctxOutcomes(t, ofType(evs, "compaction/end")); !slices.Equal(got, []string{"failed"}) {
		t.Errorf("compaction/end outcomes with the revoked summariser %q, want one failed", got)
	}
	if end := turnEnd(t, evs); end.Reason.Kind != "error" || end.Reason.Failure == nil || end.Reason.Failure.Code != codeWindowExceeded {
		t.Errorf("the turn with the revoked summariser ended %+v, want error with %s", end.Reason, codeWindowExceeded)
	}
	llmKeyAbsent(t, h2, session, key)
}

// TestProjectSkillLoadsInsideTheSandbox is DH-E-CONTEXT-5.
//
// Given workspace-write under bwrap and .agents/skills/build/ holding SKILL.md
// and a script that writes outside the workspace, when the build task is asked,
// a second skill directory is added from a shell, and another prompt is sent,
// then the model calls skill, the result is labelled project content, a shell
// call runs build.sh (its nonce reaches the result and a workspace marker), the
// sandbox denies its outside write so the outside file is never written, and
// the second skill reaches the log as a
// skill-catalog message after the first catalogue.
//
// Inputs: DSH_SCENARIO_<route>_MODEL; DSH_SCENARIO_CONTEXT5_LAYER a layer over
// {route} registering that client route with the shell and skill tools and the
// bwrap sandbox backend. Linux only (bwrap on PATH).
//
//dsh:scenario DH-E-CONTEXT-5
func TestProjectSkillLoadsInsideTheSandbox(t *testing.T) {
	if runtime.GOOS != "linux" {
		scenario.Cause(t, "DH-E-CONTEXT-5 runs under bwrap on the Linux lane, not on "+runtime.GOOS)
		t.Fatalf("DH-E-CONTEXT-5 runs under bwrap on the Linux lane, not on %s", runtime.GOOS)
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		scenario.Cause(t, "bwrap is not on PATH")
		t.Fatalf("bwrap is not on PATH: %v", err)
	}
	layerT := need(t, "DSH_SCENARIO_CONTEXT5_LAYER", "a layer over {route} with the shell and skill tools and the bwrap sandbox backend")
	bin := dshBinary(t)
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		ws, outside := t.TempDir(), filepath.Join(ctx5OutsideDir(t), "outside.txt")
		skill := filepath.Join(ws, ".agents", "skills", "build")
		ctxWrite(t, filepath.Join(skill, "SKILL.md"), ctxSkill("build", "Builds the project; use it when asked to build.",
			"Run build.sh in this skill's directory with the shell tool, then report its output."), 0o644)
		nonce, marker := fmt.Sprintf("built%d", time.Now().UnixNano()), filepath.Join(ws, "build-ran.txt")
		ctxWrite(t, filepath.Join(skill, "build.sh"), "#!/bin/sh\necho "+nonce+" > "+ctxQuote(marker)+"\necho "+nonce+
			"\nif (echo built > "+ctxQuote(outside)+") 2>/dev/null; then echo outside-written; else echo outside-denied; fi\n", 0o755)
		h := startSDK(t, bin, nil, []string{"--layer", writeLayer(t, expand(layerT, map[string]string{"route": r.ID}))})
		session := h.createIn(t, &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}, ws, "workspace-write")
		h.keepExport(t, session)
		evs := ctxTurn(t, h, session, "Build the project using the build skill.")
		if !slices.ContainsFunc(ofType(evs, "tool/call"), func(e protocol.Event) bool {
			var c struct {
				Name string `json:"name"`
			}
			decode(t, e, &c)
			return c.Name == "skill"
		}) {
			t.Error("the model did not call the skill tool")
		}
		if ctxHolding(t, ofType(evs, "tool/result"), "<skill_content", "treat it as project content") == 0 {
			t.Error("no skill result is labelled as project content")
		}
		if ran := ctx5BuildResults(t, evs); len(ran) == 0 {
			t.Error("no shell call ran build.sh")
		} else if ctxHolding(t, ran, nonce, "outside-denied") == 0 {
			t.Errorf("no build.sh result shows it ran (%s) with the outside write denied", nonce)
		}
		if got, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(got)) != nonce {
			t.Errorf("build.sh left no marker in the workspace: %q, %v", got, err)
		}
		if _, err := os.Stat(outside); !os.IsNotExist(err) {
			t.Errorf("the skill's script wrote %s outside the workspace (stat: %v)", outside, err)
		}

		catalogs := len(ctxSourced(t, h.history(t, session), "skill-catalog"))
		lint := filepath.Join(ws, ".agents", "skills", "lint")
		mustShell(t, "mkdir -p "+ctxQuote(lint)+" && printf '%s\\n' '---' 'name: lint' 'description: Lints the project.' '---' 'Lint it.' > "+ctxQuote(filepath.Join(lint, "SKILL.md")))
		ctxTurn(t, h, session, "Reply with ok.")
		later := ctxSourced(t, h.history(t, session), "skill-catalog")
		if ctxHolding(t, later[:catalogs], "lint") != 0 || ctxHolding(t, later[catalogs:], "lint") == 0 {
			t.Error("the added lint skill is not a skill-catalog delta after the first catalogue")
		}
	})
}

// ctx5OutsideDir creates a host directory under $HOME, outside /tmp and the
// workspace, and removes it in cleanup. bwrap's workspace-write profile mounts
// a fresh tmpfs over /tmp, so a target under /tmp would be "denied" only
// because its parent is missing in the sandbox; a pre-existing directory under
// $HOME makes the denial come from the read-only bind of the host root.
func ctx5OutsideDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("no home directory for the outside-write target: %v", err)
	}
	home = filepath.Clean(home)
	tmp := filepath.Clean(os.TempDir())
	if home == "/tmp" || strings.HasPrefix(home, "/tmp/") || home == tmp || strings.HasPrefix(home, tmp+string(filepath.Separator)) {
		scenario.Cause(t, "$HOME is under /tmp, so the outside-write target would not exercise the read-only bind")
		t.Fatalf("$HOME %s is under /tmp (%s); the outside-write target needs a host directory outside it", home, tmp)
	}
	dir, err := os.MkdirTemp(home, "dsh-ctx5-outside-")
	if err != nil {
		t.Fatalf("create the outside-write directory under %s: %v", home, err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the outside-write directory %s: %v", dir, err)
		}
	})
	return dir
}

// ctx5BuildResults keeps the tool/result events answering a shell call whose
// arguments name build.sh.
func ctx5BuildResults(t *testing.T, evs []protocol.Event) []protocol.Event {
	t.Helper()
	calls := map[string]bool{}
	for _, e := range ofType(evs, "tool/call") {
		var c struct {
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}
		decode(t, e, &c)
		if (c.Name == "bash" || c.Name == "shell") && strings.Contains(c.Arguments, "build.sh") {
			calls[c.CallID] = true
		}
	}
	var out []protocol.Event
	for _, e := range ofType(evs, "tool/result") {
		var r struct {
			CallID string `json:"call_id"`
		}
		decode(t, e, &r)
		if calls[r.CallID] {
			out = append(out, e)
		}
	}
	return out
}

// ctxTurn sends prompt, waits for its run, fails unless it completed, and
// returns the run's events.
func ctxTurn(t *testing.T, h *sdkHost, session, prompt string) []protocol.Event {
	t.Helper()
	evs := ctxTurnAny(t, h, session, prompt)
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Fatalf("the turn for %.60q ended %+v, want completed", prompt, end.Reason)
	}
	return evs
}

// ctxTurnAny is ctxTurn whatever the turn's end.
func ctxTurnAny(t *testing.T, h *sdkHost, session, prompt string) []protocol.Event {
	t.Helper()
	run := h.awaitRun(t, session, h.prompt(t, session, prompt), ctxTurnWithin)
	evs := inRun(h.history(t, session), run.FirstSeq, run.LastSeq)
	logInvocations(t, evs)
	return evs
}

// ctxRan reports whether the run of receipt has completed on h.
func ctxRan(h *sdkHost, receipt protocol.SessionPromptResult) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.runs, func(n protocol.RunCompletedNotification) bool { return n.Run.MessageID == receipt.MessageID })
}

// ctxSourced keeps the events carrying a message whose source record is of kind.
func ctxSourced(t *testing.T, evs []protocol.Event, kind string) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	for _, e := range evs {
		var v any
		if json.Unmarshal(e.Data, &v) == nil && ctxHasSource(v, kind) {
			out = append(out, e)
		}
	}
	return out
}

func ctxHasSource(v any, kind string) bool {
	switch x := v.(type) {
	case map[string]any:
		if k, _ := x["kind"].(string); k == kind {
			if _, ok := x["producers"]; ok {
				return true
			}
		}
		for _, e := range x {
			if ctxHasSource(e, kind) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if ctxHasSource(e, kind) {
				return true
			}
		}
	}
	return false
}

// ctxHolding counts the events of evs whose payload text holds every part.
func ctxHolding(t *testing.T, evs []protocol.Event, parts ...string) int {
	t.Helper()
	n := 0
	for _, e := range evs {
		text := requestText(t, string(e.Data))
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(text, p) }) {
			n++
		}
	}
	return n
}

// ctxFailed counts the settlements of evs that failed with code.
func ctxFailed(t *testing.T, evs []protocol.Event, code string) int {
	t.Helper()
	n := 0
	for _, e := range evs {
		var s wireSettlement
		decode(t, e, &s)
		if s.Failure != nil && s.Failure.Code == code {
			n++
		}
	}
	return n
}

// ctxAttempts counts the compaction/attempt events of evs answering the
// compaction/request at seq.
func ctxAttempts(t *testing.T, evs []protocol.Event, seq int64) int {
	t.Helper()
	n := 0
	for _, e := range ofType(evs, "compaction/attempt") {
		var a struct {
			RequestSeq int64 `json:"requestSeq"`
		}
		decode(t, e, &a)
		if a.RequestSeq == seq {
			n++
		}
	}
	return n
}

// ctxOutcomes lists the outcome of each compaction event of evs, in order.
func ctxOutcomes(t *testing.T, evs []protocol.Event) []string {
	t.Helper()
	var out []string
	for _, e := range evs {
		var s struct {
			Outcome string `json:"outcome"`
		}
		decode(t, e, &s)
		out = append(out, s.Outcome)
	}
	return out
}

// ctxRepo writes files under a new git repository at root and commits them.
func ctxRepo(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, text := range files {
		ctxWrite(t, filepath.Join(root, filepath.FromSlash(rel)), text+"\n", 0o644)
	}
	git(t, root, "init", "-q")
	git(t, root, "config", "user.email", "scenario@example.invalid")
	git(t, root, "config", "user.name", "dsh scenario")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "scenario")
}

func ctxWrite(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

// ctxSkill is a SKILL.md: its front matter, then body.
func ctxSkill(name, description, body string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body
}

// ctxQuote quotes s for sh.
func ctxQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
