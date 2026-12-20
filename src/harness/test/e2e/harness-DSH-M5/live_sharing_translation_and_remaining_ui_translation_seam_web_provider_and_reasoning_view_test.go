//go:build e2e

package e2e

// Step definitions for
// live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view.feature
// (harness:DSH-M5 Stage 10.2). Every scenario runs the shipped x/translate
// packages in process: a modernc SQLite home from testkit/temphome, a scripted
// model, a loopback fake translation endpoint and the committed goldens.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web"
)

// tswOuterT is the suite's *testing.T: it owns the temp homes and checks that
// every scripted model attempt was made.
var tswOuterT *testing.T

var tswBG = context.Background()

const tswRoute vocab.RouteID = "translate-e2e"

func tswMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// tswParagraphs is a reasoning text of paras joined as Markdown paragraphs.
func tswParagraphs(paras ...string) string { return strings.Join(paras, "\n\n") }

// tswPara is the index of para among text's paragraphs.
func tswPara(text, para string) (int, error) {
	if i := slices.Index(strings.Split(text, "\n\n"), para); i >= 0 {
		return i, nil
	}
	return 0, fmt.Errorf("the reasoning text %q has no paragraph %q", text, para)
}

type tswState struct {
	cleanups []func()

	// Request committed before dispatch.
	path         string
	id           session.ID
	seq          event.Seq
	text, answer string
	scripted     *tkmodel.Scripted
	proc         *tswProcess
	h            session.Handle
	atDispatch   []error
	sawRequest   *translate.Request
	reqSeq       event.Seq
	spec         translate.Spec
	frag         translate.Fragment

	// Web provider not in a shipped layer.
	ar *m5arState

	// Web provider sends one paragraph.
	provider    string
	ep          *tswEndpoint
	tr          *translate.Service
	webRoot     *cordis.Context
	reqsAtLoad  int
	result      string
	resultErr   error
	translateOK bool

	// Translation rendered as text, and the reasoning region.
	rig      *tswViewRig
	rendered map[string]string
	region   *tswRegion
}

func (s *tswState) defer_(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *tswState) dispose() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// ---- Scenario: Request committed before dispatch, outcome persisted ----

// tswProbe is the scripted model with a handler that, when the runtime
// dispatches an attempt, reads the store first.
type tswProbe struct {
	inner *tkmodel.Scripted
	check func()
}

func (p tswProbe) Prepare(ctx context.Context, r vocab.RouteID, m string, cfg vocab.CallConfig) (llm.Call, error) {
	c, err := p.inner.Prepare(ctx, r, m, cfg)
	return tswProbeCall{c, p.check}, err
}

type tswProbeCall struct {
	llm.Call
	check func()
}

func (c tswProbeCall) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	c.check()
	return c.Call.Attempt(ctx, req)
}

// tswProcess is one process over the SQLite home: the translate service with
// the model provider over a runtime serving tswRoute with adapter, when given.
type tswProcess struct {
	svc  session.Service
	tr   *translate.Service
	stop func() error
}

func tswBoot(path string, adapter llm.Adapter) (*tswProcess, error) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	rt := llm.New(llm.WithInterception(root))
	var closeRoute func()
	if adapter != nil {
		reg, err := rt.Register("testkit", llm.Route{ID: tswRoute, Adapter: adapter,
			Models: []llm.Model{{Name: "m1", Efforts: []string{"low", "medium", "high"}}}, Defaults: vocab.Controls{Effort: "high"}})
		if err != nil {
			root.Dispose()
			return nil, err
		}
		closeRoute = reg.Close
	}
	reg := views.New()
	tr, err := translate.New(reg, translate.Config{})
	if err == nil {
		_, err = tr.Registry().Register(model.New(rt, model.Config{}))
	}
	var st *sqlite.Store
	if err == nil {
		st, err = sqlite.Open(tswBG, path)
	}
	if err != nil {
		root.Dispose()
		return nil, err
	}
	return &tswProcess{svc: session.NewService(root, st, session.Config{Folder: reg}), tr: tr, stop: func() error {
		tr.Close()
		if closeRoute != nil {
			closeRoute()
		}
		root.Dispose()
		return st.Close(tswBG)
	}}, nil
}

// tswStoreRecords reads session id's committed records through a store
// connection of its own, as another reader of the home would.
func tswStoreRecords(path string, id session.ID) ([]event.Record, error) {
	st, err := sqlite.Open(tswBG, path)
	if err != nil {
		return nil, err
	}
	defer st.Close(tswBG)
	r, err := st.OpenRead(tswBG, string(id))
	if err != nil {
		return nil, err
	}
	defer r.Close(tswBG)
	return r.Read(tswBG, 0, 0, store.ReadOptions{})
}

