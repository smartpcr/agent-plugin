// Package stublsp is the service:stub-children language server fixture (C241): a
// server with its own Content-Length framing, initialize, document sync, and
// definition and references over a fixture project, run in-process over pipes or
// as a real stdio child (cmd/stub-lsp, built by Build).
//
// Definition answers the first occurrence of the identifier under the cursor and
// references every occurrence, searching the open documents and then the files
// under the workspace root. Positions are counted in UTF-16 code units, as the
// protocol says, so a test can check a client's conversion.
package stublsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Package is the import path of the stub's program, for Build.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stublsp/cmd/stub-lsp"

// Options configure the stub. The zero value answers every request and never
// crashes.
type Options struct {
	// CrashOn, when positive, makes the CrashOn-th navigation request call Crash
	// instead of answering. Requests are counted in CountFile when it is set, so
	// the count survives restarts of the stub's process.
	CrashOn   int
	CountFile string
	// LogFile, when set, gets every message the stub reads, one per line, after a
	// first line {"pid":N}.
	LogFile string
	// Stubborn is the idle mode: the stub answers no shutdown and ignores exit,
	// so only stopping its process tree ends it.
	Stubborn bool
	// Deaf stops reading after initialized, as a server that stopped reading
	// its input: a client's large write then blocks. It never returns from
	// Serve, so only stopping its process tree ends it; use it as a process.
	Deaf bool
	// Touch are marker files the stub tries to write on initialize, as a
	// confined server writing inside and outside its roots (DH-E-CONNECT-2);
	// each outcome goes to the log as {"touch":path,"error":text}.
	Touch []string
	// Crash is what a crashing request does; the program exits the process. Nil
	// ends Serve with ErrCrashed.
	Crash func()
}

// ErrCrashed ends Serve when a request crashes and Options.Crash is nil.
var ErrCrashed = errors.New("stublsp: crashed on demand")

// Flags renders o as the program's command-line arguments.
func (o Options) Flags() []string {
	var f []string
	if o.CrashOn > 0 {
		f = append(f, "-crash-on", strconv.Itoa(o.CrashOn))
	}
	if o.CountFile != "" {
		f = append(f, "-count-file", o.CountFile)
	}
	if o.LogFile != "" {
		f = append(f, "-log-file", o.LogFile)
	}
	if o.Stubborn {
		f = append(f, "-stubborn")
	}
	if o.Deaf {
		f = append(f, "-deaf")
	}
	for _, p := range o.Touch {
		f = append(f, "-touch", p)
	}
	return f
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Position is a protocol position: zero-based line, UTF-16 character.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type location struct {
	URI   string `json:"uri"`
	Range struct {
		Start Position `json:"start"`
		End   Position `json:"end"`
	} `json:"range"`
}

type server struct {
	o     Options
	w     io.Writer
	log   io.Writer
	root  string
	docs  map[string]string
	count int
}

// Serve runs the stub on r and w until exit, the end of r, or a crash.
func Serve(r io.Reader, w io.Writer, o Options) error {
	s := &server{o: o, w: w, log: io.Discard, docs: map[string]string{}}
	if o.LogFile != "" {
		f, err := os.OpenFile(o.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		s.log = f
		fmt.Fprintf(f, "{\"pid\":%d}\n", os.Getpid())
	}
	br := bufio.NewReader(r)
	for {
		body, err := read(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		fmt.Fprintf(s.log, "%s\n", body)
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			return err
		}
		if done, err := s.handle(m); done || err != nil {
			return err
		}
	}
}

// read is one Content-Length framed message.
func read(br *bufio.Reader) ([]byte, error) {
	n := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length: "); ok {
			if n, err = strconv.Atoi(v); err != nil {
				return nil, err
			}
		}
	}
	if n < 0 {
		return nil, errors.New("stublsp: a message without Content-Length")
	}
	body := make([]byte, n)
	_, err := io.ReadFull(br, body)
	return body, err
}

func (s *server) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(s.w, "Content-Length: %d\r\n\r\n%s", len(b), b)
	return err
}

