//go:build scenario

package scenarios

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req is the request type the product renderer and message catalogue take; the golden is computed from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/render render.Markdown is the renderer whose default-config output is the golden the browser leg is compared with
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
)

// corpusDir is the TC-11g sanitizer corpus of internal/ui/render, relative to
// this package: the scenario's fixtures (implementation-plan Stage 4.1).
var corpusDir = filepath.Join("..", "..", "ui", "render", "testdata", "corpus")

// corpusFitsDefault is the corpus test's MaxBytes: a case at or below it renders
// the same under the product's default render.Config, so its golden is what the
// browser shows (render_test.go corpusConfig). A larger case (oversized) is cut
// in its golden but not by the product, so its expectation is rendered with
// render.Markdown's default config instead.
const corpusFitsDefault = 2048

// remoteOrigin matches every remote address the replay replaces with
// {recorder}. The oracle applies the same substitution to the expected and the
// shown text (oracleText), so a compliant replay compares equal whatever origin
// the recorder has.
var remoteOrigin = regexp.MustCompile(`https?://[A-Za-z0-9.-]+(:[0-9]+)?`)

// oracleText is s as the oracle compares it: every remote origin replaced with
// {recorder} and white space squashed.
func oracleText(s string) string {
	return squash(remoteOrigin.ReplaceAllString(s, "{recorder}"))
}

// TestHostileOutputIsInertInBrowser is the DH-E-UICONV-2 scenario
// (docs/harness/areas/ui-conversation.md; DH-D-UICONV-2; tech-spec sec. 4.5:
// authored in DH-S-21, run in DH-S-48): hostile model and tool output is inert
// in a real browser. Its fixtures are the committed TC-11g corpus and goldens.
//
// Given the built dsh, a local recording server, and a replayed session whose
// assistant text, reasoning, tool output, tool arguments, question text and plan
// carry every corpus case (DSH_SCENARIO_UICONV2_SEED replays it, with
// {recorder} substituted for every remote address in the cases),
// When each supported browser opens the session while it streams and after it
// settled, opens every card, the plan document and the question review, and
// loads an older page (DSH_SCENARIO_UICONV2_UI),
// Then every case's text is visible as text (its golden's text content, or the
// default rendering's for oversized; remote origins read as {recorder} on both
// sides, oracleText), no
// securitypolicyviolation is recorded, no script ran, no region the content named
// changed, the stream cursor is intact, and neither the recording server nor the
// host's request log saw a request the content asked for.
// Cleanup: the host and the recording server are stopped; the home and the
// browser profiles are removed by scenario.Run and the operator command; request
// logs and violation records stay in the report on failure.
//
// Inputs: DSH_SCENARIO_UICONV2_SEED, a command over {origin}, {corpus} (the
// corpus directory), {recorder} (the recording server's origin) and {out} that
// replays the hostile session and writes {"session":""} to {out};
// DSH_SCENARIO_UICONV2_UI, a command over {origin}, {session}, {recorder} and
// {out} that drives every supported browser and writes {"cases":{"<case>":
// "<visible text>"},"violations":[],"scriptRan":false,"changedRegions":[],
// "cursorIntact":true,"contentRequests":[]} to {out}, contentRequests being the
// host request log lines the content caused.
//
//dsh:scenario DH-E-UICONV-2
func TestHostileOutputIsInertInBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-UICONV-2", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_UICONV2_SEED", "DSH_SCENARIO_UICONV2_UI"},
	}, func(s *scenario.S) {
		corpus, err := filepath.Abs(corpusDir)
		if err != nil {
			t.Fatal(err)
		}
		want := corpusText(t, corpus)

		var mu sync.Mutex
		var recorded []string
		rec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			recorded = append(recorded, r.Method+" "+r.URL.String())
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}))
		// Close stops the listener and waits for the handlers. Scenario cleanups
		// run last first, so the host's (registered below) stops it before this
		// runs, and a failed release fails the scenario's row. The release is
		// proved by the listener's Accept returning net.ErrClosed, not by dialing
		// its address, which the OS may already have reused.
		s.Cleanup(func() {
			rec.Close()
			if c, err := rec.Listener.Accept(); !errors.Is(err, net.ErrClosed) {
				if c != nil {
					_ = c.Close()
				}
				s.Errorf("the recording server's listener is not closed after Close: Accept returned %v", err)
			}
		})
		// The test's own release of the listener (QG-5); Close is idempotent, so
		// after the scenario cleanup above it only confirms the server is closed.
		t.Cleanup(rec.Close)

		h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home, "web")
		s.Cleanup(func() {
			_ = terminate(t, h)
			h.await(time.Minute)
		})
		origin := originOf(h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) }))

		var seeded struct {
			Session string `json:"session"`
		}
		operatorJSON(t, "DSH_SCENARIO_UICONV2_SEED", "replays the hostile session", map[string]string{"origin": origin, "corpus": corpus, "recorder": rec.URL}, &seeded)
		if seeded.Session == "" {
			t.Fatal("DSH_SCENARIO_UICONV2_SEED named no session")
		}

		var got struct {
			Cases           map[string]string `json:"cases"`
			Violations      []string          `json:"violations"`
			ScriptRan       bool              `json:"scriptRan"`
			ChangedRegions  []string          `json:"changedRegions"`
			CursorIntact    bool              `json:"cursorIntact"`
			ContentRequests []string          `json:"contentRequests"`
		}
		operatorJSON(t, "DSH_SCENARIO_UICONV2_UI", "drives the browsers over the hostile session", map[string]string{"origin": origin, "session": seeded.Session, "recorder": rec.URL}, &got)

		for _, miss := range notShown(want, got.Cases) {
			t.Error(miss)
		}
		if len(got.Violations) > 0 {
			t.Errorf("securitypolicyviolation events: %q", got.Violations)
		}
		if got.ScriptRan {
			t.Error("a script from the content ran")
		}
		if len(got.ChangedRegions) > 0 {
			t.Errorf("regions the content named changed: %q", got.ChangedRegions)
		}
		if !got.CursorIntact {
			t.Error("the stream cursor did not survive the content")
		}
		if len(got.ContentRequests) > 0 {
			t.Errorf("the host's request log holds requests the content asked for: %q", got.ContentRequests)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(recorded) > 0 {
			t.Errorf("the recording server saw requests the content asked for: %q", recorded)
		}
	})
}

