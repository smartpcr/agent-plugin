// Package oarstub is the C241 fixture for x/oar: a stand-in for the OAR bridge
// child that needs no Node and no OAR. The test binary, re-executed in place of
// Node, speaks the bridge protocol (docs/harness/libs/botiverse-oar.md §5) with
// a scripted run, can hang at either stage, can start a child of its own as the
// native agent, and can break the protocol.
package oarstub

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Env carries the Script of a re-executed test binary, as JSON.
const Env = "OARSTUB_SCRIPT"

// agentEnv marks the stub's own child, which parks until it is killed.
const agentEnv = "OARSTUB_AGENT"

// Where a Script hangs.
const (
	// HangStart is before the native session opens, after any StartLines.
	HangStart = "start"
	// HangTurn is after the prompt and the scripted text or TurnLines.
	HangTurn = "turn"
)

// Text is one root-level text of the run; ID is empty for an unlabelled one.
type Text struct {
	ID   string `json:"id,omitempty"`
	Text string `json:"text"`
}

// Script is what the stub does. The zero value is OAR 0.67.0 on Node 24 with
// claude and codex, whose turn answers "ok".
type Script struct {
	OAR      string
	Node     string
	Runtimes []string
	// Failure is ready's failure field: the package could not be loaded.
	Failure string
	// Installation is the installation status, "available" when empty.
	Installation string
	// StartLines are sent raw in place of opened, and TurnLines in place of the
	// texts and the turn.
	StartLines []string
	TurnLines  []string
	// LongLine, when not 0, starts the turn with a line of that many bytes, which
	// a TurnLines entry cannot carry: Linux limits one environment string.
	LongLine int
	Texts    []Text
	// Stderr is written to standard error once the prompt came.
	Stderr string
	// Hang is HangStart or HangTurn: the stub then ignores abort, close, the end
	// of its input and stop signals, so only a kill ends it.
	Hang string
	// Agent has the stub start a child that ignores stop signals too, as OAR
	// starts its native agent. Its pid is recorded before anything is sent.
	Agent bool
	// Dir, when set, receives what the stub saw (Seen, by Read).
	Dir string
}

// Seen is what a stub was started with and sent.
type Seen struct {
	Pid int
	// Agent is the pid of the child of Script.Agent.
	Agent  int
	Args   []string
	Env    []string
	Open   json.RawMessage
	Prompt json.RawMessage
	// Hanging is set once the stub hangs.
	Hanging bool
}

// Main plays the Script in Env and exits; without Env it runs the tests. A test
// binary that points x/oar's node at itself calls it from TestMain.
func Main(m *testing.M) {
	if _, ok := os.LookupEnv(agentEnv); ok {
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
		park()
	}
	raw, ok := os.LookupEnv(Env)
	if !ok {
		os.Exit(m.Run())
	}
	var s Script
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		fmt.Fprintln(os.Stderr, "oarstub:", err)
		os.Exit(2)
	}
	if s.Hang != "" {
		signal.Ignore(os.Interrupt, syscall.SIGTERM)
	}
	if err := Serve(s, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "oarstub:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// park waits to be killed. It is not select {}: the runtime would end the
// process as deadlocked.
func park() {
	for {
		time.Sleep(time.Hour)
	}
}

// startAgent starts the stub's own child in this process's tree.
func startAgent() (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	p, err := os.StartProcess(exe, []string{exe}, &os.ProcAttr{Env: append(os.Environ(), agentEnv+"=1"), Files: []*os.File{nil, nil, nil}})
	if err != nil {
		return 0, err
	}
	return p.Pid, nil
}

// Value is s as the value of Env.
func (s Script) Value(t testing.TB) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("oarstub: %v", err)
	}
	return string(raw)
}

// Read is what the last stub with Script.Dir dir saw so far; false before it
// started.
func Read(dir string) (Seen, bool) {
	var s Seen
	raw, err := os.ReadFile(filepath.Join(dir, "seen.json"))
	return s, err == nil && json.Unmarshal(raw, &s) == nil
}

