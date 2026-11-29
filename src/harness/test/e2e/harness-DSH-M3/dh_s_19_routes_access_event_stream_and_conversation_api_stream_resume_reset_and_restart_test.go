//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const rrWait = 10 * time.Second

// rrOuterT is the test running the suite; temp homes are torn down by it.
var rrOuterT *testing.T

// rrPeer is the peer every request of an in-test host is admitted as: the owner,
// whose context ends when the host stops.
type rrPeer struct {
	id  string
	ctx context.Context
}

func (p rrPeer) ID() string                { return p.id }
func (rrPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (p rrPeer) Context() context.Context  { return p.ctx }
func (p rrPeer) FormToken() string         { return "form-" + p.id }

// rrHost is one in-test host: host.listen on 127.0.0.1:0 admitting every request
// as the owner, host.access, host.web and host.stream over the session store.
type rrHost struct {
	root   *cordis.Context
	hub    stream.Hub
	origin string
	revoke context.CancelCauseFunc
	once   sync.Once
}

func (h *rrHost) stop() {
	h.once.Do(func() {
		h.revoke(errors.New("host stopped"))
		h.root.Dispose()
	})
}

func rrServe(st store.Store) (*rrHost, error) {
	r := cordis.New()
	r.Loggers().ClearExporters()
	r.Loggers().AddExporter(&cordis.MemoryExporter{})
	peerCtx, revoke := context.WithCancelCause(context.Background())
	h := &rrHost{root: r, revoke: revoke}
	fail := func(err error) (*rrHost, error) { h.stop(); return nil, err }
	wait := func(name string, f interface{ Wait() error }, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := f.Wait(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) error {
		f, err := r.Apply(name, body, inject...)
		return wait(name, f, err)
	}
	use := func(c *cordis.Component, config any) error {
		f, err := r.Use(c, config)
		return wait(c.Name(), f, err)
	}
	port := uint16(0)
	steps := []func() error{
		func() error {
			return apply("store", func(ctx *cordis.Context) error { _, err := session.StoreKey.Provide(ctx, st); return err })
		},
		func() error { return use(listen.Component, listen.Config{Port: &port}) },
		func() error {
			return apply("owner auth", func(ctx *cordis.Context) error {
				_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
					return rrPeer{"p1", peerCtx}, true, nil
				})
				return err
			})
		},
		func() error { return use(access.Component, cordis.None{}) },
		func() error { return use(web.Component, web.Config{}) },
		func() error { return use(stream.Component, stream.Config{}) },
		func() error {
			return apply("get", func(ctx *cordis.Context) error {
				l, err := listen.Key.Get(ctx)
				if err != nil {
					return err
				}
				h.origin = l.Origin()
				if h.hub, err = stream.Key.Get(ctx); err != nil {
					return err
				}
				return h.hub.Register(ctx, stream.Source{Topic: "transcript", Access: access.Owner()})
			}, listen.Key.Name(), stream.Key.Name())
		},
	}
	for _, s := range steps {
		if err := s(); err != nil {
			return fail(err)
		}
	}
	if !strings.HasPrefix(h.origin, "http://127.0.0.1:") {
		return fail(fmt.Errorf("the host listens on %s, want the IPv4 loopback", h.origin))
	}
	return h, nil
}

type rrEvent struct{ name, id, data string }

// rrReader is one open SSE response, parsed into events as they arrive.
type rrReader struct {
	resp   *http.Response
	events chan rrEvent
}

func (r *rrReader) close() { r.resp.Body.Close() }

func (r *rrReader) next() (rrEvent, error) {
	select {
	case ev, ok := <-r.events:
		if !ok {
			return rrEvent{}, errors.New("the stream ended")
		}
		return ev, nil
	case <-time.After(rrWait):
		return rrEvent{}, fmt.Errorf("no event within %v", rrWait)
	}
}

// sessionIDs reads n session events, skipping the live tail baseline, and fails
// on any other event.
func (r *rrReader) sessionIDs(n int) ([]string, error) {
	var out []string
	for len(out) < n {
		ev, err := r.next()
		if err != nil {
			return out, fmt.Errorf("after %v: %w", out, err)
		}
		switch ev.name {
		case stream.EventLive:
			continue
		case stream.EventSession:
			out = append(out, ev.id)
		default:
			return out, fmt.Errorf("event %q (%s) after %v, want a session event", ev.name, ev.id, out)
		}
	}
	return out, nil
}

