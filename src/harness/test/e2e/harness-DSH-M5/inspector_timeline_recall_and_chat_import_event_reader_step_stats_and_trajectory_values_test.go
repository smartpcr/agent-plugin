//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/stats"
)

// The e2e suite of Stage 9.2 (the event reader, x.stats and the trajectory's typed
// values). The command runner, the clean checkout and the step trace are mcrSuite's
// and mcrTrace's, the scenario's testing.TB is pfoTB, the browser is lssHost's.

const (
	ersFeature = "inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values.feature"
	ersFixture = "src/harness/internal/x/stats/testdata/session.dshx"
	ersKeyRef  = "secret://dshtest/values-e2e"
	ersOrigin  = "http://dsh.test"

	// ersPRHead is the head of this stage's implementation pull request, #1077. The
	// diff of step (5) is empty on main, where the pull request is merged.
	ersPRHead = "3015e1a19e90a3b40409d54715bcad52c494fd93"
	ersPRRef  = "refs/pull/1077/head"
)

var (
	ersSuite *mcrSuite

	ersSeqRow  = regexp.MustCompile(`<tr id="seq-\d+" data-seq="(\d+)"`)
	ersNewer   = regexp.MustCompile(`<a id="log-newer" href="([^"]+)"`)
	ersTotal   = regexp.MustCompile(`<tr id="stats-total" data-input="(\d+)" data-cache-read="(\d+)" data-cache-write="(\d+)" data-output="(\d+)">`)
	ersToolRec = regexp.MustCompile(`data-record="(tool:[^"]+)"`)
	ersValue   = regexp.MustCompile(`(?s)<pre class="traj-body">(.*?)</pre>`)

	// ersGone is what the inspector says of a value that is not there, by its state.
	ersGone = map[string]string{
		"evicted":  "Newer results took its place.",
		"not-live": "Not kept: it lives only while the session runs.",
	}
)

type ersSessions struct{ id string }

