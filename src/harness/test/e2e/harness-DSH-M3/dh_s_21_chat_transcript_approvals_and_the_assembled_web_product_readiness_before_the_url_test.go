//go:build e2e

package e2e

// The assembled web product's readiness (C84, DH-T-WEBAPP-2, TC-14s, flow F1):
// the real dsh, built from this checkout by testkit/dshbin and started by
// testkit/launcher as `dsh web --port 0 --no-open` on a testkit/temphome home,
// prints its launch link only once the launch is ready, so the first request
// through that link is served by the whole host. dsh prints the link only on a
// character device, so it runs on the pseudo-terminal this test binary hosts
// (tchHostTerminal), as the tool-card restart does.

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// webReadyLine is the launch's readiness report (boot's audit), written before
// Ready closes and so before host.launch prints the link.
const webReadyLine = "dsh: audit: outbound permits:"

// TC-14s: the URL dsh web prints answers at once: an immediate GET / through it
// is the shell page, never a refused connection, and the host's log shows the
// readiness report before the URL line.
//
//dsh:test DH-T-WEBAPP-2
func TestE2E_WebProductPrintsURLOnlyWhenReady(t *testing.T) {
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	bin := launcher.Build(t, mod, dshbin.DshPackage)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := temphome.New(tchShortT{t}).Root()
	wpSeedUserMessage(t, root, wpSession, wpUserText)
	h := launcher.Spawn(t, launcher.Program{
		Argv: []string{self, "--home", root, "web", "--port", "0", "--no-open"},
		Env:  []string{tchTerminalEnv + "=" + bin, "DSH_HOME=" + root},
	})
	t.Cleanup(func() { _ = h.Stop() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var link, out string
	exited := false
	if err := procwait.Poll(ctx, func() bool {
		out = tchControl.ReplaceAllString(h.Stderr.String(), "")
		link = tchLaunchLink.FindString(out)
		select {
		case <-h.Process.Exited():
			exited = true
		default:
		}
		return link != "" || exited
	}); err != nil || link == "" {
		t.Fatalf("dsh web printed no launch link (exited=%v, %v):\nstdout:\n%s\nterminal:\n%s", exited, err, h.Stdout.String(), out)
	}

	// At once: no wait, no retry. The launch link signs the owner in and sends
	// the browser on to /.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{}, Jar: jar, Timeout: 20 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Get(link)
	if err != nil {
		t.Fatalf("the first request through the printed link failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != "/" {
		t.Fatalf("the printed link led to %s answering %d, want / answering 200:\n%s", resp.Request.URL, resp.StatusCode, body)
	}
	for _, mark := range []string{`<nav id="nav"`, `<header id="header">`, `<main id="main">`} {
		if !strings.Contains(string(body), mark) {
			t.Errorf("GET / is not the shell page: no %s in\n%s", mark, body)
		}
	}

	ready := strings.Index(out, webReadyLine)
	at := strings.Index(out, link)
	if ready < 0 || ready > at {
		t.Errorf("the host log does not show readiness (%q) before the URL line:\n%s", webReadyLine, out)
	}

	// Tech-spec sec. 4.6: the assembled pages draw the held-open parts with the
	// "not available yet" key, never silently absent. H-22 (General settings)
	// is closed (DH-S-43 step 43.2): the header's appearance menu links the
	// General settings section on every page; H-8 is closed (DH-S-41 step
	// 41.10), so the user message is drawn with no notice.
	en := msg.Table("en")
	general := `href="/settings?section=general">` + en[msg.ThemeGeneral] + `</a>`
	if !strings.Contains(string(body), general) || strings.Contains(string(body), `data-held-open="H-22"`) {
		t.Errorf("GET / does not link General settings (%s):\n%s", general, body)
	}
	resp, err = client.Get(strings.TrimSuffix(resp.Request.URL.String(), "/") + "/sessions/" + wpSession)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /sessions/%s answered %d:\n%s", wpSession, resp.StatusCode, page)
	}
	chips := `<div class="t-user">` + wpUserText + `</div></article>`
	for _, want := range []string{chips, general} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the session page does not draw %s:\n%s", want, page)
		}
	}
	if strings.Contains(string(page), `data-held-open="H-8"`) {
		t.Errorf("the session page still marks H-8 held open:\n%s", page)
	}
}

// The session the readiness test seeds before dsh starts: one user message.
const (
	wpSession  = "wp-held-open"
	wpUserText = "list the sources"
)

// wpSeedUserMessage writes session sid holding one user message text to the
// storage.db of the home at root, and closes it before dsh opens the home.
func wpSeedUserMessage(t *testing.T, root, sid, text string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatalf("open storage.db: %v", err)
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	defer r.Dispose()
	h, err := session.NewService(r, st, session.Config{}).Create(ctx, nil,
		session.CreateOptions{Header: session.Header{ID: sid, Cwd: t.TempDir()}})
	if err != nil {
		t.Fatalf("create %s: %v", sid, err)
	}
	user := tchMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock(text)))
	if _, err := h.Append(ctx, tchMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatalf("close %s: %v", sid, err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatalf("close storage.db: %v", err)
	}
}
