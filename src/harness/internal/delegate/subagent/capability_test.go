package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// bare is a provider that declares no capability.
type bare struct{}

func (bare) Prepare(context.Context, subagent.PrepareRequest) (subagent.Seed, error) {
	return subagent.Seed{Kind: subagent.KindSpawn}, nil
}

func (bare) Capabilities() subagent.Capabilities { return subagent.Capabilities{} }

var okSchema = json.RawMessage(`{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}}}`)

//dsh:test DH-T-SUBAGENT-14
func TestCapabilityAndOutputSchema(t *testing.T) {
	t.Run("a capability the provider lacks is refused at admission", func(t *testing.T) {
		e := newEnv(t)
		_, c := e.component("C")
		for _, s := range []subagent.Spec{e.spec("K1"), {Session: "K2", Prompt: "do it", Preset: "reviewer"}} {
			s.Provider = bare{}
			_, err := e.rt.Start(c, s)
			if !errors.Is(err, subagent.ErrUnsupported) || !strings.HasPrefix(err.Error(), string(subagent.CodeUnsupported)+": ") {
				t.Fatalf("start %s: %v, want unsupported-capability", s.Session, err)
			}
			if _, ok := e.reg.Get(s.Session); ok {
				t.Fatalf("a refused child %s was created", s.Session)
			}
		}
		if len(e.tr.Requests()) != 0 {
			t.Fatal("a refused child reached the model")
		}
	})
	t.Run("an unparsable schema is invalid", func(t *testing.T) {
		e := newEnv(t)
		_, c := e.component("C")
		s := e.spec("K")
		s.OutputSchema = json.RawMessage(`{"type":`)
		if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrInvalid) {
			t.Fatalf("start: %v, want invalid", err)
		}
	})
	run := func(t *testing.T, replies ...string) (subagent.Result, int) {
		var turns []fakemodel.Turn
		for _, r := range replies {
			turns = append(turns, fakemodel.Reply(r))
		}
		e := newEnv(t, turns...)
		_, c := e.component("C")
		s := e.spec("K")
		s.OutputSchema = okSchema
		r := settled(t, must(e.rt.Start(c, s)))
		// The first request already asks for the schema's JSON value.
		rd, done := must2(e.sess.OpenRead(bg, session.ID(s.Session)))
		defer done()
		first := ""
		for _, ev := range must(rd.Read(bg, 0, 0)) {
			if ev.Type() == event.UserMessage.Name() {
				first = ev.Raw()
				break
			}
		}
		if !strings.Contains(first, `one JSON value that satisfies this JSON Schema`) || !strings.Contains(first, `required`) {
			t.Fatalf("the task does not carry the output schema: %s", first)
		}
		return r, len(e.tr.Requests())
	}
	t.Run("a valid answer completes", func(t *testing.T) {
		if r, n := run(t, `{"ok":true}`); r.Stop != subagent.StopCompleted || n != 1 {
			t.Fatalf("result %+v after %d requests", r, n)
		}
	})
	t.Run("an invalid answer gets one repair message", func(t *testing.T) {
		if r, n := run(t, "sure, ok", `{"ok":true}`); r.Stop != subagent.StopCompleted || r.Output != `{"ok":true}` || n != 2 {
			t.Fatalf("result %+v after %d requests, want the repaired answer", r, n)
		}
	})
	t.Run("a second invalid answer is an error", func(t *testing.T) {
		r, n := run(t, "sure, ok", `{"ok":"yes"}`)
		if r.Stop != subagent.StopError || !strings.Contains(r.Diagnostic, "output schema") || n != 2 {
			t.Fatalf("result %+v after %d requests, want error after one repair", r, n)
		}
	})
}

// A repair message whose append lands but whose flush fails is still the one
// repair: once the store recovers, the admitted repair runs, and a second
// invalid answer settles StopError instead of earning another repair.
func TestARepairWhoseFlushFailedIsTheOneRepair(t *testing.T) {
	st := &faultStore{Store: memstore.New(), session: "K"}
	e := newEnvOn(t, st, subagent.Config{}, fakemodel.Reply("sure, ok"), fakemodel.Reply(`{"ok":"yes"}`))
	subagent.SetRetry(e.rt, 5*time.Millisecond)
	kept := make(chan struct{}, 1)
	subagent.SetTrace(e.rt, func(child session.ID, point, detail string) {
		if child == "K" && point == "S1" && detail == "keep" {
			select {
			case kept <- struct{}{}:
			default:
			}
		}
	})
	st.repairFlush.Store(true)
	_, c := e.component("C")
	s := e.spec("K")
	s.OutputSchema = okSchema
	act := must(e.rt.Start(c, s))
	for range 3 {
		select {
		case <-kept:
		case <-time.After(10 * time.Second):
			t.Fatal("the run was not kept open while its repair is not durable")
		}
	}
	st.flush.Store(false)
	r := settled(t, act)
	if r.Stop != subagent.StopError || !strings.Contains(r.Diagnostic, "output schema") || len(e.tr.Requests()) != 2 {
		t.Fatalf("result %+v after %d requests, want error after one repair", r, len(e.tr.Requests()))
	}
	rd, done := must2(e.sess.OpenRead(bg, "K"))
	defer done()
	repairs := 0
	for _, ev := range must(rd.Read(bg, 0, 0)) {
		if ev.Type() == event.UserMessage.Name() && strings.Contains(ev.Raw(), subagent.SourceRepair) {
			repairs++
		}
	}
	if repairs != 1 {
		t.Fatalf("%d repair messages, want 1", repairs)
	}
}
