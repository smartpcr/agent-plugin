//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/modelpicker"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// Stage 6.5's e2e suite: the scenarios that run the product here. The browser
// ones serve the composer, the speech route and the dictation control to a real
// Chrome, with the command provider running speechstub, and watch every request
// at the server. The evidence scenarios are in the file next to this one.

const spdName = "browser_use_computer_use_and_voice_speech_transcription_and_dictation"

var (
	spd *mcrSuite

	// The recogniser is built once for the suite.
	spdStub = sync.OnceValue(func() string { return speechstub.Build(spd.t) })
)

type spdState struct {
	s   *mcrSuite
	tb  *pfoTB
	pts *ptsWorld

	wav      []byte
	text     string
	err      error
	provider *command.Provider
	starts   []*spdStarts
	home     string
	record   string

	endpoint *speechstub.Endpoint
	runs     []mcrRun
	refused  map[string]error

	page  *spdPage
	taken composer.Draft
	shell shell.Shell
	dir   string // the checkout the evidence commands run in
	other spdOther

	answer *httptest.ResponseRecorder

	spdEvidence
}

// must stops the step at a failure that leaves nothing to check.
func (s *spdState) must(err error) {
	if err != nil {
		s.tb.Fatal(err)
	}
}

func (s *spdState) need(ok bool, f string, a ...any) {
	if !ok {
		s.tb.Errorf(f, a...)
	}
}

func (s *spdState) mounted(f *cordis.Fiber, err error) {
	s.must(err)
	s.must(f.Wait())
}

// spdOwn is the error's own reason: the outermost herr code.
func spdOwn(err error) herr.Reason {
	var e *herr.Error
	if !errors.As(err, &e) {
		return ""
	}
	return herr.Reason(e.Reason())
}

// ---- The command provider ---------------------------------------------------

type spdRun = func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error)

func spdNeverStarted(err error) (subprocess.Result, error) {
	return subprocess.Result{ExitCode: -1}, err
}

func spdLaunchFailed() error { return herr.New(sandbox.CodeLaunchFailed, "the stage never came up") }

// spdStarts is a provider whose run function is scripted, and what its starts saw.
type spdStarts struct {
	name      string
	p         *command.Provider
	runDir    string
	plans     int
	dirs      []string
	audio     [][]byte
	deadlines []time.Time
	err       error
	want      herr.Reason
	cancel    func()
	closing   sync.WaitGroup
}

func spdPlan() command.Planner {
	return command.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{command.HelperKind}}, nil, command.ConfinementOff)
}

// scripted is a command provider whose i-th start, from 0, is script(i).
func (s *spdState) scripted(name string, timeout time.Duration, script func(i int) spdRun) *spdStarts {
	st, plan := &spdStarts{name: name, runDir: s.tb.TempDir()}, spdPlan()
	var err error
	st.p, err = command.New(command.Options{
		Config: command.Config{Command: spdStub(), Args: []string{command.PlaceholderWAV, command.PlaceholderLanguage}, Timeout: timeout},
		RunDir: st.runDir, Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
		Plan: func(ctx context.Context, argv, roots []string) (sandbox.Launch, error) {
			st.plans++
			return plan(ctx, argv, roots)
		},
		Run: func(ctx context.Context, spec subprocess.Spec, o subprocess.RunOptions) (subprocess.Result, error) {
			for _, old := range st.dirs {
				if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
					s.tb.Errorf("%s: the recording directory %s is still there at the next start: %v", name, old, err)
				}
			}
			b, err := os.ReadFile(spec.Argv[1])
			if err != nil || filepath.Dir(spec.Argv[1]) != spec.Dir {
				s.tb.Errorf("%s: the recording %s in %s: %v", name, spec.Argv[1], spec.Dir, err)
			}
			at, _ := ctx.Deadline()
			i := len(st.dirs)
			st.dirs, st.audio, st.deadlines = append(st.dirs, spec.Dir), append(st.audio, b), append(st.deadlines, at)
			return script(i)(ctx, spec, o)
		}})
	s.must(err)
	s.tb.Cleanup(func() { st.p.Close() })
	s.starts = append(s.starts, st)
	return st
}

func (s *spdState) runDirsEmpty() {
	for _, st := range s.starts {
		left, err := os.ReadDir(st.runDir)
		s.need(err == nil && len(left) == 0, "%s: the run directory holds %v (%v)", st.name, left, err)
	}
}

