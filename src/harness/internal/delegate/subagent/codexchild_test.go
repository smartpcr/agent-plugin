package subagent_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/codexstandin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// codexRunner is the codex provider in mode over the Codex stand-in playing
// s, which records into a file of t's.
func codexRunner(t *testing.T, s *codexstandin.Script, mode codex.Mode) *codex.Runner {
	t.Helper()
	s.Record = filepath.Join(t.TempDir(), "codex.json")
	exe, env := codexstandin.Command(t, *s)
	return must(codex.New(codex.Options{
		Config: codex.Config{Command: exe, Env: []string{env}, Mode: mode},
		Prepare: func(context.Context, sandbox.Mode, []string) (sandbox.Launch, error) {
			return subprocesstest.Launch, nil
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
			if res := settled(t, must(e.rt.Start(c, spec))); res.Stop != subagent.StopCompleted {
				t.Fatalf("result %+v", res)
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
// Codex is subagent/unavailable before any task text is sent, and a thread
// not marked unsaved or a turn that fails settles StopError.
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
			Prepare: func(context.Context, sandbox.Mode, []string) (sandbox.Launch, error) {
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
		{"saved thread", codexstandin.Script{NotEphemeral: true}, "broke its protocol"},
		{"failed turn", codexstandin.Script{Status: "failed"}, "codex: the turn failed (product-error)"},
		{"unknown phase", codexstandin.Script{Phase: "aside"}, "broke its protocol"},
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
		})
	}
}
