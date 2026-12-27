package subagent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/codexstandin"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// codexRunner is the codex provider in mode over the Codex stand-in playing
// s, which records into a file of t's.
func codexRunner(t *testing.T, s *codexstandin.Script, mode codex.Mode) *codex.Runner {
	t.Helper()
	return codexRunnerUnder(t, s, mode, subprocesstest.Launch)
}

// codexRunnerUnder is codexRunner with every start planned as launch.
func codexRunnerUnder(t *testing.T, s *codexstandin.Script, mode codex.Mode, launch sandbox.Launch) *codex.Runner {
	t.Helper()
	s.Record = filepath.Join(t.TempDir(), "codex.json")
	exe, env := codexstandin.Command(t, *s)
	return must(codex.New(codex.Options{
		Config: codex.Config{Command: exe, Env: []string{env}, Mode: mode},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return launch, nil
		},
	}))
}

// DH-D-SUBAGENT-8, scenario "Codex usage settled into the parent": the
// stand-in reports 120 tokens in and 40 out; subagent/settled carries them
// and the root's token total rises by 160. The child ran in one unsaved
// thread of mode never, with the five-call client's handshake.
func TestCodexUsageSettlesIntoTheParent(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := codexstandin.Script{Answer: "done", Usage: &codexstandin.Usage{Input: 120, Output: 40}}
	r := codexRunner(t, &s, "")
	if before := e.ledgerOf("lead").Usage(); before.Total != 0 {
		t.Fatalf("usage before the child = %+v", before)
	}
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, r
	res := settled(t, must(e.rt.Start(c, spec)))
	want := vocab.Usage{Input: 120, Output: 40, Total: 160}
	if res.Stop != subagent.StopCompleted || res.Output != "done" || res.Usage == nil || *res.Usage != want {
		t.Fatalf("result %+v (usage %+v)", res, res.Usage)
	}
	l := e.ledgerOf("lead")
	if run := l.Runs[0]; run.Provider != "codex" || run.Usage == nil || *run.Usage != want {
		t.Fatalf("settled run %+v", run)
	}
	if got := l.Usage(); got.Total != 160 || got.Input != 120 || got.Output != 40 {
		t.Fatalf("the root's usage rose to %+v, want 160", got)
	}
	// The parent's own totals, which had no model call: the token meter's
	// billed usage and the statistics strip count the settlement once.
	if views.SubagentSettled != subagent.SettledType.Name() {
		t.Fatalf("the folds read %q, the settlement is %q", views.SubagentSettled, subagent.SettledType.Name())
	}
	if u := foldOf(e, "lead", meter.UsageView()); meter.Total(u.Billed) != 160 || u.Delegated != want || u.Attempts != 0 {
		t.Fatalf("the parent's token usage %+v, want 160 delegated", u)
	}
	if st := foldOf(e, "lead", views.StatsView()); st.Usage.Total != 160 || meter.Total(st.Usage) != 160 || st.Delegated == nil || *st.Delegated != want {
		t.Fatalf("the parent's statistics %+v, want 160 delegated", st)
	}
	rec := codexstandin.Read(t, s)
	if !slices.Equal(rec.Methods, []string{"initialize", "initialized", "thread/start", "turn/start"}) || rec.Prompt != spec.Prompt {
		t.Fatalf("the stand-in saw %+v", rec)
	}
	ts := string(rec.ThreadStart)
	if !strings.Contains(ts, `"ephemeral":true`) || !strings.Contains(ts, `"approvalPolicy":"never"`) || strings.Contains(ts, `"model"`) {
		t.Fatalf("thread/start %s", ts)
	}
}