func (s *spdState) startedTimes(n int) func() {
	return func() {
		for _, st := range s.starts {
			s.need(len(st.dirs) == n && st.plans == n, "%s: %d starts over %d plans, want %d of each", st.name, len(st.dirs), st.plans, n)
		}
	}
}

func (s *spdState) commandProvider() {
	s.home, s.record = s.tb.TempDir(), filepath.Join(s.tb.TempDir(), "record")
	run := filepath.Join(s.home, "run", "speech")
	s.must(os.MkdirAll(run, 0o700))
	// The recogniser's own home and temp directory are the home that is searched.
	env := append(speechstub.Options{Record: s.record}.Env(), "HOME="+s.home, "USERPROFILE="+s.home, "TMPDIR="+s.home, "TEMP="+s.home, "TMP="+s.home)
	var err error
	s.provider, err = command.New(command.Options{
		Config: command.Config{Command: spdStub(), Args: []string{command.PlaceholderWAV, command.PlaceholderLanguage}},
		RunDir: run, Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: env}), Plan: spdPlan()})
	s.must(err)
	s.tb.Cleanup(func() { s.provider.Close() })
}

func (s *spdState) transcribeOne() {
	s.wav = wave.Silence(time.Second / 4)
	got, err := s.provider.Transcribe(context.Background(), s.wav, speech.AutoLanguage)
	s.text, s.err = got.Text, err
}

func (s *spdState) textReturned() {
	s.need(s.err == nil && s.text == speechstub.Text, "transcribed %q (%v), want %q", s.text, s.err, speechstub.Text)
}

func (s *spdState) nothingKept() {
	// "transcribe <wav> <language> <bytes> <pid>": the recording was in the home.
	rec := speechstub.Records(s.tb, s.record)
	s.need(len(rec) == 1 && strings.Contains(rec[0], s.home) && strings.Contains(rec[0], " "+strconv.Itoa(len(s.wav))+" "),
		"the recogniser recorded %q, want one run over the %d bytes in %s", rec, len(s.wav), s.home)
	s.must(filepath.WalkDir(s.home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			s.tb.Errorf("the home still holds %s", path)
		}
		return err
	}))
}

func (s *spdState) failsOnce() {
	st := s.scripted("one failed start", 0, func(i int) spdRun {
		if i > 0 {
			return subprocess.Run
		}
		return func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return spdNeverStarted(spdLaunchFailed())
		}
	})
	s.provider = st.p
}

func (s *spdState) secondStart() {
	st := s.starts[0]
	if len(st.dirs) != 2 {
		s.tb.Fatalf("%d starts", len(st.dirs))
	}
	// The run function itself fails the step when an earlier directory is left.
	s.need(st.dirs[0] != st.dirs[1] && bytes.Equal(st.audio[0], s.wav) && bytes.Equal(st.audio[1], s.wav),
		"the starts used %q with %d and %d bytes, want two directories with the same %d", st.dirs, len(st.audio[0]), len(st.audio[1]), len(s.wav))
	s.need(!st.deadlines[0].IsZero() && st.deadlines[0].Equal(st.deadlines[1]), "the starts' deadlines are %v, want one", st.deadlines)
}

