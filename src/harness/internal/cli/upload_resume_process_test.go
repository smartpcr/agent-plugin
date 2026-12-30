package cli

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// The process proofs of an upload's resume (P-273 (2)): the built dsh is killed
// while the collector holds its second window, and started again on the same
// home. This file uses nothing that the commit before Stage 23.1 does not have,
// so that it can run there too.

// The routes' references and their values: equal in length, and the last 8
// characters of the first are the first 8 of the second. The first turn uses
// refZulu, so the values are released in the other order than they sort in.
const (
	refAlpha   = "secret://uploadkill/alpha"
	refZulu    = "secret://uploadkill/zulu"
	valueAlpha = "qv7mTdLwShArEd42"
	valueZulu  = "ShArEd42kz9pRbNx"

	uploadWindow = 4
	uploadWithin = 2 * time.Minute
)

// uploadCollector is an OTLP receiver. While hold is set it answers 200 to the
// requests of the first window and holds its answer to the first one behind it.
type uploadCollector struct {
	*httptest.Server
	mu       sync.Mutex
	hold     bool
	first    event.Seq // the last seq of the first window
	requests [][]upload.Record
	bodies   []string
	bad      []string
	held     chan struct{}
}

func newUploadCollector(t *testing.T) *uploadCollector {
	t.Helper()
	c := &uploadCollector{hold: true, held: make(chan struct{}, 1)}
	c.Server = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(func() {
		c.CloseClientConnections()
		c.Close()
	})
	return c
}

func (c *uploadCollector) serve(w http.ResponseWriter, r *http.Request) {
	body, recs, err := uploadRecords(r)
	c.mu.Lock()
	if err != nil || len(recs) == 0 {
		c.bad = append(c.bad, fmt.Sprintf("%s %s: %d records, %v", r.Method, r.URL.Path, len(recs), err))
		c.mu.Unlock()
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	if len(c.requests) == 0 {
		c.first = recs[len(recs)-1].Seq
	}
	c.requests, c.bodies = append(c.requests, recs), append(c.bodies, body)
	hold := c.hold && recs[len(recs)-1].Seq > c.first
	c.mu.Unlock()
	if hold {
		select {
		case c.held <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, "{}")
}

// uploadRecords decodes an OTLP/JSON request.
func uploadRecords(r *http.Request) (string, []upload.Record, error) {
	in := io.Reader(r.Body)
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(in)
		if err != nil {
			return "", nil, err
		}
		in = z
	}
	body, err := io.ReadAll(in)
	if err != nil {
		return "", nil, err
	}
	var env struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					Body struct {
						StringValue string `json:"stringValue"`
					} `json:"body"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", nil, err
	}
	var out []upload.Record
	for _, rl := range env.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, lr := range sl.LogRecords {
				var rec upload.Record
				if err := json.Unmarshal([]byte(lr.Body.StringValue), &rec); err != nil {
					return "", nil, err
				}
				out = append(out, rec)
			}
		}
	}
	return string(body), out, nil
}

func (c *uploadCollector) seen() (requests [][]upload.Record, bodies string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests), strings.Join(append(slices.Clone(c.bodies), c.bad...), "\n")
}

// answerAll makes the collector answer everything from now on.
func (c *uploadCollector) answerAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold = false
}

// uploadRun is one home, its model, its collector and its session.
type uploadRun struct {
	t         *testing.T
	home      string
	log       string
	values    map[string]string // by reference
	collector *uploadCollector
	keys      func() []string // the model's requests' keys, in order
	host      *procHost
	token     string
	session   string
	prompt    string
	confirm   url.Values // the preview's form
}

func newUploadRun(t *testing.T, alpha, zulu string) *uploadRun {
	t.Helper()
	r := &uploadRun{t: t, home: procHome(t), values: map[string]string{refAlpha: alpha, refZulu: zulu}, collector: newUploadCollector(t)}
	if err := home.Ensure(home.New(r.home)); err != nil {
		t.Fatal(err)
	}
	r.log = filepath.Join(r.home, "host.log")
	r.prompt = fmt.Sprintf("alone %s and %s joined %s%s end", alpha, zulu, alpha, zulu[8:])
	var mu sync.Mutex
	var keys []string
	answer := model.ChatText("noted").Body
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		_, _ = io.Copy(io.Discard, rq.Body)
		mu.Lock()
		keys = append(keys, strings.TrimPrefix(rq.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(provider.Close)
	r.keys = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(keys)
	}
	r.set(refAlpha, alpha)
	r.set(refZulu, zulu)
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	temphome.UserLayer(t, r.home, fmt.Sprintf(`- id: logging
  merge:
    destination: file
    level: debug
    path: %[1]s
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[2]s
      session-upload:
        enabled: true
        endpoint: %[3]s
- insert:
    - id: route-alpha
      name: llm.openai-chat
      config: {route: alpha, baseURL: %[2]s, key: "%[4]s", models: [m-1]}
    - id: route-zulu
      name: llm.openai-chat
      config: {route: zulu, baseURL: %[2]s, key: "%[5]s", models: [m-1]}
    - id: catalogue
      name: llm.catalogue
      config:
        default: alpha
        entries:
          - {id: alpha, route: alpha, model: m-1, wire: openai-chat, displayName: Alpha, contextWindow: 100000}
          - {id: zulu, route: zulu, model: m-1, wire: openai-chat, displayName: Zulu, contextWindow: 100000}
    - id: otlplog
      name: host.otlplog
    - id: upload
      name: session.upload
      config:
        maxBatchRecords: %[6]d
`, quote(r.log), quote(provider.URL+"/v1"), quote(r.collector.URL+"/v1/logs"), refAlpha, refZulu, uploadWindow))
	return r
}

// set stores the value of ref in the home's managed store; "" removes it.
func (r *uploadRun) set(ref, value string) {
	r.t.Helper()
	store := secret.NewStore(file.New(home.New(r.home).Secrets(), file.Options{}))
	var err error
	if value != "" {
		_, err = store.Set(r.t.Context(), secret.MustParse(ref), secret.NewValue(value), "")
	} else {
		err = store.Unset(r.t.Context(), secret.MustParse(ref))
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// start starts exe on the home and signs in.
func (r *uploadRun) start(exe string) {
	r.t.Helper()
	r.host = procStartHost(r.t, exe, r.home)
	code, page := r.host.get(r.host.origin + "/")
	m := regexp.MustCompile(`"X-DSH-Token":"([^"]+)"`).FindStringSubmatch(html.UnescapeString(page))
	if code != http.StatusOK || m == nil {
		r.t.Fatalf("/ answered %d and has no form token (%v)", code, m == nil)
	}
	r.token = m[1]
}