// DH-D-SUBAGENT-8, scenario "Codex approval reaches the person": in the ask
// mode the stand-in's request to run a command reaches the root's answerer
// once; a denial reaches the stand-in, which runs nothing, and an allow runs
// the command. Mode never asks nobody and declines.
func TestCodexApprovalReachesThePerson(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     codex.Mode
		outcome  human.Outcome
		asked    int
		decision string
		ran      bool
	}{
		{"ask-denied", codex.ModeAsk, human.OutcomeDenied, 1, "decline", false},
		{"ask-allowed", codex.ModeAsk, human.OutcomeAllowedOnce, 1, "accept", true},
		{"never", "", human.OutcomeAllowedOnce, 0, "decline", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			hr := human.New()
			e.with(subagent.Config{}, subagent.WithInteractions(hr))
			lead := e.rootAgent("lead")
			ans := &approver{reg: hr, outcome: tc.outcome, seen: make(chan human.Item, 4)}
			must(hr.RegisterAnswerer(e.root, "ui", ans))
			must(hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))
			_, c := e.component("C")
			s := codexstandin.Script{Answer: "done", Command: "make clean"}
			r := codexRunner(t, &s, tc.mode)
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, r
			res := settled(t, must(e.rt.Start(c, spec)))
			// DH-T-CODEX-4: a refusal leaves the one fixed permission line.
			want := "done"
			if tc.decision == "decline" {
				want += "\n\n" + codex.DeniedLine
			}
			if res.Stop != subagent.StopCompleted || res.Output != want {
				t.Fatalf("result %+v, want completed %q", res, want)
			}
			if len(ans.seen) != tc.asked {
				t.Fatalf("the person was asked %d times, want %d", len(ans.seen), tc.asked)
			}
			if tc.asked == 1 {
				it := <-ans.seen
				p, _ := it.Payload.(approval.Prompt)
				if it.Kind != human.KindApproval || it.Session != "x" || p.Display != "make clean" || p.Origin != "codex" {
					t.Fatalf("asked %+v", it)
				}
			}
			rec := codexstandin.Read(t, s)
			if rec.Decision != tc.decision || (len(rec.Ran) > 0) != tc.ran {
				t.Fatalf("the stand-in got decision %q and ran %q", rec.Decision, rec.Ran)
			}
		})
	}
}

// DH-LIB-CODEX-R5, DH-T-CODEX-4 and DH-T-SUBAGENT-23 for
// item/permissions/requestApproval: the answer always has Codex 0.153.4's
// shape (a profile and a scope). Mode never, or a denial in the ask mode,
// grants the empty profile for the turn and leaves the fixed line; the ask
// mode's allow grants the profile Codex asked for, for the turn once or for
// the session.
func TestCodexPermissionsRequest(t *testing.T) {
	const path = "/work/out"
	for _, tc := range []struct {
		name    string
		mode    codex.Mode
		outcome human.Outcome
		asked   int
		scope   string
		granted []string
	}{
		{"ask-denied", codex.ModeAsk, human.OutcomeDenied, 1, "turn", nil},
		{"ask-once", codex.ModeAsk, human.OutcomeAllowedOnce, 1, "turn", []string{path}},
		{"ask-session", codex.ModeAsk, human.OutcomeAllowedSession, 1, "session", []string{path}},
		{"never", "", human.OutcomeAllowedOnce, 0, "turn", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			hr := human.New()
			e.with(subagent.Config{}, subagent.WithInteractions(hr))
			lead := e.rootAgent("lead")
			ans := &approver{reg: hr, outcome: tc.outcome, seen: make(chan human.Item, 4)}
			must(hr.RegisterAnswerer(e.root, "ui", ans))
			must(hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))
			_, c := e.component("C")
			s := codexstandin.Script{Answer: "done", Permissions: path}
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, codexRunner(t, &s, tc.mode)
			res := settled(t, must(e.rt.Start(c, spec)))
			want := "done"
			if tc.granted == nil {
				want += "\n\n" + codex.DeniedLine
			}
			if res.Stop != subagent.StopCompleted || res.Output != want {
				t.Fatalf("result %+v, want completed %q", res, want)
			}
			if len(ans.seen) != tc.asked {
				t.Fatalf("the person was asked %d times, want %d", len(ans.seen), tc.asked)
			}
			if tc.asked == 1 {
				it := <-ans.seen
				p, _ := it.Payload.(approval.Prompt)
				if it.Kind != human.KindApproval || it.Session != "x" || p.Origin != "codex" || p.Call != "perm-1" || !strings.Contains(p.Display, path) {
					t.Fatalf("asked %+v", it)
				}
			}
			rec := codexstandin.Read(t, s)
			if rec.Malformed || rec.Scope != tc.scope || !slices.Equal(rec.Granted, tc.granted) {
				t.Fatalf("the stand-in got malformed %v, scope %q, granted %q; want scope %q, granted %q", rec.Malformed, rec.Scope, rec.Granted, tc.scope, tc.granted)
			}
		})
	}
}