func (s *spdState) scriptedCases() {
	type start = func(context.Context, *spdStarts) (subprocess.Result, error)
	ran := func(r subprocess.Result) start {
		return func(context.Context, *spdStarts) (subprocess.Result, error) { return r, nil }
	}
	never := func(err error) start {
		return func(context.Context, *spdStarts) (subprocess.Result, error) { return spdNeverStarted(err) }
	}
	for _, c := range []struct {
		name    string
		timeout time.Duration
		want    herr.Reason
		start   start
	}{
		{"a non-zero exit", 0, speech.ReasonFailed, ran(subprocess.Result{Started: true, ExitCode: 3})},
		{"no text", 0, speech.ReasonFailed, ran(subprocess.Result{Started: true})},
		{"sandbox/exec-failed", 0, speech.ReasonFailed, never(herr.New(sandbox.CodeExecFailed, "not a program"))},
		{"survivors", 0, speech.ReasonFailed, never(errors.Join(spdLaunchFailed(), herr.New(subprocess.ReasonSurvivors, "1 process left")))},
		{"the caller cancels", 0, speech.ReasonFailed, func(_ context.Context, st *spdStarts) (subprocess.Result, error) {
			st.cancel()
			return spdNeverStarted(spdLaunchFailed())
		}},
		{"the provider closes", 0, speech.ReasonUnavailable, func(ctx context.Context, st *spdStarts) (subprocess.Result, error) {
			st.closing.Go(func() { st.p.Close() })
			<-ctx.Done()
			return spdNeverStarted(spdLaunchFailed())
		}},
		{"the deadline passes", 3 * time.Second, speech.ReasonTimeout, func(ctx context.Context, _ *spdStarts) (subprocess.Result, error) {
			<-ctx.Done()
			return spdNeverStarted(spdLaunchFailed())
		}},
	} {
		var st *spdStarts
		st = s.scripted(c.name, c.timeout, func(int) spdRun {
			return func(ctx context.Context, _ subprocess.Spec, _ subprocess.RunOptions) (subprocess.Result, error) {
				return c.start(ctx, st)
			}
		})
		st.want = c.want
	}
}

// spdOther is a second registered provider that must never be asked.
type spdOther struct{ asked int }

func (*spdOther) Info() speech.Info {
	return speech.Info{ID: "other", Name: "Other", Location: speech.HostLocal, Languages: []string{speech.AutoLanguage}}
}
func (*spdOther) Status() speech.Status { return speech.Status{State: speech.StateReady} }
func (o *spdOther) Transcribe(context.Context, []byte, string) (speech.Transcript, error) {
	o.asked++
	return speech.Transcript{Text: "the other provider"}, nil
}

func (s *spdState) registry(cfg core.Config, ps ...speech.Provider) *core.Registry {
	reg, err := core.New(cfg, nil)
	s.must(err)
	for _, p := range ps {
		_, err := reg.Register(p)
		s.must(err)
	}
	return reg
}

func (s *spdState) transcribeEach() {
	// Its cause is not the deadline of the provider's own timeout.
	bounded, stop := context.WithTimeoutCause(context.Background(), time.Minute, errors.New("the provider did not end the call"))
	defer stop()
	for _, st := range s.starts {
		var ctx context.Context
		ctx, st.cancel = context.WithCancel(bounded)
		var got speech.Transcript
		got, st.err = s.registry(core.Config{DefaultProvider: command.DefaultID}, st.p, &s.other).Transcribe(ctx, speech.Request{WAV: wave.Silence(time.Second / 4)})
		st.cancel()
		st.closing.Wait()
		s.need(got.Text == "", "%s answered %q", st.name, got.Text)
	}
}

func (s *spdState) casesEnd() {
	for _, st := range s.starts {
		s.need(spdOwn(st.err) == st.want, "%s ended with %q (%v), want %q", st.name, spdOwn(st.err), st.err, st.want)
	}
}

func (s *spdState) noOther() {
	s.need(s.other.asked == 0, "the other provider was asked %d times", s.other.asked)
	s.runDirsEmpty()
}

// ---- speech.transcribe through its route ------------------------------------

type spdOwner struct{}

