package chatimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/chatimport"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// hang bounds a wait for something a host does; only a hang reaches it.
const hang = 5 * time.Minute

var (
	launchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	controls   = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
	formToken  = regexp.MustCompile(`name="_token" value="([^"]+)"`)
	stateOf    = regexp.MustCompile(`id="chat-import-status"[^>]* data-state="([a-z]*)"`)
	progressOf = regexp.MustCompile(`<progress max="(\d+)" value="(\d+)">`)
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// shortT names the temporary folders of a test briefly: a host's paths are long.
type shortT struct{ *testing.T }

func (t shortT) TempDir() string { return temphome.Short(t.T) }

// webHost is a built `dsh web` with the import form on, and its owner's browser.
type webHost struct {
	*launcher.Host
	origin string
	client *http.Client
}

// newHome is a home whose user layer turns the bundle on as a user does.
func newHome(t *testing.T) home.Layout {
	t.Helper()
	if testing.Short() {
		t.Skip("starts built hosts")
	}
	l := temphome.New(shortT{t})
	bundle := must(os.ReadFile(filepath.Join("..", "..", "boot", "profile", "bundles", "x.chat-import.yml")))
	temphome.UserLayer(t, l.Root(), string(bundle)+"- id: x.chat-import\n  disabled: false\n")
	return l
}

func startWeb(t *testing.T, l home.Layout) *webHost {
	t.Helper()
	return signIn(t, spawnWeb(t, l, nil))
}

func spawnWeb(t *testing.T, l home.Layout, flags []string, env ...string) *launcher.Host {
	t.Helper()
	argv := append([]string{dshbin.Program(t, webkit.TermHost), dshbin.Path(t, "testhook"), "--home", l.Root()}, flags...)
	h := launcher.Spawn(t, launcher.Program{Argv: append(argv, "web", "--port", "0", "--no-open"), Env: append(env, "DSH_HOME="+l.Root())})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("dsh web's terminal:\n%s", launchLink.ReplaceAllString(terminal(h), "[launch link]"))
		}
	})
	return h
}

func terminal(h *launcher.Host) string { return controls.ReplaceAllString(h.Stderr.String(), "") }

// signIn waits until h serves and signs its owner in.
func signIn(t *testing.T, h *launcher.Host) *webHost {
	t.Helper()
	link := ""
	await(t, "the launch link", func() bool { link = launchLink.FindString(terminal(h)); return link != "" || h.Await(0) })
	if link == "" {
		t.Fatal("dsh web ended before it printed its launch link")
	}
	w := &webHost{Host: h, client: &http.Client{Jar: must(cookiejar.New(nil))}}
	w.origin, _, _ = strings.Cut(link, "/?token=")
	w.do(t, must(http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)))
	return w
}

func await(t *testing.T, what string, fact func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hang)
	defer cancel()
	if err := procwait.Poll(ctx, fact); err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
}

func (w *webHost) do(t *testing.T, rq *http.Request) string {
	t.Helper()
	rq.Header.Set("Origin", w.origin)
	resp, err := w.client.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := must(io.ReadAll(resp.Body))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d\n%s", rq.Method, rq.URL.Path, resp.StatusCode, body)
	}
	return string(body)
}

func (w *webHost) page(t *testing.T) string {
	t.Helper()
	return w.do(t, must(http.NewRequestWithContext(t.Context(), http.MethodGet, w.origin+chatimport.Path, nil)))
}

func (w *webHost) token(t *testing.T) string {
	t.Helper()
	page := w.do(t, must(http.NewRequestWithContext(t.Context(), http.MethodGet, w.origin+"/", nil)))
	if m := formToken.FindStringSubmatch(page); m != nil {
		return m[1]
	}
	t.Fatal("the start page holds no form token")
	return ""
}

// status is the state the page shows, and how many conversations are done.
func (w *webHost) status(t *testing.T) (state string, done, total int) {
	t.Helper()
	page := w.page(t)
	if m := stateOf.FindStringSubmatch(page); m != nil {
		state = m[1]
	}
	if m := progressOf.FindStringSubmatch(page); m != nil {
		total, done = must(strconv.Atoi(m[1])), must(strconv.Atoi(m[2]))
	}
	return state, done, total
}