// DH-LIB-CODEX-R4 and DH-T-CODEX-2: only this conversation's turn counts.
// Requests naming another thread, another turn or none are refused by the
// table without asking anybody and leave no permission line; notifications
// naming another thread, another turn or none change neither the answer, the
// usage nor the turn's end.
func TestCodexIgnoresOtherConversations(t *testing.T) {
	e := newEnv(t)
	hr := human.New()
	e.with(subagent.Config{}, subagent.WithInteractions(hr))
	lead := e.rootAgent("lead")
	ans := &approver{reg: hr, outcome: human.OutcomeAllowedOnce, seen: make(chan human.Item, 8)}
	must(hr.RegisterAnswerer(e.root, "ui", ans))
	must(hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))
	_, c := e.component("C")
	s := codexstandin.Script{Answer: "done", Command: "make clean", Stray: true, Usage: &codexstandin.Usage{Input: 120, Output: 40}}
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, codexRunner(t, &s, codex.ModeAsk)
	res := settled(t, must(e.rt.Start(c, spec)))
	want := vocab.Usage{Input: 120, Output: 40, Total: 160}
	if res.Stop != subagent.StopCompleted || res.Output != "done" || res.Usage == nil || *res.Usage != want {
		t.Fatalf("result %+v (usage %+v), want completed %q with %+v", res, res.Usage, "done", want)
	}
	if len(ans.seen) != 1 {
		t.Fatalf("the person was asked %d times, want 1 (this turn's command only)", len(ans.seen))
	}
	if p, _ := (<-ans.seen).Payload.(approval.Prompt); p.Display != "make clean" {
		t.Fatalf("the person was asked about %q", p.Display)
	}
	rec := codexstandin.Read(t, s)
	refusals := []string{`{"decision":"decline"}`, `{"decision":"decline"}`, `{"decision":"decline"}`, `{"permissions":{},"scope":"turn"}`}
	if !slices.Equal(rec.Stray, refusals) || rec.Decision != "accept" || !slices.Equal(rec.Ran, []string{"make clean"}) {
		t.Fatalf("the stand-in got stray answers %q, decision %q, ran %q", rec.Stray, rec.Decision, rec.Ran)
	}
}

// DH-LIB-CODEX-R8: a stopped Codex child is sent turn/interrupt, settles
// aborted, and leaves no process.
func TestCodexChildStopInterruptsTheTurn(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := codexstandin.Script{Sleep: true}
	r := codexRunner(t, &s, "")
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, r
	act := must(e.rt.Start(c, spec))
	wctx, done := context.WithTimeout(t.Context(), 20*time.Second)
	defer done()
	procwait.Until(wctx, t, func() bool { return slices.Contains(codexstandin.Read(t, s).Methods, "turn/start") })
	must(0, e.rt.Interrupt(lead, "x"))
	res := settled(t, act)
	if res.Stop != subagent.StopAborted || res.Diagnostic != "stopped: parent" || res.Cleanup != subagent.CleanupOK {
		t.Fatalf("result %+v", res)
	}
	rec := codexstandin.Read(t, s)
	if !rec.Interrupted {
		t.Fatalf("the stand-in was not interrupted: %+v", rec)
	}
	procwait.Until(wctx, t, func() bool { return subprocesstest.Exited(rec.Pid) })
}