func (r ersSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != r.id {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

type ersState struct {
	tb *pfoTB

	layout home.Layout
	st     *sqlite.Store
	id     session.ID
	rows   []byte
	body   string
	seqs   []string
	usages []vocab.Usage
	shown  []string
	total  []string

	root     string
	bound    int
	provider *httptest.Server
	asked    atomic.Int32
	proc     *launcher.Host
	host     *lssHost
	owner    lssUser
	sid      string
	values   [][]byte
	before   []string
	after    []string
	leaks    []string
	logged   []bool

	dir  string
	runs []mcrRun
}

// ---- The recorded session ----

func (s *ersState) recorded(_, as string) error {
	return s.tb.run(func() {
		s.committed(ersFixture)
		s.layout = temphome.New(s.tb)
		s.st = lssMust(sqlite.OpenHome(lssBG, s.layout))
		s.tb.Cleanup(func() { _ = s.st.Close(lssBG) })
		f := lssMust(os.Open(filepath.Join(ersSuite.root, filepath.FromSlash(ersFixture))))
		defer f.Close()
		header := lssMust(s.st.Import(lssBG, f, sqlite.ImportOptions{NewID: as}))
		s.id = session.ID(header.ID)
	})
}

// committed is the content of the tracked file at path, which must be as HEAD has it.
func (s *ersState) committed(path string) []byte {
	lssMust(ersSuite.git("ls-files", "--error-unmatch", "--", path))
	lssMust(ersSuite.git("diff", "--exit-code", "--stat", "HEAD", "--", path))
	return lssMust(os.ReadFile(filepath.Join(ersSuite.root, filepath.FromSlash(path))))
}

func (s *ersState) equalsGolden(got []byte, path string) {
	want := s.committed(path)
	if len(want) == 0 || !bytes.Equal(got, want) {
		s.tb.Errorf("the output differs from %s (%d bytes):\n%s", path, len(want), golden.Diff(string(want), string(got)))
	}
}

// ---- Step stats projection ----

// fold is the projection over st as a new process has it: a registry that has read
// nothing yet, and the session service.
func (s *ersState) fold(st *sqlite.Store) (*views.Registry, session.Service, func() (stats.State, error)) {
	reg := views.New()
	svc := session.NewService(testkit.Tree(s.tb), st, session.Config{Folder: reg})
	h := lssMust(views.Ensure(reg, stats.Fold()))
	return reg, svc, func() (stats.State, error) {
		rd, done, err := svc.OpenRead(lssBG, s.id)
		if err != nil {
			return stats.State{}, err
		}
		defer done()
		snap, err := reg.Snapshot(lssBG, rd, []string{stats.Key}, views.Stored)
		if err != nil {
			return stats.State{}, err
		}
		return h.Get(snap)
	}
}

func (s *ersState) rebuilt(key string) error {
	return s.tb.run(func() {
		reg, svc, stored := s.fold(s.st)
		if got, err := stored(); err == nil {
			s.tb.Fatalf("the imported session already has %d stored rows", len(got.Rows))
		}
		defer reg.Bind(s.st, svc)()
		lssOK(reg.Rebuild(lssBG, key, views.RebuildScope{Sessions: []session.ID{s.id}}))
	})
}

func (s *ersState) storedRows(path string) error {
	return s.tb.run(func() {
		lssOK(s.st.Close(lssBG))
		s.st = lssMust(sqlite.OpenHome(lssBG, s.layout))
		// A Stored snapshot never folds: these rows come from the store's file.
		_, _, stored := s.fold(s.st)
		var b bytes.Buffer
		for _, row := range lssMust(stored()).Rows {
			b.Write(append(lssMust(json.Marshal(row)), '\n'))
		}
		s.equalsGolden(b.Bytes(), path)
	})
}

// ---- Log pages and totals of a recorded session ----

func (s *ersState) twoAttempts() error {
	return s.tb.run(func() {
		var export bytes.Buffer
		lssOK(s.st.Export(lssBG, &export, string(s.id), sqlite.ExportOptions{}))
		for _, line := range strings.Split(strings.TrimSpace(export.String()), "\n") {
			var e struct {
				Seq  *json.Number
				Type string
				Data string
			}
			lssOK(json.Unmarshal([]byte(line), &e))
			if e.Seq == nil {
				continue // the header
			}
			s.seqs = append(s.seqs, e.Seq.String())
			if e.Type == "assistant/message" || e.Type == "assistant/attempt" {
				var p struct{ Usage vocab.Usage }
				lssOK(json.Unmarshal([]byte(e.Data), &p))
				s.usages = append(s.usages, p.Usage)
			}
		}
		if len(s.seqs) <= inspect.DefaultLogPageSize || len(s.usages) != 2 {
			s.tb.Fatalf("the fixture holds %d events and %d attempts", len(s.seqs), len(s.usages))
		}
		a, b := s.usages[0], s.usages[1]
		if a.Input == b.Input || a.CacheRead == b.CacheRead || a.CacheWrite == b.CacheWrite || a.Output == b.Output {
			s.tb.Errorf("the attempts' usage is alike in a kind of token: %+v and %+v", a, b)
		}
	})
}

// routes is a route table no listener serves, whose requests come from the owner.
func (s *ersState) routes() *web.Routes {
	return web.New(web.Config{}, web.Options{Origin: func() string { return ersOrigin }, Resolver: ersSessions{string(s.id)},
		Peer: func(*http.Request) (listen.Peer, bool) { return ihpPeer{access.OwnerPrincipal()}, true }})
}

// get is the page at path, drawn into a recorder.
func (s *ersState) get(routes *web.Routes, path, header, value string) string {
	req := httptest.NewRequest(http.MethodGet, ersOrigin+path, nil)
	req.Header.Set(header, value)
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		s.tb.Fatalf("GET %s = %d\n%s", path, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func ersLoaded(f *cordis.Fiber, err error) {
	lssOK(err)
	lssOK(f.Wait())
}

func (s *ersState) readPages() error {
	return s.tb.run(func() {
		reg, svc, _ := s.fold(s.st)
		root, routes := testkit.Tree(s.tb), s.routes()
		ersLoaded(root.Apply("services", func(ctx *cordis.Context) error {
			_, err := web.Key.Provide(ctx, routes)
			_, err2 := views.Key.Provide(ctx, reg)
			_, err3 := session.Key.Provide(ctx, svc)
			_, err4 := session.StoreKey.Provide(ctx, s.st)
			return errors.Join(err, err2, err3, err4)
		}))
		ersLoaded(root.Use(inspect.LogComponent, inspect.LogConfig{}))
		ersLoaded(root.Use(stats.Component, cordis.None{}))
		s.tb.Cleanup(reg.Bind(s.st, svc))

		pages := 0
		for path := inspect.LogPath(s.id); path != ""; pages++ {
			if pages > len(s.seqs) {
				s.tb.Fatalf("the log has no last page after %d", pages)
			}
			body := s.get(routes, path, "Accept", "text/html")
			for _, m := range ersSeqRow.FindAllStringSubmatch(body, -1) {
				s.shown = append(s.shown, m[1])
			}
			path = ""
			if m := ersNewer.FindStringSubmatch(body); m != nil {
				path = html.UnescapeString(m[1])
			}
		}
		fmt.Printf("    | %d log pages, %d rows\n", pages, len(s.shown))
		if pages < 2 {
			s.tb.Errorf("the log has %d page, want more", pages)
		}
		m := ersTotal.FindStringSubmatch(s.get(routes, inspect.StatsPath(s.id), "Accept", "text/html"))
		if m == nil {
			s.tb.Fatal("the statistics page has no totals row")
		}
		s.total = m[1:]
	})
}

func (s *ersState) everySeqOnce() error {
	if !slices.Equal(s.shown, s.seqs) {
		return fmt.Errorf("the log pages show the events %v, want those of the export %v", s.shown, s.seqs)
	}
	return nil
}

func (s *ersState) totalsAreTheSum() error {
	a, b := s.usages[0], s.usages[1]
	want := fmt.Sprint(a.Input+b.Input, a.CacheRead+b.CacheRead, a.CacheWrite+b.CacheWrite, a.Output+b.Output)
	if got := strings.Join(s.total, " "); got != want {
		return fmt.Errorf("the totals row holds %s, want %s (input, cache read, cache write, output)", got, want)
	}
	return nil
}

// ---- Overview render ----

func (s *ersState) overview() error {
	return s.tb.run(func() {
		q := query.New(s.st)
		reader := trajectory.Reader{Query: func() (*query.Service, bool) { return q, true }, Mask: func(text string) string { return text }}
		routes := s.routes()
		ersLoaded(testkit.Tree(s.tb).Apply("trajectory", func(ctx *cordis.Context) error {
			_, err := routes.Handle(ctx, trajectory.Routes(reader, s.tb.Errorf)...)
			return err
		}))
		s.body = s.get(routes, "/sessions/"+string(s.id)+"/trajectory/overview", "HX-Request", "true")
	})
}

func (s *ersState) overviewGolden(path string) error {
	return s.tb.run(func() {
		// The golden has one link a line, to be read and compared.
		s.equalsGolden([]byte(strings.ReplaceAll(s.body, "<a ", "\n<a ")+"\n"), path)
	})
}

// ---- Typed values never durable ----

func (s *ersState) valuesHome(_ string, bound int) error {
	return s.tb.run(func() {
		// The home holds the host's control socket, whose path must stay short.
		s.root, s.bound = temphome.Short(s.tb), bound
		lssOK(home.Ensure(home.New(s.root)))
	})
}

func (s *ersState) threeCallsModel() error {
	return s.tb.run(func() {
		var calls []string
		for i := range 3 {
			calls = append(calls, fmt.Sprintf(`{"index":%d,"id":"call_%d","type":"function","function":{"name":"glob","arguments":%q}}`,
				i, i, fmt.Sprintf(`{"pattern":"typed-step-%d*"}`, i)))
		}
		first := tkmodel.SSE(`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[`+strings.Join(calls, ",")+`]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`, "[DONE]").Body
		s.provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			answer := tkmodel.ChatText("noted").Body
			if s.asked.Add(1) == 1 {
				answer = first
			}
			_, _ = io.WriteString(w, answer)
		}))
		s.tb.Cleanup(s.provider.Close)
		store := secret.NewStore(file.New(home.New(s.root).Secrets(), file.Options{}))
		lssMust(store.Set(lssBG, secret.MustParse(ersKeyRef), secret.NewValue("values-key-of-this-test"), ""))
		// The host's own log is in the home too, at its most talkative.
		log := lssMust(json.Marshal(filepath.Join(s.root, "host.log")))
		temphome.UserLayer(s.tb, s.root, fmt.Sprintf("- insert:\n    - id: files\n      name: fs.tools\n"+
			"- id: logging\n  merge: {destination: file, level: debug, path: %s}\n"+
			"- id: ui.trajectory.values\n  merge: {maxResultsPerSession: %d}\n%s",
			log, s.bound, tkmodel.TwoRouteLayer("sonnet", "local", "m-1", s.provider.URL+"/v1", ersKeyRef)))
	})
}

func (s *ersState) started(string) error { return s.tb.run(s.start) }

func (s *ersState) start() {
	s.proc = launcher.Spawn(lssHostTB{s.tb}, launcher.Program{
		Argv: []string{dshbin.Program(s.tb, webkit.TermHost), dshbin.Path(s.tb), "--home", s.root, "web", "--port", "0", "--no-open"},
		Env:  []string{"DSH_HOME=" + s.root},
	})
	ctx, cancel := context.WithTimeout(lssBG, 2*time.Minute)
	defer cancel()
	link := ""
	if err := procwait.Poll(ctx, func() bool {
		link = lssLaunchLink.FindString(lssControls.ReplaceAllString(s.proc.Stderr.String(), ""))
		return link != "" || lssClosed(s.proc.Process.Exited())
	}); err != nil || link == "" {
		s.tb.Fatalf("dsh web printed no launch link (exited %v): %v", lssClosed(s.proc.Process.Exited()), err)
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	s.host = &lssHost{tb: s.tb, root: s.root, origin: origin, client: lssClient(s.tb)}
	resp := lssMust(s.host.client.Get(link))
	resp.Body.Close()
	name := auth.CookieName(origin)
	i := slices.IndexFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == name })
	if i < 0 {
		s.tb.Fatalf("the launch link answered %d and set no cookie %s", resp.StatusCode, name)
	}
	s.owner = lssUser{ck: &http.Cookie{Name: name, Value: resp.Cookies()[i].Value}}
	m := lssPageToken.FindStringSubmatch(s.host.page("/", s.owner))
	if m == nil {
		s.tb.Fatal("the owner's page carries no form token")
	}
	s.owner.token = m[1]
}

