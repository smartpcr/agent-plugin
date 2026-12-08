package subagent_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
)

func isCode(err error, c subagent.Code) bool { return errors.Is(err, &subagent.Error{Code: c}) }

// runnersOf resolves each runner by its provider name.
func runnersOf(rs ...subagent.Runner) subagent.Option {
	return subagent.WithRunners(func(p string) subagent.Runner {
		for _, r := range rs {
			if r.Provider() == p {
				return r
			}
		}
		return nil
	})
}

// counted counts the starts of its Runner.
type counted struct {
	subagent.Runner
	starts atomic.Int32
}

func (c *counted) Start(ctx context.Context, r subagent.RunRequest) (subagent.Running, error) {
	c.starts.Add(1)
	return c.Runner.Start(ctx, r)
}

// DH-T-SUBAGENT-33 (U-K1-4): a message to a running external child is
// refused; one to a settled continuable child starts a second run through its
// own provider, which resumes the child under its creator and depth and is
// linked to the first by continues. A child that is not continuable refuses
// the follow-up and nothing starts.
//
//dsh:test DH-T-SUBAGENT-33
func TestExternalFollowUpIsASecondRun(t *testing.T) {
	t.Run("continuable", func(t *testing.T) {
		e := newEnv(t)
		f := newFakeRunner(true)
		f.caps.Continuable = true
		e.with(subagent.Config{}, runnersOf(f))
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		s := e.childOf("x", lead)
		s.Model, s.Runner = nil, f
		act := must(e.rt.Start(c, s))
		<-f.got
		if _, err := e.rt.Send(c, lead, "x", subagent.Message{Text: "hurry"}); !isCode(err, subagent.CodeTargetInactive) {
			t.Fatalf("a message to the running child = %v", err)
		}
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		must(0, act.Dispose(ctx))
		f.hold = false
		r := must(e.rt.Send(c, lead, "x", subagent.Message{ID: "m1", Text: "one more thing"}))
		req := <-f.got
		if r.MessageID != "m1" || !req.Resume || req.Child != "x" || req.Depth != 1 || req.Creator.Session != "lead" ||
			!strings.Contains(req.Prompt, "one more thing") {
			t.Fatalf("receipt %+v, follow-up %+v", r, req)
		}
		must(0, e.rt.WaitQuiet(ctx, c))
		l := e.ledgerOf("lead")
		if len(l.Runs) != 2 {
			t.Fatalf("ledger runs %+v", l.Runs)
		}
		second := l.Runs[1]
		if second.Continues != l.Runs[0].Run || second.Kind != subagent.KindResume || second.Provider != "fake-process" ||
			second.Creator != "lead" || second.Depth != 1 || !second.Settled || second.Stop != subagent.StopCompleted {
			t.Fatalf("second run %+v after %+v", second, l.Runs[0])
		}
		members := must(e.rt.Tree(ctx, "x"))
		if len(members) != 2 || members[1].Session != "x" || members[1].Status != subagent.MemberSettled {
			t.Fatalf("tree %+v", members)
		}
	})
	t.Run("not continuable", func(t *testing.T) {
		e := newEnv(t)
		f := newFakeRunner(false)
		e.with(subagent.Config{}, runnersOf(f))
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		s := e.childOf("x", lead)
		s.Model, s.Runner = nil, f
		settled(t, must(e.rt.Start(c, s)))
		<-f.got
		if _, err := e.rt.Send(c, lead, "x", subagent.Message{Text: "more"}); !isCode(err, subagent.CodeNotContinuable) {
			t.Fatalf("a follow-up to a single-run child = %v", err)
		}
		if n := len(e.ledgerOf("lead").Runs); n != 1 || len(f.got) != 0 {
			t.Fatalf("%d runs recorded, %d started after the refusal", n, len(f.got))
		}
	})
}

