package stubhook_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestMain is also the stub: a hanging stub starts its own executable again as
// its child, and in these tests that is this binary.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "-hang" {
		os.Exit(stubhook.Main())
	}
	os.Exit(m.Run())
}

func TestArgsParseBack(t *testing.T) {
	want := stubhook.Options{Record: "r", Exit: 7, Stdout: `{"a": 1}`, Stderr: "no", Hang: true, Child: true, Flood: 3, Die: true, Touch: "t"}
	got, err := stubhook.Parse(want.Args())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse(%q) = %+v, %v, want %+v", want.Args(), got, err, want)
	}
	if _, err := stubhook.Parse([]string{"-nope"}); err == nil {
		t.Fatal("an unknown flag was accepted")
	}
}

func TestRunRecordsAndAnswers(t *testing.T) {
	dir := t.TempDir()
	rec, touched := filepath.Join(dir, "rec"), filepath.Join(dir, "touched")
	if got := stubhook.Records(t, rec); got != nil {
		t.Fatalf("records before a run: %v", got)
	}
	var out, errOut bytes.Buffer
	code := stubhook.Run(t.Context(), stubhook.Options{Record: rec, Exit: 7, Flood: 3, Stdout: "yes", Stderr: "no", Touch: touched},
		strings.NewReader("{}\n"), &out, &errOut)
	if code != 7 || out.String() != "xxxyes" || errOut.String() != "no" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, &out, &errOut)
	}
	if got := stubhook.Records(t, rec); len(got) != 1 || got[0].Stdin != "{}\n" || got[0].PID != os.Getpid() || got[0].Dir == "" {
		t.Fatalf("records %+v", got)
	}
	if _, err := os.Stat(touched); err != nil {
		t.Fatal(err)
	}
}

func TestRunReportsWhatItCannotDo(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "absent", "f")
	var errOut bytes.Buffer
	if code := stubhook.Run(t.Context(), stubhook.Options{Touch: bad}, strings.NewReader(""), &errOut, &errOut); code != 0 || !strings.Contains(errOut.String(), "touch:") {
		t.Fatalf("a failed touch: exit %d, %q", code, &errOut)
	}
	if code := stubhook.Run(t.Context(), stubhook.Options{Record: bad}, strings.NewReader(""), &errOut, &errOut); code != 1 {
		t.Fatalf("a failed record: exit %d", code)
	}
	if code := stubhook.Run(t.Context(), stubhook.Options{}, iotest.ErrReader(errors.New("boom")), &errOut, &errOut); code != 1 {
		t.Fatalf("a failed read: exit %d", code)
	}
}

func TestHangEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	if code := stubhook.Run(ctx, stubhook.Options{Hang: true, Stdout: "never"}, strings.NewReader(""), &out, &out); code != 1 || out.Len() != 0 {
		t.Fatalf("exit %d, output %q", code, &out)
	}
}

func TestHangStartsASleepingChild(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := filepath.Join(t.TempDir(), "rec")
	var out bytes.Buffer
	if code := stubhook.Run(ctx, stubhook.Options{Record: rec, Hang: true, Child: true}, strings.NewReader(""), &out, &out); code != 1 {
		t.Fatalf("exit %d, output %q", code, &out)
	}
	pid := stubhook.Records(t, rec)[0].Child
	child, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	alive := subprocesstest.Alive(pid)
	if err := child.Kill(); err != nil || !alive {
		t.Fatalf("child %d: alive %v, kill: %v", pid, alive, err)
	}
	procwait.Until(t.Context(), t, func() bool { return !subprocesstest.Alive(pid) })
}

// The built program answers as Run does, refuses unknown flags, and with -die
// ends in a way no exit code of its own gives.
func TestTheProgram(t *testing.T) {
	bin := stubhook.Build(t)
	for _, c := range []struct {
		args []string
		want func(code int) bool
	}{
		{stubhook.Options{Exit: 7, Stdout: "yes"}.Args(), func(code int) bool { return code == 7 }},
		{[]string{"-nope"}, func(code int) bool { return code == 1 }},
		{stubhook.Options{Die: true, Exit: 7}.Args(), func(code int) bool { return code < 0 || code > 255 }},
	} {
		got, _ := subprocess.Run(t.Context(), subprocess.Spec{
			Argv: append([]string{bin}, c.args...), Env: subprocess.Env(os.Environ()), Launch: sandbox.Trusted("stubhook: the program under test"),
		}, subprocess.RunOptions{Timeout: time.Minute})
		if !got.Started || !c.want(got.ExitCode) {
			t.Errorf("%q: started %v, exit %d", c.args, got.Started, got.ExitCode)
		}
	}
	if _, err := os.Stat(stubhook.Missing(t)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Missing names a file: %v", err)
	}
}