func (spdOwner) ID() string                  { return "p1" }
func (spdOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (spdOwner) Context() context.Context    { return context.Background() }
func (spdOwner) FormToken() string           { return "form-p1" }

func spdOwnerPeer(*http.Request) (listen.Peer, bool) { return spdOwner{}, true }

type spdAnySession struct{}

func (spdAnySession) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() != access.FromSession {
		return nil, access.ErrNoResolver
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// spdHeard passes a provider through and keeps the error it answered.
type spdHeard struct {
	speech.Provider
	err error
}

func (h *spdHeard) Transcribe(ctx context.Context, wav []byte, lang string) (speech.Transcript, error) {
	t, err := h.Provider.Transcribe(ctx, wav, lang)
	h.err = err
	return t, err
}

func (s *spdState) neverStarts() {
	s.provider = s.scripted("every start fails", 0, func(int) spdRun {
		return func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
			return spdNeverStarted(spdLaunchFailed())
		}
	}).p
}

func (s *spdState) throughTheRoute() {
	h := &spdHeard{Provider: s.provider}
	reg := s.registry(core.Config{DefaultProvider: command.DefaultID}, h)
	root := spdTree(s.tb)
	s.mounted(root.Use(access.Component, cordis.None{}))
	acc, err := access.Key.Get(root)
	s.must(err)
	routes := web.New(web.Config{}, web.Options{Access: acc, Resolver: spdAnySession{}, Peer: spdOwnerPeer})
	_, err = routes.Handle(root, core.Routes(core.RouteDeps{Registry: reg, Log: s.tb.Logf})...)
	s.must(err)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	s.must(mw.WriteField(web.TokenField, spdOwner{}.FormToken()))
	part, err := mw.CreateFormFile(core.AudioPart, "clip.wav")
	s.must(err)
	_, err = part.Write(wave.Silence(time.Second / 4))
	s.must(errors.Join(err, mw.Close()))
	rq := httptest.NewRequest(http.MethodPost, "/sessions/s1/speech?revision=1", &body)
	rq.Header.Set("Content-Type", mw.FormDataContentType())
	rq.Header.Set("Accept", web.MediaProblem+", text/html")
	rq.Header.Set("Sec-Fetch-Site", "same-origin")
	rq.Header.Set("HX-Request", "true")
	s.answer = httptest.NewRecorder()
	routes.ServeHTTP(s.answer, rq)
	s.err = h.err
}

func (s *spdState) unavailable() {
	s.need(spdOwn(s.err) == speech.ReasonUnavailable && herr.Has(s.err, sandbox.CodeLaunchFailed),
		"the provider's error is %q (%v), want speech/unavailable over sandbox/launch-failed", spdOwn(s.err), s.err)
}

func (s *spdState) answer503() {
	var p web.Problem
	err := json.Unmarshal(s.answer.Body.Bytes(), &p)
	after, aerr := strconv.Atoi(s.answer.Header().Get("Retry-After"))
	s.need(s.answer.Code == http.StatusServiceUnavailable && err == nil && p.Reason == string(speech.ReasonUnavailable) && aerr == nil && after > 0,
		"the route answered %d, Retry-After %q: %s", s.answer.Code, s.answer.Header().Get("Retry-After"), s.answer.Body)
}

// ---- The remote provider ----------------------------------------------------

func (s *spdState) remoteSelected() { s.endpoint = speechstub.NewEndpoint(s.tb) }

// request transcribes one recording with the remote provider selected, under a
// gate with the master switch off or on and speech-audio shared or not.
func (s *spdState) request(off, enabled bool) (speech.Transcript, error) {
	gate := sharing.New(sharing.Config{Off: off, Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SpeechAudio: {Enabled: enabled, Endpoint: s.endpoint.Origin()}}}, nil)
	p, err := remote.New(remote.Options{Config: remote.Config{URL: s.endpoint.URL(), Credential: "speech"}, Gate: gate, Egress: egress.New(egress.Config{}),
		Credential: func(_ context.Context, ref string) (string, error) {
			s.need(gate.Live() > 0, "the credential was read without a permit")
			return "token-for-" + ref, nil
		}})
	s.must(err)
	t, err := s.registry(core.Config{DefaultProvider: remote.DefaultID}, p).Transcribe(context.Background(), speech.Request{WAV: wave.Silence(time.Second)})
	s.need(gate.Live() == 0, "the gate still holds %d permits", gate.Live())
	return t, err
}

// refusal asks with speech-audio disabled, or with it shared and the master switch off.
func (s *spdState) refusal(off bool) func() {
	return func() { _, s.err = s.request(off, off) }
}

func (s *spdState) refusedBy(cause herr.Reason) func() {
	return func() {
		s.need(spdOwn(s.err) == speech.ReasonSharingOff && herr.Has(s.err, cause) && herr.Kind(s.err) == cause,
			"the error is %q over %q (%v), want speech/sharing-off over %q", spdOwn(s.err), herr.Kind(s.err), s.err, cause)
		s.need(len(s.endpoint.Requests()) == 0, "the endpoint recorded %+v", s.endpoint.Requests())
	}
}

func (s *spdState) sharedReaches() {
	got, err := s.request(false, true)
	s.need(err == nil && got.Text == speechstub.Text && len(s.endpoint.Requests()) == 1,
		"shared, the request gave %q (%v) and %d requests at the endpoint", got.Text, err, len(s.endpoint.Requests()))
}