// stop has the owner stop the host from its page, so that what the host writes on
// its way out is in the home too; then it looks for the values there. The page's
// stop begins only once its answer is delivered. The control endpoint's host.stop
// runs the same stop but may close the connection before it replies.
func (s *ersState) stop() {
	code, body := s.host.ask(web.Action, http.MethodPost, product.StopPath, "text/html", s.owner, nil)
	if code != http.StatusOK || !strings.Contains(body, `id="host-stopping"`) {
		s.tb.Fatalf("POST %s: %d %s, want the stopping notice", product.StopPath, code, body)
	}
	if !s.proc.Await(time.Minute) {
		s.tb.Fatal("the host did not stop within a minute of being asked")
	}
	if err := s.proc.Process.Wait(); err != nil {
		s.tb.Fatalf("the host stopped with %v", err)
	}
	s.search()
}

// search reads every file of the home for the values, as they are and as a string
// inside another JSON text, and the store's file for the calls that returned them.
func (s *ersState) search() {
	files, db := 0, home.New(s.root).DB()
	s.logged = make([]bool, len(s.values))
	lssOK(filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		for i, v := range s.values {
			quoted := lssMust(json.Marshal(string(v)))
			if bytes.Contains(b, v) || bytes.Contains(b, quoted[1:len(quoted)-1]) {
				s.leaks = append(s.leaks, fmt.Sprintf("%s holds typed value %d", path, i))
			}
			s.logged[i] = s.logged[i] || path == db && bytes.Contains(b, fmt.Appendf(nil, "typed-step-%d", i))
		}
		return nil
	}))
	fmt.Printf("    | %d files of the home read\n", files)
}