func (s *tswState) homeWithSession(second, first string) error {
	s.path = temphome.New(tswOuterT).DB()
	s.text = tswParagraphs(first, second)
	p, err := tswBoot(s.path, nil)
	if err != nil {
		return err
	}
	h, err := p.svc.Create(tswBG, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		return errors.Join(err, p.stop())
	}
	s.id = h.ID()
	user := tswMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("think")))
	asst := tswMust(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock(s.text, "", false), vocab.TextBlock("done")))
	rs, err := h.AppendGroup(tswBG, []event.Draft{
		tswMust(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: tswRoute})),
		tswMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
		tswMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asst})),
	})
	if err == nil {
		s.seq = rs[2].Seq
		_, err = h.Flush(tswBG)
	}
	return errors.Join(err, h.Close(tswBG), p.stop())
}

func (s *tswState) scriptedModelProvider(answer string) error {
	s.answer = answer
	s.scripted = tkmodel.NewScripted(tswOuterT, tkmodel.Answer(answer))
	check := func() {
		if d, n := s.h.Durable(), s.h.Len(); d != n {
			s.atDispatch = append(s.atDispatch, fmt.Errorf("at dispatch the log is durable to %d of %d", d, n))
		}
		recs, err := tswStoreRecords(s.path, s.id)
		if err != nil {
			s.atDispatch = append(s.atDispatch, fmt.Errorf("read the store at dispatch: %w", err))
			return
		}
		for _, rec := range recs {
			if rec.Type == translate.RequestType.Name() {
				var rq translate.Request
				if err := json.Unmarshal([]byte(rec.Payload), &rq); err != nil {
					s.atDispatch = append(s.atDispatch, err)
				}
				s.sawRequest = &rq
			}
		}
	}
	p, err := tswBoot(s.path, tswProbe{inner: s.scripted, check: check})
	if err != nil {
		return err
	}
	s.proc = p
	s.defer_(func() { _ = p.stop() })
	h, _, err := p.svc.Open(tswBG, nil, s.id, session.OpenOptions{})
	if err != nil {
		return err
	}
	s.h = h
	return nil
}

func (s *tswState) translateAndReopen(para, target string) error {
	i, err := tswPara(s.text, para)
	if err != nil {
		return err
	}
	s.frag = translate.Fragment{Seq: s.seq, Block: 0, Para: i}
	if s.spec, err = translate.ParseSpec(model.ID, "", target); err != nil {
		return err
	}
	got, err := s.proc.tr.Translate(tswBG, s.h, s.frag, s.spec)
	if err != nil || got != s.answer {
		return fmt.Errorf("Translate = %q, %v; want %q", got, err, s.answer)
	}
	if err := errors.Join(s.h.Close(tswBG), s.proc.stop()); err != nil {
		return err
	}
	// The scripted model is gone with the process: a second dispatch would find
	// no route.
	p, err := tswBoot(s.path, nil)
	if err != nil {
		return err
	}
	s.proc = p
	s.defer_(func() { _ = p.stop() })
	if s.h, _, err = p.svc.Open(tswBG, nil, s.id, session.OpenOptions{}); err != nil {
		return err
	}
	h := s.h
	s.defer_(func() { _ = h.Close(tswBG) })
	return nil
}

func (s *tswState) requestCommittedAtDispatch(typ, para string) error {
	if typ != translate.RequestType.Name() {
		return fmt.Errorf("the request event type is %q, not %q", translate.RequestType.Name(), typ)
	}
	if err := errors.Join(s.atDispatch...); err != nil {
		return err
	}
	if s.sawRequest == nil {
		return errors.New("the provider dispatched before translation/request was committed")
	}
	if rq := s.sawRequest; rq.Text != para || rq.Route != tswRoute || rq.Effort != "low" {
		return fmt.Errorf("at dispatch the store held %+v; want the text %q on route %s at effort low", rq, para, tswRoute)
	}
	at := s.scripted.Attempts()
	if len(at) != 1 {
		return fmt.Errorf("%d model attempts, want 1", len(at))
	}
	msgs, err := at[0].Request.Messages()
	if err != nil {
		return err
	}
	if len(msgs) != 2 || msgs[1].Blocks()[0].Text.Text != para {
		return fmt.Errorf("the model was sent %d messages, want the system text and the paragraph %q", len(msgs), para)
	}
	return nil
}

