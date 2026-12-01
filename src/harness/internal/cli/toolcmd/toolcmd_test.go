package toolcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

const testToken = "tok-0123456789abcdef-secret"

// fake is a tool endpoint that answers every request with reply and records
// what it received.
type fake struct {
	address string
	reply   scriptwire.Reply
	mu      sync.Mutex
	methods []string
	reqs    []scriptwire.Request
}

func newFake(t *testing.T, reply scriptwire.Reply) *fake {
	t.Helper()
	dir, err := os.MkdirTemp("", "dsh-tc")
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{address: filepath.Join(dir, "t.sock"), reply: reply}
	ln, err := net.Listen("unix", f.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close(); _ = os.RemoveAll(dir) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			fr, err := jsonrpc.NewReader(c, scriptwire.MaxFrameBytes).Read()
			if req, ok := fr.(*jsonrpc.Request); err == nil && ok {
				var r scriptwire.Request
				_ = json.Unmarshal(req.Params, &r)
				f.mu.Lock()
				f.methods, f.reqs = append(f.methods, req.Method), append(f.reqs, r)
				f.mu.Unlock()
				res, _ := json.Marshal(f.reply)
				_ = jsonrpc.NewWriter(c, scriptwire.MaxFrameBytes).Write(&jsonrpc.Response{ID: req.ID, Result: res})
			}
			_ = c.Close()
		}
	}()
	return f
}

func (f *fake) received() ([]string, []scriptwire.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...), append([]scriptwire.Request(nil), f.reqs...)
}

type streams struct{ out, err bytes.Buffer }

func (f *fake) env(s *streams, stdin string) Env {
	return Env{Environ: []string{"DSH_TOOL_ENDPOINT=" + f.address, "DSH_TOOL_TOKEN=" + testToken},
		Stdin: strings.NewReader(stdin), Stdout: &s.out, Stderr: &s.err}
}

//dsh:test DH-T-CLI-10
func TestArgumentsMergeInOrder(t *testing.T) {
	f := newFake(t, scriptwire.Reply{Outcome: scriptwire.OK, Value: json.RawMessage(`{}`)})
	var s streams
	st := Call(context.Background(), f.env(&s, `{"a":1,"b":"x","keep":true}`), "probe", CallOptions{Args: "-",
		Arg: []string{"b=y", "c:=[1, 2]", "a=z", "e=has=equals", "n:=null"}})
	if st != output.OK {
		t.Fatalf("status %d stderr %q", st, s.err.String())
	}
	methods, reqs := f.received()
	if len(reqs) != 1 || methods[0] != scriptwire.MethodCall || reqs[0].Name != "probe" || reqs[0].Token != testToken {
		t.Fatalf("received %v %+v", methods, reqs)
	}
	var got, want any
	_ = json.Unmarshal(reqs[0].Args, &got)
	_ = json.Unmarshal([]byte(`{"a":"z","b":"y","c":[1,2],"e":"has=equals","keep":true,"n":null}`), &want)
	if g, _ := json.Marshal(got); string(g) != mustJSON(want) {
		t.Errorf("args = %s", g)
	}
}

//dsh:test DH-T-CLI-10
func TestMalformedDocumentRefusedBeforeConnecting(t *testing.T) {
	f := newFake(t, scriptwire.Reply{Outcome: scriptwire.OK})
	for _, c := range []struct {
		name string
		o    CallOptions
		want string
	}{
		{"trailing comma", CallOptions{Args: "{\n  \"a\": 1,\n}"}, "line 3, column 1"},
		{"two values", CallOptions{Args: `{} {}`}, "line 1, column 4"},
		{"not an object", CallOptions{Args: `[1]`}, "not a JSON object"},
		{"cut short", CallOptions{Args: `{"a":`}, "line 1, column 6"},
		{"bad typed arg", CallOptions{Arg: []string{"n:=nope"}}, "--arg n: line 1"},
		{"no equals", CallOptions{Arg: []string{"bare"}}, "not field=value"},
		{"no field", CallOptions{Arg: []string{"=v"}}, "names no field"},
	} {
		var s streams
		if st := Call(context.Background(), f.env(&s, ""), "probe", c.o); st != output.Invalid || !strings.Contains(s.err.String(), c.want) {
			t.Errorf("%s: status %d stderr %q, want 5 and %q", c.name, st, s.err.String(), c.want)
		}
	}
	if methods, _ := f.received(); len(methods) != 0 {
		t.Errorf("a malformed call connected: %v", methods)
	}
}

