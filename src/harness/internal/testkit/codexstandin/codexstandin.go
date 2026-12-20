// Package codexstandin is the C241 Codex stand-in: a scripted `codex` for
// the delegate/subagent/codex tests. `--version` prints the script's version
// line; `app-server --stdio` speaks the app-server's line-delimited JSON-RPC
// (docs/harness/libs/openai-codex.md sec. 2): the handshake, one ephemeral
// thread, one turn that reports token usage, may ask to run a command, and
// ends with an answer message. What it saw and decided is recorded as JSON in
// the script's Record file. A test binary re-executes itself into it (Main,
// Command), as testkit/claudestandin does for `claude`.
package codexstandin

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"testing"
	"time"
)

// Env carries the Script of a re-executed test binary, as JSON.
const Env = "CODEXSTANDIN_SCRIPT"

// DefaultVersion is the --version line when Script.Version is "": the first
// release the provider supports.
const DefaultVersion = "codex-cli 0.153.4"

// PlantedSecret is in every turn error's message; it must never reach a
// result (DH-T-CODEX-2).
const PlantedSecret = "sk-codexstandin-planted-secret"

// The stand-in's thread and turn ids, and those its stray messages name.
const (
	Thread      = "thr_standin"
	Turn        = "turn_standin"
	OtherThread = "thr_other"
	OtherTurn   = "turn_other"
)

// StrayAnswer is the answer the stray notifications carry; it must never be
// a run's result.
const StrayAnswer = "stray answer"

// BreakWait bounds the wait for Script.BreakAfter: past it the unknown
// request is sent anyway, so a question never delivered fails its test
// rather than hanging it.
const BreakWait = 30 * time.Second

// Usage is the token usage the turn reports.
type Usage struct {
	Input  int `json:"input"`
	Cached int `json:"cached,omitempty"`
	Output int `json:"output"`
}

// Script is what the stand-in does. The zero value answers "ok" with no
// usage.
type Script struct {
	Version string `json:"version,omitempty"`
	Answer  string `json:"answer,omitempty"`
	// Phase is the answer message's phase; "" is final_answer, "none" sends
	// the message with no phase.
	Phase string `json:"phase,omitempty"`
	Usage *Usage `json:"usage,omitempty"`
	// Command, when set, is a command the turn asks approval to run before
	// it answers: it is run (recorded in Ran) only on accept or
	// acceptForSession.
	Command string `json:"command,omitempty"`
	// Permissions, when set, is a path the turn asks, after Command, to be
	// allowed to write through item/permissions/requestApproval; the answer
	// is recorded in Scope and Granted, or as Malformed.
	Permissions string `json:"permissions,omitempty"`
	// Stray makes the turn send requests and notifications that are not its
	// own (another thread, another turn, no thread or turn): the requests
	// first, their answers recorded in Stray, and after the answer a rival
	// answer (StrayAnswer), usage and a failed turn/completed.
	Stray bool `json:"stray,omitempty"`
	// Sleep makes the turn wait, after turn/started, until turn/interrupt or
	// the end of its input.
	Sleep bool `json:"sleep,omitempty"`
	// Status is turn/completed's status; "" is completed.
	Status string `json:"status,omitempty"`
	// ErrorInfo, with Status "failed", is the turn error's codexErrorInfo:
	// a bare name such as "contextWindowExceeded", or, starting with "{", the
	// JSON object form such as {"httpConnectionFailed":{"httpStatusCode":503}}.
	// The error's message carries PlantedSecret.
	ErrorInfo string `json:"errorInfo,omitempty"`
	// NotEphemeral answers thread/start with a thread not marked ephemeral.
	NotEphemeral bool `json:"notEphemeral,omitempty"`
	// Break makes the stand-in break the protocol and then stay up until its
	// input ends: "initialize" answers initialize with a line that is not
	// JSON; "ask" sends an unknown request while its approval request (of
	// Command) waits; "unknown" sends an unknown request at the turn's start
	// and, without waiting for its answer, goes on to answer and complete
	// the turn.
	Break string `json:"break,omitempty"`
	// BreakAfter, with Break "ask", is a file the stand-in waits for (until
	// its input ends, or BreakWait passes) before it sends the unknown
	// request, so a test can hold the break until it saw the question.
	BreakAfter string `json:"breakAfter,omitempty"`
	// Record is the file the run's Record is written to; "" records nothing.
	Record string `json:"record,omitempty"`
}

// Record is what one run saw and did.
type Record struct {
	Args        []string        `json:"args"`
	Cwd         string          `json:"cwd"`
	Pid         int             `json:"pid"`
	Methods     []string        `json:"methods"`
	ThreadStart json.RawMessage `json:"threadStart,omitempty"`
	Prompt      string          `json:"prompt,omitempty"`
	Decision    string          `json:"decision,omitempty"`
	Ran         []string        `json:"ran,omitempty"`
	Scope       string          `json:"scope,omitempty"`
	Granted     []string        `json:"granted,omitempty"`
	Malformed   bool            `json:"malformed,omitempty"`
	Stray       []string        `json:"stray,omitempty"`
	Interrupted bool            `json:"interrupted,omitempty"`
}

// Main runs the stand-in when Env is set and exits; otherwise it runs the
// tests. A test binary that uses Command calls it from TestMain.
func Main(m *testing.M) {
	raw, ok := os.LookupEnv(Env)
	if !ok {
		os.Exit(m.Run())
	}
	var s Script
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		fmt.Fprintln(os.Stderr, "codexstandin:", err)
		os.Exit(2)
	}
	os.Exit(Run(s, os.Args[1:], os.Stdin, os.Stdout))
}

// Command is the executable and the environment entry that make a codex
// provider start the stand-in playing s.
func Command(t testing.TB, s Script) (exe, env string) {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("codexstandin: %v", err)
	}
	if exe, err = os.Executable(); err != nil {
		t.Fatalf("codexstandin: %v", err)
	}
	return exe, Env + "=" + string(raw)
}

// Read is the Record of the run that played s, or the zero Record.
func Read(t testing.TB, s Script) Record {
	t.Helper()
	// The stand-in rewrites the record in place, so a read can catch it half
	// written; such a read is retried.
	for try := 0; ; try++ {
		var r Record
		raw, err := os.ReadFile(s.Record)
		if err != nil || len(raw) == 0 {
			return r
		}
		err = json.Unmarshal(raw, &r)
		if err == nil {
			return r
		}
		if try == 50 {
			t.Fatalf("codexstandin record: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Run plays `codex` with args and returns the exit status.
func Run(s Script, args []string, in io.Reader, out io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		v := s.Version
		if v == "" {
			v = DefaultVersion
		}
		fmt.Fprintln(out, v)
		return 0
	}
	if len(args) < 1 || args[0] != "app-server" {
		fmt.Fprintln(os.Stderr, "codexstandin: unknown command", args)
		return 2
	}
	srv := newServer(s, out)
	srv.rec.Args = args
	srv.rec.Cwd, _ = os.Getwd()
	srv.rec.Pid = os.Getpid()
	srv.save()
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		srv.handle(sc.Bytes())
	}
	srv.endInput()
	srv.turns.Wait()
	return 0
}
