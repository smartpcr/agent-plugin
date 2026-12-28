// Package stubforge is the service:stubforge fixture (M5 C241): stand-in `gh`
// and `glab` executables on a temp PATH that answer from a script, for x/forge's
// tests and its scenarios.
//
// They are as read-only as the harness must be (DH-ADR-38): a command outside
// archtest.CodeHostReads is refused with ExitRefused whatever the script says,
// so a test that reaches one fails. Every call is logged with the names, never
// the values, of the variables it was given.
package stubforge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

// Package is the stub's main package.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge/cmd/stub-forge"

// The programs.
const (
	GH   = "gh"
	GLab = "glab"
)

// Exit codes of a command the stub does not answer.
const (
	ExitRefused    = 97 // outside the closed read list
	ExitUnscripted = 98 // no Reply matches
)

// Reply answers the calls it matches.
type Reply struct {
	// Verb is the command answered ("pr view"); Contains, when set, must be one
	// of its later arguments or part of one. The first match wins.
	Verb     string `json:"verb"`
	Contains string `json:"contains,omitempty"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Exit     int    `json:"exit,omitempty"`
	// Slow is the wait before answering.
	Slow time.Duration `json:"slow,omitempty"`
	// Flood writes that many bytes to standard output, then stays running until
	// it is stopped, so only the reader's cap ends the call.
	Flood int `json:"flood,omitempty"`
}

// Call is one logged call.
type Call struct {
	Program string    `json:"program"`
	Args    []string  `json:"args"`
	PID     int       `json:"pid"`
	At      time.Time `json:"at"`
	// Env is the names of its environment variables, sorted.
	Env     []string `json:"env"`
	Refused bool     `json:"refused,omitempty"`
}

// Stub is a directory holding the two programs.
type Stub struct {
	t   testing.TB
	Dir string
}

// Install builds the stub and links it as gh and glab into a temp directory,
// with empty scripts.
func Install(t testing.TB) *Stub {
	t.Helper()
	bin := launcher.Build(t, ".", Package)
	s := &Stub{t: t, Dir: t.TempDir()}
	for _, p := range []string{GH, GLab} {
		name := p
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		// A link, not a copy: a file just written cannot be executed while
		// another thread's fork holds it open.
		if err := os.Link(bin, filepath.Join(s.Dir, name)); err != nil {
			t.Fatalf("stubforge: %v", err)
		}
		s.Script(p)
	}
	return s
}

// UsePath puts the stubs first on this process's PATH until the test ends.
func (s *Stub) UsePath(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", s.Dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Script replaces program's replies, from its next call on.
func (s *Stub) Script(program string, replies ...Reply) {
	s.t.Helper()
	b, err := json.Marshal(replies)
	if err != nil {
		s.t.Fatalf("stubforge: %v", err)
	}
	path := scriptPath(s.Dir, program)
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		s.t.Fatalf("stubforge: %v", err)
	}
	// On Windows the rename fails while a running stub reads the old script.
	procwait.Until(context.Background(), s.t, func() bool { return os.Rename(path+".new", path) == nil })
}

// Calls is every call so far, in order.
func (s *Stub) Calls() []Call {
	s.t.Helper()
	b, err := os.ReadFile(logPath(s.Dir))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatalf("stubforge: %v", err)
	}
	var calls []Call
	for line := range bytes.Lines(b) {
		var c Call
		if !bytes.HasSuffix(line, []byte("\n")) {
			break // still being written
		}
		if err := json.Unmarshal(line, &c); err != nil {
			s.t.Fatalf("stubforge: call log: %v", err)
		}
		calls = append(calls, c)
	}
	return calls
}

func scriptPath(dir, program string) string { return filepath.Join(dir, program+".script.json") }
func logPath(dir string) string             { return filepath.Join(dir, "calls.jsonl") }

// Main is Serve for the program executable names. When executable fails there is
// no directory to log the call in, so nothing is written but the error.
func Main(executable func() (string, error), args []string, stdout, stderr io.Writer) int {
	exe, err := executable()
	if err != nil {
		fmt.Fprintln(stderr, "stubforge:", err)
		return ExitUnscripted
	}
	return Serve(exe, args, stdout, stderr)
}

// Serve is the stub program: it runs as the program its executable is named
// after, logs the call, answers it and returns the exit code.
func Serve(exe string, args []string, stdout, stderr io.Writer) int {
	dir, program := filepath.Dir(exe), strings.TrimSuffix(filepath.Base(exe), ".exe")
	verb := strings.Join(args[:min(2, len(args))], " ")
	c := Call{Program: program, Args: args, PID: os.Getpid(), At: time.Now(),
		Refused: !slices.Contains(archtest.CodeHostReads[program], verb)}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "" {
			c.Env = append(c.Env, name)
		}
	}
	slices.Sort(c.Env)
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "stubforge: "+format+"\n", a...)
		return code
	}
	if err := logCall(dir, c); err != nil {
		return fail(ExitUnscripted, "%v", err)
	}
	if c.Refused {
		return fail(ExitRefused, "%s %s is not on the read list", program, verb)
	}
	b, err := os.ReadFile(scriptPath(dir, program))
	if err != nil {
		return fail(ExitUnscripted, "%v", err)
	}
	var replies []Reply
	if err := json.Unmarshal(b, &replies); err != nil {
		return fail(ExitUnscripted, "%v", err)
	}
	i := slices.IndexFunc(replies, func(r Reply) bool {
		return r.Verb == verb && slices.ContainsFunc(append(args[2:], ""), func(a string) bool { return strings.Contains(a, r.Contains) })
	})
	if i < 0 {
		return fail(ExitUnscripted, "no reply for %s %s", program, strings.Join(args, " "))
	}
	r := replies[i]
	if r.Slow > 0 {
		<-time.After(r.Slow)
	}
	_, _ = io.WriteString(stderr, r.Stderr)
	_, _ = io.WriteString(stdout, r.Stdout)
	if r.Flood > 0 {
		// When the reader closes the pipe, wait to be stopped all the same.
		_, _ = io.WriteString(stdout, strings.Repeat("x", r.Flood))
		<-time.After(time.Hour)
	}
	return r.Exit
}

func logCall(dir string, c Call) error {
	line, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(logPath(dir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
