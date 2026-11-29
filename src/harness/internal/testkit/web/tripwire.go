package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
)

// Tripwires is what a lane run must leave empty (DH-D-WEBAPP-6): a test whose
// record has any non-empty field fails, even when every assertion it made held.
type Tripwires struct {
	// ConsoleErrors are the page's console errors and uncaught exceptions, and
	// any fault of the browser's recording (an incomplete record is no proof).
	ConsoleErrors []string `json:"consoleErrors,omitempty"`
	// UnusedRecordings are the replay's recorded replies the run never asked for.
	UnusedRecordings []string `json:"unusedRecordings,omitempty"`
	// Resets are the stream's reset events the page received: the server could
	// not resume the page's cursor, so it refetched the transcript.
	Resets []string `json:"resets,omitempty"`
}

// Empty reports whether no tripwire fired.
func (w Tripwires) Empty() bool {
	return len(w.ConsoleErrors) == 0 && len(w.UnusedRecordings) == 0 && len(w.Resets) == 0
}

// Check fails t once for each field of w that is not empty.
func (w Tripwires) Check(t testing.TB) {
	t.Helper()
	for _, f := range []struct {
		name string
		got  []string
	}{
		{"ConsoleErrors", w.ConsoleErrors},
		{"UnusedRecordings", w.UnusedRecordings},
		{"Resets", w.Resets},
	} {
		if len(f.got) > 0 {
			t.Errorf("web: tripwire %s fired %d time(s):\n  %s", f.name, len(f.got), strings.Join(f.got, "\n  "))
		}
	}
}

// resetsKey is the sessionStorage key resetRecorder appends to; sessionStorage
// outlives a reload of the tab, so resets before a reload are still counted.
const resetsKey = "dsh-tripwire-resets"

// resetRecorder runs before every document (Browser.BeforeEachDocument, which
// CSP does not govern): it wraps EventSource so every stream the page opens
// also records each reset event it receives, without changing what the page's
// own listeners see.
const resetRecorder = `(() => {
  const ES = window.EventSource;
  if (typeof ES !== 'function' || ES.dshTripwire) {
    return;
  }
  class Watched extends ES {
    constructor(url, init) {
      super(url, init);
      this.addEventListener('reset', (e) => {
        try {
          const list = JSON.parse(sessionStorage.getItem('` + resetsKey + `') || '[]');
          list.push(String(url) + ' ' + String(e.data || ''));
          sessionStorage.setItem('` + resetsKey + `', JSON.stringify(list));
        } catch (_) {
          console.error('web tripwire: could not record a reset');
        }
      });
    }
  }
  Watched.dshTripwire = true;
  window.EventSource = Watched;
})()`

// drainTasks resolves after the page's queued tasks have run (three rounds of a
// MessageChannel round trip and a 16ms timer, as testkit/browser drains before
// Close), so a reset event already delivered is recorded before readResets.
const drainTasks = `(async () => {
  for (let i = 0; i < 3; i++) {
    await new Promise((resolve) => {
      const ch = new MessageChannel();
      ch.port1.onmessage = () => { ch.port1.close(); resolve(); };
      ch.port2.postMessage(0);
    });
    await new Promise((resolve) => setTimeout(resolve, 16));
  }
  return 'drained';
})()`

// readResets is the recorded resets as a JSON array; empty off the origin.
const readResets = `(() => { try { return sessionStorage.getItem('` + resetsKey + `') || '[]'; } catch (_) { return '[]'; } })()`

func parseResets(s string) ([]string, error) {
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("web: the recorded resets %q: %w", s, err)
	}
	return out, nil
}

// unusedRecordings compares the replies recorded in dir/session.jsonl with the
// requests the replay wrote to requests: each reply past the last request is
// unused. The replay itself refuses an unused reply only when it unloads,
// which a stopped host may never reach, so the count is taken here.
func unusedRecordings(dir, requests string) ([]string, error) {
	path := filepath.Join(dir, replay.SessionFile)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	turns, err := replay.Load(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	asked, err := filepath.Glob(filepath.Join(requests, "*.json"))
	if err != nil {
		return nil, err
	}
	var out []string
	for i := len(asked); i < len(turns); i++ {
		out = append(out, fmt.Sprintf("%s: reply %d of %d was never requested", path, i+1, len(turns)))
	}
	return out, nil
}
