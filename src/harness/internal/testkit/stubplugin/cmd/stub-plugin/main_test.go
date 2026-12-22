package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// host is the host side of an in-memory connection to the stub's plugin side: it
// answers host/subscribe and host/appendRecord, refusing a record into the
// session "elsewhere", and keeps every request it was sent.
type host struct {
	mu   sync.Mutex
	got  []hostRequest
	conn *jsonrpc.Conn
}

type hostRequest struct {
	Method string
	Params map[string]any
}

func (h *host) requests() []hostRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hostRequest(nil), h.got...)
}

func (h *host) handler(method string) jsonrpc.Handler {
	return func(_ context.Context, raw json.RawMessage) (any, error) {
		var params map[string]any
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		h.mu.Lock()
		h.got = append(h.got, hostRequest{Method: method, Params: params})
		h.mu.Unlock()
		if params["session"] == "elsewhere" {
			return nil, plugin.Errorf(plugin.ReasonCapabilityDenied, "not this plugin's session")
		}
		return proto.Empty{}, nil
	}
}

// connect returns the plugin side of a connection whose host side is h.
func connect(t *testing.T) (*jsonrpc.Conn, *host) {
	t.Helper()
	toHostR, toHostW := io.Pipe()
	toPluginR, toPluginW := io.Pipe()
	h := &host{}
	h.conn = jsonrpc.Serve(t.Context(), toHostR, toPluginW, jsonrpc.Options{Methods: map[string]jsonrpc.Handler{
		plugin.MethodSubscribe:    h.handler(plugin.MethodSubscribe),
		plugin.MethodAppendRecord: h.handler(plugin.MethodAppendRecord),
	}})
	c := jsonrpc.Serve(t.Context(), toPluginR, toHostW, jsonrpc.Options{})
	t.Cleanup(func() {
		_ = c.Close()
		_ = h.conn.Close()
		for _, p := range []io.Closer{toHostR, toHostW, toPluginR, toPluginW} {
			_ = p.Close()
		}
	})
	return c, h
}

// lines returns file's JSON lines, decoded, once every goroutine of the test's
// bubble is blocked: the stub has noted all it will until the test acts again.
// It fails unless there are n of them.
func lines(t *testing.T, file string, n int) []map[string]any {
	t.Helper()
	synctest.Wait()
	b, _ := os.ReadFile(file)
	var out []map[string]any
	for i, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %d of %s: %v: %s", i+1, file, err, l)
		}
		out = append(out, m)
	}
	if len(out) != n {
		t.Fatalf("%s holds %d lines, want %d:\n%s", file, len(out), n, b)
	}
	return out
}
func TestOutcomeOf(t *testing.T) {
	refused := &jsonrpc.Error{Reason: plugin.ReasonCapabilityDenied, Details: json.RawMessage(`{"capability":"session.events.read"}`)}
	if got, want := outcomeOf(refused), `plugin/capability-denied {"capability":"session.events.read"}`; got != want {
		t.Errorf("outcomeOf(protocol error) = %q, want %q", got, want)
	}
	if got, want := outcomeOf(errors.New("connection closed")), "connection closed"; got != want {
		t.Errorf("outcomeOf(other error) = %q, want %q", got, want)
	}
}

func TestSlowHoldsTheReaderUntilTheFileExists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		until, file := filepath.Join(dir, "release"), filepath.Join(dir, "events.jsonl")
		var mu sync.Mutex
		var passed []string
		p := kit.Plugin{Notified: func(_ *jsonrpc.Conn, method string, _ json.RawMessage) {
			mu.Lock()
			passed = append(passed, method)
			mu.Unlock()
		}}
		slow(&p, until, file)

		release := sync.OnceValue(func() error { return os.WriteFile(until, nil, 0o600) })
		returned := make(chan struct{})
		// However the test ends, the held notification is let go and joined.
		t.Cleanup(func() {
			_ = release()
			<-returned
		})
		go func() {
			defer close(returned)
			p.Notified(nil, plugin.MethodEventsNotify, json.RawMessage(`{}`))
		}()
		if got := lines(t, file, 1); got[0]["stalled"] != plugin.MethodEventsNotify {
			t.Fatalf("events file %v, want one {\"stalled\":%q}", got, plugin.MethodEventsNotify)
		}
		// The holder polls for the file in virtual time: a second passes, and
		// it is still held.
		<-time.After(time.Second)
		synctest.Wait()
		select {
		case <-returned:
			t.Fatal("the first notification returned before the release file existed")
		default:
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		<-returned

		// Later notifications pass straight through, and are noted no more.
		p.Notified(nil, plugin.MethodToolsChanged, json.RawMessage(`{}`))
		mu.Lock()
		got := append([]string(nil), passed...)
		mu.Unlock()
		if want := []string{plugin.MethodEventsNotify, plugin.MethodToolsChanged}; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("passed on %v, want %v", got, want)
		}
		lines(t, file, 1)
	})
}
func TestEventsSubscribesAndRecords(t *testing.T) {
	synctest.Test(t, testEventsSubscribesAndRecords)
}