func (s *tswState) outcomeFollows(typ string) error {
	if typ != translate.OutcomeType.Name() {
		return fmt.Errorf("the outcome event type is %q, not %q", translate.OutcomeType.Name(), typ)
	}
	evs, err := s.h.Read(tswBG, 0, 0)
	if err != nil {
		return err
	}
	var outs []translate.OutcomePayload
	reqs := 0
	for _, ev := range evs {
		switch ev.Type() {
		case translate.RequestType.Name():
			reqs++
			s.reqSeq = ev.Seq()
		case translate.OutcomeType.Name():
			o, err := translate.OutcomeType.As(ev)
			if err != nil {
				return err
			}
			if reqs == 0 || ev.Seq() <= s.reqSeq {
				return fmt.Errorf("the outcome at %d does not follow its request", ev.Seq())
			}
			outs = append(outs, o)
		}
	}
	if reqs != 1 || len(outs) != 1 || outs[0].RequestSeq != s.reqSeq || outs[0].Outcome != translate.OutcomeOK {
		return fmt.Errorf("the reopened log holds %d requests and outcomes %+v; want one request at %d and one ok outcome for it", reqs, outs, s.reqSeq)
	}
	return nil
}

func (s *tswState) foldHoldsResult(want string) error {
	fold, err := s.proc.tr.Fold(tswBG, s.h)
	if err != nil {
		return err
	}
	if len(fold.Done) != 1 || len(fold.Pending) != 0 {
		return fmt.Errorf("the rebuilt translations fold is %+v; want one done and none pending", fold)
	}
	got, ok, err := s.proc.tr.Lookup(tswBG, s.h, s.frag, s.spec)
	if err != nil || !ok || got != want {
		return fmt.Errorf("Lookup after reopening = %q, %v, %v; want %q", got, ok, err, want)
	}
	if n := len(s.scripted.Attempts()); n != 1 {
		return fmt.Errorf("%d model attempts after reopening, want 1", n)
	}
	return nil
}

// ---- Scenario: Web provider not in a shipped layer ----

// shippedProfiles stacks the shipped profiles as Stage 1.3's scenario does,
// except that an embedded bundle no shipped profile stacks must be an optional
// (experimental, "x.") bundle rather than an error: experimental bundles such
// as x.browser-mcp ship embedded and off.
func (s *tswState) shippedProfiles(dir string) error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	s.ar = &m5arState{bundlesDir: filepath.Join(mod, filepath.FromSlash(dir))}
	files, err := filepath.Glob(filepath.Join(s.ar.bundlesDir, "*.yml"))
	if err != nil {
		return err
	}
	var onDisk []string
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".yml"); name != profile.OptionalName {
			onDisk = append(onDisk, name)
		}
	}
	slices.Sort(onDisk)
	embedded := profile.BundleNames()
	if !slices.Equal(onDisk, embedded) {
		return fmt.Errorf("bundles on disk %v differ from the embedded bundles %v", onDisk, embedded)
	}
	defs := map[string][]string{}
	for _, d := range slices.Concat(profile.Definitions(), profile.Builtins()) {
		defs[d.Name] = d.Bundles
	}
	s.ar.shipped = []m5arProfile{{"base", append(slices.Clone(defs[profile.Core]), "base")}}
	for _, p := range []struct{ name, def string }{
		{"core", profile.Core}, {"web", profile.Web}, {"headless", profile.Headless}, {"sdk", profile.SDK},
		{"acp", profile.ACP}, {"minimal", profile.SDKMinimal}, {"offline", profile.Admin},
	} {
		if len(defs[p.def]) == 0 {
			return fmt.Errorf("profile %s has no definition", p.def)
		}
		s.ar.shipped = append(s.ar.shipped, m5arProfile{p.name, defs[p.def]})
	}
	stacked := map[string]bool{}
	for _, p := range s.ar.shipped {
		for _, b := range p.bundles {
			if !slices.Contains(embedded, b) || strings.HasPrefix(b, profile.OptionalPrefix) {
				return fmt.Errorf("shipped %s stacks %s, which is not a shipped embedded bundle", p.name, b)
			}
			stacked[b] = true
		}
	}
	for _, b := range embedded {
		if !stacked[b] && !strings.HasPrefix(b, profile.OptionalPrefix) {
			return fmt.Errorf("bundle %s is stacked by no shipped profile and is not optional", b)
		}
	}
	return nil
}

func (s *tswState) composeShipped() error { return s.ar.eachShippedProfileComposed() }

func (s *tswState) entryListsEqualGoldens() error { return s.ar.entryListsEqualGoldens() }