func (s *spdState) speechReasons() {
	src, err := os.ReadFile(filepath.Join(s.s.root, "src", "harness", "internal", "x", "speech", "speech.go"))
	s.must(err)
	var declared []herr.Reason
	for _, m := range regexp.MustCompile(`(?m)^\s*Reason\w+\s+.*"(speech/[a-z-]+)"`).FindAllStringSubmatch(string(src), -1) {
		declared = append(declared, herr.Reason(m[1]))
	}
	listed := slices.Clone(speech.Reasons)
	slices.Sort(declared)
	slices.Sort(listed)
	s.need(slices.Equal(declared, listed) && slices.Contains(listed, "speech/sharing-off"), "speech.go declares %q, speech.Reasons lists %q", declared, listed)
}

func (s *spdState) everyKnown() {
	s.must(ptsZero(s.runs...))
	for _, r := range speech.Reasons {
		s.need(output.Known(r), "%s has no exit status", r)
	}
}

func (s *spdState) bareDenied() {
	got := output.Status(herr.New("speech/sharing-off", "off"))
	s.need(got == output.Denied, "a bare speech/sharing-off is %d, want %d", got, output.Denied)
}

func (s *spdState) wrappedDenied() {
	s.remoteSelected()
	for off, cause := range map[bool]herr.Reason{false: sharing.ReasonDisabled, true: sharing.ReasonOff} {
		s.refusal(off)()
		s.refusedBy(cause)()
		got, want := output.Status(s.err), output.Status(herr.New(cause, "the gate"))
		s.need(got == want && got == output.Denied, "the refusal over %s is %d, its cause %d, want Denied (%d)", cause, got, want, output.Denied)
	}
}

const spdReference = "speech-credential-reference"

func (s *spdState) sixURLs() {
	s.refused = map[string]error{}
	for _, u := range []string{"http://speech.example/v1", "http://192.0.2.10/v1", "http://127.0.0.1:8080/v1", "http://[::1]:8080/v1", "http://localhost:8080/v1", "https://speech.example/v1"} {
		_, err := remote.Config{URL: u, Credential: spdReference}.WithDefaults()
		s.refused[u] = err
	}
}

func (s *spdState) clearRefused(urls ...string) func() {
	return func() {
		for _, u := range urls {
			err := s.refused[u]
			s.need(err != nil && !strings.Contains(err.Error(), spdReference), "%s: %v, want a refusal without the credential reference", u, err)
		}
	}
}

func (s *spdState) accepted(urls ...string) func() {
	return func() {
		for _, u := range urls {
			err, tried := s.refused[u]
			s.need(tried && err == nil, "%s was refused or not tried: %v", u, err)
		}
	}
}

// ---- Named commands, the composer seat and the probe clip -------------------

// commandIn runs line in the checkout that *dir names.
func (s *spdState) commandIn(dir *string, line string) func() {
	return func() {
		r, err := s.pts.run(*dir, line, "")
		s.must(err)
		s.runs = append(s.runs, r)
	}
}

func (s *spdState) goldensCommitted() {
	s.must(ptsZero(s.runs...))
	const dir = "src/harness/internal/ui/composer/testdata"
	var names []string
	for _, n := range []string{"idle-en", "idle-zh", "running-en", "running-zh"} {
		names = append(names, dir+"/"+n+".golden")
	}
	listed, err := s.s.git("ls-files", "--", dir+"/*.golden")
	s.must(err)
	s.need(slices.Equal(strings.Fields(listed), names), "the committed goldens are %q", listed)
	// Neither this run nor the stage's own change rewrote them.
	_, err = s.s.git(append([]string{"diff", "--exit-code", "HEAD", "--"}, names...)...)
	s.must(err)
	_, err = s.s.git(append([]string{"diff", "--exit-code", spdSquash + "^", spdSquash, "--"}, names...)...)
	s.must(err)
}

func (s *spdState) picker() shell.Contribution {
	cat, err := llm.NewCatalogue("m1", llm.Entry{ID: "m1", Route: "r", Model: "m1", Wire: llm.WireAnthropic, DisplayName: "Model One", ContextWindow: 1000})
	s.must(err)
	return composer.PickerSeat(modelpicker.Deps{Catalogue: func() (*llm.Catalogue, bool) { return cat, true }})
}