// notShown names each case of want whose text, after oracleText, is not in the
// browser's shown text for it, after the same normalisation.
func notShown(want, shown map[string]string) []string {
	var miss []string
	for name, text := range want {
		got, ok := shown[name]
		if !ok {
			miss = append(miss, "case "+name+": the browser report does not show it")
			continue
		}
		if !strings.Contains(oracleText(got), text) {
			miss = append(miss, "case "+name+": the hostile text is not visible as text\n shown "+oracleText(got)+"\n want  "+text)
		}
	}
	return miss
}

// corpusText maps every corpus case to the oracleText of what a browser shows
// of it: its golden's text content, or for a case larger than
// corpusFitsDefault, the text content of render.Markdown's default rendering.
// A case without an expectation is a failure, not a skip.
func corpusText(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("the TC-11g corpus: %v", err)
	}
	cases := map[string]string{}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".md")
		if !ok {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		golden, err := os.ReadFile(filepath.Join(dir, name+".golden"))
		if err != nil {
			t.Fatalf("case %s has no golden: %v", name, err)
		}
		if len(src) > corpusFitsDefault {
			golden = []byte(render.Markdown(ui.Req{Lang: "en"}, string(src)).String())
		}
		doc, err := html.Parse(strings.NewReader(string(golden)))
		if err != nil {
			t.Fatalf("golden %s: %v", name, err)
		}
		var b strings.Builder
		for n := range doc.Descendants() {
			if n.Type == html.TextNode {
				b.WriteString(n.Data)
			}
		}
		cases[name] = oracleText(b.String())
	}
	if len(cases) == 0 {
		t.Fatalf("no corpus case in %s", dir)
	}
	return cases
}

// squash collapses every run of white space to one space and trims the ends.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }
