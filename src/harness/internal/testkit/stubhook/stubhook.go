// Package stubhook is the service:stub-children hook command fixture (C241): a
// program that records the event on its standard input and then answers as its
// flags say. It exits with any code and output, hangs (optionally with a
// sleeping child), floods its standard output, or dies as a killed process. A
// start failure needs no mode: a test names Missing's path instead.
package stubhook

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Package is the import path of the stub's program, for Build.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook/cmd/stub-hook"

// Options are one hook's script. The zero value reads its input and exits 0.
type Options struct {
	// Record, when set, gets one JSON line per run: a Record.
	Record string
	// Exit, Stdout and Stderr are the answer.
	Exit           int
	Stdout, Stderr string
	// Hang waits to be stopped instead of answering; with Child it first starts
	// a sleeping child of its own.
	Hang, Child bool
	// Flood writes that many bytes to standard output before the answer or hang.
	Flood int
	// Die ends the process as a kill does: SIGKILL, or on Windows a control
	// status no program returns by itself.
	Die bool
	// Interrupt ends it as SIGINT, or on Windows a console event, does.
	Interrupt bool
	// Touch is a file the hook tries to create; a failure is reported on
	// standard error and the scripted answer follows.
	Touch string
}

// Record is what one run saw: its process, its sleeping child (0 for none), its
// working directory, its project directory variable and the exact input bytes.
type Record struct {
	PID     int    `json:"pid"`
	Child   int    `json:"child,omitempty"`
	Dir     string `json:"dir"`
	Project string `json:"project,omitempty"`
	Stdin   string `json:"stdin"`
}

// flags declares the program's flags over o.
func (o *Options) flags(fs *flag.FlagSet) {
	fs.StringVar(&o.Record, "record", "", "file receiving one JSON line per run")
	fs.IntVar(&o.Exit, "exit", 0, "exit code")
	fs.StringVar(&o.Stdout, "stdout", "", "text for standard output")
	fs.StringVar(&o.Stderr, "stderr", "", "text for standard error")
	fs.BoolVar(&o.Hang, "hang", false, "wait to be stopped")
	fs.BoolVar(&o.Child, "child", false, "with -hang, start a sleeping child first")
	fs.IntVar(&o.Flood, "flood", 0, "bytes to write to standard output")
	fs.BoolVar(&o.Die, "die", false, "end as a killed process")
	fs.BoolVar(&o.Interrupt, "interrupt", false, "end as an interrupted process")
	fs.StringVar(&o.Touch, "touch", "", "file to try to create")
}

// Args renders o as the program's arguments; Parse reads them back.
func (o Options) Args() []string {
	var a []string
	str := func(name, v string) {
		if v != "" {
			a = append(a, "-"+name+"="+v)
		}
	}
	str("record", o.Record)
	str("stdout", o.Stdout)
	str("stderr", o.Stderr)
	str("touch", o.Touch)
	set := func(name string, on bool) {
		if on {
			a = append(a, "-"+name)
		}
	}
	set("hang", o.Hang)
	set("child", o.Child)
	set("die", o.Die)
	set("interrupt", o.Interrupt)
	if o.Exit != 0 {
		a = append(a, "-exit="+strconv.Itoa(o.Exit))
	}
	if o.Flood != 0 {
		a = append(a, "-flood="+strconv.Itoa(o.Flood))
	}
	return a
}

// Parse reads the program's arguments.
func Parse(args []string) (Options, error) {
	var o Options
	fs := flag.NewFlagSet("stub-hook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o.flags(fs)
	err := fs.Parse(args)
	return o, err
}

// Run plays o and returns the exit code; a hang ends only with ctx.
func Run(ctx context.Context, o Options, stdin io.Reader, stdout, stderr io.Writer) int {
	in, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintln(stderr, "stub-hook: read the event:", err)
		return 1
	}
	rec := Record{PID: os.Getpid(), Project: os.Getenv("CLAUDE_PROJECT_DIR"), Stdin: string(in)}
	rec.Dir, _ = os.Getwd()
	if o.Hang && o.Child {
		p, err := sleeper()
		if err != nil {
			fmt.Fprintln(stderr, "stub-hook: start the child:", err)
			return 1
		}
		rec.Child = p.Pid()
	}
	if err := appendRecord(o.Record, rec); err != nil {
		fmt.Fprintln(stderr, "stub-hook: record:", err)
		return 1
	}
	if o.Touch != "" {
		if err := os.WriteFile(o.Touch, []byte("touched\n"), 0o600); err != nil {
			fmt.Fprintln(stderr, "stub-hook: touch:", err)
		}
	}
	if o.Die {
		die()
	}
	if o.Interrupt {
		interrupt()
	}
	if o.Flood > 0 {
		_, _ = io.WriteString(stdout, strings.Repeat("x", o.Flood))
	}
	if o.Hang {
		<-ctx.Done()
		return 1
	}
	_, _ = io.WriteString(stdout, o.Stdout)
	_, _ = io.WriteString(stderr, o.Stderr)
	return o.Exit
}

// sleeper starts this program again as a hung hook with an empty input, in the
// caller's process tree.
func sleeper() (*subprocess.Process, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return subprocess.Start(context.Background(), subprocess.Spec{
		Argv: append([]string{self}, Options{Hang: true}.Args()...), Env: os.Environ(),
		Launch: sandbox.Trusted("stubhook: the stub's own sleeping child"),
	})
}

func appendRecord(path string, r Record) error {
	if path == "" {
		return nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// Build compiles the stub's program and returns its absolute path.
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}

// Missing is an absolute path that names no program, for a start failure.
func Missing(t testing.TB) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "no-such-hook")
}

// Records reads the runs recorded in path so far, none when it does not exist.
func Records(t testing.TB, path string) []Record {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []Record
	for line := range strings.Lines(string(b)) {
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("stubhook: record %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

// hangLimit ends a hung stub that nothing stopped, so a broken test leaves no
// process behind for long.
const hangLimit = 10 * time.Minute

// Main is the program: it plays its arguments and returns the exit code.
func Main() int {
	o, err := Parse(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "stub-hook:", err)
		return 1
	}
	ctx, stop := context.WithTimeout(context.Background(), hangLimit)
	defer stop()
	return Run(ctx, o, os.Stdin, os.Stdout, os.Stderr)
}
