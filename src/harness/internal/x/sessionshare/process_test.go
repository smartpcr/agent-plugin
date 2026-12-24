package sessionshare_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	routes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

var (
	launchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	refusalID  = regexp.MustCompile("[0-9a-f]{16}") // the request id of a refusal page
	controls   = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
)

// seeded are the uploads seedHome stores, by what refers to them.
type seeded struct{ sent, elsewhere, staged string }

// seedHome writes the sessions "shared" and "other" and three uploads through the
// stores a host opens: a message of shared refers to one, only a message of
// other to the second, and shared's draft alone to the third.
func seedHome(t *testing.T, l home.Layout) seeded {
	t.Helper()
	st := must(sqlite.OpenHome(bg, l))
	defer func() {
		if err := st.Close(bg); err != nil {
			t.Fatal(err)
		}
	}()
	files := routes.StoreAttachments(must(attachments.New(must(blob.New(l)), attachments.Config{})), must(routes.OpenOwners(bg, st)))
	save := func(sid session.ID, name, body string) string {
		return must(files.Save(bg, sid, name, strings.NewReader(body))).Ref
	}
	s := seeded{sent: save("shared", "sent.txt", "was sent"), elsewhere: save("other", "elsewhere.txt", "another session's"), staged: save("shared", "staged.txt", "never sent")}

	tree := cordis.New()
	defer tree.Dispose()
	svc := session.NewService(tree, st, session.Config{})
	for id, texts := range map[string][2]string{
		"shared": {"see [sent.txt](dsh-attachment:" + s.sent + ")", "an answer in the shared session"},
		"other":  {"see [elsewhere.txt](dsh-attachment:" + s.elsewhere + ")", "an answer in the other session"},
	} {
		h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: t.TempDir()}}))
		say(t, h, vocab.RoleUser, id+"-u", texts[0])
		say(t, h, vocab.RoleAssistant, id+"-a", texts[1])
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
	}
	drafts := must(composer.Open(bg, st))
	must(drafts.Attach(bg, access.OwnerPrincipal(), "shared", composer.Attachment{Ref: s.staged, Name: "staged.txt"}))
	return s
}

// startWeb starts the built `dsh web` on the home at l and port, on a terminal
// (it prints its launch link nowhere else), and answers it as a product with the
// launch link. table holds the routes its sweep requests.
func startWeb(t *testing.T, l home.Layout, port string, table *web.Routes) (*product, *launcher.Host, string) {
	t.Helper()
	h := launcher.Spawn(t, launcher.Program{
		Argv: []string{dshbin.Program(t, webkit.TermHost), dshbin.Path(t), "--home", l.Root(), "web", "--port", port, "--no-open"},
		Env:  []string{"DSH_HOME=" + l.Root()},
	})
	terminal := func() string { return controls.ReplaceAllString(h.Stderr.String(), "") }
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("dsh web's terminal:\n%s", launchLink.ReplaceAllString(terminal(), "[launch link]"))
		}
	})
	ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
	defer cancel()
	link := ""
	if err := procwait.Poll(ctx, func() bool { link = launchLink.FindString(terminal()); return link != "" || exited(h) }); err != nil || link == "" {
		t.Fatalf("dsh web printed no launch link (exited %v): %v", exited(h), err)
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if want := "http://127.0.0.1:" + port; origin != want {
		t.Fatalf("dsh web listens on %s, want %s", origin, want)
	}
	return &product{routes: table, root: l.Root(), origin: origin, client: newClient(t)}, h, link
}

func exited(h *launcher.Host) bool {
	select {
	case <-h.Process.Exited():
		return true
	default:
		return false
	}
}

// auditOf reads the share audit rows of the home at l as another process on it
// does: a registry of another listener, which ends no row of this one.
func auditOf(t *testing.T, l home.Layout) map[sessionshare.ID]sessionshare.AuditRow {
	t.Helper()
	st := must(sqlite.OpenHome(bg, l))
	defer func() { _ = st.Close(bg) }()
	r := must(sessionshare.New(bg, st, sessionshare.Options{Origin: "http://127.0.0.1:1"}))
	defer func() { _ = r.Close(bg) }()
	out := map[sessionshare.ID]sessionshare.AuditRow{}
	for _, row := range must(r.Audit(bg)) {
		out[row.Share] = row
	}
	return out
}