// send posts form and decodes a JSON answer into out, unless it is nil.
func (r *uploadRun) send(method, path string, form url.Values, out any) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.host.origin+path, strings.NewReader(form.Encode()))
	if err != nil {
		r.t.Fatal(err)
	}
	for k, v := range map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": r.host.origin, "X-DSH-Token": r.token, "Accept": "application/json"} {
		req.Header.Set(k, v)
	}
	resp, err := r.host.client.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode/100 != 2 {
		r.t.Fatalf("%s %s answered %d (%v): %s\nhost log:\n%s", method, path, resp.StatusCode, err, b, r.hostLog())
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			r.t.Fatalf("%s %s: %v: %s", method, path, err, b)
		}
	}
}

func (r *uploadRun) hostLog() string {
	b, _ := os.ReadFile(r.log)
	return string(b)
}

// converse has one turn on each route, zulu's first, whose prompts hold the
// values, and keeps the form of the preview of both.
func (r *uploadRun) converse() {
	r.t.Helper()
	dir := filepath.Join(r.home, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	var ws struct {
		ID string `json:"id"`
	}
	r.send(http.MethodPost, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	r.send(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "route": {"zulu"}, "model": {"m-1"}, "requestId": {"upload-kill"}}, &created)
	r.session = created.Session
	path := "/sessions/" + url.PathEscape(r.session)
	r.send(http.MethodPost, path+"/prompt", url.Values{"text": {r.prompt}, "requestId": {"turn-1"}}, nil)
	r.previewOf(1)
	r.send(http.MethodPut, path+"/model", url.Values{"route": {"alpha"}, "model": {"m-1"}}, nil)
	r.send(http.MethodPost, path+"/prompt", url.Values{"text": {"again " + r.prompt}, "requestId": {"turn-2"}}, nil)
	page := r.previewOf(2)
	r.confirm = url.Values{}
	for _, name := range []string{"through", "fingerprint", "digest", "destination"} {
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page)
		if m == nil {
			r.t.Fatalf("the preview has no field %s", name)
		}
		r.confirm.Set(name, html.UnescapeString(m[1]))
	}
	keys := r.keys()
	if z, a := slices.Index(keys, r.values[refZulu]), slices.Index(keys, r.values[refAlpha]); z != 0 || a < 0 {
		r.t.Fatalf("zulu's key came first at request %d and alpha's at %d, want 0 and a later one; the session has:\n%s\nhost log:\n%s", z, a, r.read().raw, r.hostLog())
	}
}

