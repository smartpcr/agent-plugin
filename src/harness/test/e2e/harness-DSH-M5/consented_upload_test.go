//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
)

// The e2e suite of Stage 3.2 (C176, C182). The restart scenarios run the upload
// host -- this test binary re-executed as TestConsentedUploadHost, which opens
// the temp home's modernc store and runs session/upload over it -- as a real
// process the launcher kills after the first batch and restarts cold on the
// same home (DSH_HOME). The other scenarios run in process or run the package
// test that holds their proof.

const (
	// cuHostEnv selects the upload host's mode in a re-executed test binary.
	cuHostEnv     = "DSH_E2E_UPLOAD_HOST"
	cuEndpointEnv = "DSH_E2E_UPLOAD_ENDPOINT"
	cuSession     = session.ID("s-up")
	cuLine        = "consented-upload: "
	cuWithin      = 60 * time.Second
)

type cuNote struct {
	Text string `json:"text"`
}

var (
	cuOuterT *testing.T
	cuBG     = context.Background()
	// cuNoteType is ignorable, so the shipped dsh, which does not declare it,
	// reads the seeded session and uploads the notes as their raw records.
	cuNoteType = event.MustDefine(event.Default(), event.Spec[cuNote]{Name: "e2e-consented-upload/note", Version: 1, Ignorable: true})
)

// cuHost is one upload host over a home: the store, the session service with
// the upload fold registered before any session, the sharing gate on for
// session-upload to endpoint, and the uploader.
type cuHost struct {
	sessions session.Service
	svc      *upload.Service
}

// openHost opens the upload host on root; redactorAdded registers one more
// redactor, which changes the fingerprint. Everything is closed when t ends.
func openHost(t testing.TB, root, endpoint string, redactorAdded bool) (*cuHost, error) {
	st, err := sqlite.OpenHome(cuBG, home.New(root), sqlite.WithKind("e2e-consented-upload"))
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = st.Close(cuBG) })
	c := cordis.New()
	t.Cleanup(c.Dispose)
	folds := views.New()
	if _, err := views.Ensure(folds, upload.Fold()); err != nil {
		return nil, err
	}
	sessions := session.NewService(c, st, session.Config{Folder: folds})
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: endpoint},
	}}, nil)
	reds := upload.NewRegistry(nil)
	if redactorAdded {
		if err := reds.Add(upload.Redactor{ID: "e2e-added", Version: 1, Apply: func(r upload.Record) (upload.Record, error) { return r, nil }}); err != nil {
			return nil, err
		}
	}
	svc, err := upload.New(upload.Options{Sessions: sessions, Folds: folds, Gate: gate, Redactors: reds,
		Exporter: otlplog.New(egresstest.New(t, u.Scheme+"://"+u.Host).Service()),
		Config:   upload.Config{MaxBatchRecords: 10}})
	if err != nil {
		return nil, err
	}
	t.Cleanup(svc.Close)
	return &cuHost{sessions: sessions, svc: svc}, nil
}

// seed creates session cuSession with n notes and closes it, so a later
// process reads and records its upload events without taking it over.
func (h *cuHost) seed(n int) error {
	s, err := h.sessions.Create(cuBG, nil, session.CreateOptions{Header: session.Header{ID: string(cuSession)}, Scope: scope.Key{}})
	if err != nil {
		return err
	}
	if err := cuAppend(s, 0, n); err != nil {
		return err
	}
	return s.Close(cuBG)
}

func cuAppend(s session.Handle, from, n int) error {
	for i := from; i < from+n; i++ {
		d, err := cuNoteType.Draft(cuNote{Text: "note " + strconv.Itoa(i)})
		if err == nil {
			_, err = s.Append(cuBG, d)
		}
		if err != nil {
			return err
		}
	}
	_, err := s.Flush(cuBG)
	return err
}

// ended waits for the session's upload to end and returns its state.
func (h *cuHost) ended(t testing.TB) upload.State {
	var st upload.State
	ctx, cancel := context.WithTimeout(cuBG, cuWithin)
	defer cancel()
	procwait.Until(ctx, t, func() bool {
		var err error
		st, err = h.svc.Status(cuBG, cuSession)
		return err == nil && !st.Active()
	})
	return st
}