func (s *tswState) noGoldenLists(pkg, name string) error {
	if name != web.Name {
		return fmt.Errorf("the web provider component is %q, not %q", web.Name, name)
	}
	files, err := filepath.Glob(filepath.Join(s.ar.bundlesDir, "testdata", "composed", "*.golden"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("no committed composed goldens (%v)", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(pkg)) || bytes.Contains(data, []byte(name)) {
			return fmt.Errorf("%s lists the web translation provider", filepath.Base(f))
		}
	}
	return nil
}

func (s *tswState) noProfileMounts(name string) error {
	var bad []string
	for _, p := range s.ar.shipped {
		m5arWalk(s.ar.composed[p.name], "", func(id string, e loader.EntryOptions) {
			for _, c := range append([]string{e.ID, e.Name}, m5arConfigComponents(e.Config)...) {
				if strings.Contains(c, name) || strings.Contains(c, "translate/web") {
					bad = append(bad, fmt.Sprintf("%s: %s (%s) mounts %s", p.name, id, m5arNameOf(e), c))
				}
			}
		})
	}
	if len(bad) != 0 {
		return fmt.Errorf("shipped profiles mount the web translation provider:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---- Scenario: Web provider sends one paragraph ----

type tswHit struct{ method, uri, agent, cookie, body string }

// tswEndpoint is a fake translation endpoint on a loopback listener that
// records every request and replies as provider's endpoint does.
type tswEndpoint struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits []tswHit
}

func tswNewEndpoint(reply string) *tswEndpoint {
	e := &tswEndpoint{}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.hits = append(e.hits, tswHit{r.Method, r.URL.RequestURI(), r.Header.Get("User-Agent"), r.Header.Get("Cookie"), string(body)})
		e.mu.Unlock()
		_, _ = io.WriteString(w, reply)
	}))
	return e
}

func (e *tswEndpoint) got() []tswHit {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.hits)
}

var tswReplies = map[string]string{
	web.Bing: `[{"translations":[{"text":"Hello, world.","to":"en"}]}]`,
}

func (s *tswState) fakeEndpoint(provider string) error {
	if _, ok := tswReplies[provider]; !ok {
		return fmt.Errorf("no web provider %q", provider)
	}
	s.provider = provider
	s.ep = tswNewEndpoint(tswReplies[provider])
	ep := s.ep
	s.defer_(ep.srv.Close)
	return nil
}

func (s *tswState) webSession(first, second string) error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.defer_(root.Dispose)
	reg := views.New()
	tr, err := translate.New(reg, translate.Config{})
	if err != nil {
		return err
	}
	s.tr = tr
	s.defer_(tr.Close)
	h, err := session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(tswBG, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		return err
	}
	s.h = h
	s.defer_(func() { _ = h.Close(tswBG) })
	s.text = tswParagraphs(first, second)
	m := tswMust(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock(s.text, "", false)))
	r, err := h.Append(tswBG, tswMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))
	if err != nil {
		return err
	}
	s.seq = r.Seq
	_, err = h.Flush(tswBG)
	return err
}

// loadWeb loads translate.web as the composition does: a root providing the
// translate service, egress and a sharing gate whose translation sender names
// the endpoint, on or off. A previous load is unloaded first.
func (s *tswState) loadWeb(permit bool) error {
	if s.webRoot != nil {
		s.webRoot.Dispose()
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.webRoot = root
	s.defer_(root.Dispose)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Translation: {Enabled: permit, Endpoint: s.ep.srv.URL},
	}}, nil)
	for _, provide := range []func() error{
		func() error { _, err := translate.Key.Provide(root, s.tr); return err },
		func() error { _, err := egress.Key.Provide(root, egress.New(egress.Config{})); return err },
		func() error { _, err := sharing.Key.Provide(root, gate); return err },
	} {
		if err := provide(); err != nil {
			return err
		}
	}
	f, err := root.Use(web.Component, web.Config{Enabled: true,
		BingEndpoint: s.ep.srv.URL + "/translate", GoogleEndpoint: s.ep.srv.URL + "/translate_a/single"})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		return fmt.Errorf("load %s: %w", web.Name, err)
	}
	s.reqsAtLoad, err = s.webRequests()
	return err
}

func (s *tswState) webOn() error { return s.loadWeb(true) }

// webReloadedOff unloads translate.web and loads it again over a fresh session
// of the same paragraphs, so the refusal is not answered from the first
// session's translations fold.
func (s *tswState) webReloadedOff() error {
	paras := strings.SplitN(s.text, "\n\n", 2)
	if err := errors.Join(s.fakeEndpoint(s.provider), s.webSession(paras[0], paras[1])); err != nil {
		return err
	}
	return s.loadWeb(false)
}

func (s *tswState) webRequests() (int, error) {
	evs, err := s.h.Read(tswBG, 0, 0)
	n := 0
	for _, ev := range evs {
		if ev.Type() == translate.RequestType.Name() {
			n++
		}
	}
	return n, err
}

func (s *tswState) userTranslates(para, provider, target string) error {
	i, err := tswPara(s.text, para)
	if err != nil {
		return err
	}
	sp, err := translate.ParseSpec(provider, "", target)
	if err != nil {
		return err
	}
	s.result, s.resultErr = s.tr.Translate(tswBG, s.h, translate.Fragment{Seq: s.seq, Block: 0, Para: i}, sp)
	return nil
}

func (s *tswState) translationIs(want string) error {
	if s.resultErr != nil || s.result != want {
		return fmt.Errorf("Translate = %q, %v; want %q", s.result, s.resultErr, want)
	}
	return nil
}

