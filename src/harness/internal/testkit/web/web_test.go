package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// recordingTB records Fatal, Skip, Errorf and Log calls of the harness under test
// and passes everything else to the real test, so a tripwire the harness fires
// is observed instead of failing this test.
type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	fatals []string
	skips  []string
	errs   []string
	logs   []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Log(args ...any) { r.add(&r.logs, fmt.Sprint(args...)) }

func (r *recordingTB) Fatal(args ...any) { r.end(&r.fatals, fmt.Sprint(args...)) }

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.end(&r.fatals, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Skip(args ...any) { r.end(&r.skips, fmt.Sprint(args...)) }

func (r *recordingTB) Skipf(format string, args ...any) {
	r.end(&r.skips, fmt.Sprintf(format, args...))
}

func (r *recordingTB) SkipNow() { r.end(&r.skips, "SkipNow") }

func (r *recordingTB) Error(args ...any) { r.add(&r.errs, fmt.Sprint(args...)) }

func (r *recordingTB) Errorf(format string, args ...any) {
	r.add(&r.errs, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.fatals)+len(r.errs) > 0
}

func (r *recordingTB) add(to *[]string, msg string) {
	r.mu.Lock()
	*to = append(*to, msg)
	r.mu.Unlock()
}

func (r *recordingTB) end(to *[]string, msg string) {
	r.add(to, msg)
	runtime.Goexit()
}

// run calls f with r on its own goroutine, as the testing package runs a test,
// so that Fatal and Skip end only f; it reports whether f returned.
func (r *recordingTB) run(f func(testing.TB)) bool {
	done := make(chan bool)
	go func() {
		returned := false
		defer func() { done <- returned }()
		f(r)
		returned = true
	}()
	return <-done
}

// fakePage stands in for Chromium: the stub browser of Stage 1.5 answers
// --version and starts, but speaks no DevTools protocol.
type fakePage struct {
	ev      browser.Evidence
	resets  string
	scripts []string
	closed  bool
	// late, when set, is the resets the page holds once its queued tasks
	// have run: a reset delivered but not yet recorded when Stop begins.
	late string
	// html is the page's document; empty is a small one.
	html string
	// dead, when set, is a page that can no longer be read.
	dead bool
	// evals counts what the page was asked.
	evals atomic.Int32
}

func (p *fakePage) BeforeEachDocument(js string) error {
	p.scripts = append(p.scripts, js)
	return nil
}

func (p *fakePage) Evidence() browser.Evidence { return p.ev }

func (p *fakePage) Close() error {
	p.closed = true
	return nil
}

func (p *fakePage) evalString(expr string) (string, error) {
	p.evals.Add(1)
	if p.dead {
		return "", errors.New("the page answers nothing")
	}
	switch expr {
	case drainTasks:
		if p.late != "" {
			p.resets = p.late
		}
		return "drained", nil
	case readResets:
		return p.resets, nil
	}
	return cmp.Or(p.html, "<html><body>fake</body></html>"), nil
}

// overStubs replaces the browser seams with p and returns the stub dsh.
func overStubs(t *testing.T, p *fakePage) string {
	t.Helper()
	require, open := requireBrowser, openPage
	t.Cleanup(func() { requireBrowser, openPage = require, open })
	requireBrowser = func(testing.TB) {}
	openPage = func(context.Context, string, ...browser.Flag) (page, *browser.Browser, error) { return p, nil, nil }
	return dshbin.Program(t, "./internal/testkit/web/testdata/stubdsh")
}

// recording writes a replay recording of n text replies.
func recording(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	lines := []string{`{"dsh_export":1}`}
	for i := range n {
		data, _ := json.Marshal(map[string]any{
			"message": map[string]any{
				"id": fmt.Sprintf("msg-%d", i), "role": "assistant",
				"blocks": []any{map[string]any{"kind": "text", "text": map[string]any{"text": "Done."}}},
			},
			"request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1},
		})
		line, _ := json.Marshal(map[string]any{"seq": i, "type": "assistant/message", "pv": 4, "data": string(data)})
		lines = append(lines, string(line))
	}
	if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestStartOverStubsFailsOnAnUnusedRecording is TC-15s "Harness over stubs"
// (DH-T-WEBAPP-12): with the stub dsh, which answers one of a two-reply
// recording, Start returns the loopback origin and the sign-in link, the stub's
// process tree is gone after Stop, and the test fails on
// UnusedRecordings and on nothing else, with the run's evidence saved.
func TestStartOverStubsFailsOnAnUnusedRecording(t *testing.T) {
	p := &fakePage{resets: "[]"}
	stub := overStubs(t, p)
	rec := &recordingTB{TB: t}
	var in *Instance
	var w Tripwires
	if !rec.run(func(tb testing.TB) {
		in = Start(tb, Options{Binary: stub, Replay: recording(t, 2), Env: []string{"DSH_STUBDSH_PLAY=1"}})
		w = in.Stop()
	}) {
		t.Fatalf("Start did not return: fatals %q", rec.fatals)
	}
	if !strings.HasPrefix(in.URL, "http://127.0.0.1:") || in.SignIn != in.URL+"/?token=stubtoken" {
		t.Fatalf("URL %q, SignIn %q: want the stub's loopback origin and its launch link", in.URL, in.SignIn)
	}
	if len(p.scripts) != 1 || p.scripts[0] != resetRecorder || !p.closed {
		t.Fatalf("page scripts %d, closed %v: want the reset recorder installed and the page closed", len(p.scripts), p.closed)
	}
	if len(w.UnusedRecordings) != 1 || !strings.Contains(w.UnusedRecordings[0], "reply 2 of 2") || len(w.ConsoleErrors)+len(w.Resets) != 0 {
		t.Fatalf("tripwires %+v, want exactly reply 2 of 2 unused", w)
	}
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], "tripwire UnusedRecordings") {
		t.Fatalf("errors %q, want one naming the UnusedRecordings tripwire", rec.errs)
	}
	if _, err := os.Stat(filepath.Join(t.ArtifactDir(), "host.log")); err != nil {
		t.Fatalf("no evidence saved on the failure: %v", err)
	}
	if _, err := (&http.Client{}).Get(in.SignIn); err == nil {
		t.Fatal("the stub dsh still answers after Stop")
	}
}