// TestConsentedUploadHost is the upload host process of the restart scenarios;
// it does nothing unless the suite re-executed this binary with cuHostEnv set.
// "authorise" seeds the home's session with 40 notes, authorises the preview
// of 0..30 and waits for the launcher to kill it; "resume" and
// "resume-redactor-added" resume the upload cold and print its end.
func TestConsentedUploadHost(t *testing.T) {
	mode := os.Getenv(cuHostEnv)
	if mode == "" {
		return
	}
	h, err := openHost(t, os.Getenv("DSH_HOME"), os.Getenv(cuEndpointEnv), strings.HasSuffix(mode, "redactor-added"))
	if err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "authorise", "authorise-redactor-added":
		if err := h.seed(40); err != nil {
			t.Fatal(err)
		}
		p, err := h.svc.Preview(cuBG, cuSession, 30)
		if err != nil {
			t.Fatal(err)
		}
		cuPrint(t, "preview", p)
		if _, err := h.svc.Authorise(cuBG, p); err != nil {
			t.Fatal(err)
		}
		select {
		case <-t.Context().Done():
		case <-time.After(2 * cuWithin):
			t.Fatal("the upload host was not killed")
		}
	default:
		if _, err := h.svc.Resume(cuBG, cuSession); err != nil {
			t.Fatal(err)
		}
		cuPrint(t, "state", h.ended(t))
	}
}

// cuPrint writes one result line the suite reads from the host's stdout.
func cuPrint(t *testing.T, kind string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(os.Stdout, "%s%s %s\n", cuLine, kind, b)
}

// cuRead is the host's result line of kind, decoded into v.
func cuRead(out, kind string, v any) error {
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), cuLine+kind+" "); ok {
			return json.Unmarshal([]byte(rest), v)
		}
	}
	return fmt.Errorf("the upload host printed no %s line:\n%s", kind, out)
}

// holdingSink fronts an uploadsink: when holding, every request after the
// first waits unanswered until its sender dies or release, and then is refused
// without reaching the sink.
type holdingSink struct {
	sink *uploadsink.Sink
	srv  *httptest.Server

	mu      sync.Mutex
	holding bool
	seen    int
	held    int
	release chan struct{}
}

func newHoldingSink(t testing.TB, holding bool) *holdingSink {
	h := &holdingSink{sink: uploadsink.New(t), holding: holding, release: make(chan struct{})}
	target, err := url.Parse(h.sink.Origin())
	if err != nil {
		t.Fatal(err)
	}
	fwd := httputil.NewSingleHostReverseProxy(target)
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen++
		hold := h.holding && h.seen > 1
		if hold {
			h.held++
		}
		h.mu.Unlock()
		if hold {
			select {
			case <-r.Context().Done():
			case <-h.release:
			}
			http.Error(w, "held", http.StatusServiceUnavailable)
			return
		}
		fwd.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { h.stopHolding(); h.srv.Close() })
	return h
}

func (h *holdingSink) endpoint() string { return h.srv.URL + "/" + string(sharing.SessionUpload) }

func (h *holdingSink) heldCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held
}

// stopHolding releases the held requests and passes every later one through.
func (h *holdingSink) stopHolding() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holding {
		h.holding = false
		close(h.release)
	}
}

// received is every record the sink got, in arrival order.
func (h *holdingSink) received() ([]upload.Record, error) {
	var out []upload.Record
	for _, req := range h.sink.Of(string(sharing.SessionUpload)) {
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
		if err := json.Unmarshal(req.Body, &env); err != nil {
			return nil, fmt.Errorf("request body: %w", err)
		}
		for _, rl := range env.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					var rec upload.Record
					if err := json.Unmarshal([]byte(lr.Body.StringValue), &rec); err != nil {
						return nil, fmt.Errorf("record body: %w", err)
					}
					out = append(out, rec)
				}
			}
		}
	}
	return out, nil
}

// cuState is one scenario's state.
type cuState struct {
	w       *m5World
	sink    *holdingSink
	host    *cuHost
	sess    session.Handle
	preview upload.Preview
	state   upload.State
	proc    *launcher.Host

	testOut string
	testErr error
}

func (s *cuState) sinkOnLoopback(holding bool) error {
	s.sink = newHoldingSink(s.w.t, holding)
	return nil
}