// addWorkspace registers a new folder and returns the workspace's id.
func (w *webHost) addWorkspace(t *testing.T) string {
	t.Helper()
	form := url.Values{web.TokenField: {w.token(t)}, "path": {t.TempDir()}}
	rq := must(http.NewRequestWithContext(t.Context(), http.MethodPost, w.origin+"/workspaces", strings.NewReader(form.Encode())))
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var ws struct{ ID string }
	if body := w.do(t, rq); json.Unmarshal([]byte(body), &ws) != nil || ws.ID == "" {
		t.Fatalf("POST /workspaces answers %s", body)
	}
	return ws.ID
}

// upload submits the form and returns once the import has started.
func (w *webHost) upload(t *testing.T, workspace string, export []byte) {
	t.Helper()
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	for _, f := range [][2]string{{web.TokenField, w.token(t)}, {"workspace", workspace}} {
		if err := form.WriteField(f[0], f[1]); err != nil {
			t.Fatal(err)
		}
	}
	must(must(form.CreateFormFile("file", "export.zip")).Write(export))
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	rq := must(http.NewRequestWithContext(t.Context(), http.MethodPost, w.origin+chatimport.Path, &b))
	rq.Header.Set("Content-Type", form.FormDataContentType())
	w.do(t, rq)
}

// finish waits for the import to end well and returns the page that says so.
func (w *webHost) finish(t *testing.T) string {
	t.Helper()
	await(t, "the end of the import", func() bool { state, _, _ := w.status(t); return state != "importing" })
	page := w.page(t)
	if m := stateOf.FindStringSubmatch(page); m == nil || m[1] != "done" {
		t.Fatalf("the import ended otherwise:\n%s", page)
	}
	return page
}

// export is a ZIP of n conversations with the ids prefix-0 to prefix-(n-1), each
// of the same number of messages.
func export(t *testing.T, prefix string, n, messages int) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	add := func(name, text string) { must(io.WriteString(must(z.Create(name)), text)) }
	add("manifest.json", `{"export_format_version":3}`)
	var rows []string
	for i := range n {
		id := fmt.Sprintf("%s-%d", prefix, i)
		rows = append(rows, fmt.Sprintf(`{"id":%q,"inserted_at":"2025-01-01T00:00:00Z","updated_at":"2025-01-01T01:00:00Z"}`, id))
		var said []string
		for m := range messages {
			parent, role, kind := strconv.Itoa(m), "ASSISTANT", "RESPONSE"
			if m == 0 {
				parent = "null"
			}
			if m%2 == 0 {
				role, kind = "USER", "REQUEST"
			}
			said = append(said, fmt.Sprintf(`{"id":%d,"parent_id":%s,"role":%q,"status":"FINISHED","inserted_at":"2025-01-01T00:00:00Z","fragments":[{"type":%q,"content":"message %d of %s"}]}`,
				m+1, parent, role, kind, m+1, id))
		}
		add("chat_sessions/"+id+".json", fmt.Sprintf(`{"id":%q,"title":"About %s","inserted_at":"2025-01-01T00:00:00Z","messages":[%s]}`, id, id, strings.Join(said, ",")))
	}
	add("chat_session_index.json", "["+strings.Join(rows, ",")+"]")
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// inStore runs read on the home's sessions.
func inStore(t *testing.T, l home.Layout, read func(st *sqlite.Store)) {
	t.Helper()
	st := must(sqlite.OpenHome(t.Context(), l))
	defer func() {
		if err := st.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Error(err)
		}
	}()
	read(st)
}