func (s *tswState) receivedOne(para string) error {
	hits := s.ep.got()
	if len(hits) != 1 {
		return fmt.Errorf("the endpoint received %d requests, want 1: %+v", len(hits), hits)
	}
	// Bing's wire body is the JSON array of the one text (web/testdata/wire/bing.golden).
	want := tswMust(json.Marshal([]map[string]string{{"Text": para}}))
	h := hits[0]
	if h.method != http.MethodPost || h.body != string(want) || h.cookie != "" || h.agent != egress.UserAgent {
		return fmt.Errorf("the endpoint received %+v; want one POST of %s with User-Agent %q and no cookie", h, want, egress.UserAgent)
	}
	for _, other := range strings.Split(s.text, "\n\n") {
		if other != para && strings.Contains(h.body, other) {
			return fmt.Errorf("the request body carries the paragraph %q too", other)
		}
	}
	return nil
}

func (s *tswState) refusedWith(code string) error {
	if s.resultErr == nil || string(herr.Kind(s.resultErr)) != code || code != string(translate.CodeUnavailable) {
		return fmt.Errorf("Translate = %q, %v; want refused with %s", s.result, s.resultErr, code)
	}
	return nil
}

func (s *tswState) receivedNone() error {
	if hits := s.ep.got(); len(hits) != 0 {
		return fmt.Errorf("the endpoint received %d requests with the permit off: %+v", len(hits), hits)
	}
	n, err := s.webRequests()
	if err != nil {
		return err
	}
	if n != s.reqsAtLoad {
		return fmt.Errorf("a refused translation logged %d translation/request events", n-s.reqsAtLoad)
	}
	return nil
}

// ---- Scenario: Translation rendered as text ----

// tswFake is a translation provider that answers every paragraph with out.
type tswFake struct{ out string }

func (f *tswFake) ID() string             { return "fake" }
func (f *tswFake) Class() translate.Class { return translate.ClassWeb }
func (f *tswFake) Recipe() string         { return "fake/1" }
func (f *tswFake) Prepare(translate.Input) (translate.Request, error) {
	return translate.Request{Endpoint: "https://fake.invalid/t"}, nil
}
func (f *tswFake) Available(context.Context) (bool, string) { return true, "" }
func (f *tswFake) Send(context.Context, translate.Request) (string, translate.Usage, error) {
	return f.out, translate.Usage{}, nil
}

// tswViewRig is translate.view over a session of one assistant message whose
// first block is reasoning: the fixture of the view's committed goldens.
type tswViewRig struct {
	st  store.Store
	v   *view.View
	h   session.Handle
	seq event.Seq
}

var tswEN = ui.Req{Lang: "en", FormToken: "tok"}

const tswViewReasoning = "First thought.\n\n```go\nx := 1\n```\n\nSecond thought."

// tswNewViewRig builds the rig over st with the message's blocks; header, when
// set, names the session.
func (s *tswState) tswNewViewRig(st store.Store, header session.Header, out string, before func(session.Handle) error, blocks ...vocab.Block) (*tswViewRig, error) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.defer_(root.Dispose)
	reg := views.New()
	tr, err := translate.New(reg, translate.Config{})
	if err != nil {
		return nil, err
	}
	s.defer_(tr.Close)
	if _, err := tr.Registry().Register(&tswFake{out: out}); err != nil {
		return nil, err
	}
	svcs := session.NewService(root, st, session.Config{Folder: reg})
	h, err := svcs.Create(tswBG, nil, session.CreateOptions{Scope: scope.Key{}, Header: header})
	if err != nil {
		return nil, err
	}
	s.defer_(func() { _ = h.Close(tswBG) })
	if before != nil {
		if err := before(h); err != nil {
			return nil, err
		}
	}
	m := tswMust(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, blocks...))
	r, err := h.Append(tswBG, tswMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))
	if err != nil {
		return nil, err
	}
	if _, err := h.Flush(tswBG); err != nil {
		return nil, err
	}
	pref, err := prefs.Define(prefs.NewMemory(), view.PrefName, view.ShowTranslation)
	if err != nil {
		return nil, err
	}
	v := &view.View{Config: view.Config{Provider: "fake", TargetLanguage: "zh"}, Service: tr, Sessions: svcs, Pref: pref}
	s.defer_(v.Close)
	return &tswViewRig{st: st, v: v, h: h, seq: r.Seq}, nil
}

func (s *tswState) blockTranslatedAs(out *godog.DocString) error {
	rig, err := s.tswNewViewRig(memstore.New(), session.Header{}, out.Content, nil, vocab.ReasoningBlock(tswViewReasoning, "", false))
	s.rig = rig
	return err
}