func (s *cuState) sessionHolds(id string, n int) error {
	if session.ID(id) != cuSession {
		return fmt.Errorf("the suite's session is %q", cuSession)
	}
	h, err := openHost(s.w.t, s.w.home().Root(), s.sink.endpoint(), false)
	if err != nil {
		return err
	}
	s.host = h
	s.sess, err = h.sessions.Create(cuBG, nil, session.CreateOptions{Header: session.Header{ID: string(cuSession)}, Scope: scope.Key{}})
	if err != nil {
		return err
	}
	s.w.t.Cleanup(func() { _ = s.sess.Close(cuBG) })
	return cuAppend(s.sess, 0, n)
}

func (s *cuState) previewed(through int) (err error) {
	s.preview, err = s.host.svc.Preview(cuBG, cuSession, event.Seq(through))
	if err == nil && s.preview.Count != through+1 {
		err = fmt.Errorf("the preview of 0..%d holds %d records", through, s.preview.Count)
	}
	return err
}

func (s *cuState) appended(n int, id string) error {
	head := 40
	return cuAppend(s.sess, head, n)
}

func (s *cuState) requests(n int) error {
	if got := s.sink.sink.Count(); got != n {
		return fmt.Errorf("the upload sink received %d requests, want %d", got, n)
	}
	return nil
}

func (s *cuState) authorised() error {
	_, err := s.host.svc.Authorise(cuBG, s.preview)
	return err
}

func (s *cuState) ends(why string) error {
	s.state = s.host.ended(s.w.t)
	return s.endedAs(why)
}

func (s *cuState) endedAs(why string) error {
	if s.state.Phase != upload.PhaseEnded || string(s.state.Reason) != why {
		return fmt.Errorf("the upload is %+v, want ended %q", s.state, why)
	}
	return nil
}

func (s *cuState) digestMatches() error {
	got, err := s.sink.received()
	if err != nil {
		return err
	}
	if len(got) != s.preview.Count || upload.Digest(got) != s.preview.Digest {
		return fmt.Errorf("the sink received %d records (digest match %v), want exactly the %d previewed",
			len(got), upload.Digest(got) == s.preview.Digest, s.preview.Count)
	}
	return nil
}

// spawn starts the upload host in mode on the scenario's home.
func (s *cuState) spawn(mode string) (*launcher.Host, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	s.w.home()
	return s.w.shared.Spawn(s.w.t, launcher.Program{
		Argv: []string{exe, "-test.run=^TestConsentedUploadHost$", "-test.v", "-test.timeout=5m"},
		Env:  []string{cuHostEnv + "=" + mode, cuEndpointEnv + "=" + s.sink.endpoint()},
	}), nil
}

func (s *cuState) hostAuthorised() (err error) {
	s.proc, err = s.spawn("authorise")
	return err
}

func (s *cuState) hostAuthorisedWithRedactor() (err error) {
	s.proc, err = s.spawn("authorise-redactor-added")
	return err
}

// dshRestarted starts the shipped dsh web on the scenario's home with the
// layer a user adds to turn session-upload on toward the sink: host.otlplog and
// session.upload inserted, nothing else. Nothing in the test resumes the
// upload; only the component's own start-up recovery can.
func (s *cuState) dshRestarted() error {
	layer := "- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n      session-upload:\n" +
		"        enabled: true\n        endpoint: " + s.sink.endpoint() + "\n" +
		"- insert:\n    - id: otlplog\n      name: host.otlplog\n" +
		"    - id: upload\n      name: session.upload\n      config:\n        maxBatchRecords: 10\n"
	if err := s.w.userLayer(layer); err != nil {
		return err
	}
	return s.w.start("web", "--no-open", "--port", "0")
}

// dshEnds reads, from this process, the end dsh recorded for the upload.
func (s *cuState) dshEnds(why string) error {
	h, err := openHost(s.w.t, s.w.home().Root(), s.sink.endpoint(), false)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cuBG, 2*cuWithin)
	defer cancel()
	if procwait.Poll(ctx, func() bool {
		s.state, err = h.svc.Status(cuBG, cuSession)
		return err == nil && !s.state.Active()
	}) != nil {
		return fmt.Errorf("dsh did not end the upload (last %+v, %v); dsh stderr:\n%s", s.state, err, s.w.host.Stderr.String())
	}
	return s.endedAs(why)
}