// TestTripwiresFireOnConsoleErrorsAndResets: a console error the page logged
// and a stream reset the recorder saw each fail the test, and a run with none
// of the three passes.
func TestTripwiresFireOnConsoleErrorsAndResets(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		p := &fakePage{resets: "[]"}
		stub := overStubs(t, p)
		rec := &recordingTB{TB: t}
		var w Tripwires
		rec.run(func(tb testing.TB) {
			w = Start(tb, Options{Binary: stub, Replay: recording(t, 1), Env: []string{"DSH_STUBDSH_PLAY=1"}}).Stop()
		})
		if !w.Empty() || rec.Failed() {
			t.Fatalf("tripwires %+v, errors %q, fatals %q: want a clean run", w, rec.errs, rec.fatals)
		}
	})
	t.Run("console error and reset", func(t *testing.T) {
		p := &fakePage{resets: `["/sessions/s1/live?tab=t1 cursor"]`, ev: browser.Evidence{ConsoleErrors: []string{"Uncaught TypeError: x is undefined"}}}
		stub := overStubs(t, p)
		rec := &recordingTB{TB: t}
		var w Tripwires
		rec.run(func(tb testing.TB) { w = Start(tb, Options{Binary: stub}).Stop() })
		if len(w.ConsoleErrors) != 1 || len(w.Resets) != 1 || len(w.UnusedRecordings) != 0 {
			t.Fatalf("tripwires %+v, want one console error and one reset", w)
		}
		joined := strings.Join(rec.errs, "\n")
		if len(rec.errs) != 2 || !strings.Contains(joined, "tripwire ConsoleErrors") || !strings.Contains(joined, "tripwire Resets") {
			t.Fatalf("errors %q, want the ConsoleErrors and Resets tripwires", rec.errs)
		}
	})
	t.Run("reset delivered as the run stops", func(t *testing.T) {
		p := &fakePage{resets: "[]", late: `["/sessions/s1/live?tab=t1 late"]`}
		stub := overStubs(t, p)
		rec := &recordingTB{TB: t}
		var w Tripwires
		rec.run(func(tb testing.TB) { w = Start(tb, Options{Binary: stub}).Stop() })
		if len(w.Resets) != 1 || !strings.Contains(w.Resets[0], "late") || len(rec.errs) != 1 {
			t.Fatalf("tripwires %+v, errors %q: want the late reset counted", w, rec.errs)
		}
	})
}