func (s *tswState) viewRendersIn(l1, l2 string) error {
	if err := s.rig.v.Change(tswBG, tswEN, access.OwnerPrincipal(), s.rig.h.ID(), s.rig.seq, 0, view.ShowTranslation); err != nil {
		return err
	}
	s.rendered = map[string]string{}
	for _, lang := range []string{l1, l2} {
		b, err := s.rig.v.Render(tswBG, ui.Req{Lang: lang, FormToken: "tok"}, access.OwnerPrincipal(), s.rig.h.ID(), s.rig.seq, 0)
		if err != nil {
			return fmt.Errorf("render in %s: %w", lang, err)
		}
		s.rendered[lang] = strings.ReplaceAll(string(b.HTML()), string(s.rig.h.ID()), "SID")
	}
	return nil
}

func (s *tswState) escapedInEach(tag1, tag2, escaped string) error {
	for lang, got := range s.rendered {
		if low := strings.ToLower(got); strings.Contains(low, tag1) || strings.Contains(low, tag2) || !strings.Contains(got, escaped) {
			return fmt.Errorf("%s: the translation's markup survived:\n%s", lang, got)
		}
	}
	return nil
}

// tswGolden compares got with the committed golden at rel under the module.
func tswGolden(rel, got string) error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if string(want) != got {
		return fmt.Errorf("the render differs from %s:\n%s", rel, golden.Diff(string(want), got))
	}
	return nil
}

func (s *tswState) eachEqualsGolden(pattern string) error {
	var errs []error
	for _, lang := range slices.Sorted(func(yield func(string) bool) {
		for l := range s.rendered {
			if !yield(l) {
				return
			}
		}
	}) {
		errs = append(errs, tswGolden(strings.ReplaceAll(pattern, "<lang>", lang), s.rendered[lang]))
	}
	return errors.Join(errs...)
}

// ---- Scenario: Reasoning body region wraps settled blocks only ----

type tswRegion struct {
	root      *cordis.Context
	sh        shell.Shell
	rig       *tswViewRig
	tailPlain string
	page      string
}

func tswApply(root *cordis.Context, name string, fn func(*cordis.Context) error) error {
	f, err := root.Apply(name, fn)
	if err == nil {
		err = f.Wait()
	}
	return err
}

// tswTranscriptOf is the #transcript markup of a page drawn by tr, one
// article per line as the committed transcript golden holds it.
func tswTranscriptOf(page ui.SafeHTML) (string, error) {
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	ns, err := html.ParseFragment(strings.NewReader(page.String()), body)
	if err != nil {
		return "", err
	}
	var find func(*html.Node) *html.Node
	find = func(n *html.Node) *html.Node {
		for _, a := range n.Attr {
			if a.Key == "id" && a.Val == "transcript" {
				return n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if f := find(c); f != nil {
				return f
			}
		}
		return nil
	}
	for _, n := range ns {
		if t := find(n); t != nil {
			var b bytes.Buffer
			if err := html.Render(&b, t); err != nil {
				return "", err
			}
			return strings.ReplaceAll(b.String(), "</article>", "</article>\n"), nil
		}
	}
	return "", errors.New("the page has no #transcript")
}

// tswTail is the live tail of a reasoning stream still in flight in turn 2.
func tswTail(tr *transcript.Service, id session.ID) string {
	fs := []agent.StreamFrame{{Kind: agent.FrameStart}, {Kind: agent.FrameChunk, Seq: 1, Reasoning: "still <i>thinking</i>"}}
	for i := range fs {
		fs[i].Session, fs[i].Turn, fs[i].Step, fs[i].Attempt = id, 2, 1, 1
	}
	return tr.Live(ui.Req{Tab: "t1"}, id, stream.LiveTail{Session: id, Turn: 2, Step: 1, Attempt: 1, Frames: fs, Baseline: true}).String()
}

func (s *tswState) transcriptWithReasoning() error {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.defer_(root.Dispose)
	sh := shell.New()
	if err := tswApply(root, transcript.Name, func(c *cordis.Context) error {
		return sh.Declare(c, shell.Region{Name: transcript.RegionReasoningBody, Kind: shell.Wrap})
	}); err != nil {
		return err
	}
	st, err := sqlite.OpenHome(tswBG, temphome.New(tswOuterT))
	if err != nil {
		return err
	}
	s.defer_(func() { _ = st.Close(tswBG) })
	turn1 := func(h session.Handle) error {
		u := tswMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("**hi** <script>x</script>")))
		for _, d := range []event.Draft{
			tswMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
			tswMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: u})),
		} {
			if _, err := h.Append(tswBG, d); err != nil {
				return err
			}
		}
		return nil
	}
	rig, err := s.tswNewViewRig(st, session.Header{ID: "s1", Cwd: tswOuterT.TempDir()}, `<script>alert("x")</script> 思考`, turn1,
		vocab.ReasoningBlock("Plan <script>alert(2)</script> it.", "", false),
		vocab.ReasoningBlock("", "sig", true),
		vocab.TextBlock("# Reply\n\nSome *markdown*.\n\n<script>alert(1)</script>"))
	if err != nil {
		return err
	}
	u := tswMust(vocab.RestoreMessage("u2", vocab.RoleUser, nil, vocab.TextBlock("again")))
	for _, d := range []event.Draft{
		tswMust(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		tswMust(event.TurnStartType.Draft(event.TurnStart{Turn: 2})),
		tswMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: u})),
	} {
		if _, err := rig.h.Append(tswBG, d); err != nil {
			return err
		}
	}
	if _, err := rig.h.Flush(tswBG); err != nil {
		return err
	}
	s.region = &tswRegion{root: root, sh: sh, rig: rig}
	return nil
}