//dsh:test DH-T-CLI-10
func TestOutputModes(t *testing.T) {
	f := newFake(t, scriptwire.Reply{Outcome: scriptwire.OK, Text: "model text",
		Value: json.RawMessage(`{"text":"hello","items":["a",{"b":2}],"n":12345678901234567890}`)})
	for _, c := range []struct {
		name string
		o    CallOptions
		want string
	}{
		{"value", CallOptions{}, `{"text":"hello","items":["a",{"b":2}],"n":12345678901234567890}` + "\n"},
		{"text", CallOptions{Text: true}, "model text"},
		{"pick string raw", CallOptions{Pick: "/text", Picked: true}, "hello\n"},
		{"pick number exact", CallOptions{Pick: "/n", Picked: true}, "12345678901234567890\n"},
		{"pick lines", CallOptions{Pick: "/items", Picked: true, Lines: true}, "a\n{\"b\":2}\n"},
		{"pick whole", CallOptions{Pick: "", Picked: true, Lines: false}, `{"items":["a",{"b":2}],"n":12345678901234567890,"text":"hello"}` + "\n"},
	} {
		var s streams
		if st := Call(context.Background(), f.env(&s, ""), "probe", c.o); st != output.OK || s.out.String() != c.want {
			t.Errorf("%s: status %d stdout %q, want %q (stderr %q)", c.name, st, s.out.String(), c.want, s.err.String())
		}
		if strings.Contains(s.out.String()+s.err.String(), testToken) {
			t.Errorf("%s: the token was printed", c.name)
		}
	}
	var s streams
	if st := Call(context.Background(), f.env(&s, ""), "probe", CallOptions{Envelope: true}); st != output.OK {
		t.Fatalf("envelope: status %d", st)
	}
	var r scriptwire.Reply
	if err := json.Unmarshal(s.out.Bytes(), &r); err != nil || r.Outcome != scriptwire.OK || r.Text != "model text" {
		t.Errorf("envelope = %q (%v)", s.out.String(), err)
	}
	s = streams{}
	if st := Call(context.Background(), f.env(&s, ""), "probe", CallOptions{Pick: "/missing", Picked: true}); st != output.Invalid {
		t.Errorf("pick of a missing field: status %d", st)
	}
	s = streams{}
	if st := Call(context.Background(), f.env(&s, ""), "probe", CallOptions{Pick: "/text", Picked: true, Lines: true}); st != output.Invalid {
		t.Errorf("--lines on a string: status %d", st)
	}
}

//dsh:test DH-T-CLI-10
func TestRepliesMapToStatuses(t *testing.T) {
	fail := func(o scriptwire.Outcome, code string) scriptwire.Reply { return scriptwire.Fail(o, code, "m") }
	for _, c := range []struct {
		reply scriptwire.Reply
		want  int
	}{
		{fail(scriptwire.ToolFailed, "fs/not-found"), output.Failed},
		{fail(scriptwire.ToolFailed, "tools/invalid-output"), output.Failed},
		{fail(scriptwire.Refused, "tools/denied"), output.Denied},
		{fail(scriptwire.Refused, "approval/rejected"), output.Denied},
		{fail(scriptwire.TokenRejected, "tools/token-rejected"), output.Unavailable},
		{fail(scriptwire.Unavailable, "tools/activation-failed"), output.Unavailable},
		{fail(scriptwire.BadRequest, "tools/unknown-tool"), output.Invalid},
		{fail(scriptwire.BadRequest, "tools/bad-request"), output.Invalid},
		{fail(scriptwire.ToolFailed, "tools/busy"), output.Busy},
		{fail(scriptwire.Limit, "tools/timeout"), output.Limit},
		{fail(scriptwire.Limit, "tools/some-new-limit"), output.Limit},
		{fail(scriptwire.Cancelled, "tools/aborted"), output.Cancelled},
		{fail(scriptwire.Cancelled, "approval/cancelled"), output.Cancelled},
		{scriptwire.Reply{Outcome: "from-the-future"}, output.Failed},
	} {
		if got := Status(c.reply); got != c.want {
			t.Errorf("%+v: status %d, want %d", c.reply.Error, got, c.want)
		}
	}
	f := newFake(t, fail(scriptwire.TokenRejected, "tools/token-rejected"))
	var s streams
	if st := List(context.Background(), f.env(&s, ""), false); st != output.Unavailable ||
		!strings.Contains(s.err.String(), "tools/token-rejected") || strings.Contains(s.err.String(), testToken) {
		t.Errorf("list with a dead token: status %d stderr %q", st, s.err.String())
	}
}

