//go:build !linux

package cli

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"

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

// procStartInTerminal starts `<exe> --home home web --port 0 --no-open` on a
// terminal of its own (subprocess.StartTerminal: a pseudoconsole on Windows), so
// its standard error is a terminal and it prints its launch link there, and signs
// in with it; end asks the host to end, as SIGTERM does.
func procStartInTerminal(t *testing.T, exe, home string, end func(*subprocess.Terminal) error) *procHost {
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
			t.Errorf("closing the host's terminal: %v", err)
		}
		<-read
	})
	p := &procHost{t: t, exited: term.Exited(), end: func() error { return end(term) }}
	p.signIn(screen.text, func() string { return "" })
	return p
}