// previewOf waits until the preview shows the end of the turns' last one.
func (r *uploadRun) previewOf(turns int) (page string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), uploadWithin)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		_, page = r.host.get(r.host.origin + "/sessions/" + url.PathEscape(r.session) + "/panel/upload")
		return strings.Count(page, `data-type="turn/end"`) >= turns
	}); err != nil {
		r.t.Fatalf("turn %d did not end: %v\nhost log:\n%s", turns, err, r.hostLog())
	}
	return page
}

// authorise confirms the preview and waits until the collector holds the
// second window.
func (r *uploadRun) authorise() {
	r.t.Helper()
	r.send(http.MethodPost, "/sessions/"+url.PathEscape(r.session)+"/panel/upload", r.confirm, nil)
	select {
	case <-r.collector.held:
	case <-time.After(uploadWithin):
		requests, _ := r.collector.seen()
		r.t.Fatalf("no request behind the first window came: %d requests\nhost log:\n%s", len(requests), r.hostLog())
	}
}

// kill ends the host's process without telling it, and waits until it is gone.
func (r *uploadRun) kill() {
	r.t.Helper()
	var pids []int
	for _, p := range launcher.Processes(r.t) {
		if strings.Contains(p.Args, r.home) {
			pids = append(pids, p.PID)
		}
	}
	if len(pids) != 1 {
		r.t.Fatalf("%d processes name the home, want the host alone", len(pids))
	}
	p, err := os.FindProcess(pids[0])
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		r.t.Fatal(err)
	}
	r.gone()
}

func (r *uploadRun) gone() {
	r.t.Helper()
	select {
	case <-r.host.exited:
	case <-time.After(uploadWithin):
		r.t.Fatal("the host did not exit")
	}
}

// uploadLog is what the session's log has of its upload.
type uploadLog struct {
	events     []string // the payloads of session-upload/*
	raw        string   // the payloads of the others
	refs       []string // authorised's masked_refs
	authorised int
	delivered  []event.Seq
	ended      []string
}

func (r *uploadRun) read() uploadLog {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), uploadWithin)
	defer cancel()
	var out uploadLog
	for _, rec := range sessionRecords(r.t, ctx, r.home, r.session) {
		if !strings.HasPrefix(rec.Type, "session-upload/") {
			out.raw += rec.Payload + "\n"
			continue
		}
		out.events = append(out.events, rec.Type+" "+rec.Payload)
		var p struct {
			Through    event.Seq `json:"through"`
			Reason     string    `json:"reason"`
			MaskedRefs []string  `json:"masked_refs"`
		}
		if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
			r.t.Fatal(err)
		}
		switch strings.TrimPrefix(rec.Type, "session-upload/") {
		case "authorised":
			out.authorised++
			out.refs = p.MaskedRefs
		case "delivered":
			out.delivered = append(out.delivered, p.Through)
		case "ended":
			out.ended = append(out.ended, p.Reason)
		}
	}
	return out
}