// quiet fails on any session or reset event within d.
func (r *rrReader) quiet(d time.Duration) error {
	deadline := time.After(d)
	for {
		select {
		case ev, ok := <-r.events:
			if !ok {
				return nil
			}
			if ev.name != stream.EventLive {
				return fmt.Errorf("unexpected event %q (%s)", ev.name, ev.id)
			}
		case <-deadline:
			return nil
		}
	}
}

type rrState struct {
	path    string
	st      *sqlite.Store
	open    map[string]store.Writer
	host    *rrHost
	hosts   []*rrHost
	resps   []*http.Response
	clients []*http.Client
	tabs    map[string]string
	tab     string
	reader  *rrReader

	burst []int
	last  *http.Response
	body  []byte

	tree []loader.EntryOptions
}

func (s *rrState) close() {
	for _, r := range s.resps {
		r.Body.Close()
	}
	for _, c := range s.clients {
		c.CloseIdleConnections()
	}
	for _, w := range s.open {
		_ = w.Close(context.Background())
	}
	for i := len(s.hosts) - 1; i >= 0; i-- {
		s.hosts[i].stop()
	}
	if s.st != nil {
		_ = s.st.Close(context.Background())
	}
	*s = rrState{}
}

func (s *rrState) homeDB() error {
	if rrOuterT == nil {
		return errors.New("the suite runs without its test, so it has no temp home")
	}
	home := temphome.Dir(rrOuterT)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	s.path = filepath.Join(home, "dsh.db")
	return s.openStore()
}

func (s *rrState) openStore() error {
	st, err := sqlite.Open(context.Background(), s.path, sqlite.WithFollowInterval(5*time.Millisecond))
	if err != nil {
		return fmt.Errorf("open the sqlite store at %s: %w", s.path, err)
	}
	s.st = st
	return nil
}

var rrStamp = time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()

func rrAppend(w store.Writer, first, through event.Seq) error {
	ctx := context.Background()
	for seq := first; seq <= through; {
		var recs []store.Record
		start := seq
		for ; seq <= through && len(recs) < 100; seq++ {
			d, err := event.ToolCall.Draft(event.ToolCallPayload{CallID: "c", Name: "grep", Arguments: `{"q":"x"}`})
			if err != nil {
				return err
			}
			rrStamp++
			rec, err := d.Stamp(seq, rrStamp)
			if err != nil {
				return err
			}
			recs = append(recs, rec)
		}
		if err := w.Append(ctx, store.Batch{First: start, Records: recs}); err != nil {
			return fmt.Errorf("append seq %d..: %w", start, err)
		}
	}
	return w.Flush(ctx)
}

// seed creates session id holding seq 0..through, its writer left open.
func (s *rrState) seed(id string, through int) (store.Writer, error) {
	w, err := s.st.Create(context.Background(), store.Header{ID: id}, store.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", id, err)
	}
	s.track(id, w)
	return w, rrAppend(w, 0, event.Seq(through))
}

func (s *rrState) track(id string, w store.Writer) {
	if s.open == nil {
		s.open = map[string]store.Writer{}
	}
	s.open[id] = w
}

func (s *rrState) startHost() error {
	h, err := rrServe(s.st)
	if err != nil {
		return err
	}
	s.host = h
	s.hosts = append(s.hosts, h)
	return nil
}

func (s *rrState) get(path string, header ...string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, s.host.origin+path, nil)
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	c := &http.Client{Transport: &http.Transport{}}
	s.clients = append(s.clients, c)
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	s.resps = append(s.resps, resp)
	return resp, nil
}

func (s *rrState) follow(path string, header ...string) (*rrReader, error) {
	resp, err := s.get(path, header...)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		return nil, fmt.Errorf("GET %s: Content-Type %q, want text/event-stream", path, ct)
	}
	r := &rrReader{resp: resp, events: make(chan rrEvent, 4096)}
	go func() {
		defer close(r.events)
		sc := bufio.NewScanner(resp.Body)
		var ev rrEvent
		var data []string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					ev.data = strings.Join(data, "\n")
					r.events <- ev
				}
				ev, data = rrEvent{}, nil
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			}
		}
	}()
	s.reader = r
	return r, nil
}