// Serve plays s on r and w until the host closes the run or r ends.
func Serve(s Script, r io.Reader, w io.Writer) error {
	seen := Seen{Pid: os.Getpid(), Args: os.Args[1:], Env: os.Environ()}
	record := func() error {
		if s.Dir == "" {
			return nil
		}
		raw, err := json.Marshal(seen)
		if err != nil {
			return err
		}
		// Renamed into place, so a reader never sees half a record.
		tmp := filepath.Join(s.Dir, "seen.tmp")
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return err
		}
		// Windows refuses the rename while a reader has the old record open.
		for try := 0; ; try++ {
			if err = os.Rename(tmp, filepath.Join(s.Dir, "seen.json")); err == nil || try == 500 {
				return err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	hang := func() error {
		seen.Hanging = true
		if err := record(); err != nil {
			return err
		}
		park()
		return nil
	}
	in := bufio.NewReader(r)
	send := func(m map[string]any) error {
		raw, err := json.Marshal(m)
		if err == nil {
			_, err = w.Write(append(raw, '\n'))
		}
		return err
	}
	raw := func(lines []string) error {
		for _, l := range lines {
			if _, err := io.WriteString(w, l+"\n"); err != nil {
				return err
			}
		}
		return nil
	}
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	if s.Runtimes == nil {
		s.Runtimes = []string{"claude", "codex"}
	}
	if s.Agent {
		var err error
		if seen.Agent, err = startAgent(); err != nil {
			return err
		}
	}
	if err := record(); err != nil {
		return err
	}
	if err := send(map[string]any{"type": "ready", "bridge": 1, "oar": or(s.OAR, "0.67.0"), "node": or(s.Node, "24.1.0"),
		"runtimes": s.Runtimes, "failure": s.Failure}); err != nil {
		return err
	}
	line, err := next(in, "open")
	if line == nil {
		return err
	}
	seen.Open = line
	status := or(s.Installation, "available")
	if err := send(map[string]any{"type": "installation", "status": status, "version": "1.2.3"}); err != nil {
		return err
	}
	switch {
	case s.StartLines != nil:
		err = raw(s.StartLines)
	case status == "available" && s.Hang != HangStart:
		err = send(map[string]any{"type": "opened"})
	}
	if err != nil {
		return err
	}
	if s.Hang == HangStart {
		return hang()
	}
	if line, err = next(in, "prompt"); line == nil {
		return err
	}
	seen.Prompt = line
	if err := record(); err != nil {
		return err
	}
	if s.Stderr != "" {
		fmt.Fprintln(os.Stderr, s.Stderr)
	}
	if s.LongLine != 0 {
		if err := raw([]string{strings.Repeat("x", s.LongLine)}); err != nil {
			return err
		}
	}
	if s.TurnLines != nil {
		if err := raw(s.TurnLines); err != nil {
			return err
		}
		if s.Hang == HangTurn {
			return hang()
		}
		_, err := next(in, "close")
		return err
	}
	if s.Texts == nil {
		s.Texts = []Text{{Text: "ok"}}
	}
	for _, t := range s.Texts {
		if err := send(map[string]any{"type": "text", "id": t.ID, "text": t.Text}); err != nil {
			return err
		}
	}
	if s.Hang == HangTurn {
		return hang()
	}
	if err := send(map[string]any{"type": "turn", "outcome": "completed"}); err != nil {
		return err
	}
	_, err = next(in, "close")
	return err
}

// next is the host's next message of type want, or nil when the host closed the
// run or the input ended first; an abort is passed over.
func next(in *bufio.Reader, want string) ([]byte, error) {
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return nil, nil
		}
		var m struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &m); err != nil {
			return nil, fmt.Errorf("the host sent %q: %w", line, err)
		}
		switch m.Type {
		case want:
			return line, nil
		case "close":
			return nil, nil
		case "abort":
		default:
			return nil, fmt.Errorf("the host sent %s, want %s", m.Type, want)
		}
	}
}