// killed checks the log a killed host left: a first window delivered, no end,
// and the raw values.
func (r *uploadRun) killed() {
	r.t.Helper()
	l := r.read()
	requests, _ := r.collector.seen()
	if len(requests) != 2 || len(requests[0]) != uploadWindow {
		r.t.Fatalf("%d requests before the kill, want a window of %d records and the held one", len(requests), uploadWindow)
	}
	if last := requests[0][uploadWindow-1].Seq; l.authorised != 1 || !slices.Equal(l.delivered, []event.Seq{last}) || len(l.ended) != 0 {
		r.t.Fatalf("the killed host left %q, want one authorised, delivered through %d and no end", l.events, last)
	}
	if !strings.Contains(l.raw, r.prompt) {
		r.t.Fatal("the log does not hold the raw prompt")
	}
}

// restart starts the built dsh on the home, waits for the end of the upload,
// stops the host and returns the log it left.
func (r *uploadRun) restart() uploadLog {
	r.t.Helper()
	asked := len(r.keys())
	r.collector.answerAll()
	r.start(dshbin.Path(r.t))
	ctx, cancel := context.WithTimeout(r.t.Context(), uploadWithin)
	defer cancel()
	var l uploadLog
	if err := procwait.Poll(ctx, func() bool { l = r.read(); return len(l.ended) > 0 }); err != nil {
		r.t.Fatalf("the upload did not end: %v; it has %q\nhost log:\n%s", err, l.events, r.hostLog())
	}
	if err := r.host.end(); err != nil {
		r.t.Fatal(err)
	}
	r.gone()
	if n := len(r.keys()); n != asked {
		r.t.Errorf("%d model requests after the restart, want none", n-asked)
	}
	return r.read()
}

// hides checks that no upload event, host log line or request to the collector
// holds a value the secrets have had.
func (r *uploadRun) hides(l uploadLog, more ...string) {
	r.t.Helper()
	_, bodies := r.collector.seen()
	log := r.hostLog()
	if log == "" {
		r.t.Error("the host wrote no log file")
	}
	for _, v := range append([]string{r.values[refAlpha], r.values[refZulu]}, more...) {
		for where, text := range map[string]string{"an upload event": strings.Join(l.events, "\n"), "the host log": log, "a request": bodies} {
			if strings.Contains(text, v) {
				r.t.Errorf("%s holds a secret value", where)
			}
		}
	}
}

// unsent checks that the upload ended for a new confirmation, and that the
// collector got nothing more than the before requests.
func (r *uploadRun) unsent(l uploadLog, before int) {
	r.t.Helper()
	if !slices.Equal(l.ended, []string{string(upload.NeedsReconfirmation)}) {
		r.t.Errorf("the upload ended %q, want %s; host log:\n%s", l.ended, upload.NeedsReconfirmation, r.hostLog())
	}
	if requests, _ := r.collector.seen(); len(requests) != before {
		r.t.Errorf("%d requests after the restart, want none", len(requests)-before)
	}
}

// The first scenario of Stage 23.1: a confirmed upload with masked values goes
// on after a kill, from its watermark, with exactly the confirmed records.
func TestUploadResumesAfterTheHostIsKilled(t *testing.T) {
	r := newUploadRun(t, valueAlpha, valueZulu)
	exe := dshbin.Path(t)
	t.Logf("dsh SHA-256 %s", fileSum(t, exe))
	r.start(exe)
	r.converse()
	r.authorise()
	r.kill()
	r.killed()
	l := r.restart()
	if !slices.Equal(l.ended, []string{string(upload.Completed)}) || l.authorised != 1 {
		t.Fatalf("the upload has %q, want one authorised and completed; host log:\n%s", l.events, r.hostLog())
	}
	if !slices.Equal(l.refs, []string{refAlpha, refZulu}) {
		t.Errorf("masked_refs %q, want both references", l.refs)
	}
	requests, bodies := r.collector.seen()
	first, held, after := requests[0], requests[1], slices.Concat(requests[2:]...)
	all := slices.Concat(first, after)
	if through := fmt.Sprint(all[len(all)-1].Seq); upload.Digest(all) != r.confirm.Get("digest") || through != r.confirm.Get("through") {
		t.Errorf("the first window and the requests after the restart are not the previewed records in order, once each: %d records through %s", len(all), through)
	}
	if len(after) < len(held) || upload.Digest(after[:len(held)]) != upload.Digest(held) {
		t.Error("the records of the held request did not arrive again")
	}
	const masked = "alone [redacted] and [redacted] joined [redacted] end"
	before, _ := json.Marshal(slices.Concat(first, held))
	rest, _ := json.Marshal(after)
	if !strings.Contains(string(before), masked) || !strings.Contains(string(rest), masked) {
		t.Errorf("the prompt is not masked as %q both before the kill (%v) and after it (%v)", masked, strings.Contains(string(before), masked), strings.Contains(string(rest), masked))
	}
	for _, part := range []string{valueAlpha[:8], valueZulu[:8], valueZulu[8:]} {
		if strings.Contains(bodies, part) {
			t.Error("a request holds a part of a value")
		}
	}
	r.hides(l)
}