// DH-LIB-CODEX-R2 and R3, DH-E-SUBAGENT-5 locally: a missing or too old
// Codex is subagent/unavailable before any task text is sent, and a turn
// that fails or names an unknown phase settles StopError.
func TestCodexChildRefusals(t *testing.T) {
	t.Run("too old", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		s := codexstandin.Script{Version: "codex-cli 0.120.0"}
		spec := e.childOf("x", lead)
		spec.Model, spec.Runner = nil, codexRunner(t, &s, "")
		if _, err := e.rt.Start(c, spec); !errors.Is(err, subagent.ErrUnavailable) {
			t.Fatalf("start of an old Codex = %v, want %s", err, subagent.CodeUnavailable)
		}
		if rec := codexstandin.Read(t, s); rec.Pid != 0 {
			t.Fatalf("the app-server was started: %+v", rec)
		}
	})
	t.Run("missing", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		r := must(codex.New(codex.Options{Config: codex.Config{Command: filepath.Join(t.TempDir(), "codex")},
			Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
				return subprocesstest.Launch, nil
			}}))
		spec := e.childOf("x", lead)
		spec.Model, spec.Runner = nil, r
		if _, err := e.rt.Start(c, spec); !errors.Is(err, subagent.ErrUnavailable) {
			t.Fatalf("start of a missing Codex = %v, want %s", err, subagent.CodeUnavailable)
		}
	})
	for _, tc := range []struct {
		name string
		s    codexstandin.Script
		diag string
	}{
		{"failed turn", codexstandin.Script{Status: "failed"}, "codex: the turn failed (product-error)"},
		{"unknown phase", codexstandin.Script{Phase: "aside"}, "broke its protocol"},
		// DH-LIB-CODEX-R5: an unknown request fails the run even when a
		// successful turn/completed follows it at once.
		{"unknown request then completion", codexstandin.Script{Break: "unknown", Answer: "done"}, "broke its protocol"},
		// DH-T-CODEX-2: each failure kind maps to its category, with the
		// HTTP status Codex reported and never its message.
		{"usage limit", codexstandin.Script{Status: "failed", ErrorInfo: "usageLimitExceeded"}, "codex: the turn failed (limit)"},
		{"unauthorized", codexstandin.Script{Status: "failed", ErrorInfo: "unauthorized"}, "codex: the turn failed (access-policy)"},
		{"sandbox", codexstandin.Script{Status: "failed", ErrorInfo: "sandboxError"}, "codex: the turn failed (access-policy)"},
		{"overloaded", codexstandin.Script{Status: "failed", ErrorInfo: "serverOverloaded"}, "codex: the turn failed (service)"},
		{"retries", codexstandin.Script{Status: "failed", ErrorInfo: `{"responseTooManyFailedAttempts":{"httpStatusCode":500}}`}, "codex: the turn failed (service, HTTP 500)"},
		{"connection", codexstandin.Script{Status: "failed", ErrorInfo: `{"httpConnectionFailed":{"httpStatusCode":503}}`}, "codex: the turn failed (transport, HTTP 503)"},
		{"stream", codexstandin.Script{Status: "failed", ErrorInfo: `{"responseStreamDisconnected":{"httpStatusCode":null}}`}, "codex: the turn failed (transport)"},
		{"bad request", codexstandin.Script{Status: "failed", ErrorInfo: "badRequest"}, "codex: the turn failed (product-error)"},
		{"other", codexstandin.Script{Status: "failed", ErrorInfo: "other"}, "codex: the turn failed (product-error)"},
		{"unknown kind", codexstandin.Script{Status: "failed", ErrorInfo: "somethingNew"}, "codex: the turn failed (unknown)"},
		{"no answer", codexstandin.Script{Phase: "commentary"}, "codex: the turn completed with no answer (invalid-result)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, codexRunner(t, &tc.s, "")
			res := settled(t, must(e.rt.Start(c, spec)))
			if res.Stop != subagent.StopError || !strings.Contains(res.Diagnostic, tc.diag) || res.Output != "" {
				t.Fatalf("result %+v, want error %q", res, tc.diag)
			}
			if strings.Contains(res.Diagnostic, codexstandin.PlantedSecret) || strings.Contains(res.Diagnostic, "the turn failed:") {
				t.Fatalf("Codex's own message reached the result: %q", res.Diagnostic)
			}
		})
	}
}