func (s *tswState) regionPage(rq ui.Req) (string, error) {
	g := s.region
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return query.New(g.rig.st), true }, Shell: g.sh})
	p, err := tr.Page(tswBG, rq, g.rig.h.ID())
	if err != nil {
		return "", err
	}
	return tswTranscriptOf(p.Main)
}

func (s *tswState) rendersWithoutView() error {
	g := s.region
	page, err := s.regionPage(ui.Req{})
	g.page = page
	g.tailPlain = tswTail(transcript.New(transcript.Options{Shell: g.sh}), g.rig.h.ID())
	return err
}

func (s *tswState) transcriptEqualsGolden(rel string) error { return tswGolden(rel, s.region.page) }

func (s *tswState) viewComposedAndChosen() error {
	g := s.region
	if err := tswApply(g.root, view.Name, func(c *cordis.Context) error { return g.sh.Contribute(c, g.rig.v.Contribution()) }); err != nil {
		return err
	}
	if err := g.rig.v.Change(tswBG, tswEN, access.OwnerPrincipal(), g.rig.h.ID(), g.rig.seq, 0, view.ShowTranslation); err != nil {
		return err
	}
	page, err := s.regionPage(tswEN)
	g.page = page
	return err
}

func (s *tswState) settledBodyInRegion(region string) error {
	if region != transcript.RegionReasoningBody {
		return fmt.Errorf("the transcript's reasoning region is %q, not %q", transcript.RegionReasoningBody, region)
	}
	got := s.region.page
	wrap := fmt.Sprintf(`<div class="t-reasoning" data-block="0"><section id="rt-%d-0" class="rt-block" data-state="translated" data-show="translation">`, s.region.rig.seq)
	if !strings.Contains(got, wrap) || !strings.Contains(got, `name="action" value="original"`) ||
		!strings.Contains(got, `<div class="t-reasoning-text"><div class="sanitized" hx-disable=""><p>&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; 思考</p>`) ||
		strings.Contains(strings.ToLower(got), "<script") {
		return fmt.Errorf("the settled block's body is not the view's switch over the escaped translation (want %s):\n%s", wrap, got)
	}
	return nil
}

func (s *tswState) redactedNotDrawn() error {
	got := s.region.page
	if n := strings.Count(got, `class="t-reasoning"`); n != 1 || strings.Contains(got, `data-block="1"`) || strings.Contains(got, "sig") {
		return fmt.Errorf("%d reasoning blocks drawn, want only the unredacted one:\n%s", n, got)
	}
	return nil
}

func (s *tswState) tailUnchanged() error {
	g := s.region
	wrapped := tswTail(transcript.New(transcript.Options{Shell: g.sh}), g.rig.h.ID())
	if wrapped != g.tailPlain || !strings.Contains(wrapped, "still &lt;i&gt;thinking&lt;/i&gt;") || strings.Contains(wrapped, "rt-") {
		return fmt.Errorf("the live tail changed with the view composed:\nwithout %s\nwith    %s", g.tailPlain, wrapped)
	}
	if strings.Contains(g.page, "still") {
		return fmt.Errorf("the live tail is inside the transcript:\n%s", g.page)
	}
	return nil
}

// onePageEqualsGolden draws the view's committed fixture, one assistant
// message whose reasoning block holds a code paragraph between two others,
// through the region with a translation chosen.
func (s *tswState) onePageEqualsGolden(rel string) error {
	rig, err := s.tswNewViewRig(memstore.New(), session.Header{}, `<script>alert("x")</script> 思考`, nil, vocab.ReasoningBlock(tswViewReasoning, "", false))
	if err != nil {
		return err
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.defer_(root.Dispose)
	sh := shell.New()
	if err := tswApply(root, transcript.Name, func(c *cordis.Context) error {
		return sh.Declare(c, shell.Region{Name: transcript.RegionReasoningBody, Kind: shell.Wrap})
	}); err != nil {
		return err
	}
	if err := tswApply(root, view.Name, func(c *cordis.Context) error { return sh.Contribute(c, rig.v.Contribution()) }); err != nil {
		return err
	}
	if err := rig.v.Change(tswBG, tswEN, access.OwnerPrincipal(), rig.h.ID(), rig.seq, 0, view.ShowTranslation); err != nil {
		return err
	}
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return query.New(rig.st), true }, Shell: sh})
	p, err := tr.Page(tswBG, tswEN, rig.h.ID())
	if err != nil {
		return err
	}
	got := strings.ReplaceAll(p.Main.String(), string(rig.h.ID()), "SID")
	return tswGolden(rel, strings.ReplaceAll(got, "</div></section>", "</div></section>\n"))
}