// The second scenario of Stage 23.1, (a) to (c): a secret that changed while
// the host was down ends the upload with nothing more sent.
func TestChangedSecretEndsTheUploadAfterAKill(t *testing.T) {
	const other = "wB3nYtGcHsJ6uFx1"
	for _, c := range []struct{ name, zulu, now string }{
		{"a: changed", valueZulu, other},
		{"b: removed", valueZulu, ""},
		{"c: one of two that held the same value changed", valueAlpha, other},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newUploadRun(t, valueAlpha, c.zulu)
			r.start(dshbin.Path(t))
			r.converse()
			r.authorise()
			r.kill()
			r.killed()
			r.set(refZulu, c.now)
			requests, _ := r.collector.seen()
			l := r.restart()
			r.unsent(l, len(requests))
			r.hides(l, other)
		})
	}
}

// The second scenario of Stage 23.1, (d): an upload that a host without
// masked_refs and masked_at authorised ends with nothing more sent.
// DSH_TEST_LEGACY_BIN names such a program; without it the test writes the
// events that program leaves.
func TestUploadOfAnOldHostEndsUnsent(t *testing.T) {
	r := newUploadRun(t, valueAlpha, valueZulu)
	if exe := os.Getenv("DSH_TEST_LEGACY_BIN"); exe != "" {
		t.Logf("the killed host is DSH_TEST_LEGACY_BIN, SHA-256 %s", fileSum(t, exe))
		r.start(exe)
		r.converse()
		r.authorise()
		r.kill()
		r.killed()
	} else {
		exe := dshbin.Path(t)
		t.Logf("the test writes the old host's events into the home of dsh, SHA-256 %s", fileSum(t, exe))
		r.start(exe)
		r.converse()
		r.kill()
		r.writeOld()
	}
	before := r.read()
	for _, ev := range before.events {
		if strings.Contains(ev, "masked_") {
			t.Fatalf("the old host's event is %s, want none of the two fields", ev)
		}
	}
	if before.authorised != 1 || len(before.delivered) != 1 || len(before.ended) != 0 {
		t.Fatalf("the old host left %q", before.events)
	}
	requests, _ := r.collector.seen()
	l := r.restart()
	r.unsent(l, len(requests))
	r.hides(l)
}

// writeOld appends what an older host leaves of the confirmed preview:
// authorised without the two fields, and the first window delivered.
func (r *uploadRun) writeOld() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), uploadWithin)
	defer cancel()
	st, err := sqlite.OpenHome(ctx, home.New(r.home))
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	root := cordis.New()
	defer root.Dispose()
	h, _, err := session.NewService(root, st, session.Config{}).Open(ctx, nil, session.ID(r.session), session.OpenOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = h.Close(ctx) }()
	var through event.Seq
	if _, err := fmt.Sscan(r.confirm.Get("through"), &through); err != nil {
		r.t.Fatal(err)
	}
	authorised, err := upload.AuthorisedType.Draft(upload.Authorised{Through: through, Consent: h.Len(), Destination: r.confirm.Get("destination"),
		Fingerprint: r.confirm.Get("fingerprint"), Digest: r.confirm.Get("digest"), Count: int(through) + 1})
	if err != nil {
		r.t.Fatal(err)
	}
	delivered, err := upload.DeliveredType.Draft(upload.Delivered{Through: uploadWindow - 1})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, d := range []event.Draft{authorised, delivered} {
		if _, err := h.Append(ctx, d); err != nil {
			r.t.Fatal(err)
		}
	}
	if _, err := h.Flush(ctx); err != nil {
		r.t.Fatal(err)
	}
}