//dsh:test DH-T-CLI-10
func TestWithoutTheVariablesIsUnavailable(t *testing.T) {
	var s streams
	env := Env{Stdin: strings.NewReader(""), Stdout: &s.out, Stderr: &s.err}
	if st := Call(context.Background(), env, "probe", CallOptions{}); st != output.Unavailable {
		t.Errorf("call: status %d", st)
	}
	env.Environ = []string{"DSH_TOOL_ENDPOINT=" + filepath.Join(t.TempDir(), "gone.sock"), "DSH_TOOL_TOKEN=x"}
	if st := List(context.Background(), env, false); st != output.Unavailable {
		t.Errorf("list against no socket: status %d", st)
	}
}

func TestListAndDescribe(t *testing.T) {
	f := newFake(t, scriptwire.Reply{Outcome: scriptwire.OK, Tools: []scriptwire.Tool{
		{Name: "read_file", Description: "Read a file.\nMore.", Parameters: json.RawMessage(`{"type":"object"}`)}}})
	var s streams
	if st := List(context.Background(), f.env(&s, ""), false); st != output.OK || s.out.String() != "read_file\tRead a file.\n" {
		t.Errorf("list: %d %q", st, s.out.String())
	}
	s = streams{}
	if st := List(context.Background(), f.env(&s, ""), true); st != output.OK || s.out.String() != `[{"name":"read_file","description":"Read a file.\nMore."}]`+"\n" {
		t.Errorf("list --json: %d %q", st, s.out.String())
	}
	s = streams{}
	if st := Describe(context.Background(), f.env(&s, ""), "read_file", false); st != output.OK || !strings.Contains(s.out.String(), "\"type\": \"object\"") {
		t.Errorf("describe: %d %q", st, s.out.String())
	}
	if _, reqs := f.received(); reqs[2].Name != "read_file" {
		t.Errorf("describe sent %+v", reqs[2])
	}
}

func TestPointer(t *testing.T) {
	doc := []byte(`{"a/b":1,"m~n":2,"arr":[10,20],"":3,"~1":4}`)
	for p, want := range map[string]string{"/a~1b": "1", "/m~0n": "2", "/arr/1": "20", "/arr/0": "10", "/": "3", "/~01": "4"} {
		v, err := Select(doc, p)
		if err != nil || render(v) != want {
			t.Errorf("%s = %v, %v", p, v, err)
		}
	}
	for _, p := range []string{"/arr/01", "/arr/2", "/arr/-", "/arr/+1", "/arr/-0", "/arr/ 1", "/arr/1e0", "/a~1b/x", "nope", "/m~2n", "/m~", "/a~b"} {
		if _, err := Select(doc, p); err == nil {
			t.Errorf("%s: no error", p)
		}
	}
	var s streams
	env := Env{Stdin: strings.NewReader("not json"), Stdout: &s.out, Stderr: &s.err}
	if st := Pick(env, "/a", "", false); st != output.Invalid {
		t.Errorf("pick of not JSON: %d", st)
	}
	file := filepath.Join(t.TempDir(), "args.json")
	if err := os.WriteFile(file, []byte(`{"phase":"review"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s = streams{}
	env.Stdout = &s.out
	if st := Pick(env, "/phase", file, false); st != output.OK || s.out.String() != "review\n" {
		t.Errorf("pick --file: %d %q", st, s.out.String())
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(errors.New("marshal"))
	}
	return string(b)
}
