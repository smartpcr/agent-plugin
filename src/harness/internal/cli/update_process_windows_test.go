package cli

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	wproc "github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// procVT matches the escape sequences a pseudoconsole writes around the text.
var procVT = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)

// procScreen is what a pseudoconsole showed, safe to read while it is written.
type procScreen struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *procScreen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// text is the screen without its escape sequences.
func (s *procScreen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return procVT.ReplaceAllString(s.b.String(), "")
}

// procStartHost starts `<exe> --home home web --port 0 --no-open` on a
// pseudoconsole of its own (subprocess.StartTerminal), so its standard error is
// a console and it prints its launch link there, and signs in with it; stop
// closes the pseudoconsole, which the host receives as CTRL_CLOSE_EVENT, its
// SIGTERM.
func procStartHost(t *testing.T, exe, home string) *procHost {
	t.Helper()
	term, err := subprocess.StartTerminal(t.Context(), subprocess.Spec{
		Argv:   []string{exe, "--home", home, "web", "--port", "0", "--no-open"},
		Dir:    t.TempDir(),
		Env:    subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
		Launch: sandbox.Trusted("the P-27 process proofs' own dsh build"),
	}, wproc.Size{Cols: 512, Rows: 64}) // wide enough that the link is not wrapped
	if err != nil {
		t.Fatal(err)
	}
	var screen procScreen
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			_, _ = screen.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := term.Close(ctx); err != nil {
			t.Errorf("closing the host's console: %v", err)
		}
		<-read
	})
	p := &procHost{t: t, exited: term.Exited(), end: func() error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return term.PTY().Hangup(ctx)
	}}
	p.signIn(screen.text, func() string { return "" })
	return p
}

// Scenario "Windows refuses two unsigned builds (P-27)": neither N nor N+1
// carries an Authenticode signature, so no publisher can be compared and
// `dsh update --yes` refuses with update/signature; the copy and the absent
// .previous file are unchanged, and the host started from the copy, still
// answering the same signed-in session, reports N with no restart pending.
func TestWindowsRefusesTwoUnsignedBuilds(t *testing.T) {
	n, next := procBuild(t, procN), procBuild(t, procNext)
	exe, home := procCopy(t, n), procHome(t)
	before := fileSum(t, exe)
	host := procStartHost(t, exe, home)
	if rel, restart := host.about(); rel != procN || restart {
		t.Fatalf("before the update the host reports %q, restart pending %v", rel, restart)
	}

	code, out := procUpdate(t, exe, procFeed(t, updatefeed.Valid, procNext, next))
	if code == 0 || !strings.Contains(out, string(update.ReasonSignature)) {
		t.Fatalf("exit %d, want a refusal naming %s:\n%s", code, update.ReasonSignature, out)
	}
	if fileSum(t, exe) != before {
		t.Fatal("the program file changed")
	}
	if _, err := os.Stat(exe + ".previous"); !os.IsNotExist(err) {
		t.Fatalf("a .previous file was left: %v", err)
	}
	if rel, restart := host.about(); rel != procN || restart {
		t.Fatalf("after the refusal the host reports %q, restart pending %v; want %s and none", rel, restart, procN)
	}
}