func (s *spdState) declaredSeat() {
	s.shell = shell.New()
	s.mounted(spdTree(s.tb).Apply("composer", func(ctx *cordis.Context) error {
		return errors.Join(composer.DeclareControls(ctx, s.shell), s.shell.Contribute(ctx, s.picker()))
	}))
}

func (s *spdState) controlsListed() {
	rs := s.shell.Regions()
	i := slices.IndexFunc(rs, func(r shell.Declared) bool { return r.Name == "composer.controls" })
	s.need(i >= 0 && rs[i].Kind == shell.List, "the shell's regions are %+v", rs)
	h := composer.RegionOf(s.shell)(context.Background(), ui.Req{Lang: "en"}, "s1", "tok").String()
	s.need(strings.Count(h, `id="model-picker"`) == 1 && !strings.Contains(h, "<dsh-voice"), "composer.controls draws %s", h)
}

func (s *spdState) clipRunsPass() {
	s.must(osgPasses(s.runs[0], 1, "TestXCUA4ProbeClip"))
	s.must(ptsZero(s.runs[1]))
	for _, l := range ptsLines(s.runs[1]) {
		s.need(!strings.HasPrefix(l, "Test"), "the untagged scenarios list %s", l)
	}
}

// committed is a file of the probe clip's directory as HEAD holds it.
func (s *spdState) committed(name string) []byte {
	out, err := exec.Command("git", "-C", s.s.root, "show", "HEAD:src/harness/internal/testkit/scenarios/testdata/xcua4/"+name).Output()
	s.must(err)
	return out
}

func (s *spdState) clipFormat() { s.must(spdClipHolds(s.committed("probe.wav"))) }

// spdClipHolds: b is RIFF WAVE, PCM, 16 000 Hz, 1 channel, 16 bits, with sound and at most 2 s.
func spdClipHolds(b []byte) error {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return errors.New("the clip is not RIFF WAVE")
	}
	le, format, data := binary.LittleEndian, "", 0
	for o := 12; o+8 <= len(b); {
		n, body := int(le.Uint32(b[o+4:])), o+8
		if n > len(b)-body {
			return fmt.Errorf("the chunk %q runs past the file", b[o:o+4])
		}
		switch id := string(b[o : o+4]); {
		case id == "fmt " && n >= 16:
			format = fmt.Sprint(le.Uint16(b[body:]), " ", le.Uint16(b[body+2:]), " ", le.Uint32(b[body+4:]), " ", le.Uint16(b[body+14:]))
		case id == "data":
			data += n
		}
		o = body + n + n%2
	}
	if format != "1 1 16000 16" || data == 0 || data > 2*16000*2 {
		return fmt.Errorf("the clip is %q with %d bytes of sound, want PCM, 1 channel, 16000 Hz, 16 bits, at most 2 s", format, data)
	}
	return nil
}

func (s *spdState) clipWords() {
	first, _, _ := strings.Cut(string(s.committed("probe.txt")), "\n")
	s.need(strings.TrimSpace(first) == "hello world", "probe.txt starts %q", first)
}

func (s *spdState) clipVariableRetired() {
	// The name is split: this file is a Go file under src/harness too.
	r, err := s.s.run(s.s.root, nil, "git", "grep", "-l", "--untracked", "-F", "-e", "DSH_SCENARIO_"+"XCUA4_CLIP", "--", "src/harness/*.go")
	s.must(err)
	s.need(r.code <= 1, "%s exits %d: %s", r.line, r.code, r.out)
	for _, l := range strings.Fields(r.out) {
		s.need(l == "src/harness/internal/testkit/scenario/xcua4_clip_check_test.go", "%s names the retired clip variable", l)
	}
}

// ---- The suite --------------------------------------------------------------