// DH-LIB-CODEX-R6: a turn that fails because the context window was
// exceeded settles max-tokens with the partial answer kept.
func TestCodexContextLimitKeepsThePartialAnswer(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := codexstandin.Script{Answer: "half done", Phase: "partial_answer", Status: "failed", ErrorInfo: "contextWindowExceeded"}
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, codexRunner(t, &s, "")
	res := settled(t, must(e.rt.Start(c, spec)))
	if res.Stop != subagent.StopMaxTokens || res.Output != "half done" || !strings.Contains(res.Diagnostic, "max-tokens") {
		t.Fatalf("result %+v, want max-tokens with the partial answer", res)
	}
	if run := e.ledgerOf("lead").Runs[0]; run.Stop != subagent.StopMaxTokens {
		t.Fatalf("settled run %+v", run)
	}
}

// DH-LIB-CODEX-R1 and DH-LIB-CLAUDEAGENTSDK-R9 for Codex: the run is handed
// to its owner only after the handshake and an unsaved thread. A thread not
// marked unsaved, or a reply to initialize that is not JSON from a Codex that
// then stays up, fails Start itself, promptly, and only once the app-server
// is gone; no task text was sent.
func TestCodexChildStartFailsBeforeReady(t *testing.T) {
	for _, tc := range []struct {
		name    string
		s       codexstandin.Script
		methods []string
	}{
		{"saved thread", codexstandin.Script{NotEphemeral: true}, []string{"initialize", "initialized", "thread/start"}},
		{"initialize not JSON", codexstandin.Script{Break: "initialize"}, []string{"initialize"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, codexRunner(t, &tc.s, "")
			began := time.Now()
			_, err := e.rt.Start(c, spec)
			if !errors.Is(err, external.ErrNotReady) || !errors.Is(err, external.ErrProtocol) {
				t.Fatalf("start = %v, want %v of %v", err, external.ErrNotReady, external.ErrProtocol)
			}
			if took := time.Since(began); took > 20*time.Second {
				t.Fatalf("the failed start took %s", took)
			}
			rec := codexstandin.Read(t, tc.s)
			if !subprocesstest.Exited(rec.Pid) {
				t.Fatalf("the app-server %d outlived the failed start", rec.Pid)
			}
			if !slices.Equal(rec.Methods, tc.methods) || rec.Prompt != "" {
				t.Fatalf("the stand-in saw %+v", rec)
			}
		})
	}
}

// silentPerson is asked and never answers; with delivered set, each question
// it is given also creates that file.
type silentPerson struct {
	seen      chan human.Item
	delivered string
}

func (p *silentPerson) Deliver(_ context.Context, it human.Item) error {
	p.seen <- it
	if p.delivered != "" {
		return os.WriteFile(p.delivered, nil, 0o600)
	}
	return nil
}
func (p *silentPerson) Withdraw(human.ID, human.Reason) {}

// A protocol failure while the person is still asked (an unknown server
// request) cancels the question: the run settles StopError at once, not
// when the person answers or the time limit passes, and the stand-in's
// command is declined and never run. The stand-in sends the unknown request
// only once the person holds the question (BreakAfter), as the client
// dispatches the two requests concurrently.
func TestCodexProtocolFailureCancelsTheQuestion(t *testing.T) {
	e := newEnv(t)
	hr := human.New()
	e.with(subagent.Config{}, subagent.WithInteractions(hr))
	lead := e.rootAgent("lead")
	delivered := filepath.Join(t.TempDir(), "delivered")
	p := &silentPerson{seen: make(chan human.Item, 2), delivered: delivered}
	must(hr.RegisterAnswerer(e.root, "ui", p))
	must(hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))
	_, c := e.component("C")
	s := codexstandin.Script{Command: "make clean", Break: "ask", BreakAfter: delivered}
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, codexRunner(t, &s, codex.ModeAsk)
	res := settled(t, must(e.rt.Start(c, spec)))
	if res.Stop != subagent.StopError || !strings.Contains(res.Diagnostic, "broke its protocol") {
		t.Fatalf("result %+v", res)
	}
	if len(p.seen) != 1 {
		t.Fatalf("the person was asked %d times, want 1", len(p.seen))
	}
	wctx, done := context.WithTimeout(t.Context(), 20*time.Second)
	defer done()
	rec := codexstandin.Read(t, s)
	procwait.Until(wctx, t, func() bool { return subprocesstest.Exited(rec.Pid) })
	if rec = codexstandin.Read(t, s); len(rec.Ran) != 0 || (rec.Decision != "" && rec.Decision != "decline") {
		t.Fatalf("the stand-in got decision %q and ran %q", rec.Decision, rec.Ran)
	}
}

