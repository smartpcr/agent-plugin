package stublsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type client struct {
	w    io.Writer
	r    *bufio.Reader
	done chan error
}

func start(t *testing.T, o Options) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{w: inW, r: bufio.NewReader(outR), done: make(chan error, 1)}
	go func() {
		err := Serve(inR, outW, o)
		outW.CloseWithError(io.EOF)
		c.done <- err
	}()
	t.Cleanup(func() {
		inW.Close()
		outR.Close()
		<-c.done
	})
	return c
}

func (c *client) send(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c.w, "Content-Length: "+itoa(len(b))+"\r\n\r\n"+string(b)); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (c *client) recv(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	b, err := read(c.r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (c *client) call(t *testing.T, id int, method string, params any) map[string]json.RawMessage {
	t.Helper()
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return c.recv(t)
}

func at(uri string, line, char int) map[string]any {
	return map[string]any{"textDocument": map[string]string{"uri": uri}, "position": Position{line, char}}
}

// 😀 is two UTF-16 units, so "target" on the use line starts at unit 5, not 4.
const useText = "x := 1\n😀 = target()\n"

func TestServeNavigatesOpenDocumentsAndTheRoot(t *testing.T) {
	root := t.TempDir()
	def := filepath.Join(root, "def.go")
	if err := os.WriteFile(def, []byte("func target() {}\nvar targets = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "log")
	c := start(t, Options{LogFile: log})
	init := c.call(t, 1, "initialize", map[string]any{"rootUri": uriOf(root)})
	if !strings.Contains(string(init["result"]), `"definitionProvider":true`) {
		t.Fatalf("initialize = %s", init["result"])
	}
	use := uriOf(filepath.Join(root, "use.go"))
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "textDocument/didOpen",
		"params": map[string]any{"textDocument": map[string]string{"uri": use, "text": "stale"}}})
	if m := c.recv(t); string(m["method"]) != `"textDocument/publishDiagnostics"` {
		t.Fatalf("didOpen published %v", m)
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange",
		"params": map[string]any{"textDocument": map[string]string{"uri": use}, "contentChanges": []map[string]string{{"text": useText}}}})

	var defn location
	if err := json.Unmarshal(c.call(t, 2, "textDocument/definition", at(use, 1, 6))["result"], &defn); err != nil {
		t.Fatal(err)
	}
	// The open document is searched first; its occurrence is the definition.
	if defn.URI != use || defn.Range.Start != (Position{1, 5}) || defn.Range.End != (Position{1, 11}) {
		t.Fatalf("definition = %+v", defn)
	}
	var refs []location
	if err := json.Unmarshal(c.call(t, 3, "textDocument/references", at(use, 1, 8))["result"], &refs); err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[1].URI != uriOf(def) || refs[1].Range.Start != (Position{0, 5}) {
		t.Fatalf("references = %+v (whole words only)", refs)
	}
	if r := c.call(t, 4, "textDocument/references", at(use, 0, 2))["result"]; string(r) != "[]" {
		t.Fatalf("no identifier: %s", r)
	}
	if e := c.call(t, 5, "textDocument/hover", at(use, 0, 0))["error"]; !strings.Contains(string(e), "-32601") {
		t.Fatalf("hover error = %s", e)
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "textDocument/didClose",
		"params": map[string]any{"textDocument": map[string]string{"uri": use}}})
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "$/unknown"})
	if r := c.call(t, 6, "shutdown", nil); string(r["result"]) != "null" {
		t.Fatalf("shutdown = %v", r)
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "exit"})
	if err := <-c.done; err != nil {
		t.Fatalf("Serve after exit: %v", err)
	}
	c.done <- nil

	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if !strings.HasPrefix(lines[0], `{"pid":`) || len(lines) != 12 || !strings.Contains(lines[11], `"exit"`) {
		t.Fatalf("log:\n%s", b)
	}
}

