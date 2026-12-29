//go:build scenario

package scenarios

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	//lint:ignore scenarioimport the page's request log is the browser driver's type, as in host_browser_test.go
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// promptSessionsEnv names the number of sessions TestEveryPromptReachesTheModel
// opens; unset is two.
const promptSessionsEnv = "DSH_SCENARIO_PROMPT_SESSIONS"

// promptWithin bounds the wait from a prompt's click to its model request.
const promptWithin = 20 * time.Second

// newPromptModel is a stub model on loopback that answers every request with
// one short text, and the number of requests it had.
func newPromptModel(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	asked := &atomic.Int64{}
	m := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: text\ndata: {\"text\":\"done\"}\n\nevent: usage\ndata: {\"input\":8,\"output\":4}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(m.Close)
	return m.URL, asked
}

// within polls cond for at most d.
func within(t *testing.T, d time.Duration, cond func() bool) bool {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); hold(t, 50*time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// promptPage is the page state P-266 (5) asks for when a prompt reached no
// model: its URL, what the composer holds, whether its island is ready, the
// connection indicator, the end of its transcript, and its last 12 requests.
func promptPage(b *browser.Browser) string {
	state, err := browser.Eval[string](b, `JSON.stringify({ url: location.href, composer: document.querySelector('#composer-text')?.value ?? null,
  ready: document.querySelector('dsh-composer')?.dataset.ready ?? null, state: document.querySelector('#ui-state')?.dataset.state ?? null,
  transcript: (document.querySelector('#transcript')?.innerText ?? '').slice(-600) })`)
	var out strings.Builder
	fmt.Fprintf(&out, "page %s (%v); last requests:", state, err)
	rs := b.Evidence().Requests
	for _, r := range rs[max(0, len(rs)-12):] {
		fmt.Fprintf(&out, "\n  %s %s %d %s", r.Method, r.URL, r.Status, r.Failed)
	}
	return noLaunchToken(out.String())
}

// TestEveryPromptReachesTheModel guards the prompt helper of this package
// (P-266 (5)): on dsh web in real Chromium, two turns in each of the sessions
// are sent through (*chromium).prompt, and each has a model request within
// promptWithin of its click. A page that is still upgrading its composer
// swallows a prompt typed too early, so a helper that does not wait loses turns.
// It is a check of the test kit, no indexed scenario.
func TestEveryPromptReachesTheModel(t *testing.T) {
	sessions := 2
	if v := os.Getenv(promptSessionsEnv); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("%s=%q is no number of sessions", promptSessionsEnv, v)
		}
		sessions = n
	}
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	modelURL, asked := newPromptModel(t)
	home := filepath.Join(uiconvShortDir(t), "h") // the control socket is under it
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, bin, "--home", home,
		"--layer", writeLayer(t, s19NoOpen), "--layer", writeLayer(t, sideLayer(modelURL)), "web", "--port", "0")
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	origin := drive.signIn(t, h.waitFor(t, 2*time.Minute, "a launch link", human6Link))

	turns, failed := 0, 0
	for s := 1; s <= sessions; s++ {
		sideNewSessionOn(t, drive, origin, t.TempDir(), uiconvRoute, uiconvModel)
		b := drive.active(t)
		for n := 1; n <= 2; n++ {
			prompt := fmt.Sprintf("prompt-ready s%03d t%d end", s, n)
			from := asked.Load()
			drive.prompt(t, prompt)
			turns++
			if !within(t, promptWithin, func() bool { return asked.Load() > from }) {
				failed++
				t.Errorf("session %d turn %d: no model request within %v of the click; %s", s, n, promptWithin, promptPage(b))
				break
			}
			// The turn's own text shows in the transcript and has ended, so a late
			// request of this turn cannot count as one of the next. The composer is
			// ready again only on the page the send leads to: a fast turn can end on
			// the page before it, whose navigation would cut off the next session's
			// create.
			drive.awaitTrue(t, time.Minute, "the turn's end", tcComposerReady+` && `+uiconvIdle+` && document.querySelectorAll('#transcript .t-turn').length === `+strconv.Itoa(n)+` && document.querySelector('#transcript').textContent.includes(`+jsString(prompt)+`)`)
		}
	}
	t.Logf("prompts: %d sessions, %d turns, %d failed turns", sessions, turns, failed)
	if want := 2 * sessions; turns != want {
		t.Errorf("%d turns ran, want %d", turns, want)
	}
}
