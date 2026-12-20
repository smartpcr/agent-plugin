// Package stubplugin is the service:stub-plugin fixture: a protocol v1 plugin
// built from wire/plugin/kit's scriptable fake, run as a real child process
// (cmd/stub-plugin, built by Build) so a test drives the host-side session
// (wire/plugin/proto) over the child's standard streams.
package stubplugin

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Package is the import path of the stub's program, for Build.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin/cmd/stub-plugin"

// Options configure the stub's program.
type Options struct {
	Name, Version string // the identity it answers initialize with
	// TextFile, when set, makes the stub offer one tool, greet, answering with the
	// file's text; a relative path is read from the working directory at each call.
	TextFile string
	// Request, when set, is a plugin-to-host request the stub sends once
	// initialized arrives, with Params (JSON). It then logs one line,
	// "stub-plugin: <method> -> <outcome>", the outcome being ok or the reason.
	Request, Params string
	// ExitAfter, when set, makes the stub crash (exit code 3) this long after
	// initialized arrives.
	ExitAfter time.Duration
	// HangPings makes the stub never answer ping: alive, but hung.
	HangPings bool
	// Nested, when set with TextFile, makes greet call this host tool through
	// host/callTool (no arguments) and append its answer.
	Nested string
	// EnvFile, when set, makes the stub write its environment there at start,
	// one NAME=value per line, so a test sees what the host passed it.
	EnvFile string
	// StderrEnv, when set, makes the stub print that variable's value to its
	// standard error at start, as a careless plugin would.
	StderrEnv string
	// Skill, when set, makes the stub provide that skill (skills.provide), its
	// text "# <Skill>" then "Steps the stub plugin gives for <Skill>.".
	Skill string
	// Subscribe, when set, makes the stub subscribe to these event types once
	// initialized (session.events.read); every notification it then gets, and
	// the outcome of each request it makes, is a JSON line in EventsFile.
	Subscribe  []string
	EventsFile string
	// Record, when set, makes the stub append record Record (with the event's
	// seq) into each event's session, then try the session "elsewhere".
	Record string
	// Announce, when set, makes the stub's first event replace its tools and
	// skills with one tool and one skill of that name, sending tools/changed
	// and skills/changed.
	Announce string
	// Burst, with Announce, sends tools/changed that many times instead of once.
	Burst int
	// StallList, with Announce, makes the listings after the announcement
	// never answer. Each such listing is noted {"listed": method} in
	// EventsFile either way.
	StallList bool
	// SlowUntil, when set, is the slow-consumer mode: at its first host
	// notification the stub notes {"stalled":<method>} in EventsFile and stops
	// reading until the file SlowUntil exists, so the host's writes back up
	// while a test commits events.
	SlowUntil string
	// RecordOwner, with Record, sends an "owner" field naming this other
	// plugin in each record's host/appendRecord params, as a plugin forging
	// another's records would; the host sets the owner itself.
	RecordOwner string
}

// Flags renders o as the program's command-line arguments.
func (o Options) Flags() []string {
	f := []string{"-name", o.Name, "-version", o.Version}
	if o.EnvFile != "" {
		f = append(f, "-env-file", o.EnvFile)
	}
	if o.Skill != "" {
		f = append(f, "-skill", o.Skill)
	}
	if len(o.Subscribe) > 0 {
		f = append(f, "-subscribe", strings.Join(o.Subscribe, ","))
	}
	if o.Burst > 0 {
		f = append(f, "-burst", strconv.Itoa(o.Burst))
	}
	if o.StallList {
		f = append(f, "-stall-list")
	}
	for _, kv := range [][2]string{{"-events-file", o.EventsFile}, {"-record", o.Record}, {"-announce", o.Announce},
		{"-slow-until", o.SlowUntil}, {"-record-owner", o.RecordOwner}} {
		if kv[1] != "" {
			f = append(f, kv[0], kv[1])
		}
	}
	if o.StderrEnv != "" {
		f = append(f, "-stderr-env", o.StderrEnv)
	}
	if o.TextFile != "" {
		f = append(f, "-text-file", o.TextFile)
	}
	if o.Request != "" {
		f = append(f, "-request", o.Request, "-params", o.Params)
	}
	if o.ExitAfter > 0 {
		f = append(f, "-exit-after", o.ExitAfter.String())
	}
	if o.HangPings {
		f = append(f, "-hang-pings")
	}
	if o.Nested != "" {
		f = append(f, "-nested", o.Nested)
	}
	return f
}

// Build compiles the stub's program and returns its absolute path.
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}

// Process is a started stub: the host reads Stdout and writes Stdin.
type Process struct {
	Stdout io.Reader
	Stdin  io.Writer
	Stderr *testkit.Buffer
	Proc   *subprocess.Process
}

// Start runs argv (the binary, absolute, and its flags) in dir through
// world/subprocess. When the test ends standard input closes, the program has
// launcher.Grace to exit, and its tree is stopped; a surviving tree fails the test.
func Start(t testing.TB, argv []string, dir string) *Process {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		t.Fatal(err)
	}
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: secret.NewStore()})
	proc, err := subprocess.Start(context.Background(), subprocess.Spec{
		Argv: argv, Dir: dir, Env: env, Stdin: inR, Stdout: outW, Stderr: errW, Grace: launcher.Grace,
		Launch: sandbox.Trusted("stubplugin: the stub plugin, built by the test"),
	})
	closeAll(inR, outW, errW)
	if err != nil {
		closeAll(inW, outR, errR)
		t.Fatalf("stubplugin: start %s: %v", argv[0], err)
	}
	p := &Process{Stdout: outR, Stdin: inW, Stderr: &testkit.Buffer{}, Proc: proc}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(p.Stderr, errR)
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		grace := time.Duration(0)
		select {
		case <-proc.Exited():
		case <-time.After(launcher.Grace):
			grace = launcher.Grace
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*launcher.Grace)
		defer cancel()
		if err := proc.StopTree(ctx, grace); err != nil {
			t.Errorf("stubplugin: the tree of %s outlives the test: %v", argv[0], err)
		}
		_ = proc.Wait()
		closeAll(outR, errR)
		<-drained
	})
	return p
}

func closeAll(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