func TestServeCrashesOnTheCountedRequest(t *testing.T) {
	count := filepath.Join(t.TempDir(), "count")
	c := start(t, Options{CrashOn: 2, CountFile: count})
	c.call(t, 1, "textDocument/definition", at("file:///none", 0, 0))
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "textDocument/references", "params": at("file:///none", 0, 0)})
	if err := <-c.done; !errors.Is(err, ErrCrashed) {
		t.Fatalf("Serve = %v, want ErrCrashed", err)
	}
	c.done <- nil
	if b, _ := os.ReadFile(count); string(b) != "2" {
		t.Fatalf("count file = %q", b)
	}

	crashed := false
	d := start(t, Options{CrashOn: 1, Crash: func() { crashed = true }})
	d.call(t, 1, "textDocument/definition", at("file:///none", 0, 0))
	if !crashed {
		t.Fatal("Crash was not called")
	}
}

// A marker the stub can write is written; one it cannot is logged with its error.
func TestServeTouchesMarkersOnInitialize(t *testing.T) {
	dir := t.TempDir()
	in, out, log := filepath.Join(dir, "in"), filepath.Join(dir, "no", "out"), filepath.Join(dir, "log")
	c := start(t, Options{Touch: []string{in, out}, LogFile: log})
	c.call(t, 1, "initialize", map[string]any{"rootUri": uriOf(dir)})
	if _, err := os.Stat(in); err != nil {
		t.Fatalf("the writable marker: %v", err)
	}
	data, _ := os.ReadFile(log)
	logged := map[string]string{}
	for _, l := range strings.Split(string(data), "\n") {
		var r struct{ Touch, Error string }
		if json.Unmarshal([]byte(l), &r) == nil && r.Touch != "" {
			logged[r.Touch] = r.Error
		}
	}
	if e, ok := logged[in]; !ok || e != "" {
		t.Fatalf("the writable marker logged %q (%v)", e, ok)
	}
	if e := logged[out]; e == "" {
		t.Fatalf("the unwritable marker logged no error:\n%s", data)
	}
}

func TestStubbornServeIgnoresShutdownAndExit(t *testing.T) {
	c := start(t, Options{Stubborn: true})
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "shutdown"})
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "exit"})
	if r := c.call(t, 2, "textDocument/references", at("file:///none", 0, 0)); string(r["id"]) != "2" {
		t.Fatalf("stubborn server answered %v first", r)
	}
}

func TestServeRefusesBadInput(t *testing.T) {
	for _, in := range []string{"Content-Length: 2\r\n\r\n{x", "X: 1\r\n\r\n", "Content-Length: z\r\n\r\n"} {
		if err := Serve(strings.NewReader(in), io.Discard, Options{}); err == nil {
			t.Errorf("%q: Serve = nil", in)
		}
	}
	if err := Serve(strings.NewReader(""), io.Discard, Options{LogFile: filepath.Join(t.TempDir(), "no", "log")}); err == nil {
		t.Error("an unopenable log file was accepted")
	}
}

func TestFlagsAndWord(t *testing.T) {
	got := Options{CrashOn: 2, CountFile: "c", LogFile: "l", Stubborn: true, Deaf: true, Touch: []string{"a", "b"}}.Flags()
	if want := []string{"-crash-on", "2", "-count-file", "c", "-log-file", "l", "-stubborn", "-deaf", "-touch", "a", "-touch", "b"}; !slices.Equal(got, want) {
		t.Fatalf("Flags = %q", got)
	}
	if (Options{}).Flags() != nil {
		t.Fatal("zero Options have flags")
	}
	for _, tc := range []struct {
		pos  Position
		want string
	}{{Position{1, 6}, "target"}, {Position{1, 3}, ""}, {Position{5, 0}, ""}, {Position{0, -1}, ""}} {
		if got := Word(useText, tc.pos); got != tc.want {
			t.Errorf("Word(%v) = %q, want %q", tc.pos, got, tc.want)
		}
	}
	if pathOf("http://x/y") != "" || pathOf("%zz") != "" {
		t.Fatal("pathOf accepted a non-file URI")
	}
}
