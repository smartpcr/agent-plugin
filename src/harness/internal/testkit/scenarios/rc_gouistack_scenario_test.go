//go:build scenario

package scenarios

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestPagePolicyHoldsWithTerminal is the DH-E-GOUISTACK-3 scenario
// (docs/harness/libs/go-ui-stack.md; DH-LIB-GOUISTACK-R2/R4/R9 and the
// browser half of DH-LIB-XTERMJS-R3/R5/R6; authored and run in DH-S-48, 48.4).
//
// Given the candidate, a recording server, the pinned Chromium recording every
// securitypolicyviolation, and a replayed session whose output carries script
// elements, handler, hx-get and hx-swap-oob attributes, an element with a real
// region's id, a style element and a remote image (pointing at {recorder}),
// When the session, settings and terminal views open, the terminal is typed
// into, a program asks for the cursor position, the theme changes and the
// terminal element is removed,
// Then no request the content asked for reaches the recorder or the host, no
// region it named changes, every violation is one the content caused; the
// terminal draws, fits, takes input in its frame, the program gets one reply,
// the theme change keeps the shell and the program's colours, and the
// element's removal closes its WebSocket.
// Cleanup: the host and the recorder stop; the home by scenario.Run.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_GOUISTACK3_SEED over {origin}, {recorder}
// and {out} writing {"session":""}; DSH_SCENARIO_GOUISTACK3_UI over {step}
// (pages), {origin}, {session}, {recorder} and {out} writing
// {"violations":[{"cause":"content","text":""}],"contentRequests":[],
// "changedRegions":[],"drawn":false,"fits":false,"inputInFrame":false,
// "cursorReplies":0,"themeKept":false,"socketClosedOnRemove":false}.
//
//dsh:scenario DH-E-GOUISTACK-3
func TestPagePolicyHoldsWithTerminal(t *testing.T) {
	scenario.Run(t, "DH-E-GOUISTACK-3", scenario.Needs{Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_GOUISTACK3_SEED", "DSH_SCENARIO_GOUISTACK3_UI"}}, func(s *scenario.S) {
		var mu sync.Mutex
		var recorded []string
		rec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			recorded = append(recorded, r.Method+" "+r.URL.String())
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(rec.Close)
		r := startRC(t, s, s.Home, s19NoOpen)
		vars := map[string]string{"origin": r.origin, "recorder": rec.URL}
		var seeded struct{ Session string }
		operatorJSON(t, "DSH_SCENARIO_GOUISTACK3_SEED", "replays the hostile session", vars, &seeded)
		vars["session"] = seeded.Session
		var x struct {
			Violations                                                 []struct{ Cause, Text string }
			ContentRequests, ChangedRegions                            []string
			Drawn, Fits, InputInFrame, ThemeKept, SocketClosedOnRemove bool
			CursorReplies                                              int
		}
		rcDrive(t, s, "DSH_SCENARIO_GOUISTACK3_UI", "pages", vars, &x)
		for _, v := range x.Violations {
			if v.Cause != "content" {
				t.Errorf("a violation the hostile content did not cause: %+v", v)
			}
		}
		if len(x.ContentRequests) > 0 || len(x.ChangedRegions) > 0 {
			t.Errorf("the content was not inert: requests %q, changed regions %q", x.ContentRequests, x.ChangedRegions)
		}
		if !x.Drawn || !x.Fits || !x.InputInFrame || x.CursorReplies != 1 || !x.ThemeKept || !x.SocketClosedOnRemove {
			t.Errorf("the terminal: drawn %v, fits %v, input in frame %v, cursor replies %d (want 1), theme kept %v, socket closed on remove %v",
				x.Drawn, x.Fits, x.InputInFrame, x.CursorReplies, x.ThemeKept, x.SocketClosedOnRemove)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(recorded) > 0 {
			t.Errorf("the recording server saw requests the content asked for: %q", recorded)
		}
	})
}

// TestDshOpensSystemBrowser is the DH-E-GOUISTACK-4 scenario (go-ui-stack.md;
// DH-LIB-GOUISTACK-R10/R14/R15 and the browser half of DH-LIB-ELECTRON-R1/R2;
// authored and run in DH-S-48, 48.3). Edge rows run where the Windows lane
// pins it; Firefox is the manual checklist; Safari waits for the macOS return
// stage.
//
// Given the candidate with the replay provider, a home, and the pinned browser
// with a fresh profile as the system default,
// When bare `dsh` runs; a turn runs; the tab idles past every timeout; the
// three stream cuts of DH-E-GOUISTACK-1 repeat; a terminal opens; a hidden
// tab gets an approval turn's notification, which is selected; `dsh` runs a
// second time; the UI is installed and opened; then, with no host, `dsh` runs
// with the launch disabled,
// Then one tab shows the session after the token exchange with no token in the
// address or history; the answer streams and the stream is open after the
// wait; after each cut every seq is there once and in order (checked against
// the session's persisted log: each cut a gap-free start of it, none shorter
// than the one before, the last, taken after the turn closed, all of it); the terminal
// echoes; one notification names the session and the approval with no
// transcript text and its selection focuses the tab; the second run exits 0 on
// the same origin; the installed window shows the same UI under the same
// cookie; the last run prints the URL and opens nothing.
// Cleanup: the hosts stop, no process remains; the driver removes the app.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_GOUISTACK4_UI over {step}
// (open|idle|cuts|terminal|notify|second|installed|no-launch), {origin} and
// {out} writing {"tabs":0,"address":"","history":[],"sessionShown":false,
// "streamed":false,"openAfterIdle":false,"session":"","after":0,"cuts":[[1,2]],"echoed":false,
// "notifications":[],"title":"","transcriptShown":false,"focused":false,"origin":"",
// "installs":true,"sameUI":false,"sameCookie":false,"newTabs":0}, the notify
// step's title being the session title the tab shows; the cuts
// step writes {out} once the turn of its last cut has closed, with after the
// #stream-cursor data-after the first tab was drawn with and each cut the seq of
// every session event its stream delivered since, by the end of that cut.
//
//dsh:scenario DH-E-GOUISTACK-4
func TestDshOpensSystemBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-GOUISTACK-4", scenario.Needs{Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_GOUISTACK4_UI"}}, func(s *scenario.S) {
		h, origin := startLaunching(t, s)
		type report struct {
			Tabs, NewTabs                                                  int
			After                                                          int64
			Address, Origin, Session, Title                                string
			History, Notifications                                         []string
			Cuts                                                           [][]int64
			SessionShown, Streamed, OpenAfterIdle, Echoed, TranscriptShown bool
			Focused, Installs, SameUI, SameCookie                          bool
		}
		step := func(name string) report {
			t.Helper()
			var x report
			rcDrive(t, s, "DSH_SCENARIO_GOUISTACK4_UI", name, map[string]string{"origin": origin}, &x)
			return x
		}
		if x := step("open"); x.Tabs != 1 || !x.SessionShown || !tokenFree(append(x.History, x.Address)...) {
			t.Errorf("want one tab on the session with no token in the address or history, got %+v", x)
		}
		if x := step("idle"); !x.Streamed || !x.OpenAfterIdle {
			t.Errorf("want the answer streamed and the stream open after the idle wait, got %+v", x)
		}
		if x := step("cuts"); len(x.Cuts) != 3 || x.Session == "" {
			t.Errorf("want three stream cuts of a named session, got %d of %q", len(x.Cuts), x.Session)
		} else {
			want := rcStoredSeqs(t, s, s.Home, x.Session)
			for i, seqs := range x.Cuts {
				last := i == len(x.Cuts)-1
				if err := rcSeqs(want, x.After, seqs, last); err != nil {
					t.Errorf("after cut %d the tab does not show the persisted seqs once and in order: %v", i+1, err)
				} else if i > 0 && len(seqs) < len(x.Cuts[i-1]) {
					t.Errorf("after cut %d the tab shows %d seqs, fewer than the %d after cut %d", i+1, len(seqs), len(x.Cuts[i-1]), i)
				}
			}
		}
		if x := step("terminal"); !x.Echoed {
			t.Error("the terminal did not echo")
		}
		if x := step("notify"); len(x.Notifications) != 1 || x.TranscriptShown || !x.Focused {
			t.Errorf("want one notification without transcript text whose selection focuses the tab, got %+v", x)
		} else if n := x.Notifications[0]; x.Title == "" || !strings.Contains(n, x.Title) || !strings.Contains(strings.ToLower(n), "approv") {
			t.Errorf("the notification %q does not name the session %q the tab shows and the approval", n, x.Title)
		}
		again := runDsh(t, time.Minute, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home)
		if x := step("second"); again.code != 0 || x.Origin != origin {
			t.Errorf("the second `dsh` exited %d and opened %q, want 0 on %s", again.code, x.Origin, origin)
		}
		if x := step("installed"); x.Installs && (!x.SameUI || !x.SameCookie) {
			t.Errorf("the installed window does not show the same UI under the same cookie: %+v", x)
		}
		_ = terminate(t, h)
		h.await(time.Minute)
		last := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home, "--layer", writeLayer(t, s19NoOpen))
		s.Cleanup(func() { _ = terminate(t, last); last.await(time.Minute) })
		storageLaunchLink(t, last, 2*time.Minute)
		if x := step("no-launch"); x.NewTabs != 0 {
			t.Errorf("with the launch disabled %d tabs opened", x.NewTabs)
		}
	})
}