// TestEvidenceRedactsTheLaunchToken: the saved host.log carries no sign-in token.
func TestEvidenceRedactsTheLaunchToken(t *testing.T) {
	got := new(secrets).redact("dsh: open http://127.0.0.1:5/?token=s3cr3t-T_ok\n")
	if strings.Contains(got, "s3cr3t") || !strings.Contains(got, "?token=REDACTED") {
		t.Fatalf("redact = %q", got)
	}
}

// TestAFailedRunPrintsAndSavesNoToken: a failed run's page, console errors, CSP
// violations, requests and resets may quote the launch link, or the form token
// in either form the product writes it, the hidden input and the X-DSH-Token
// header in hx-headers, or bare; the test's output, the returned record and
// every saved file hold neither.
func TestAFailedRunPrintsAndSavesNoToken(t *testing.T) {
	launch, form := strings.Repeat("s3cr3t-T_ok", 4)[:43], strings.Repeat("f0f1e2d3", 8)
	link := "http://127.0.0.1:5/?token=" + launch
	// The body and form elements of ui/shell and ui/product's page.
	html := `<html><body hx-headers="{&quot;X-Dsh-Tab&quot;:&quot;tab1&quot;,&quot;X-DSH-Token&quot;:&quot;` + form + `&quot;}">` +
		`<form id="update-check" hx-post="/product/update/check" hx-headers="{&quot;X-DSH-Token&quot;:&quot;` + form + `&quot;}">` +
		`<input type="hidden" name="_token" value="` + form + `"><button id="update-check-now"></button></form></body></html>`
	page := func() *fakePage {
		return &fakePage{
			resets: `["/live?a=1&token=` + launch + ` late"]`,
			html:   html,
			ev: browser.Evidence{
				ConsoleErrors: []string{"error (network): Failed to load resource: 403 at " + link + ":0", "error: refused " + form},
				Violations: []browser.Violation{
					{Directive: "form-action", BlockedURI: "http://127.0.0.1:5/x?_token=" + form, DocumentURI: link, SourceFile: link, Line: 7, Sample: html},
					{Directive: "connect-src", BlockedURI: "http://127.0.0.1:5/" + form, SourceFile: "http://127.0.0.1:5/" + launch, Line: 8},
				},
				Requests: []browser.Request{{Method: "GET", URL: link, Failed: "refused " + link}},
				Messages: []browser.Message{{URL: "http://127.0.0.1:5/live?token=" + launch}},
				Faults:   []string{"no decode: " + html},
			},
		}
	}
	clean := func(where, text string) {
		t.Helper()
		if strings.Contains(text, "s3cr3t") || strings.Contains(text, "f0f1e2d3") || strings.Contains(text, "stubtoken") {
			t.Errorf("%s holds a token", where)
		}
	}

	stub := overStubs(t, page())
	rec := &recordingTB{TB: t}
	var w Tripwires
	rec.run(func(tb testing.TB) { w = Start(tb, Options{Binary: stub}).Stop() })
	if len(w.ConsoleErrors) != 2 || len(w.Resets) != 1 || len(rec.errs) != 2 || !strings.Contains(rec.errs[0], "/?token=REDACTED:0") {
		t.Fatalf("%d console errors, %d resets, %d failures: want 2, 1 and 2, the first naming the link redacted", len(w.ConsoleErrors), len(w.Resets), len(rec.errs))
	}
	clean("the test's output", strings.Join(append(rec.errs, rec.logs...), "\n"))
	clean("the record", strings.Join(append(w.ConsoleErrors, w.Resets...), "\n"))
	files, err := os.ReadDir(t.ArtifactDir())
	if err != nil || len(files) != 4 {
		t.Fatalf("%d evidence files (%v), want 4", len(files), err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(t.ArtifactDir(), f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		clean(f.Name(), string(b))
		if f.Name() == "page.html" && !strings.Contains(string(b), `X-DSH-Token&quot;:&quot;REDACTED&quot;}`) {
			t.Error("page.html lost the markup around the form token")
		}
	}

	// A lane test prints the page's errors itself, before Stop has run.
	overStubs(t, page())
	rec = &recordingTB{TB: t}
	rec.run(func(tb testing.TB) {
		in := Start(tb, Options{Binary: stub})
		in.checkPage(tb)
		in.quiet(tb).Log("sent", form)
		in.quiet(tb).Fatal(errors.New("navigate " + link))
	})
	formatted := &recordingTB{TB: t}
	formatted.run(func(tb testing.TB) {
		quietT{TB: tb, known: new(secrets)}.Logf("stderr: %s", link)
		quietT{TB: tb, known: new(secrets)}.Fatalf("terminal: %s", link)
	})
	if len(formatted.logs) != 1 || len(formatted.fatals) != 1 {
		t.Fatalf("%d formatted logs, %d fatals, want one each", len(formatted.logs), len(formatted.fatals))
	}
	clean("the formatted log", formatted.logs[0]+formatted.fatals[0])
	if len(rec.errs) != 4 || len(rec.logs) != 1 || len(rec.fatals) != 1 || !strings.Contains(rec.errs[2], "form-action blocked http://127.0.0.1:5/x?_token=REDACTED at ") {
		t.Fatalf("%d errors, %d logs, %d fatals: want 4, 1 and 1, the third error naming the violation", len(rec.errs), len(rec.logs), len(rec.fatals))
	}
	clean("the page's errors", strings.Join(rec.errs, "\n"))
	clean("the log", rec.logs[0]+rec.fatals[0])
	ev, err := json.Marshal((&Instance{page: page(), known: new(secrets)}).evidence())
	if err != nil {
		t.Fatal(err)
	}
	clean("the page's record", string(ev))
}

// TestAnEarlyMessageHoldsNoToken: a test that fails before anything has named the
// form token prints the message once with the bare value blanked, by each method,
// on a page that can be read and on one that cannot. No message asks the page
// anything, so none waits for it or leaves an evaluation pending in it.
func TestAnEarlyMessageHoldsNoToken(t *testing.T) {
	form := strings.Repeat("f0f1e2d3", 8)
	launch := strings.Repeat("s3cr3t-T_ok", 4)[:43]
	const failed = "\n--"
	for name, say := range map[string]func(testing.TB, string){
		"Log":    func(tb testing.TB, s string) { tb.Log(s) },
		"Logf":   func(tb testing.TB, s string) { tb.Logf("row %q", s) },
		"Error":  func(tb testing.TB, s string) { tb.Error(s) },
		"Errorf": func(tb testing.TB, s string) { tb.Errorf("row %q", s) },
		"Fatal":  func(tb testing.TB, s string) { tb.Fatal(s) },
		"Fatalf": func(tb testing.TB, s string) { tb.Fatalf("row %q", s) },
	} {
		for _, dead := range []bool{false, true} {
			p := &fakePage{dead: dead}
			in := &Instance{known: new(secrets), page: p}
			in.known.learn("http://127.0.0.1:5/?token=" + launch)
			rec := &recordingTB{TB: t}
			rec.run(func(tb testing.TB) { say(in.quiet(tb), "shows "+form+" and "+launch) })
			got := strings.Join(slices.Concat(rec.logs, rec.errs, rec.fatals), failed)
			if strings.Contains(got, form) || strings.Count(got, "shows REDACTED and REDACTED") != 1 || strings.Contains(got, failed) {
				t.Errorf("%s, page dead %v: token kept %v, %d messages, want it blanked in one", name, dead, strings.Contains(got, form), len(rec.logs)+len(rec.errs)+len(rec.fatals))
			}
			if want := !strings.HasPrefix(name, "Log"); rec.Failed() != want {
				t.Errorf("%s, page dead %v: failed %v, want %v", name, dead, rec.Failed(), want)
			}
			if n := p.evals.Load(); n != 0 {
				t.Errorf("%s asked the page %d questions, want none", name, n)
			}
		}
	}
}

// TestStartKnowsItsLaunchToken: the token is blanked wherever it stands from the
// moment Start returns, before anything else has read the terminal.
func TestStartKnowsItsLaunchToken(t *testing.T) {
	in := Start(t, Options{Binary: overStubs(t, &fakePage{resets: "[]"})})
	_, value, _ := strings.Cut(in.SignIn, "?token=")
	if value == "" || in.known.redact("bare "+value) != "bare REDACTED" {
		t.Errorf("a %d-character launch token is not known when Start returns", len(value))
	}
}

// TestRedactFindsAFormTokenInEveryQuoting: the header stands as JSON in an
// attribute, whose quotes the template and Chrome escape differently, and in a
// console message plain or escaped again; the value alone is known afterwards.
// The value that is not hex is blanked only through its name, then as learned:
// the shape rule would hide a quoting the kit fails to read.
func TestRedactFindsAFormTokenInEveryQuoting(t *testing.T) {
	for _, form := range []string{strings.Repeat("f0f1e2d3", 8), "synthetic-form_token-that-is-not-hex"} {
		for _, s := range []string{
			`hx-headers="{&quot;X-DSH-Token&quot;:&quot;` + form + `&quot;}"`,
			`hx-headers="{&#34;X-DSH-Token&#34;:&#34;` + form + `&#34;}"`,
			`{"If-Match":"3","X-DSH-Token":"` + form + `"}`,
			`"{\"X-DSH-Token\": \"` + form + `\"}"`,
			`x-dsh-token: ` + form,
			`headers.set('X-DSH-Token', '` + form + `')`,
			`<input name="_token" type="hidden" value="` + form + `">`,
			"name=\"_token\"\r\n\r\n" + form + "\r\n",
			`_token=` + form + `&a=1`,
		} {
			k := new(secrets)
			if got, want := k.redact(s), strings.ReplaceAll(s, form, redacted); got != want {
				t.Errorf("redact(%q) = %q, want only the token blanked", strings.ReplaceAll(s, form, "FORM"), strings.ReplaceAll(got, form, "FORM"))
			}
			if got := k.redact("bare " + form); got != "bare REDACTED" {
				t.Errorf("after %q the bare token was kept", strings.ReplaceAll(s, form, "FORM"))
			}
		}
	}
	if in := `<b data-token="x">token</b> X-DSH-Token`; new(secrets).redact(in) != in {
		t.Errorf("redact changed %q, which names no credential", in)
	}
}

// TestStubTreeAndHomeGoAfterAFailedRun is TC-15s's cleanup and timeout case
// (DH-T-WEBAPP-12): whether dsh never prints its link within LinkTimeout or the
// run fails on a tripwire, once the test ends the temp home is removed and no
// process of dsh's tree, down to a child dsh started, is left running.
func TestStubTreeAndHomeGoAfterAFailedRun(t *testing.T) {
	for _, c := range []struct {
		name, env, want string
	}{
		{"startup timeout", "DSH_STUBDSH_SILENT=1", "printed no launch link"},
		{"tripwire failure", "DSH_STUBDSH_PLAY=1", "tripwire UnusedRecordings"},
	} {
		t.Run(c.name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "report")
			errReported := errors.New("the stub dsh reported its tree and printed no link")
			waits := make(chan context.Context, 1)
			if c.name == "startup timeout" {
				// A handshake: the wait for the link ends once the stub has
				// started its child and written its report, never on a clock the
				// stub's start (slow under a lane's load) can outrun.
				// LinkTimeout's default only bounds a stub that never reports,
				// and that ending fails the case below, apart from its checks.
				old := linkWait
				linkWait = func() (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithTimeout(context.Background(), LinkTimeout)
					reported, done := context.WithCancelCause(ctx)
					go func() {
						if procwait.Poll(ctx, func() bool { return reportWritten(report) }) == nil {
							done(errReported)
						}
					}()
					waits <- reported
					return reported, func() { done(context.Canceled); cancel() }
				}
				t.Cleanup(func() { linkWait = old })
			}
			var rec *recordingTB
			t.Run("run", func(t *testing.T) {
				stub := overStubs(t, &fakePage{resets: "[]"})
				rec = &recordingTB{TB: t}
				rec.run(func(tb testing.TB) {
					Start(tb, Options{Binary: stub, Replay: recording(t, 2), Env: []string{c.env, "DSH_STUBDSH_REPORT=" + report}}).Stop()
				})
			})
			if c.name == "startup timeout" {
				select {
				case waited := <-waits:
					if cause := context.Cause(waited); !errors.Is(cause, errReported) {
						t.Fatalf("the wait for the link ended on %v, not on the stub's report: the stub dsh wrote no report within LinkTimeout (%v)", cause, LinkTimeout)
					}
				default:
					t.Fatal("Start never waited for the launch link")
				}
			}
			if got := strings.Join(append(rec.fatals, rec.errs...), "\n"); !strings.Contains(got, c.want) {
				t.Fatalf("failures %q, want one naming %q", got, c.want)
			}
			b, err := os.ReadFile(report)
			if err != nil {
				t.Fatalf("the stub dsh reported no tree: %v", err)
			}
			home, pidText, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
			pid, err := strconv.Atoi(pidText)
			if err != nil || home == "" {
				t.Fatalf("report %q", b)
			}
			if _, err := os.Stat(home); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the temp home %s outlived the test: %v", home, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if procwait.Poll(ctx, func() bool { return subprocesstest.Exited(pid) }) != nil {
				t.Errorf("dsh's child %d still runs after the test", pid)
			}
		})
	}
}