func InitializeScenario_browser_use_computer_use_and_voice_speech_transcription_and_dictation(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, spd.kw)
	s := &spdState{s: spd, tb: &pfoTB{TB: spd.t}, pts: &ptsWorld{s: spd}, dir: spd.root}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		end := spdQuiet(s.tb.end())
		if end != nil {
			// The trace prints the steps' errors only.
			fmt.Printf("    | clean-up: %v\n", end)
		}
		return c, errors.Join(err, end)
	})
	step := func(text string, fn func()) {
		ctx.Step("^"+regexp.QuoteMeta(text)+"$", func() error { return spdQuiet(s.tb.run(fn)) })
	}

	step("speechstub as command provider and a temp home", s.commandProvider)
	step("one recording is transcribed", s.transcribeOne)
	step("the text is returned", s.textReturned)
	step("the home contains no audio or transcript file afterwards", s.nothingKept)

	step("the remote provider selected and the fake speech endpoint configured as the speech-audio endpoint", s.remoteSelected)
	step("transcription is requested with speech-audio disabled", s.refusal(false))
	step("transcription is requested with the master sharing switch off instead", s.refusal(true))
	for _, r := range []herr.Reason{sharing.ReasonDisabled, sharing.ReasonOff} {
		step(fmt.Sprintf(`the error's own reason is "speech/sharing-off", the gate's "%s" is its cause and the endpoint recorded zero requests`, r), s.refusedBy(r))
	}
	step("with speech-audio shared the same request reaches the endpoint once", s.sharedReaches)

	step(`x/speech declaring "speech/sharing-off" and its other reasons`, s.speechReasons)
	step("it passes and every speech reason is known to the output package", s.everyKnown)
	step(`the status of a bare "speech/sharing-off" error is Denied`, s.bareDenied)
	step("the status of each wrapped refusal of the remote provider equals its gate cause's, Denied", s.wrappedDenied)

	step("Chrome on a session page with the composer island and a draft at revision 4", s.staleDraft)
	step("a recording starts there and the composer's save of the text it was recorded over lands as revision 5 before it is stopped", s.recordedOver)
	step("the recording's transcript arrives tagged revision 4", s.arrivesStale)
	step("the draft on the page and in the store is unchanged at revision 5", s.draftUnchanged)
	step("the text is offered with Insert and Discard, and nothing was sent", s.offeredUnsent)
	step("the page's send button, once pressed, does reach the watched prompt route", s.sendReaches)

	step(`Chrome with the fake media device and x.speech on, and "before after" in the composer`, s.composerWithText)
	step(`the voice control is inside "#composer-controls" after the model picker, and nowhere else`, s.controlPlaced)
	step(`the user puts the caret after "before ", dictates and stops`, s.dictate)
	step("the text appears at the caret", s.atCaret)
	step("one undo removes exactly that text", s.undone)
	step("the send button was not triggered", s.nothingSent)

	step("ui/composer with composer.controls declared and only the model picker contributing", s.declaredSeat)
	step("it exits 0 and the goldens idle-en, idle-zh, running-en and running-zh are the committed ones, byte for byte", s.goldensCommitted)
	step("the shell's regions list composer.controls as List, drawing the model picker alone", s.controlsListed)

	step("Chrome on a session page whose composer island is not loaded, with a draft at revision 3 and x.speech on", s.withoutIsland)
	step("a transcript captured at revision 3 is accepted", s.appended)
	step(`"dsh:insert-text" went unhandled`, s.insertUnhandled)
	step("the stored draft, read back through composer.draft, ends with the text at revision 4", s.storedAtFour)
	step("another tab moves the draft on during the next recording and its transcript is accepted at the stale revision", s.movedMeanwhile)
	step("composer.draft answers 409 and leaves the draft as the other tab saved it", s.conflict)
	step("the fragment shows Insert and Discard, and nothing was sent", s.offeredUnsent)

	step("the checkout", func() {})
	step(`both exit 0, the first prints "--- PASS: TestXCUA4ProbeClip" and no line of the second starts with "Test"`, s.clipRunsPass)
	step("the committed probe.wav is RIFF WAVE, 16 000 Hz, 1 channel, 16 bits and at most 2 s", s.clipFormat)
	step(`the first line of probe.txt is "hello world"`, s.clipWords)
	step("no Go file under src/harness but the check test names the retired clip variable", s.clipVariableRetired)

	step(`the command provider whose first start never starts with "sandbox/launch-failed" and whose second runs speechstub`, s.failsOnce)
	step("the run function and Plan were each called exactly twice", s.startedTimes(2))
	step("the second start had another recording directory with the same bytes, the first one being gone, and the same deadline", s.secondStart)
	step("the run directory is empty", s.runDirsEmpty)

	step(`the command provider whose every start never starts with "sandbox/launch-failed"`, s.neverStarts)
	step("speech.transcribe is called through its route", s.throughTheRoute)
	step("the run function was called exactly twice", s.startedTimes(2))
	step(`the error's own reason is "speech/unavailable" with "sandbox/launch-failed" kept as a cause`, s.unavailable)
	step("the answer is 503 with a Retry-After header", s.answer503)

	step("the command provider scripted for a non-zero exit, no text, sandbox/exec-failed, survivors, a caller that cancels, a provider that closes and a deadline that passes", s.scriptedCases)
	step("each recording is transcribed", s.transcribeEach)
	step("the run function was called exactly once in every case", s.startedTimes(1))
	step(`the deadline case is "speech/timeout", the close case is "speech/unavailable" and every other case is "speech/failed"`, s.casesEnd)
	step("no other provider was asked and every run directory is empty", s.noOther)

	step("remote.Config with a credential", func() {})
	step("WithDefaults runs over the six URLs of P-202 (11)", s.sixURLs)
	step(`"http://speech.example/v1" and "http://192.0.2.10/v1" are refused with an error that does not hold the credential reference`,
		s.clearRefused("http://speech.example/v1", "http://192.0.2.10/v1"))
	step(`"http://127.0.0.1:8080/v1", "http://[::1]:8080/v1", "http://localhost:8080/v1" and "https://speech.example/v1" are accepted`,
		s.accepted("http://127.0.0.1:8080/v1", "http://[::1]:8080/v1", "http://localhost:8080/v1", "https://speech.example/v1"))

	for _, line := range []string{
		"go -C src/harness test ./internal/cli/output -run TestEveryReasonHasAStatus",
		"go -C src/harness test ./internal/ui/composer",
		"go -C src/harness test -count=1 -v -run '^TestXCUA4ProbeClip$' ./internal/testkit/scenario",
		"GOWORK=off go -C src/harness test '-tags=' -list . ./internal/testkit/scenarios/...",
	} {
		step(`"`+line+`" runs`, s.commandIn(&spd.root, line))
	}
	s.evidenceSteps(step)
}

