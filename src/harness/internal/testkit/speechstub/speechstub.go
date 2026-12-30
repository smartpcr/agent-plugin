// Package speechstub is the test kit's speech recogniser and fake remote speech
// endpoint (C241). Build compiles the recogniser (./cmd/recogniser) into a
// test's temp directory; it is called as `recogniser <wav> [language]`, checks
// that <wav> is a RIFF/WAVE file, and prints the text Options say (Text by
// default), plain or as a JSON object. Options render the SPEECHSTUB_* switches
// that steer it. Endpoint is a loopback transcription server that answers a
// multipart POST with {"text": ...} and counts what it receives.
package speechstub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Package is the recogniser's import path.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub/cmd/recogniser"

// Text is what the recogniser and the endpoint answer unless told otherwise.
const Text = "hello from the speech stub"

// Build compiles the recogniser into a temp directory and returns its absolute
// path; the file is named recogniser (recogniser.exe on Windows).
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}

// Options steer one recogniser run.
type Options struct {
	// Text, when set, is what the recogniser prints.
	Text string
	// JSONField, when set, makes the recogniser print {"<field>": text}.
	JSONField string
	// Sleep, when positive, is how long the recogniser waits before answering.
	Sleep time.Duration
	// Exit, when not zero, is the exit code of a run that prints nothing.
	Exit int
	// Noise, when positive, is how many bytes the recogniser prints before its text.
	Noise int
	// Blank makes the recogniser answer with no text: whitespace, or a JSON
	// null in the JSONField.
	Blank bool
	// Record, when set, is a file the recogniser appends one line per run to,
	// before it sleeps: "transcribe <wav> <language> <bytes> <pid>".
	Record string
}

// Env is the switches as KEY=VALUE entries for the recogniser's environment.
func (o Options) Env() []string {
	var env []string
	if o.Text != "" {
		env = append(env, "SPEECHSTUB_TEXT="+o.Text)
	}
	if o.JSONField != "" {
		env = append(env, "SPEECHSTUB_JSON="+o.JSONField)
	}
	if o.Sleep > 0 {
		env = append(env, "SPEECHSTUB_SLEEP="+o.Sleep.String())
	}
	if o.Exit != 0 {
		env = append(env, "SPEECHSTUB_EXIT="+strconv.Itoa(o.Exit))
	}
	if o.Noise > 0 {
		env = append(env, "SPEECHSTUB_NOISE="+strconv.Itoa(o.Noise))
	}
	if o.Blank {
		env = append(env, "SPEECHSTUB_BLANK=1")
	}
	if o.Record != "" {
		env = append(env, "SPEECHSTUB_RECORD="+o.Record)
	}
	return env
}

// Records reads the record file's lines; none when it does not exist or is still
// empty.
func Records(t testing.TB, path string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("speechstub: read records: %v", err)
	}
	text := strings.TrimRight(string(b), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// Request is one request the endpoint received.
type Request struct {
	Method        string
	Path          string
	Authorization string
	ContentType   string
	// Fields are the multipart form's text fields.
	Fields map[string]string
	// Audio is the size of the form's file part, -1 when there was none.
	Audio int
}

// Endpoint is the fake remote speech endpoint on a loopback httptest server.
type Endpoint struct {
	srv *httptest.Server

	mu       sync.Mutex
	text     string
	status   int
	requests []Request
}

// NewEndpoint starts the endpoint; the test's cleanup stops it.
func NewEndpoint(t testing.TB) *Endpoint {
	t.Helper()
	e := &Endpoint{text: Text, status: http.StatusOK}
	e.srv = httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)
	return e
}

// URL is the transcription URL.
func (e *Endpoint) URL() string { return e.srv.URL + "/v1/audio/transcriptions" }

// Origin is the server's scheme://host:port.
func (e *Endpoint) Origin() string { return e.srv.URL }

// Answer sets the HTTP status and the text of later answers.
func (e *Endpoint) Answer(status int, text string) {
	e.mu.Lock()
	e.status, e.text = status, text
	e.mu.Unlock()
}

// Requests are the requests received so far.
func (e *Endpoint) Requests() []Request {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Request(nil), e.requests...)
}

func (e *Endpoint) serve(w http.ResponseWriter, r *http.Request) {
	req := Request{Method: r.Method, Path: r.URL.Path, Authorization: r.Header.Get("Authorization"),
		ContentType: r.Header.Get("Content-Type"), Fields: map[string]string{}, Audio: -1}
	if mr, err := r.MultipartReader(); err == nil {
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			var b bytes.Buffer
			_, _ = io.Copy(&b, io.LimitReader(p, 64<<20))
			if p.FileName() != "" {
				req.Audio = b.Len()
			} else {
				req.Fields[p.FormName()] = b.String()
			}
		}
	}
	e.mu.Lock()
	e.requests = append(e.requests, req)
	status, text := e.status, e.text
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status != http.StatusOK {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": text}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"text": text})
}