// M5-TC-41 and M5-TC-42 at a real host: a viewer of `dsh web` reads the shared
// session and is refused every other request, which changes nothing and stops
// nothing; a second stop of a share changes nothing; and a restart on the same
// home and port ends the share that was live, its cookie and its link.
//
//dsh:test DH-T-XSHARE-3
func TestShareOnARealHostAcrossARestart(t *testing.T) {
	l := temphome.New(shortT{t})
	files := seedHome(t, l)
	temphome.UserLayer(t, l.Root(), "- insert:\n    - id: share\n      name: "+sessionshare.Name+"\n")
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = probe.Close() })
	port := strconv.Itoa(probe.Addr().(*net.TCPAddr).Port)
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}

	p, host, link := startWeb(t, l, port, bootWeb(t).routes)
	owner, ownerToken := p.signInBy(t, link)
	code, body := p.post(t, "/workspaces", owner, url.Values{web.TokenField: {ownerToken}, "path": {t.TempDir()}})
	var ws struct{ ID string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &ws) != nil || ws.ID == "" {
		t.Fatalf("POST /workspaces: %d %s", code, body)
	}
	a := p.share(t, "/sessions/shared/shares", owner, ownerToken)
	b := p.share(t, "/sessions/shared/shares", owner, ownerToken)
	if a.Share.ID == b.Share.ID {
		t.Fatalf("both shares are %s", a.Share.ID)
	}
	viewer, _ := p.join(t, a.Invite)
	second, _ := p.join(t, b.Invite)

	history := func(sid string) string { t.Helper(); return p.page(t, "/sessions/"+sid+"/events", owner) }
	shared, other, layers := history("shared"), history("other"), p.files(t)
	if !strings.Contains(shared, "an answer in the shared session") || !strings.Contains(other, "an answer in the other session") {
		t.Fatalf("the owner's history lacks the seeded messages:\n%s\n%s", shared, other)
	}

	opened := p.page(t, "/sessions/shared", viewer)
	if !strings.Contains(opened, "sent.txt") {
		t.Error("the viewer's page lacks the first seeded message")
	}
	token, tab := envelope(t, opened)
	// after is the last record the caller has: 0 leaves out the first message.
	live := p.follow(t, "/sessions/shared/live?after=0&tab="+url.QueryEscape(tab), viewer)
	live.shows(t, "an answer in the shared session")
	if code, body := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+files.sent, viewer, ""); code != http.StatusOK || body != "was sent" {
		t.Errorf("the viewer reads the upload shared refers to: %d %q", code, body)
	}
	for name, ref := range map[string]string{"another session's": files.elsewhere, "unreferenced": files.staged} {
		code, body := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+ref, viewer, "")
		denied(t, "the viewer reads the "+name+" upload", code, body)
	}
	// The sweep checks the other four operations are served on shared, and that
	// everything else but the public routes is refused.
	p.sweep(t, viewer, token, ws.ID)

	p.page(t, "/sessions/shared", viewer)
	if exited(host) || !live.open() {
		t.Fatalf("after the refusals: host exited %v, follow stream open %v", exited(host), live.open())
	}
	for sid, before := range map[string]string{"shared": shared, "other": other} {
		if now := history(sid); now != before {
			t.Errorf("the refusals changed the owner's history of %s:\n%s", sid, golden.Diff(before, now))
		}
	}
	if now := p.files(t); !maps.Equal(now, layers) {
		t.Error("the refusals changed the home's configuration files")
	}

	stop := "/sessions/shared/shares/" + string(a.Share.ID)
	first, body := p.send(t, http.MethodDelete, stop, owner, ownerToken)
	ended := auditOf(t, l)[a.Share.ID]
	if first != http.StatusNoContent || ended.Reason != sessionshare.Stopped || ended.Ended.IsZero() || ended.StoppedBy == "" {
		t.Fatalf("stopping share A: %d %s, audit row %+v", first, body, ended)
	}
	if again, body := p.send(t, http.MethodDelete, stop, owner, ownerToken); again != first {
		t.Errorf("stopping share A again: %d %s, want %d", again, body, first)
	}
	if row := auditOf(t, l)[a.Share.ID]; row != ended {
		t.Errorf("the second stop changed A's audit row:\n%+v\nwas %+v", row, ended)
	}
	p.page(t, "/sessions/shared", second)
	if row := auditOf(t, l)[b.Share.ID]; row.Reason != "" || row.Joined.IsZero() {
		t.Fatalf("share B before the restart: %+v, want it live and joined", row)
	}

	if err := host.Stop(); err != nil {
		t.Fatal(err)
	}
	p, _, link = startWeb(t, l, port, p.routes)
	owner, _ = p.signInBy(t, link)
	if code, body := p.send(t, http.MethodGet, "/shares", owner, ""); code != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Errorf("GET /shares after the restart: %d %s, want no live share", code, body)
	}
	rows := auditOf(t, l)
	if row := rows[b.Share.ID]; row.Reason != sessionshare.HostStopped {
		t.Errorf("share B after the restart: %+v, want it ended %q", row, sessionshare.HostStopped)
	}
	if rows[a.Share.ID] != ended {
		t.Errorf("the restart changed A's audit row:\n%+v\nwas %+v", rows[a.Share.ID], ended)
	}
	if code, body := p.send(t, http.MethodGet, "/sessions/shared", second, ""); code != http.StatusUnauthorized {
		t.Errorf("B's old cookie opens the session: %d %s, want 401", code, body)
	}
	refusal := func(link string) string {
		t.Helper()
		resp := must(p.client.Get(link))
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || len(resp.Cookies()) != 0 {
			t.Errorf("GET an invitation that admits nobody: %d with %d cookies, want 404 and none", resp.StatusCode, len(resp.Cookies()))
		}
		return refusalID.ReplaceAllString(string(must(io.ReadAll(resp.Body))), "")
	}
	if spent, unknown := refusal(b.Invite), refusal(p.origin+sessionshare.JoinPath+"?invite=unknown"); spent != unknown {
		t.Errorf("B's link and an unknown one are refused differently:\n%s", golden.Diff(unknown, spent))
	}
}