// P-19, scenario "Settled external child stays in its tree across restart":
// member M of root R started the stubacp child C, which settled. After the
// manager is reopened on the same SQLite home, C, which has no session of its
// own, is found from R's subagent/started: a message from M reaches C's
// provider (refused not-continuable, as an ACP child is) and the tree of C is
// R's with M as C's creator; a message and a resume from another root R2 are
// refused not-in-tree, and no child process starts.
func TestSettledExternalChildStaysInItsTreeAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	st1 := must(sqlite.Open(bg, path))
	e1 := newEnvOn(t, st1, subagent.Config{MaxDepth: 2})
	r := e1.rootAgent("R")
	m := must(e1.reg.Create(e1.root, agent.CreateOptions{Session: "M", Parent: r, Depth: 1, Model: agent.ModelSelection{Route: route}})).Agent().Ref()
	_, c1 := e1.component("C1")
	s := e1.childOf("C", m)
	s.Model, s.Runner = nil, stubRunner(t, stubacp.Script{Replies: []string{"done"}}, "")
	if res := settled(t, must(e1.rt.Start(c1, s))); res.Stop != subagent.StopCompleted || res.Output != "done" {
		t.Fatalf("C settled %+v", res)
	}
	e1.root.Dispose()
	must(0, st1.Close(bg))

	st2 := must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st2.Close(bg) })
	e2 := newEnvOn(t, st2, subagent.Config{MaxDepth: 2})
	acpc := &counted{Runner: stubRunner(t, stubacp.Script{Replies: []string{"again"}}, "")}
	f := newFakeRunner(false)
	f.caps.Continuable = true
	e2.with(subagent.Config{MaxDepth: 2}, runnersOf(acpc, f))
	must(e2.reg.Resume(e2.root, agent.CreateOptions{Session: "R", Model: agent.ModelSelection{Route: route}}))
	m2 := must(e2.reg.Resume(e2.root, agent.CreateOptions{Session: "M", Model: agent.ModelSelection{Route: route}})).Agent().Ref()
	r2 := e2.rootAgent("R2")
	_, c := e2.component("C2")

	if _, err := e2.rt.Send(c, r2, "C", subagent.Message{Text: "hello"}); !isCode(err, subagent.CodeNotInTree) {
		t.Fatalf("R2's message to C = %v", err)
	}
	if _, err := e2.rt.Send(c, m2, "C", subagent.Message{Text: "more"}); !isCode(err, subagent.CodeNotContinuable) {
		t.Fatalf("M's message to C = %v", err)
	}
	members := must(e2.rt.Tree(bg, "C"))
	if len(members) != 2 || members[0].Session != "R" || members[1].Session != "C" || members[1].Creator != "M" ||
		members[1].Depth != 2 || members[1].Status != subagent.MemberSettled {
		t.Fatalf("the tree of C %+v", members)
	}
	_, err := e2.rt.Start(c, subagent.Spec{Session: "C", Creator: r2, Prompt: "take over", Resume: true, Runner: f})
	if !isCode(err, subagent.CodeNotInTree) {
		t.Fatalf("R2's resume of C = %v", err)
	}
	if n := acpc.starts.Load(); n != 0 || len(f.got) != 0 {
		t.Fatalf("%d ACP and %d resumed children started", n, len(f.got))
	}
}

// Runtime.Send is once-only for an external follow-up too: the follow-up run
// carries the message's id to the child and its subagent/started records it,
// so a resend of that id, while the run works, after it settled and after the
// manager is reopened on the same SQLite home, is the first receipt and starts
// nothing; another message starts the next run.
func TestExternalFollowUpIsSentOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	st1 := must(sqlite.Open(bg, path))
	e1 := newEnvOn(t, st1, subagent.Config{})
	f := newFakeRunner(false)
	f.caps.Continuable = true
	e1.with(subagent.Config{}, runnersOf(f))
	lead := e1.rootAgent("lead")
	_, c := e1.component("C")
	s := e1.childOf("x", lead)
	s.Model, s.Runner = nil, f
	settled(t, must(e1.rt.Start(c, s)))
	<-f.got
	f.hold = true
	msg := subagent.Message{ID: "m1", Text: "one more thing"}
	r := must(e1.rt.Send(c, lead, "x", msg))
	if req := <-f.got; r.MessageID != "m1" || req.MessageID != "m1" {
		t.Fatalf("receipt %+v, the child was handed message %q", r, req.MessageID)
	}
	if again := must(e1.rt.Send(c, lead, "x", msg)); again != r || len(f.got) != 0 {
		t.Fatalf("a resend while the run works = %+v, %d more starts", again, len(f.got))
	}
	must(0, e1.rt.Interrupt(lead, "x"))
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	must(0, e1.rt.WaitQuiet(ctx, c))
	if again := must(e1.rt.Send(c, lead, "x", msg)); again != r || len(f.got) != 0 {
		t.Fatalf("a resend after the run settled = %+v, %d more starts", again, len(f.got))
	}
	first := e1.ledgerOf("lead").Runs
	if len(first) != 2 || first[1].Message != "m1" {
		t.Fatalf("ledger runs %+v", first)
	}
	e1.root.Dispose()
	must(0, st1.Close(bg))

	st2 := must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st2.Close(bg) })
	e2 := newEnvOn(t, st2, subagent.Config{})
	f2 := newFakeRunner(false)
	f2.caps.Continuable = true
	e2.with(subagent.Config{}, runnersOf(f2))
	lead2 := must(e2.reg.Resume(e2.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route}})).Agent().Ref()
	_, c2 := e2.component("C2")
	if again := must(e2.rt.Send(c2, lead2, "x", msg)); again != r || len(f2.got) != 0 {
		t.Fatalf("a resend after the restart = %+v, %d starts", again, len(f2.got))
	}
	must(e2.rt.Send(c2, lead2, "x", subagent.Message{ID: "m2", Text: "and another"}))
	if req := <-f2.got; req.MessageID != "m2" || !req.Resume {
		t.Fatalf("the next follow-up %+v", req)
	}
	must(0, e2.rt.WaitQuiet(ctx, c2))
	// m1 is no longer the latest run's message, and is still sent once.
	if again := must(e2.rt.Send(c2, lead2, "x", msg)); again != r || len(f2.got) != 0 {
		t.Fatalf("a resend of an earlier run's message = %+v, %d starts", again, len(f2.got))
	}
	if runs := e2.ledgerOf("lead").Runs; len(runs) != 3 || runs[2].Continues != first[1].Run || runs[2].Message != "m2" {
		t.Fatalf("ledger runs after the restart %+v", runs)
	}
}