// foldOf folds d over the whole stored log of root.
func foldOf[S any](e *env, root session.ID, d views.Definition[S]) S {
	e.t.Helper()
	r, done := must2(e.sess.OpenRead(bg, root))
	defer done()
	evs := must(r.Read(bg, 0, int(r.Len())))
	return views.FoldFrom(d, d.Init(r.Header()), evs)
}

// fullStage confirms its start fully confined, as a host sandbox seam would.
type fullStage struct{}

func (fullStage) Wrap(argv []string, _ []uintptr, _ sandbox.Pass) (sandbox.Wrapped, error) {
	return sandbox.Wrapped{Argv: argv}, nil
}
func (fullStage) Confirm(context.Context) (sandbox.Confinement, error) {
	return sandbox.Confinement{State: sandbox.StateFull, Backend: sandbox.BackendBwrap}, nil
}
func (fullStage) Release(context.Context) error { return nil }

// P-58 (3): subagent/settled records how the host confirmed an external
// run's start was confined, and nothing more: by-product when the start ran
// unconfined, full when the seam confirmed full; a local run has none. The
// creator's notice says the same.
func TestSettledRecordsTheConfirmedConfinement(t *testing.T) {
	for _, tc := range []struct {
		name     string
		external bool
		launch   sandbox.Launch
		want     subagent.Confined
		notice   string
	}{
		{"unconfined", true, subprocesstest.Launch, subagent.ConfinedByProduct, "Confined: by-product (it ran outside the host's sandbox)"},
		{"full", true, sandbox.Staged(sandboxtest.Policy(sandbox.DangerFullAccess), fullStage{}, "test seam: confirmed full"), subagent.ConfinedFull, "Confined: full"},
		{"local", false, sandbox.Launch{}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var turns []fakemodel.Turn
			if !tc.external {
				turns = append(turns, fakemodel.Reply("done"))
			}
			e := newEnv(t, append(turns, fakemodel.Reply("noted"))...)
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			spec := e.childOf("x", lead)
			spec.Notify = true
			if tc.external {
				spec.Model, spec.Runner = nil, codexRunnerUnder(t, &codexstandin.Script{Answer: "done"}, "", tc.launch)
			}
			res := settled(t, must(e.rt.Start(c, spec)))
			if res.Stop != subagent.StopCompleted || res.Confined != tc.want {
				t.Fatalf("result %+v, want confined %q", res, tc.want)
			}
			if run := e.ledgerOf("lead").Runs[0]; run.Confined != tc.want {
				t.Fatalf("settled run %+v, want confined %q", run, tc.want)
			}
			ag, ok := e.reg.Get("lead")
			if !ok {
				t.Fatal("the lead is gone")
			}
			ctx, cancel := context.WithTimeout(bg, 10*time.Second)
			defer cancel()
			must(0, agent.WaitIdle(ctx, ag))
			raw := e.logOf("lead")
			if strings.Contains(raw, `"confined"`) != (tc.want != "") {
				t.Fatalf("the settlement's confined field (want %q): %s", tc.want, raw)
			}
			if !strings.Contains(raw, "settled: completed.") || !strings.Contains(raw, tc.notice) || strings.Contains(raw, "Confined: ") != (tc.notice != "") {
				t.Fatalf("the notice (want %q in it): %s", tc.notice, raw)
			}
		})
	}
}