func rrSeqIDs(sid string, from, through int) []string {
	var out []string
	for n := from; n <= through; n++ {
		out = append(out, sid+":"+strconv.Itoa(n))
	}
	return out
}

func (s *rrState) livePath(sid, tab string) string { return "/sessions/" + sid + "/live?tab=" + tab }

// Scenario: resume by Last-Event-ID.

func (s *rrState) hostWithSession(sid string, through int) error {
	if err := s.homeDB(); err != nil {
		return err
	}
	if _, err := s.seed(sid, through); err != nil {
		return err
	}
	return s.startHost()
}

func (s *rrState) hostOverEmptyStore() error {
	if err := s.homeDB(); err != nil {
		return err
	}
	return s.startHost()
}

func (s *rrState) readThrough(sid, lastID string) error {
	i := strings.LastIndexByte(lastID, ':')
	n, err := strconv.Atoi(lastID[i+1:])
	if i < 0 || err != nil || lastID[:i] != sid {
		return fmt.Errorf("%q is not an event id of %s", lastID, sid)
	}
	s.tab = s.host.hub.NewTab(access.OwnerPrincipal()).ID()
	r, err := s.follow(s.livePath(sid, s.tab))
	if err != nil {
		return err
	}
	got, err := r.sessionIDs(n + 1)
	if err != nil {
		return err
	}
	if want := rrSeqIDs(sid, 0, n); !slices.Equal(got, want) {
		return fmt.Errorf("the first connection read %v, want %v", got, want)
	}
	return nil
}

func (s *rrState) dropConnection() error {
	if s.reader == nil {
		return errors.New("no connection is open")
	}
	s.reader.close()
	return nil
}

func (s *rrState) appendSeq(sid string, from, through int) error {
	w, ok := s.open[sid]
	if !ok {
		var err error
		if w, err = s.st.OpenWrite(context.Background(), sid, store.OpenOptions{}); err != nil {
			return fmt.Errorf("open %s for writing: %w", sid, err)
		}
		s.track(sid, w)
	}
	return rrAppend(w, event.Seq(from), event.Seq(through))
}

func (s *rrState) reconnectLastEventID(id string) error {
	_, err := s.follow(s.livePath("s1", s.tab), stream.HeaderLastEventID, id)
	return err
}

func (s *rrState) receivesSeq(from, through int, sid string) error {
	want := rrSeqIDs(sid, from, through)
	got, err := s.reader.sessionIDs(len(want))
	if err != nil {
		return err
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("received %v, want %v exactly once each in order", got, want)
	}
	return nil
}

func (s *rrState) nothingMore() error { return s.reader.quiet(300 * time.Millisecond) }

// Scenario: resume after a host restart.

func (s *rrState) storeWithTwoSessions(sid1 string, through1 int, sid2 string, count2 int) error {
	if err := s.homeDB(); err != nil {
		return err
	}
	for _, x := range []struct {
		id      string
		through int
	}{{sid1, through1}, {sid2, count2 - 1}} {
		w, err := s.seed(x.id, x.through)
		if err != nil {
			return err
		}
		if err := w.Close(context.Background()); err != nil {
			return err
		}
		delete(s.open, x.id)
	}
	return nil
}

func (s *rrState) hostWithClosedTab(name string) error {
	if err := s.startHost(); err != nil {
		return err
	}
	id := s.host.hub.NewTab(access.OwnerPrincipal()).ID()
	s.tabs = map[string]string{name: id}
	r, err := s.follow("/events?tab=" + id)
	if err != nil {
		return err
	}
	if err := r.quiet(100 * time.Millisecond); err != nil {
		return fmt.Errorf("tab %s on the first host: %w", name, err)
	}
	r.close()
	return nil
}

func (s *rrState) restartHost() error {
	s.host.stop()
	if err := s.st.Close(context.Background()); err != nil {
		return fmt.Errorf("close the store: %w", err)
	}
	s.st = nil
	if err := s.openStore(); err != nil {
		return err
	}
	return s.startHost()
}

func (s *rrState) oldTabReset(name, event string) error {
	id, ok := s.tabs[name]
	if !ok {
		return fmt.Errorf("no tab %s was opened", name)
	}
	if _, known := s.host.hub.Tab(id, access.OwnerPrincipal()); known {
		return fmt.Errorf("the restarted host still knows tab %s", name)
	}
	if _, err := s.follow("/events?tab=" + id); err != nil {
		return err
	}
	return s.firstEvent(event)
}

