//go:build scenario

package scenarios

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// view3Seq and view3Head read the session page B serves: every transcript
// node's start seq, and the #stream-cursor naming the head of the cut the page
// was drawn at (ui/transcript views.go).
var (
	view3Seq  = regexp.MustCompile(`data-seq="(\d+)"`)
	view3Head = regexp.MustCompile(`id="stream-cursor" hidden data-after="(\d+)"`)
)

// TestSecondProcessListsAndSearchesALiveSession is DH-E-VIEW-3
// (e2e-scenarios.md "Views across processes"; DH-S-32 step 32.2).
//
// Given process A, an SDK host holding a session's write lease and running a
// turn on the signed-in client route, and process B, a listening web host on
// the same home,
// When B lists the sessions, opens the session page and searches for a word A
// just committed, while A's turn runs and after it ends,
// Then no page B draws shows a node seq above the head it names; the word is
// not found before A commits it and is found after; B's reads append no event;
// and while another process holds the database's write lock, B answers one
// classified store/busy error and never a partial list.
//
// Inputs: DSH_SCENARIO_<route>_MODEL; DSH_SCENARIO_VIEW3_LAYER a layer over
// {route} registering that client route on the SQLite store, for both
// processes; DSH_SCENARIO_WEB_ARGS (startWebHost); DSH_SCENARIO_VIEW3_SEARCH a
// token-free path on B over {q} that answers the session search and names each
// hit's session id; DSH_SCENARIO_VIEW3_LOCK a command over {db} and {ready}
// that takes an exclusive write lock on that database, then creates the file
// {ready} names, and holds the lock until it is stopped.
//
//dsh:scenario DH-E-VIEW-3
func TestSecondProcessListsAndSearchesALiveSession(t *testing.T) {
	layerT := need(t, "DSH_SCENARIO_VIEW3_LAYER", "a layer over {route} registering that client route on the SQLite store")
	searchT := need(t, "DSH_SCENARIO_VIEW3_SEARCH", "a token-free path on the web host over {q} answering the session search with each hit's session id")
	lockT := need(t, "DSH_SCENARIO_VIEW3_LOCK", "a command over {db} and {ready} taking an exclusive write lock on that SQLite database, then creating the file {ready}, and holding the lock until stopped")
	if !strings.Contains(lockT, "{ready}") {
		t.Fatalf("DSH_SCENARIO_VIEW3_LOCK names no {ready} file to create once it holds the write lock: %s", lockT)
	}
	bin := dshBinary(t)
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		home := filepath.Join(t.TempDir(), "home")
		layer := writeLayer(t, expand(layerT, map[string]string{"route": r.ID}))
		a := startSDK(t, bin, nil, []string{"--home", home, "--layer", layer})
		session := a.create(t, &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)})
		a.keepExport(t, session)
		b := startWebHost(t, bin, home, nil, layer)
		c := storageSignIn(t, t.Context(), b.link)

		word := fmt.Sprintf("viewthree%d", time.Now().UnixNano())
		search := func() bool {
			t.Helper()
			code, body := c.send(http.MethodGet, expand(searchT, map[string]string{"q": url.QueryEscape(word)}), nil, "application/json")
			if code != http.StatusOK {
				t.Fatalf("B's search for %q answered %d: %s", word, code, body)
			}
			return strings.Contains(string(body), session)
		}
		if search() {
			t.Fatalf("B found %q before A committed it", word)
		}

		receipt := a.prompt(t, session, "Reply with exactly the word "+word+" and nothing else.")
		done := func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return slices.ContainsFunc(a.runs, func(n protocol.RunCompletedNotification) bool { return n.Run.MessageID == receipt.MessageID })
		}
		// A page counts as read during the turn only when the turn had not
		// completed before B's read began.
		deadline := time.Now().Add(ctxTurnWithin)
		during := 0
		for pages := 0; ; pages++ {
			running := !done()
			view3Page(t, c, session)
			if running {
				during++
			}
			if !running && pages > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("A's turn for %q did not complete within %s of B's polling (%d pages read)", word, ctxTurnWithin, pages+1)
			}
			<-time.After(250 * time.Millisecond)
		}
		if during == 0 {
			t.Fatalf("B read no session page while A's turn for %q was still running", word)
		}
		run := a.awaitRun(t, session, receipt, ctxTurnWithin)
		logInvocations(t, inRun(a.history(t, session), run.FirstSeq, run.LastSeq))
		if !search() {
			t.Fatalf("B did not find %q after A committed it", word)
		}

		before := len(a.history(t, session))
		var page struct {
			Sessions []view3Listed `json:"sessions"`
		}
		if code, body := c.call(http.MethodGet, "/sessions", nil, &page); code != http.StatusOK ||
			!slices.Contains(page.Sessions, view3Listed{ID: session}) {
			t.Fatalf("B's list answered %d without A's session: %s", code, body)
		}
		view3Page(t, c, session)
		search()
		if after := len(a.history(t, session)); after != before {
			t.Fatalf("B's reads appended %d events to A's session", after-before)
		}

		ready := filepath.Join(t.TempDir(), "lock.ready")
		lock := startShellTree(t, expand(lockT, map[string]string{"db": filepath.Join(home, "dsh.db"), "ready": ready}))
		view3AwaitLock(t, lock.Process.Exited(), ready, time.Minute)
		code, body := c.send(http.MethodGet, "/sessions", nil, "application/json")
		if err := lock.Stop(); err != nil {
			t.Logf("stopping the lock holder: %v", err)
		}
		if code/100 == 2 || !strings.Contains(string(body), "store/busy") || strings.Contains(string(body), `"sessions"`) {
			t.Fatalf("B's list under a held write lock answered %d %s, want one store/busy error and no list", code, body)
		}
		if code, body := c.call(http.MethodGet, "/sessions", nil, nil); code != http.StatusOK {
			t.Fatalf("B's list after the lock was released answered %d: %s", code, body)
		}
	})
}

// view3AwaitLock waits until the lock holder creates its ready file, the sign it
// holds the write lock, and fails when the holder exits first or within passes.
func view3AwaitLock(t *testing.T, exited <-chan struct{}, ready string, within time.Duration) {
	t.Helper()
	deadline := time.After(within)
	for {
		if _, err := os.Stat(ready); err == nil {
			return
		}
		select {
		case <-exited:
			t.Fatalf("the lock holder exited before creating %s", ready)
		case <-deadline:
			t.Fatalf("the lock holder did not create %s within %v", ready, within)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// view3Listed is a session of B's list, by id alone.
type view3Listed struct {
	ID string `json:"id"`
}

// view3Page opens the session page on B and fails when a node it draws starts
// above the head the page names.
func view3Page(t *testing.T, c *storageClient, session string) {
	t.Helper()
	code, body := c.send(http.MethodGet, "/sessions/"+url.PathEscape(session), nil, "text/html")
	if code != http.StatusOK {
		t.Fatalf("B's session page answered %d: %s", code, body)
	}
	m := view3Head.FindSubmatch(body)
	if m == nil {
		t.Fatalf("B's session page names no head:\n%s", body)
	}
	head, _ := strconv.ParseInt(string(m[1]), 10, 64)
	for _, s := range view3Seq.FindAllSubmatch(body, -1) {
		if seq, _ := strconv.ParseInt(string(s[1]), 10, 64); seq > head {
			t.Fatalf("B's session page shows seq %d above the head %d it read", seq, head)
		}
	}
}