// reportWritten reports whether the stub dsh's report at path holds both its
// lines: os.WriteFile creates the file before it writes it.
func reportWritten(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Count(string(b), "\n") >= 2
}

// TestStartFailsAndNeverSkipsOnTheStubBrowser: Start over the stub browser,
// which exits instead of starting headless, fails with browser/unavailable and
// never skips (M3-C-15), before it starts dsh. The stub records its headless
// start just before it exits. A loaded machine can reach the start timeout before
// the stub runs (the first launch of a fresh build is the slowest); such a run
// proves nothing about a browser that exits, so it is made again, at most three
// times in all.
func TestStartFailsAndNeverSkipsOnTheStubBrowser(t *testing.T) {
	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(browser.MinMajor)+".0.0.0")
	stub := dshbin.Program(t, "./internal/testkit/browser/testdata/stubbrowser")
	dir := t.TempDir()
	for run := 1; ; run++ {
		record := filepath.Join(dir, strconv.Itoa(run))
		t.Setenv("DSH_STUBBROWSER_PIDS", record)
		rec := &recordingTB{TB: t}
		deadline := time.Now().Add(browser.StartTimeout)
		if rec.run(func(tb testing.TB) {
			Start(tb, Options{Binary: "no-dsh-is-started", Browser: stub})
		}) {
			t.Fatal("Start returned over a browser that does not start")
		}
		st, err := os.Stat(record)
		ran := err == nil && st.ModTime().Before(deadline)
		if len(rec.skips) == 0 && len(rec.fatals) == 1 {
			if ran && strings.Contains(rec.fatals[0], string(browser.ReasonUnavailable)) {
				return
			}
			if !ran && run < 3 && strings.Contains(rec.fatals[0], string(browser.ReasonStartTimeout)) {
				t.Logf("run %d: the stub had not run by the start timeout", run)
				continue
			}
		}
		t.Fatalf("run %d: skips %q, fatals %q, the stub ran in time: %v (%v); want one Fatal naming %s from a stub that ran", run, rec.skips, rec.fatals, ran, err, browser.ReasonUnavailable)
	}
}