func (s *rrState) firstEvent(name string) error {
	ev, err := s.reader.next()
	if err != nil {
		return err
	}
	if ev.name != name {
		return fmt.Errorf("the first event is %q (%s), want %q", ev.name, ev.id, name)
	}
	return nil
}

func (s *rrState) newTabWithInterests(name string) error {
	t := s.host.hub.NewTab(access.OwnerPrincipal())
	if err := t.Watch("transcript", "s1"); err != nil {
		return fmt.Errorf("tab %s watches transcript s1: %w", name, err)
	}
	s.tabs[name] = t.ID()
	return nil
}

func (s *rrState) followOnTab(path, name string) error {
	id, ok := s.tabs[name]
	if !ok {
		return fmt.Errorf("no tab %s", name)
	}
	_, err := s.follow(path + "&tab=" + id)
	return err
}

// Scenario: burst answers 429.

func (s *rrState) burstOpens(path string, n int, within string) error {
	window, err := time.ParseDuration(within)
	if err != nil {
		return err
	}
	tab := s.host.hub.NewTab(access.OwnerPrincipal()).ID()
	start := time.Now()
	for i := 1; i <= n; i++ {
		resp, err := s.get(path+"?tab="+tab, "Accept", "application/json")
		if err != nil {
			return err
		}
		s.burst = append(s.burst, resp.StatusCode)
		if i == n {
			s.last = resp
			s.body, _ = io.ReadAll(resp.Body)
		}
		resp.Body.Close()
	}
	if el := time.Since(start); el >= window {
		return fmt.Errorf("the %d opens took %v, not within %v", n, el, window)
	}
	return nil
}

func (s *rrState) firstOpensOK(n int) error {
	for i, code := range s.burst[:n] {
		if code != http.StatusOK {
			return fmt.Errorf("open %d answered %d, want 200 (all: %v)", i+1, code, s.burst)
		}
	}
	return nil
}

func (s *rrState) lastIs429(header string) error {
	if s.last.StatusCode != http.StatusTooManyRequests {
		return fmt.Errorf("the last open answered %d, want 429 (all: %v)", s.last.StatusCode, s.burst)
	}
	ra := s.last.Header.Get(header)
	if n, err := strconv.Atoi(ra); err != nil || n <= 0 {
		return fmt.Errorf("%s = %q, want a positive number of seconds", header, ra)
	}
	if ct := s.last.Header.Get("Content-Type"); !strings.HasPrefix(ct, web.MediaProblem) {
		return fmt.Errorf("Content-Type %q, want %s", ct, web.MediaProblem)
	}
	var p struct {
		Status int `json:"status"`
	}
	if err := json.Unmarshal(s.body, &p); err != nil || p.Status != http.StatusTooManyRequests {
		return fmt.Errorf("the body %s is not a Problem with status 429: %v", s.body, err)
	}
	return nil
}

// Scenario: composed web profile.

func (s *rrState) webBundle() error {
	if _, err := profile.Bundle(profile.Web); err != nil {
		return fmt.Errorf("the web bundle: %w", err)
	}
	return nil
}

func (s *rrState) composeWeb() error {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	if def.Name == "" {
		return errors.New("no web profile definition")
	}
	layers, err := profile.BundleLayers(def)
	if err != nil {
		return err
	}
	tree, issues, err := profile.Compose(def, layers)
	if err != nil && herr.Kind(err) != profile.ReasonMissingRequired {
		return fmt.Errorf("compose web: %w", err)
	}
	if len(issues) > 0 {
		return fmt.Errorf("compose web: %v", issues)
	}
	s.tree = tree
	return nil
}

func rrGoldenSection(rel, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	headers := map[string]bool{}
	for _, d := range profile.Definitions() {
		headers["# "+d.Name] = true
	}
	var out []string
	in, found := false, false
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if headers[line] {
			if in {
				break
			}
			in = line == "# "+name
			found = found || in
			continue
		}
		if in && !strings.HasPrefix(line, "# ") {
			out = append(out, line)
		}
	}
	if !found {
		return "", fmt.Errorf("%s has no section %s", rel, name)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n"), nil
}