func testEventsSubscribesAndRecords(t *testing.T) {
	c, h := connect(t)
	file := filepath.Join(t.TempDir(), "events.jsonl")
	p := kit.Plugin{}
	events(&p, "message,tool", file, "stub.seen", "", "", 1, false)

	p.AfterInit(t.Context(), c)
	got := lines(t, file, 1)
	if got[0]["request"] != plugin.MethodSubscribe || got[0]["outcome"] != "ok" {
		t.Fatalf("subscribe noted as %v, want request %s outcome ok", got[0], plugin.MethodSubscribe)
	}
	if reqs := h.requests(); len(reqs) != 1 || reqs[0].Method != plugin.MethodSubscribe || !strings.Contains(mustJSON(t, reqs[0].Params), `"types":["message","tool"]`) {
		t.Fatalf("host got %+v, want one host/subscribe of message and tool", reqs)
	}

	// A notification that is not an event is noted and starts nothing.
	p.Notified(c, plugin.MethodToolsChanged, json.RawMessage(`{}`))
	ev, _ := json.Marshal(proto.EventParams{Session: "s1", Seq: 7, Type: "message"})
	p.Notified(c, plugin.MethodEventsNotify, ev)

	got = lines(t, file, 5)
	if got[1]["method"] != plugin.MethodToolsChanged || got[2]["method"] != plugin.MethodEventsNotify {
		t.Errorf("notifications noted as %v then %v, want %s then %s", got[1], got[2], plugin.MethodToolsChanged, plugin.MethodEventsNotify)
	}
	own, other := got[3], got[4]
	if own["request"] != plugin.MethodAppendRecord || own["outcome"] != "ok" {
		t.Errorf("record into the event's session noted as %v, want %s ok", own, plugin.MethodAppendRecord)
	}
	if other["request"] != plugin.MethodAppendRecord || !strings.HasPrefix(other["outcome"].(string), plugin.ReasonCapabilityDenied) {
		t.Errorf("record into elsewhere noted as %v, want %s refused %s", other, plugin.MethodAppendRecord, plugin.ReasonCapabilityDenied)
	}
	reqs := h.requests()
	if len(reqs) != 3 {
		t.Fatalf("host got %d requests, want subscribe and two records: %+v", len(reqs), reqs)
	}
	if s := mustJSON(t, reqs[1].Params); !strings.Contains(s, `"session":"s1"`) || !strings.Contains(s, `"record":"stub.seen"`) || !strings.Contains(s, `"seq":7`) || strings.Contains(s, `"owner"`) {
		t.Errorf("first record params %s, want stub.seen into s1 with seq 7 and no owner", s)
	}
	if s := mustJSON(t, reqs[2].Params); !strings.Contains(s, `"session":"elsewhere"`) {
		t.Errorf("second record params %s, want the session elsewhere", s)
	}
}

func TestEventsSendsAForgedOwner(t *testing.T) {
	synctest.Test(t, testEventsSendsAForgedOwner)
}

func testEventsSendsAForgedOwner(t *testing.T) {
	c, h := connect(t)
	file := filepath.Join(t.TempDir(), "events.jsonl")
	p := kit.Plugin{}
	events(&p, "", file, "stub.seen", "other-plugin", "", 1, false)
	if p.AfterInit != nil {
		t.Fatal("no subscription asked, yet AfterInit was set")
	}

	ev, _ := json.Marshal(proto.EventParams{Session: "s2", Seq: 3, Type: "message"})
	p.Notified(c, plugin.MethodEventsNotify, ev)
	lines(t, file, 3)
	reqs := h.requests()
	if len(reqs) != 2 {
		t.Fatalf("host got %+v, want two records", reqs)
	}
	if s := mustJSON(t, reqs[0].Params); !strings.Contains(s, `"owner":"other-plugin"`) || !strings.Contains(s, `"session":"s2"`) || !strings.Contains(s, `"seq":3`) {
		t.Errorf("record params %s, want owner other-plugin, session s2 and seq 3", s)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