func (s *ersState) post(path string, form url.Values, out any) {
	code, body := s.host.change(http.MethodPost, path, s.owner, form)
	if code/100 != 2 {
		s.tb.Fatalf("POST %s: %d %s", path, code, body)
	}
	if out != nil {
		lssOK(json.Unmarshal([]byte(body), out))
	}
}

func (s *ersState) threeValues() error {
	return s.tb.run(func() {
		dir := s.tb.TempDir()
		real := lssMust(filepath.EvalSymlinks(dir))
		for i := range 3 {
			name := fmt.Sprintf("typed-step-%d.txt", i)
			lssOK(os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			// What the call returns, made from the file alone: the evicted value is
			// shown nowhere to be copied from. The live two prove the form.
			s.values = append(s.values, lssMust(json.Marshal(map[string]any{"parts": []any{
				map[string]any{"text": map[string]any{"text": filepath.Join(real, name)}}}})))
		}
		var ws struct{ ID string }
		s.post("/workspaces", url.Values{"path": {dir}}, &ws)
		var created struct{ Session string }
		s.post("/sessions", url.Values{"workspace": {ws.ID}, "route": {"local"}, "model": {"m-1"}, "requestId": {"ers-session"}}, &created)
		s.sid = created.Session
		s.post("/sessions/"+url.PathEscape(s.sid)+"/prompt", url.Values{"text": {"Find three files."}, "requestId": {"ers-turn"}}, nil)
		// The second request carries the three results, so every call has settled.
		if !lssSoon(func() bool { return s.asked.Load() >= 2 }) {
			s.tb.Fatalf("the model was asked %d times, want the results in a second request", s.asked.Load())
		}
		s.before = s.inspected()
	})
}

// inspected is what the inspector shows for the typed value of each tool record of
// the session, oldest first.
func (s *ersState) inspected() (pages []string) {
	base := "/sessions/" + url.PathEscape(s.sid) + "/trajectory"
	for _, m := range ersToolRec.FindAllStringSubmatch(s.host.page(base, s.owner), -1) {
		pages = append(pages, s.host.page(base+"/records/"+url.PathEscape(html.UnescapeString(m[1]))+"?part=value", s.owner))
	}
	if len(pages) != 3 {
		s.tb.Fatalf("the trajectory shows %d tool records, want 3", len(pages))
	}
	return pages
}

func (s *ersState) restarted() error {
	return s.tb.run(func() {
		s.stop()
		s.start()
		s.after = s.inspected()
		s.stop()
	})
}

func ersIsGone(page, state string) error {
	if text := ersGone[state]; text == "" || !strings.Contains(page, text) || ersValue.MatchString(page) {
		return fmt.Errorf("the value is not shown as %s:\n%s", state, page)
	}
	return nil
}

func (s *ersState) oldestEvicted(state string) error {
	return s.tb.run(func() {
		lssOK(ersIsGone(s.before[0], state))
		for i := 1; i < len(s.before); i++ {
			m := ersValue.FindStringSubmatch(s.before[i])
			if m == nil {
				s.tb.Fatalf("value %d is not live:\n%s", i, s.before[i])
			}
			var got bytes.Buffer
			lssOK(json.Compact(&got, []byte(html.UnescapeString(m[1]))))
			if !bytes.Equal(got.Bytes(), s.values[i]) {
				s.tb.Errorf("value %d is %s, want %s", i, got.Bytes(), s.values[i])
			}
		}
	})
}

func (s *ersState) allGone(state string) error {
	var errs []error
	for i, page := range s.after {
		if err := ersIsGone(page, state); err != nil {
			errs = append(errs, fmt.Errorf("value %d: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

func (s *ersState) nothingKept() error {
	if len(s.leaks) != 0 {
		return errors.New(strings.Join(s.leaks, "\n"))
	}
	if !slices.Equal(s.logged, []bool{true, true, true}) {
		return fmt.Errorf("the store's file holds the calls %v: the search of the home proves nothing", s.logged)
	}
	return nil
}

// ---- The acceptance scenario holds step (5) ----

func (s *ersState) prHead(upstream string) error {
	return s.tb.run(func() {
		if r := lssMust(ersSuite.run(ersSuite.root, nil, "git", "cat-file", "-e", ersPRHead+"^{commit}")); r.code != 0 {
			lssMust(ersSuite.git("fetch", "--quiet", "origin", ersPRRef))
		}
		lssMust(ersSuite.git("rev-parse", "--verify", "--quiet", "refs/remotes/"+upstream))
		s.dir = lssMust(ersSuite.checkout(ersPRHead))
	})
}

func (s *ersState) commands(table *godog.Table) error {
	return s.tb.run(func() {
		for _, row := range table.Rows[1:] {
			words := ihpArg.FindAllString(row.Cells[0].Value, -1)
			for i, w := range words {
				words[i] = strings.Trim(w, "'")
			}
			i := slices.IndexFunc(words, func(w string) bool { return !strings.Contains(w, "=") })
			r := lssMust(ersSuite.run(s.dir, words[:i], words[i], words[i+1:]...))
			r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
			fmt.Printf("    | exit %d\n", r.code)
			s.runs = append(s.runs, r)
		}
		if len(s.runs) != 3 {
			s.tb.Fatalf("the table names %d commands, want 3", len(s.runs))
		}
	})
}

func (s *ersState) firstTwoPass(line string) error {
	return errors.Join(ihpWant(s.runs[0], 0), ihpWant(s.runs[1], 0, line+" ("))
}

// changed is the diff's lines that begin with sign, without it or the file headers.
func (s *ersState) changed(sign string) (lines []string) {
	for _, l := range strings.Split(s.runs[2].out, "\n") {
		if rest, ok := strings.CutPrefix(l, sign); ok && !strings.HasPrefix(rest, sign+sign+" ") {
			lines = append(lines, strings.TrimSpace(rest))
		}
	}
	return lines
}

// addsStepFive finds step (5) in the test's body: one added block whose neighbours in
// the diff, unchanged, are the end of step (4) and the start of step (6).
func (s *ersState) addsStepFive() error {
	if err := ihpWant(s.runs[2], 0, "\n+\t\t// (5)\n"); err != nil {
		return err
	}
	before, rest, _ := strings.Cut(s.runs[2].out, "\n+\t\t// (5)\n")
	block, _, ok := strings.Cut(rest, "\n \t\t// (6)\n")
	hunk := before[strings.LastIndex(before, "\n@@ ")+1:]
	if !ok || !strings.Contains(hunk, "\n \t\t\tt.Errorf(\"(4) go tool pprof:") || strings.Contains(hunk, "// (6)") {
		return fmt.Errorf("step (5) is not added between steps (4) and (6):\n%s", s.runs[2].out)
	}
	for _, l := range strings.Split(block, "\n") {
		if !strings.HasPrefix(l, "+") {
			return fmt.Errorf("step (5) is not one added block; it holds %q", l)
		}
	}
	var errs []error
	for what, parts := range map[string][]string{
		"log check":    {"xiExport(t, s, env, sid)", `/log"); !slices.Equal(got, seqs)`, "(5) the log pages show"},
		"totals check": {`/stats"`, "#stats-total", "total != usage", "(5) the totals row is"},
	} {
		for _, p := range parts {
			if !strings.Contains(block, p) {
				errs = append(errs, fmt.Errorf("step (5) has no %s: it lacks %q", what, p))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *ersState) removesComment() error {
	const comment = "// Step (5), the log and statistics pages of session A, is Stage 9.2's: it adds the"
	if !slices.Contains(s.changed("-"), comment) || slices.Contains(s.changed("+"), comment) {
		return fmt.Errorf("the diff does not remove %q:\n%s", comment, s.runs[2].out)
	}
	return nil
}

func (s *ersState) addsNo(name string) error {
	added := s.changed("+")
	if len(added) == 0 {
		return errors.New("the diff adds no line")
	}
	for _, l := range added {
		if strings.Contains(l, name) {
			return fmt.Errorf("the diff adds %q", l)
		}
	}
	return nil
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values(ctx *godog.ScenarioContext) {
	s := &ersState{tb: &pfoTB{TB: ersSuite.t}}
	lssTB = s.tb
	new(mcrTrace).register(ctx, ersSuite.kw)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, s.tb.end())
	})

	ctx.Step(`^the recorded session fixture loaded into the SQLite store of a temporary home( as "([^"]*)")?$`, s.recorded)

	ctx.Step(`^the "([^"]*)" projection is rebuilt into that store, which held no row of it$`, s.rebuilt)
	ctx.Step(`^the rows read from the reopened store equal "([^"]*)"$`, s.storedRows)

	ctx.Step(`^a temporary home with "([^"]*)" on and room for (\d+) typed values of a session$`, s.valuesHome)
	ctx.Step(`^a model on 127\.0\.0\.1 that asks for three tool calls in one message$`, s.threeCallsModel)
	ctx.Step(`^the built "([^"]*)" started on that home, its owner signed in$`, s.started)
	ctx.Step(`^a live session whose three tool calls returned their values$`, s.threeValues)
	ctx.Step(`^the host stops and starts again on that home$`, s.restarted)
	ctx.Step(`^the oldest value was "([^"]*)" and the other two were shown whole before the restart$`, s.oldestEvicted)
	ctx.Step(`^all three are "([^"]*)" after it$`, s.allGone)
	ctx.Step(`^no file of the home holds a typed value after either stop, while the store's file holds the three calls$`, s.nothingKept)

	ctx.Step(`^it fills more than one log page and holds two settled model attempts with different usage$`, s.twoAttempts)
	ctx.Step(`^the owner reads every log page and the statistics page through httptest request recorders$`, s.readPages)
	ctx.Step(`^the seq values read are those of the session's export, each once and in order$`, s.everySeqOnce)
	ctx.Step(`^the totals row equals the sum of the two attempts for each kind of token$`, s.totalsAreTheSum)

	ctx.Step(`^a clean checkout of this stage's PR head with "([^"]*)" fetched$`, s.prHead)
	ctx.Step(`^these commands run in it:$`, s.commands)
	ctx.Step(`^the first two exit 0 and the second prints "([^"]*)"$`, s.firstTwoPass)
	ctx.Step(`^the diff adds the log check and the totals check of step \(5\) between steps \(4\) and \(6\)$`, s.addsStepFive)
	ctx.Step(`^the diff removes the comment that left step \(5\) to this stage$`, s.removesComment)
	ctx.Step(`^the diff adds no "([^"]*)" name$`, s.addsNo)

	ctx.Step(`^the owner requests the trajectory overview of that session$`, s.overview)
	ctx.Step(`^the overview equals "([^"]*)"$`, s.overviewGolden)
}

func TestE2E_inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values(t *testing.T) {
	kw, err := mcrKeywords(ersFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("find the repository: %v", err)
	}
	ersSuite = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values",
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_event_reader_step_stats_and_trajectory_values,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ersFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the event reader, step statistics and trajectory values scenarios failed")
	}
}