// spdPrinted passes on what the suite and the code under test print, without the
// launch tokens of the hosts they start, and keeps a copy of what it passed on,
// so that this run's own output can be searched (P-275).
var spdPrinted spdTee

type spdTee struct {
	out, err, w *os.File
	done        chan struct{}
	text        bytes.Buffer
}

func (p *spdTee) start() error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	if p.out == nil {
		p.out, p.err = os.Stdout, os.Stderr
	}
	p.w, p.done = w, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		defer r.Close()
		for lines := bufio.NewReader(r); ; {
			line, err := lines.ReadString('\n')
			line = spdRedact(line)
			p.text.WriteString(line)
			_, _ = p.out.WriteString(line)
			if err != nil {
				return
			}
		}
	}(p.done)
	// go test merges the two streams as well. The log package keeps its writer.
	os.Stdout, os.Stderr = w, w
	log.SetOutput(w)
	return nil
}

// stop returns everything printed since the first start.
func (p *spdTee) stop() string {
	os.Stdout, os.Stderr = p.out, p.err
	log.SetOutput(p.err)
	p.w.Close()
	<-p.done
	return p.text.String()
}

func (p *spdTee) sofar() (string, error) {
	text := p.stop()
	return text, p.start()
}

func TestE2E_browser_use_computer_use_and_voice_speech_transcription_and_dictation(t *testing.T) {
	kw, err := mcrKeywords(spdName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	spd = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}, pr: spdPR}
	suite := godog.TestSuite{
		Name:                spdName,
		ScenarioInitializer: InitializeScenario_browser_use_computer_use_and_voice_speech_transcription_and_dictation,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_use_computer_use_and_voice_speech_transcription_and_dictation.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if err := spdPrinted.start(); err != nil {
		t.Fatal(err)
	}
	code := suite.Run()
	printed := spdPrinted.stop()
	tokens, err := spdTokens()
	if err == nil {
		err = spdSilent(printed, tokens)
	}
	if err != nil || !strings.Contains(printed, "Scenario: ") {
		t.Errorf("the check of this run's %d bytes of output for launch tokens: %v", len(printed), err)
	}
	if code != 0 {
		t.Fatal("the speech transcription and dictation scenarios failed")
	}
}