func (s *cuState) killedAfterFirstBatch() error {
	ctx, cancel := context.WithTimeout(cuBG, cuWithin)
	defer cancel()
	if procwait.Poll(ctx, func() bool { return s.sink.heldCount() > 0 }) != nil {
		return fmt.Errorf("no second batch reached the sink; host output:\n%s%s", s.proc.Stdout.String(), s.proc.Stderr.String())
	}
	if err := s.proc.Stop(); err != nil {
		return err
	}
	s.sink.stopHolding()
	if err := cuRead(s.proc.Stdout.String(), "preview", &s.preview); err != nil {
		return err
	}
	return s.requests(1)
}

func (s *cuState) restarted(mode string) error {
	h, err := s.spawn(mode)
	if err != nil {
		return err
	}
	if !h.Await(2 * cuWithin) {
		return fmt.Errorf("the restarted upload host did not exit; stderr:\n%s", h.Stderr.String())
	}
	if code := h.Process.ExitCode(); code != 0 {
		return fmt.Errorf("the restarted upload host exited %d:\n%s%s", code, h.Stdout.String(), h.Stderr.String())
	}
	return cuRead(h.Stdout.String(), "state", &s.state)
}

// goTest runs the package test name of pkg in the harness module, from Go's
// test cache when nothing it reads changed.
func (s *cuState) goTest(name, pkg string) error {
	root, err := ufiModuleRoot()
	if err != nil {
		return err
	}
	cmd := exec.Command("go", "test", "-run", "^"+name+"$", pkg)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	s.testOut, s.testErr = string(out), err
	return nil
}

func (s *cuState) testPassed() error {
	if s.testErr != nil || !strings.Contains(s.testOut, "ok") {
		return errors.Join(s.testErr, fmt.Errorf("the package test failed:\n%s", s.testOut))
	}
	return nil
}

func InitializeScenario_consented_upload(sc *godog.ScenarioContext) {
	s := &cuState{w: newM5World(cuOuterT)}
	m5SharedSteps(sc, s.w)
	sc.Step(`^an upload sink on loopback$`, func() error { return s.sinkOnLoopback(false) })
	sc.Step(`^an upload sink on loopback that holds every request after the first$`, func() error { return s.sinkOnLoopback(true) })
	sc.Step(`^the home's session "([^"]*)" holds (\d+) events$`, s.sessionHolds)
	sc.Step(`^the upload of events 0\.\.(\d+) is previewed$`, s.previewed)
	sc.Step(`^(\d+) more events are appended to "([^"]*)"$`, s.appended)
	sc.Step(`^the upload sink has received (\d+) requests$`, s.requests)
	sc.Step(`^the preview is authorised$`, s.authorised)
	sc.Step(`^the upload ends "([^"]*)"$`, s.ends)
	sc.Step(`^the digest of what the upload sink received equals the preview digest$`, s.digestMatches)
	sc.Step(`^an upload host process authorised the upload of events 0\.\.30 of 40 in batches of 10$`, s.hostAuthorised)
	sc.Step(`^an upload host process with a redactor added authorised the upload of events 0\.\.30 of 40 in batches of 10$`, s.hostAuthorisedWithRedactor)
	sc.Step(`^the launcher kills the upload host once the second batch is held$`, s.killedAfterFirstBatch)
	sc.Step(`^the shipped dsh web starts on the same home with session-upload on toward the upload sink$`, s.dshRestarted)
	sc.Step(`^dsh's upload ends "([^"]*)"$`, s.dshEnds)
	sc.Step(`^the upload host restarts unchanged on the same home$`, func() error { return s.restarted("resume") })
	sc.Step(`^the upload host restarts with a redactor added on the same home$`, func() error { return s.restarted("resume-redactor-added") })
	sc.Step(`^the restarted upload ends "([^"]*)"$`, s.endedAs)
	sc.Step(`^"([^"]*)" runs in "([^"]*)"$`, s.goTest)
	sc.Step(`^that test passes$`, s.testPassed)
}

func TestE2E_consented_upload(t *testing.T) {
	cuOuterT = t
	suite := godog.TestSuite{
		Name:                "consented_upload",
		ScenarioInitializer: InitializeScenario_consented_upload,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"consented_upload.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("consented_upload e2e scenarios failed")
	}
}