func InitializeScenario_live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view(ctx *godog.ScenarioContext) {
	s := &tswState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	ctx.Step(`^a test-created temp home holding a session whose settled reasoning block has the paragraph "([^"]*)" after "([^"]*)"$`, s.homeWithSession)
	ctx.Step(`^the model provider with a scripted model answering "([^"]*)" whose handler reads the store when called$`, s.scriptedModelProvider)
	ctx.Step(`^the paragraph "([^"]*)" is translated into "([^"]*)" and the home is reopened$`, s.translateAndReopen)
	ctx.Step(`^"([^"]*)" for "([^"]*)" was already committed when the provider dispatched$`, s.requestCommittedAtDispatch)
	ctx.Step(`^"([^"]*)" follows it in the log as its one ok outcome$`, s.outcomeFollows)
	ctx.Step(`^the translations fold rebuilt from the store holds "([^"]*)" for the paragraph without a second dispatch$`, s.foldHoldsResult)

	ctx.Step(`^every shipped profile stacked from the bundles under "([^"]*)"$`, s.shippedProfiles)
	ctx.Step(`^each shipped profile is composed$`, s.composeShipped)
	ctx.Step(`^each profile's entry list equals its committed "testdata/composed/<profile>\.golden"$`, s.entryListsEqualGoldens)
	ctx.Step(`^no committed golden lists "([^"]*)" or "([^"]*)"$`, s.noGoldenLists)
	ctx.Step(`^no composed profile mounts "([^"]*)" as an entry or a preset child$`, s.noProfileMounts)

	ctx.Step(`^a fake "([^"]*)" translation endpoint on a loopback listener$`, s.fakeEndpoint)
	ctx.Step(`^a session whose settled reasoning block has the paragraph "([^"]*)" before "([^"]*)"$`, s.webSession)
	ctx.Step(`^translate\.web loaded with the endpoint and the translation permit on$`, s.webOn)
	ctx.Step(`^the user translates the paragraph "([^"]*)" with "([^"]*)" into "([^"]*)"$`, s.userTranslates)
	ctx.Step(`^the translation is "([^"]*)"$`, s.translationIs)
	ctx.Step(`^the endpoint received exactly one request, whose body is the paragraph "([^"]*)" alone$`, s.receivedOne)
	ctx.Step(`^translate\.web is loaded again over a fresh session with a fresh fake endpoint and the translation permit off$`, s.webReloadedOff)
	ctx.Step(`^the translation is refused with "([^"]*)"$`, s.refusedWith)
	ctx.Step(`^the endpoint received no request$`, s.receivedNone)

	ctx.Step(`^a reasoning block whose translation by the chosen provider is:$`, s.blockTranslatedAs)
	ctx.Step(`^the reasoning view renders the translated block in "([^"]*)" and in "([^"]*)"$`, s.viewRendersIn)
	ctx.Step(`^no rendered block holds a "([^"]*)" or "([^"]*)" tag and each holds "([^"]*)"$`, s.escapedInEach)
	ctx.Step(`^each rendered block equals the committed "([^"]*)"$`, s.eachEqualsGolden)

	ctx.Step(`^a transcript with one settled reasoning block, one redacted block and a streaming reasoning tail$`, s.transcriptWithReasoning)
	ctx.Step(`^it renders without translate\.view$`, s.rendersWithoutView)
	ctx.Step(`^the transcript HTML equals the committed "([^"]*)" byte for byte$`, s.transcriptEqualsGolden)
	ctx.Step(`^translate\.view is composed and a translation is chosen$`, s.viewComposedAndChosen)
	ctx.Step(`^the settled block's body sits inside "([^"]*)" as the view's switch and the translated text drawn by the reasoning partial$`, s.settledBodyInRegion)
	ctx.Step(`^the redacted block is not drawn$`, s.redactedNotDrawn)
	ctx.Step(`^the streaming tail is unchanged and original$`, s.tailUnchanged)
	ctx.Step(`^the view's one-block page equals the committed "([^"]*)"$`, s.onePageEqualsGolden)
}

func TestE2E_live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view(t *testing.T) {
	tswOuterT = t
	t.Cleanup(func() { tswOuterT = nil })
	suite := godog.TestSuite{
		Name:                "live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view",
		ScenarioInitializer: InitializeScenario_live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the translation seam, web provider and reasoning view scenarios failed")
	}
}