func (s *server) reply(id json.RawMessage, result any) error {
	return s.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *server) handle(m message) (done bool, err error) {
	var p struct {
		RootURI      string `json:"rootUri"`
		TextDocument struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
		Position Position `json:"position"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "initialize":
		s.root = pathOf(p.RootURI)
		for _, path := range s.o.Touch {
			msg := ""
			if err := os.WriteFile(path, []byte("stublsp\n"), 0o644); err != nil {
				msg = err.Error()
			}
			line, _ := json.Marshal(map[string]string{"touch": path, "error": msg})
			fmt.Fprintf(s.log, "%s\n", line)
		}
		return false, s.reply(m.ID, map[string]any{
			"capabilities": map[string]any{"textDocumentSync": 1, "definitionProvider": true, "referencesProvider": true},
			"serverInfo":   map[string]string{"name": "stublsp"},
		})
	case "initialized":
		for s.o.Deaf {
			time.Sleep(time.Hour) // a sleep, not a block the runtime calls a deadlock
		}
		return false, nil
	case "textDocument/didOpen":
		s.docs[p.TextDocument.URI] = p.TextDocument.Text
		return false, s.send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
			"params": map[string]any{"uri": p.TextDocument.URI, "diagnostics": []any{}}})
	case "textDocument/didChange":
		if n := len(p.ContentChanges); n > 0 {
			s.docs[p.TextDocument.URI] = p.ContentChanges[n-1].Text
		}
		return false, nil
	case "textDocument/didClose":
		delete(s.docs, p.TextDocument.URI)
		return false, nil
	case "shutdown":
		if s.o.Stubborn {
			return false, nil
		}
		return false, s.reply(m.ID, nil)
	case "exit":
		return !s.o.Stubborn, nil
	case "textDocument/definition", "textDocument/references":
		if s.o.CrashOn > 0 && s.next() == s.o.CrashOn {
			if s.o.Crash == nil {
				return true, ErrCrashed
			}
			s.o.Crash()
		}
		locs := s.find(Word(s.docs[p.TextDocument.URI], p.Position))
		if m.Method == "textDocument/definition" && len(locs) > 0 {
			return false, s.reply(m.ID, locs[0])
		}
		return false, s.reply(m.ID, locs)
	}
	if m.ID == nil {
		return false, nil
	}
	return false, s.send(map[string]any{"jsonrpc": "2.0", "id": m.ID,
		"error": map[string]any{"code": -32601, "message": "method not found: " + m.Method}})
}

// next is the number of navigation requests so far, this one included.
func (s *server) next() int {
	if s.o.CountFile == "" {
		s.count++
		return s.count
	}
	b, _ := os.ReadFile(s.o.CountFile)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n++
	_ = os.WriteFile(s.o.CountFile, []byte(strconv.Itoa(n)), 0o600)
	return n
}

// Word is the identifier at pos (UTF-16) in text; "" when there is none.
func Word(text string, pos Position) string {
	lines := strings.Split(text, "\n")
	if pos.Line < 0 || pos.Line >= len(lines) {
		return ""
	}
	u := utf16.Encode([]rune(lines[pos.Line]))
	if pos.Character < 0 || pos.Character >= len(u) {
		return ""
	}
	start, end := pos.Character, pos.Character
	for start > 0 && ident(rune(u[start-1])) {
		start--
	}
	for end < len(u) && ident(rune(u[end])) {
		end++
	}
	return string(utf16.Decode(u[start:end]))
}

func ident(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// find is every whole-word occurrence of w: the open documents first, in URI
// order, then the other files under the root, in walk order.
func (s *server) find(w string) []location {
	locs := []location{}
	if w == "" {
		return locs
	}
	for _, uri := range slices.Sorted(maps.Keys(s.docs)) {
		locs = append(locs, occurrences(uri, s.docs[uri], w)...)
	}
	if s.root != "" {
		_ = filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || s.docs[uriOf(p)] != "" {
				return nil
			}
			if b, err := os.ReadFile(p); err == nil {
				locs = append(locs, occurrences(uriOf(p), string(b), w)...)
			}
			return nil
		})
	}
	return locs
}

func occurrences(uri, text, w string) []location {
	var out []location
	ww := utf16.Encode([]rune(w))
	for n, line := range strings.Split(text, "\n") {
		u := utf16.Encode([]rune(line))
		for i := 0; i+len(ww) <= len(u); i++ {
			if !slices.Equal(u[i:i+len(ww)], ww) ||
				(i > 0 && ident(rune(u[i-1]))) || (i+len(ww) < len(u) && ident(rune(u[i+len(ww)]))) {
				continue
			}
			var l location
			l.URI = uri
			l.Range.Start = Position{n, i}
			l.Range.End = Position{n, i + len(ww)}
			out = append(out, l)
		}
	}
	return out
}

func pathOf(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

func uriOf(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// Build compiles the stub's program and returns its absolute path. Run it with
// Options.Flags; it serves on its standard input and output.
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}