func (s *rrState) equalsGolden(rel string) error {
	want, err := rrGoldenSection(rel, profile.Web)
	if err != nil {
		return err
	}
	got, err := json.MarshalIndent(s.tree, "", "  ")
	if err != nil {
		return err
	}
	if string(got) != want {
		return fmt.Errorf("web composes to\n%s\nwant its section of %s\n%s", got, rel, want)
	}
	return nil
}

func rrFind(es []loader.EntryOptions, name string) (loader.EntryOptions, bool) {
	for _, e := range es {
		if e.Name == name && !e.Group {
			return e, true
		}
		if e, ok := rrFind(e.Children, name); ok {
			return e, true
		}
	}
	return loader.EntryOptions{}, false
}

func (s *rrState) streamEntryPins(hb, wt, ma string, limit int) error {
	e, ok := rrFind(s.tree, "host.stream")
	if !ok {
		return errors.New("the web profile mounts no host.stream")
	}
	var c stream.Config
	if err := json.Unmarshal(e.Config, &c); err != nil {
		return fmt.Errorf("host.stream config %s: %w", e.Config, err)
	}
	parse := func(v string) time.Duration { d, _ := time.ParseDuration(v); return d }
	want := stream.Config{Heartbeat: parse(hb), WriteTimeout: parse(wt), MaxAge: parse(ma), ReplayLimit: limit}
	if c != want {
		return fmt.Errorf("host.stream config = %+v, want %+v", c, want)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_stream_resume_reset_and_restart(ctx *godog.ScenarioContext) {
	s := &rrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		s.close()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^a host on 127\.0\.0\.1:0 over a store in a temp home with session "([^"]*)" at seq (\d+)$`, s.hostWithSession)
	ctx.Step(`^a host on 127\.0\.0\.1:0 over a store in a temp home$`, s.hostOverEmptyStore)
	ctx.Step(`^an SSE client on a new tab reads session "([^"]*)" through "([^"]*)"$`, s.readThrough)
	ctx.Step(`^the connection drops$`, s.dropConnection)
	ctx.Step(`^session "([^"]*)" appends seq (\d+) to (\d+)$`, s.appendSeq)
	ctx.Step(`^the client reconnects with Last-Event-ID "([^"]*)"$`, s.reconnectLastEventID)
	ctx.Step(`^it receives seq (\d+) to (\d+) of "([^"]*)" exactly once each in order$`, s.receivesSeq)
	ctx.Step(`^nothing more arrives$`, s.nothingMore)

	ctx.Step(`^a store in a temp home with session "([^"]*)" at seq (\d+) and session "([^"]*)" holding (\d+) events$`, s.storeWithTwoSessions)
	ctx.Step(`^a host on 127\.0\.0\.1:0 over that store whose stream for tab "([^"]*)" was opened and closed$`, s.hostWithClosedTab)
	ctx.Step(`^the host is stopped and a new host starts on the same home$`, s.restartHost)
	ctx.Step(`^the stream for the old tab "([^"]*)" receives "([^"]*)" as its first event$`, s.oldTabReset)
	ctx.Step(`^the client registers its interests on a new tab "([^"]*)"$`, s.newTabWithInterests)
	ctx.Step(`^the client follows "([^"]*)" on tab "([^"]*)"$`, s.followOnTab)
	ctx.Step(`^it receives "([^"]*)" as its first event$`, s.firstEvent)

	ctx.Step(`^one peer opens and closes "([^"]*)" (\d+) times within (\S+) on one tab$`, s.burstOpens)
	ctx.Step(`^the first (\d+) opens answered 200$`, s.firstOpensOK)
	ctx.Step(`^the 11th answers 429 with a "([^"]*)" header and a Problem body$`, s.lastIs429)

	ctx.Step(`^the updated web\.yml bundle$`, s.webBundle)
	ctx.Step(`^the web profile composition runs$`, s.composeWeb)
	ctx.Step(`^its output equals the web section of "([^"]*)"$`, s.equalsGolden)
	ctx.Step(`^its host\.stream entry pins heartbeat "([^"]*)", writeTimeout "([^"]*)", maxAge "([^"]*)" and replayLimit (\d+)$`, s.streamEntryPins)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_stream_resume_reset_and_restart(t *testing.T) {
	rrOuterT = t
	t.Cleanup(func() { rrOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_stream_resume_reset_and_restart,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_stream_resume_reset_and_restart.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the stream resume, reset and restart scenarios failed")
	}
}