// stored is every session of the home by the conversation it came from. Two
// sessions of one conversation fail the test.
func stored(t *testing.T, l home.Layout) map[string]string {
	t.Helper()
	out := map[string]string{}
	inStore(t, l, func(st *sqlite.Store) {
		for q := (store.Query{Limit: store.MaxPage}); ; {
			page := must(st.List(t.Context(), q))
			for _, s := range page.Summaries {
				id := s.Header.ID
				_, from, err := st.Provenance(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if other, ok := out[from]; ok {
					t.Errorf("%s is stored twice, as %s and %s", from, other, id)
				}
				out[from] = id
			}
			if q.Cursor = page.Next; q.Cursor == "" {
				return
			}
		}
	})
	return out
}

// conversations is what export(t, prefix, n, messages) must become: by
// conversation, the type and the text of every event, in order.
func conversations(prefix string, n, messages int) map[string][]string {
	out := map[string][]string{}
	for i := range n {
		id := fmt.Sprintf("%s-%d", prefix, i)
		var events []string
		for m := 1; m <= messages; m += 2 {
			events = append(events, "turn/start ")
			if m == 1 {
				events = append(events, "system/message ")
			}
			events = append(events,
				fmt.Sprintf("user/message message %d of %s", m, id),
				"step/start ",
				fmt.Sprintf("assistant/message message %d of %s", m+1, id),
				"step/end ", "turn/end ")
		}
		out["deepseek-chat/"+id+"@2025-01-01T01:00:00Z"] = append(events, "session/title About "+id)
	}
	return out
}

// whole fails the test unless every session holds every event of its
// conversation in want, read from the log itself.
func whole(t *testing.T, l home.Layout, sessions map[string]string, want map[string][]string) {
	t.Helper()
	inStore(t, l, func(st *sqlite.Store) {
		for from, id := range sessions {
			r := must(st.OpenRead(t.Context(), id))
			records := must(r.Read(t.Context(), 0, 0, store.ReadOptions{}))
			if err := r.Close(t.Context()); err != nil {
				t.Error(err)
			}
			var events []string
			for i, rec := range records {
				var p struct {
					Title   string
					Message struct {
						Blocks []struct{ Text struct{ Text string } }
					}
				}
				if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil || rec.Seq != store.Seq(i) {
					t.Fatalf("%s: event %d has sequence %d: %v", from, i, rec.Seq, err)
				}
				text := p.Title
				for _, b := range p.Message.Blocks {
					text += b.Text.Text
				}
				events = append(events, rec.Type+" "+text)
			}
			if !slices.Equal(events, want[from]) {
				t.Fatalf("%s is not the whole conversation: %d events, want %d\n%q\nwant\n%q", from, len(events), len(want[from]), events, want[from])
			}
		}
	})
}

// staged is the files in the staging folder.
func staged(t *testing.T, l home.Layout) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	entries, err := os.ReadDir(filepath.Join(l.Root(), chatimport.StagingDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}

// Two hosts of one home import at the same time. The sweep at the second host's
// start and the one of its retention remove the file of a dead host and leave the
// file of the first host's import, and both imports end with their full result.
//
//dsh:test DH-T-XINSPECT-14
func TestTwoHostsImportOnOneHome(t *testing.T) {
	const many = 900
	l := newHome(t)
	first := startWeb(t, l)
	workspace := first.addWorkspace(t)
	first.upload(t, workspace, export(t, "first", many, 120))
	files := staged(t, l)
	if len(files) != 1 {
		t.Fatalf("the staging folder holds %v during the first import", files)
	}
	// during fails the test when the first import ended too early to prove anything.
	during := func(what string) {
		t.Helper()
		left := staged(t, l)
		state, done, total := first.status(t)
		if state != "importing" {
			t.Fatalf("the first import was %s (%d of %d) before %s: the export is too small for this machine", state, done, total, what)
		}
		for name := range files {
			if !left[name] {
				t.Fatalf("the file of the running import was gone after %s", what)
			}
		}
		t.Logf("after %s the first import has done %d of %d", what, done, total)
	}
	abandon := func(name string) {
		t.Helper()
		f := must(home.CreatePrivateFile(filepath.Join(l.Root(), chatimport.StagingDir, name)))
		must(f.WriteString("of a dead host"))
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	abandon("before-start.zip")
	rounds := t.TempDir()
	retention := temphome.Layer(t, t.TempDir(), "retention.yml", "- insert:\n    - id: retention\n      name: storage.retention\n"+
		"    - id: rounds\n      name: storage.testkit-retention-round\n      config:\n        dir: "+strconv.Quote(rounds)+"\n")
	second := signIn(t, spawnWeb(t, l, []string{"--layer", retention}))
	// The page is there only after the start's sweep, so that sweep cannot be the
	// one that removes the next file.
	if state, _, _ := second.status(t); state != "" {
		t.Errorf("the second host shows an import it does not run: %s", state)
	}
	if staged(t, l)["before-start.zip"] {
		t.Error("the second host's start left the file of a dead host")
	}
	during("the second host's start")
	abandon("before-retention.zip")
	// A round that ran before the form joined the collector removes nothing, so
	// another is asked for until the file is gone.
	await(t, "the retention sweep", func() bool {
		if !staged(t, l)["before-retention.zip"] {
			return true
		}
		if err := os.WriteFile(filepath.Join(rounds, "arm"), nil, 0o600); err != nil {
			t.Logf("arm a retention round: %v", err)
		}
		return false
	})
	during("the retention sweep")

	second.upload(t, workspace, export(t, "second", 3, 4))
	if page := second.finish(t); !strings.Contains(page, "Conversations imported: 3<") {
		t.Errorf("the second host's result:\n%s", page)
	}
	during("the second host's import")

	if page := first.finish(t); !strings.Contains(page, fmt.Sprintf("Conversations imported: %d<", many)) {
		t.Error("the first host's result is not the whole export")
	}
	if files := staged(t, l); len(files) != 0 {
		t.Errorf("the staging folder holds %v after both imports", files)
	}
	if n := len(stored(t, l)); n != many+3 {
		t.Errorf("the home holds %d sessions, want %d", n, many+3)
	}
}

// A host killed half-way through an import leaves whole sessions only. The next
// one removes the uploaded copy, and the same upload adds what is missing.
//
//dsh:test DH-T-XINSPECT-14
func TestKilledImportIsCompletedByTheNext(t *testing.T) {
	const many = 500
	l := newHome(t)
	h := startWeb(t, l)
	workspace := h.addWorkspace(t)
	upload, want := export(t, "c", many, 40), conversations("c", many, 40)
	h.upload(t, workspace, upload)
	state, done, total := "", 0, 0
	await(t, "the first stored conversation", func() bool {
		state, done, total = h.status(t)
		return state != "importing" || done > 0
	})
	if state != "importing" || done >= total {
		t.Fatalf("the import was %s (%d of %d) before the kill: the export is too small for this machine", state, done, total)
	}
	if err := h.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !h.Await(hang) {
		t.Fatal("the killed host still runs")
	}
	before := stored(t, l)
	if len(before) == 0 || len(before) >= many {
		t.Fatalf("the killed host had stored %d of %d conversations", len(before), many)
	}
	// Every session the killed host lists is complete, before anything repairs it.
	whole(t, l, before, want)
	if files := staged(t, l); len(files) != 1 {
		t.Fatalf("the killed host left %v in the staging folder, want its upload", files)
	}

	h = startWeb(t, l)
	if files := staged(t, l); len(files) != 0 {
		t.Errorf("the next host's start left %v in the staging folder", files)
	}
	if now := stored(t, l); !maps.Equal(now, before) {
		t.Errorf("the restart changed the sessions: %d, were %d", len(now), len(before))
	}
	h.upload(t, workspace, upload)
	page := h.finish(t)
	for _, want := range []string{fmt.Sprintf("Conversations imported: %d<", many-len(before)), fmt.Sprintf("Conversations already imported before: %d<", len(before))} {
		if !strings.Contains(page, want) {
			t.Errorf("the second result does not say %q", want)
		}
	}
	after := stored(t, l)
	for from, id := range before {
		if after[from] != id {
			t.Errorf("%s was session %s before the second upload and is %q", from, id, after[from])
		}
	}
	for from := range want {
		if after[from] == "" {
			t.Errorf("%s is still missing", from)
		}
	}
	if len(after) != many {
		t.Errorf("the home holds %d sessions, want %d", len(after), many)
	}
	whole(t, l, after, want)
	if files := staged(t, l); len(files) != 0 {
		t.Errorf("the staging folder holds %v after the import", files)
	}
}
