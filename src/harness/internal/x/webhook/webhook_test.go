package webhook_test

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/webhooksender"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook/github"
)

const route vocab.RouteID = "r/a"

const (
	hook   = "/x/webhook/github"
	source = "forge"
)

// key is the webhook secret of the tests, a fixture and no credential.
const key = "fixture webhook key"

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type stubPrompt struct{}

func (stubPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	fp, err := vocab.Digest([]string{})
	return prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "webhook-test", Text: "You are the test agent."}}, Fingerprint: fp}, err
}

func (stubPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// rig is the two components over a driven agent registry on a SQLite store in a
// temporary home, with the fake model serving turns in order.
type rig struct {
	t       *testing.T
	home    string
	root    *cordis.Context
	st      *sqlite.Store
	tr      *model.Transport
	svc     session.Service
	agents  agent.Registry
	perms   *permission.Service
	table   *cordis.EffectHandle // perms, as the components see it
	log     *cordis.MemoryExporter
	folder  string
	wsID    string
	runtime webhook.Runtime
	fiber   *cordis.Fiber
	origin  string
	send    webhooksender.Sender
	// flush, when set, runs before each flush of a session whose prompt is not yet
	// durable, and its error is the flush's. Set it in newRig's change.
	flush func(context.Context) error
}

// promptStore is the rig's store with rig.flush in its writers.
type promptStore struct {
	*sqlite.Store
	r *rig
}

func (s promptStore) Create(ctx context.Context, h store.Header, o store.CreateOptions) (store.Writer, error) {
	w, err := s.Store.Create(ctx, h, o)
	if err != nil {
		return nil, err
	}
	return &promptWriter{Writer: w, r: s.r}, nil
}

type promptWriter struct {
	store.Writer
	r       *rig
	pending atomic.Bool
}

func (w *promptWriter) Append(ctx context.Context, b store.Batch) error {
	err := w.Writer.Append(ctx, b)
	if err == nil && slices.ContainsFunc(b.Records, func(rec event.Record) bool { return rec.Type == agent.SplicedType.Name() }) {
		w.pending.Store(true)
	}
	return err
}

func (w *promptWriter) Flush(ctx context.Context) error {
	if w.r.flush != nil && w.pending.Load() {
		if err := w.r.flush(ctx); err != nil {
			return err
		}
	}
	err := w.Writer.Flush(ctx)
	if err == nil {
		w.pending.Store(false)
	}
	return err
}

func newRig(t *testing.T, change func(*webhook.Config, *rig), turns ...model.Turn) *rig {
	t.Helper()
	home := temphome.Dir(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return newRigIn(t, home, change, turns...)
}

// newRigIn is newRig in a home that others may share: it opens a store of its own,
// as another process does.
func newRigIn(t *testing.T, home string, change func(*webhook.Config, *rig), turns ...model.Turn) *rig {
	t.Helper()
	ctx := t.Context()
	r := &rig{t: t, home: home, root: cordis.New(), folder: t.TempDir(), log: &cordis.MemoryExporter{}}
	r.st = must(sqlite.Open(ctx, filepath.Join(home, "dsh.db")))
	r.root.Loggers().ClearExporters()
	r.root.Loggers().AddExporter(r.log)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(r.logged())
		}
		r.root.Dispose()
		if err := r.st.Close(context.Background()); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(r.root.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	must(0, must(r.root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	folds := views.New()
	r.svc = session.NewService(r.root, promptStore{r.st, r}, session.Config{Folder: folds})
	r.agents = agent.NewRegistry(r.root)
	rt := llm.New()
	r.tr = model.NewTransport(t, turns...)
	model.Register(t, rt, route, r.tr)
	scopes := scope.NewTable(r.root)
	owner := func(name string) *cordis.Context {
		var c *cordis.Context
		must(0, must(r.root.Apply(name, func(o *cordis.Context) error { c = o; return nil })).Wait())
		return c
	}
	must(r.agents.SetFactory(r.root, must(driver.NewFactory(driver.FactoryOptions{
		Context: owner("driver"), Sessions: r.svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: stubPrompt{},
	}))))
	cat := must(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := must(agentpreset.New(r.root, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "test"}))
	must(0, presets.Load(agentpreset.Config{Default: "main"}, []agentpreset.Declaration{{ID: "main"}}))

	box := must(policy.New(policy.Config{}, policy.Deps{Owner: owner("policy"), Sessions: r.svc}))
	grants := approval.NewGrants()
	asks := approval.New(approval.Config{Registry: human.New(), Grants: grants, Sessions: r.svc, Policy: approval.PolicyAsk})
	must(asks.Bind(r.root, r.svc))
	r.perms = must(permission.New(permission.Config{DefaultPreset: "ask", Presets: []permission.Preset{
		{Name: "ask", Mode: sandbox.WorkspaceWrite, Approval: approval.PolicyAsk},
		{Name: permission.PresetReadOnly, Mode: sandbox.ReadOnly, Approval: approval.PolicyAsk},
		{Name: permission.PresetWorkspaceWrite, Mode: sandbox.WorkspaceWrite, Approval: approval.PolicyAsk},
	}}, permission.Deps{Sessions: r.svc, Sandbox: box, Approval: asks, Grants: grants, Views: folds}))
	titles := must(title.New(folds))
	t.Cleanup(titles.Close)
	must(0, titles.Listen(owner("titles")))

	db := kv.DB(r.st)
	ws := must(must(workspace.Open(ctx, db)).Add(ctx, r.folder))
	r.wsID, r.folder = ws.ID, ws.Path
	secrets := secret.NewStore(secret.EnvSource(os.LookupEnv))
	t.Setenv("FORGE_WEBHOOK", key)
	must(agent.Agents.Provide(r.root, r.agents))
	must(session.Key.Provide(r.root, r.svc))
	must(agentpreset.Key.Provide(r.root, presets))
	r.table = must(permission.Key.Provide(r.root, r.perms))
	must(title.Key.Provide(r.root, titles))
	must(kv.DBKey.Provide(r.root, db))
	must(secret.Key.Provide(r.root, secrets))

	cfg := webhook.Config{Listen: webhook.Listen{Addr: "127.0.0.1:0"}, Rules: []webhook.Rule{r.rule("on-push")}}
	if change != nil {
		change(&cfg, r)
	}
	r.fiber = must(r.root.Use(webhook.Component, cfg))
	must(0, r.fiber.Wait())
	ref := must(secret.Parse("secret://forge/webhook"))
	must(0, must(r.root.Use(github.Component, github.Config{Source: source, Path: hook, Secret: ref})).Wait())
	r.bind()
	r.send = webhooksender.Sender{URL: r.url(hook), Secret: key}
	return r
}

// bind reads the runtime and its origin from the running component. Its fiber ends
// here: one left open would run again, unsynchronized, whenever they are replaced.
func (r *rig) bind() {
	r.t.Helper()
	f := must(r.root.Inject([]string{webhook.Key.Name(), webhook.IngressKey.Name()}, func(c *cordis.Context) error {
		r.runtime = must(webhook.Key.Get(c))
		r.origin = must(webhook.IngressKey.Get(c)).Origin()
		return nil
	}))
	must(0, f.Wait())
	f.Dispose()
}

func (r *rig) url(path string) string { return r.origin + path }

// rule matches push and starts one session in the rig's workspace.
func (r *rig) rule(id string) webhook.Rule {
	return webhook.Rule{ID: id, Kind: github.Kind, Source: source, Events: []string{"push"}, Session: &webhook.Session{
		Workspace: r.folder, Title: "Triage a push", Prompt: "Summarise the push.",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}, Include: []string{"/ref"},
	}}
}

func (r *rig) post(d webhooksender.Delivery) webhooksender.Reply {
	r.t.Helper()
	res, err := r.send.Send(r.t.Context(), d)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func push(id string) webhooksender.Delivery {
	return webhooksender.Delivery{ID: id, Event: "push", Body: []byte(`{"ref":"refs/heads/main","n":1}`)}
}

// asked waits until the model has been asked once.
func (r *rig) asked() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	if err := r.tr.WaitRequests(ctx, 1); err != nil {
		r.t.Fatalf("%v\n%s", err, r.logged())
	}
}

// settled waits until the record of id is past received.
func (r *rig) settled(id string) webhook.Record {
	r.t.Helper()
	ran := make(chan struct{}, 1)
	webhook.OnSettled(r.runtime, func() {
		select {
		case ran <- struct{}{}:
		default:
		}
	})
	timeout := time.After(20 * time.Second)
	for {
		if rec := r.record(id); rec.State != webhook.Received && rec.State != "" {
			return rec
		}
		select {
		case <-ran:
		case <-timeout:
			r.t.Fatalf("delivery %s was not settled: %+v", id, must(r.runtime.Records(webhook.Page{})))
		}
	}
}

// record is the record of id as it is now, zero for none.
func (r *rig) record(id string) webhook.Record {
	r.t.Helper()
	for _, rec := range must(r.runtime.Records(webhook.Page{})) {
		if rec.ID == id {
			return rec
		}
	}
	return webhook.Record{}
}

// stored are the sessions of the home.
func (r *rig) stored() []store.Summary {
	r.t.Helper()
	return must(r.st.List(r.t.Context(), store.Query{Limit: store.MaxPage})).Summaries
}

func (r *rig) logged() string {
	var b strings.Builder
	for _, m := range r.log.Messages() {
		fmt.Fprintln(&b, m)
	}
	return b.String()
}

// M5-TC-33: a wrong or missing signature on a malformed body is refused 401 before
// anything reads the body as JSON: no parse error is logged and nothing is kept.
func TestWrongSignatureRefusedBeforeParse(t *testing.T) {
	r := newRig(t, nil)
	for name, s := range map[string]webhooksender.Signature{"wrong": webhooksender.Wrong, "missing": webhooksender.Missing} {
		res := r.post(webhooksender.Delivery{ID: "d-" + name, Event: "push", Body: []byte(`{"ref": `), Signature: s})
		t.Logf("%s signature, malformed JSON: %d %q", name, res.Status, res.Body)
		if res.Status != http.StatusUnauthorized {
			t.Errorf("%s signature: status %d, want 401", name, res.Status)
		}
	}
	if log := r.logged(); strings.Contains(strings.ToLower(log), "json") || strings.Contains(log, "unexpected end") {
		t.Errorf("a parse error was logged:\n%s", log)
	}
	if recs := must(r.runtime.Records(webhook.Page{})); len(recs) != 0 {
		t.Errorf("records %+v, want none", recs)
	}
	// The same body with the right signature is parsed, and only then refused.
	if res := r.post(webhooksender.Delivery{ID: "d-right", Event: "push", Body: []byte(`{"ref": `)}); res.Status != http.StatusBadRequest {
		t.Errorf("signed malformed JSON: status %d, want 400", res.Status)
	}
}

// DH-T-XHOOKS-7, M5-TC-33: a delivery sent twice starts one ordinary session, and
// webhook.deliveries holds one row that counts the duplicate.
func TestDuplicateDeliveryStartsOneSession(t *testing.T) {
	r := newRig(t, nil, model.Reply("Read it."))
	first, second, err := r.send.SendTwice(t.Context(), push("d-1"))
	if err != nil || first.Status != http.StatusAccepted || second.Status != http.StatusAccepted {
		t.Fatalf("answers %d and %d, %v, want 202 twice", first.Status, second.Status, err)
	}
	r.asked()
	rec := r.settled("d-1")
	if rec.State != webhook.Admitted || rec.Session() == "" || rec.Duplicates != 1 {
		t.Fatalf("record %+v, want one admitted session and one duplicate", rec)
	}
	all := r.stored()
	if len(all) != 1 || all[0].Header.ID != string(rec.Session()) || all[0].Header.Cwd != r.folder {
		t.Fatalf("stored sessions %+v, want the recorded one in the workspace folder", all)
	}
	var rows int
	if err := r.st.WriteTx(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM kv WHERE namespace = ?`, webhook.Namespace).Scan(&rows)
	}); err != nil || rows != 1 {
		t.Errorf("webhook.deliveries holds %d rows, %v, want 1", rows, err)
	}
	id := rec.Session()
	if got := must(r.perms.Current(t.Context(), id)); got != permission.PresetReadOnly {
		t.Errorf("permission preset %q, want read-only", got)
	}
	if in := must(must(workspace.Open(t.Context(), kv.DB(r.st))).Members(t.Context(), r.wsID)); len(in) != 1 || in[0] != id {
		t.Errorf("workspace sessions %v, want %s", in, id)
	}
	// The payload is in the first message only as labelled data.
	log, release, err := r.svc.OpenRead(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var message string
	for _, ev := range must(log.Read(t.Context(), 0, 0)) {
		if ev.Type() == "user/message" && message == "" {
			message = ev.Raw()
		}
	}
	for _, want := range []string{"Summarise the push.", "untrusted data", "refs/heads/main", `"webhook"`} {
		if !strings.Contains(message, want) {
			t.Errorf("the first message lacks %q: %s", want, message)
		}
	}
}

// A sender that stalls in the middle of its body is answered and disconnected within
// the ingress's read timeout. That holds for a request refused before its body is
// read too: net/http reads the rest of the body before it sends the refusal.
func TestStalledBodyIsCut(t *testing.T) {
	const limit = 500 * time.Millisecond
	webhook.SetReadTimeout(t, limit)
	r := newRig(t, nil)
	for _, c := range []struct {
		name, path, contentType string
		want                    int
	}{
		{"delivery", hook, "application/json", http.StatusRequestTimeout},
		{"wrong content type", hook, "text/plain", http.StatusUnsupportedMediaType},
		{"no such path", "/", "application/json", http.StatusNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			addr := strings.TrimPrefix(r.origin, "http://")
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			began := time.Now()
			if err := conn.SetDeadline(began.Add(limit + 5*time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: 1000\r\n\r\n{", c.path, addr, c.contentType); err != nil {
				t.Fatal(err)
			}
			br := bufio.NewReader(conn)
			res, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("no answer after %s: %v", time.Since(began), err)
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			if res.StatusCode != c.want {
				t.Errorf("status %d, want %d", res.StatusCode, c.want)
			}
			// The server may reset the connection; only a timeout means it is still open.
			if _, err := br.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the connection is still open after %s: %v", time.Since(began), err)
			}
		})
	}
	if recs := must(r.runtime.Records(webhook.Page{})); len(recs) != 0 {
		t.Errorf("records %+v, want none", recs)
	}
}

// M5-TC-33: the ingress answers its one path and nothing of the browser UI, a
// launch exchange included.
func TestListenerServesNothingElse(t *testing.T) {
	r := newRig(t, nil)
	asked := false
	must(listen.Exchange.On(r.root, func(*cordis.Context, *listen.Credentials) ([]*http.Cookie, bool, error) {
		asked = true
		return nil, false, nil
	}))
	for _, path := range []string{"/", "/api/sessions", "/?token=abc", "/assets/app.css", hook + "/more", hook + "/"} {
		res, err := http.Get(r.url(path))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, res.StatusCode)
		}
	}
	if asked {
		t.Error("the ingress asked listen/exchange about a launch token")
	}
}
