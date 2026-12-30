package remote_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// outer is the error's own reason: the outermost herr code.
func outer(err error) herr.Reason {
	var e *herr.Error
	if !errors.As(err, &e) {
		return ""
	}
	return herr.Reason(e.Reason())
}

func shared(endpoint string, enabled bool) sharing.Config {
	return sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.SpeechAudio: {Enabled: enabled, Endpoint: endpoint}}}
}

// selected is a registry with the remote provider over gate registered and selected.
func selected(t *testing.T, ep *speechstub.Endpoint, gate *sharing.Gate, cfg remote.Config) (*core.Registry, *remote.Provider) {
	t.Helper()
	if cfg.URL == "" {
		cfg.URL = ep.URL()
	}
	p, err := remote.New(remote.Options{Config: cfg, Gate: gate, Egress: egress.New(egress.Config{}),
		Credential: func(_ context.Context, ref string) (string, error) {
			if gate.Live() == 0 {
				t.Error("the credential was read without a permit")
			}
			return "token-for-" + ref, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := core.New(core.Config{DefaultProvider: remote.DefaultID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	return reg, p
}

// Scenario: Remote provider is a sender.
func TestRemoteProviderIsASender(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    sharing.Config
		lookup func(string) (string, bool)
		cause  herr.Reason
	}{
		"speech-audio disabled": {cfg: shared("", false), cause: sharing.ReasonDisabled},
		"master switch off":     {cfg: sharing.Config{Off: true, Kinds: shared("", true).Kinds}, cause: sharing.ReasonOff},
		"switch off by env": {cfg: shared("", true), cause: sharing.ReasonOff,
			lookup: func(n string) (string, bool) { return "1", n == sharing.EnvOff }},
	} {
		t.Run(name, func(t *testing.T) {
			ep := speechstub.NewEndpoint(t)
			s := tc.cfg.Kinds[sharing.SpeechAudio]
			s.Endpoint = ep.Origin()
			tc.cfg.Kinds[sharing.SpeechAudio] = s
			gate := sharing.New(tc.cfg, tc.lookup)
			reg, p := selected(t, ep, gate, remote.Config{Credential: "speech"})
			if st := p.Status(); st.State != speech.StateUnavailable || !strings.Contains(st.Reason, string(tc.cause)) {
				t.Errorf("Status = %+v", st)
			}
			_, err := reg.Transcribe(context.Background(), speech.Request{WAV: wave.Silence(time.Second)})
			if got := outer(err); got != speech.ReasonSharingOff {
				t.Fatalf("Reason() = %q (%v), want speech/sharing-off", got, err)
			}
			if !herr.Has(err, tc.cause) || herr.Kind(err) != tc.cause {
				t.Errorf("the gate's %s is not kept as the cause: %v", tc.cause, err)
			}
			if n := len(ep.Requests()); n != 0 {
				t.Errorf("the endpoint received %d requests", n)
			}
			if n := gate.Live(); n != 0 {
				t.Errorf("the gate holds %d permits", n)
			}
		})
	}
}

func TestRemoteTranscribesWhileShared(t *testing.T) {
	ep := speechstub.NewEndpoint(t)
	gate := sharing.New(shared(ep.Origin(), true), nil)
	reg, p := selected(t, ep, gate, remote.Config{Model: "whisper-1", Credential: "speech", Languages: []string{"auto", "en"}})
	if st := p.Status(); st.State != speech.StateReady {
		t.Fatalf("Status = %+v", st)
	}
	if i := p.Info(); i.Location != speech.Cloud || i.Endpoint != ep.Origin() {
		t.Errorf("Info = %+v", i)
	}
	wav := wave.Silence(time.Second)
	got, err := reg.Transcribe(context.Background(), speech.Request{WAV: wav, Language: "en"})
	if err != nil || got.Text != speechstub.Text {
		t.Fatalf("Transcribe = %+v, %v", got, err)
	}
	reqs := ep.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %+v", reqs)
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.Audio != len(wav) || r.Fields["model"] != "whisper-1" || r.Fields["language"] != "en" ||
		r.Authorization != "Bearer token-for-speech" || !strings.HasPrefix(r.ContentType, "multipart/form-data") {
		t.Errorf("request = %+v", r)
	}
	if n := gate.Live(); n != 0 {
		t.Errorf("the permit was kept: %d live", n)
	}

	// auto sends no language field.
	if _, err := reg.Transcribe(context.Background(), speech.Request{WAV: wav}); err != nil {
		t.Fatal(err)
	}
	if _, ok := ep.Requests()[1].Fields["language"]; ok {
		t.Error("auto sent a language")
	}

	ep.Answer(http.StatusInternalServerError, "boom")
	if _, err := reg.Transcribe(context.Background(), speech.Request{WAV: wav}); outer(err) != speech.ReasonFailed {
		t.Errorf("a 500 answer: %v", err)
	}
	ep.Answer(http.StatusOK, "   ")
	if _, err := reg.Transcribe(context.Background(), speech.Request{WAV: wav}); outer(err) != speech.ReasonFailed {
		t.Errorf("a blank answer: %v", err)
	}
}

// An endpoint that sends its headers and part of the answer, then stalls, is
// speech/timeout when the provider's deadline passes, as a stall before the
// headers is; the permit is released.
func TestRemoteBodyStallIsATimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"text": "hel`))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	gate := sharing.New(shared(srv.URL, true), nil)
	p, err := remote.New(remote.Options{Config: remote.Config{URL: srv.URL, Timeout: 500 * time.Millisecond}, Gate: gate, Egress: egress.New(egress.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Transcribe(context.Background(), wave.Silence(time.Second), speech.AutoLanguage)
	if outer(err) != speech.ReasonTimeout {
		t.Fatalf("a stalled body: %v, want speech/timeout", err)
	}
	if n := gate.Live(); n != 0 {
		t.Errorf("the permit was kept: %d live", n)
	}
}

// silent is an endpoint that reads a request, says so on the channel and answers
// nothing until the caller hangs up or the test ends.
func silent(t *testing.T) (origin string, arrived <-chan struct{}) {
	t.Helper()
	got := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		select {
		case got <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

// A call cut while its request runs says what cut it. The caller's cancellation
// also releases the permit, and is not reported as sharing turned off.
func TestRemoteCutInFlightSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		cut   func(cancel func(), g *sharing.Gate, p *remote.Provider)
		want  herr.Reason
		cause error
	}{
		"the caller cancels": {func(cancel func(), _ *sharing.Gate, _ *remote.Provider) { cancel() }, speech.ReasonFailed, context.Canceled},
		"sharing turned off": {func(_ func(), g *sharing.Gate, _ *remote.Provider) { g.Configure(sharing.Config{Off: true}) }, speech.ReasonSharingOff, nil},
		"unloaded":           {func(_ func(), _ *sharing.Gate, p *remote.Provider) { p.Close() }, speech.ReasonUnavailable, nil},
	} {
		t.Run(name, func(t *testing.T) {
			origin, arrived := silent(t)
			gate := sharing.New(shared(origin, true), nil)
			p, err := remote.New(remote.Options{Config: remote.Config{URL: origin, Timeout: 20 * time.Second}, Gate: gate, Egress: egress.New(egress.Config{})})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done, finished := make(chan error, 1), make(chan struct{})
			t.Cleanup(func() { cancel(); <-finished })
			go func() {
				defer close(finished)
				_, err := p.Transcribe(ctx, wave.Silence(time.Second), speech.AutoLanguage)
				done <- err
			}()
			select {
			case <-arrived:
			case err := <-done:
				t.Fatalf("the call ended before it was cut: %v", err)
			}
			tc.cut(cancel, gate, p)
			err = <-done
			if outer(err) != tc.want || tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("Transcribe: %v, want %s over %v", err, tc.want, tc.cause)
			}
			if n := gate.Live(); n != 0 {
				t.Errorf("the permit was kept: %d live", n)
			}
		})
	}
}

// Close returns only once a running call has ended, and none is admitted after.
func TestCloseWaitsForTheRunningCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const origin = "https://speech.example"
		cut, release := false, make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		p, err := remote.New(remote.Options{Config: remote.Config{URL: origin, Credential: "speech"}, Gate: sharing.New(shared(origin, true), nil), Egress: egress.New(egress.Config{}),
			Credential: func(ctx context.Context, _ string) (string, error) {
				<-ctx.Done()
				cut = true
				<-release
				return "", ctx.Err()
			}})
		if err != nil {
			t.Fatal(err)
		}
		done, closed := make(chan error, 1), false
		transcribe := func() error {
			_, err := p.Transcribe(t.Context(), wave.Silence(time.Second), speech.AutoLanguage)
			return err
		}
		var running sync.WaitGroup
		t.Cleanup(func() { letGo(); p.Close(); running.Wait() })
		running.Go(func() { done <- transcribe() })
		synctest.Wait()
		running.Go(func() { p.Close(); closed = true })
		synctest.Wait()
		if !cut || closed {
			t.Errorf("while the call runs: cancelled %v, Close returned %v; want true, false", cut, closed)
		}
		letGo()
		synctest.Wait()
		if !closed {
			t.Error("Close did not return after the call ended")
		}
		for name, err := range map[string]error{"cut by Close": <-done, "after Close": transcribe()} {
			if outer(err) != speech.ReasonUnavailable {
				t.Errorf("a call %s: %v, want speech/unavailable", name, err)
			}
		}
	})
}

// A call whose caller has already gone is a cancelled call, though the gate
// refuses it a permit, and nothing is sent.
func TestRemoteCancelledBeforeItsPermit(t *testing.T) {
	ep := speechstub.NewEndpoint(t)
	_, p := selected(t, ep, sharing.New(shared(ep.Origin(), true), nil), remote.Config{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Transcribe(ctx, wave.Silence(time.Second), speech.AutoLanguage); outer(err) != speech.ReasonFailed || !errors.Is(err, context.Canceled) {
		t.Errorf("Transcribe: %v, want speech/failed over a cancellation", err)
	}
	if n := len(ep.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

func TestRemoteRefusesAnotherEndpoint(t *testing.T) {
	ep, other := speechstub.NewEndpoint(t), speechstub.NewEndpoint(t)
	gate := sharing.New(shared(other.Origin(), true), nil)
	reg, _ := selected(t, ep, gate, remote.Config{})
	_, err := reg.Transcribe(context.Background(), speech.Request{WAV: wave.Silence(time.Second)})
	if outer(err) != speech.ReasonSharingOff || !egress.IsNotPermitted(err) {
		t.Fatalf("a URL outside the shared endpoint: %v", err)
	}
	if n := len(ep.Requests()) + len(other.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

// Scenario: Audio and token never leave in clear text (P-202 (11)).
func TestRemoteRefusesClearText(t *testing.T) {
	const ref = "secret:speech-key"
	for u, ok := range map[string]bool{
		"http://speech.example/v1":    false,
		"http://192.0.2.10/v1":        false,
		"http://localhost.example/v1": false,
		"http://127.0.0.1:8080/v1":    true,
		"http://[::1]:8080/v1":        true,
		"http://localhost:8080/v1":    true,
		"https://speech.example/v1":   true,
	} {
		_, err := remote.Config{URL: u, Credential: ref}.WithDefaults()
		if (err == nil) != ok {
			t.Errorf("url %q: %v, want accepted = %v", u, err, ok)
		}
		if err != nil && (strings.Contains(err.Error(), ref) || strings.Contains(err.Error(), u)) {
			t.Errorf("url %q: the error repeats the configuration: %v", u, err)
		}
	}
}

// guards is an egress service that records the guard of each client it is asked for.
type guards struct {
	*egress.Service
	asked []egress.Guard
}

func (g *guards) Client(kind string, p egress.Permit, o egress.Options) (*http.Client, error) {
	g.asked = append(g.asked, o.Guard)
	return g.Service.Client(kind, p, o)
}

// The name localhost is accepted for http, but its address is the resolver's
// answer: the client a call uses dials loopback addresses only, so an answer
// naming another machine gets neither the audio nor the token (P-202 (11)). An
// https endpoint may be anywhere.
func TestRemoteClearTextDialsLoopbackOnly(t *testing.T) {
	ep := speechstub.NewEndpoint(t)
	called := func(endpoint, origin string) egress.Guard {
		t.Helper()
		g := &guards{Service: egress.New(egress.Config{Observe: func(r *http.Request) error {
			if r.URL.Scheme == "https" {
				return errors.New("not sent by this test")
			}
			return nil
		}})}
		p, err := remote.New(remote.Options{Config: remote.Config{URL: endpoint}, Gate: sharing.New(shared(origin, true), nil), Egress: g})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Transcribe(context.Background(), wave.Silence(time.Second), speech.AutoLanguage); (err == nil) != (endpoint == ep.URL()) {
			t.Fatalf("a call to %s: %v", endpoint, err)
		}
		if len(g.asked) != 1 {
			t.Fatalf("a call to %s asked for %d clients, want 1", endpoint, len(g.asked))
		}
		return g.asked[0]
	}
	guard := called(ep.URL(), ep.Origin())
	if guard == nil {
		t.Fatal("an http client has no guard on the address it dials")
	}
	for addr, ok := range map[string]bool{
		"127.0.0.1:80": true, "127.0.0.2:80": true, "[::1]:80": true, "[::ffff:127.0.0.1]:80": true,
		"192.0.2.10:80": false, "10.0.0.1:80": false, "169.254.169.254:80": false, "0.0.0.0:80": false, "[2001:db8::1]:80": false,
	} {
		if err := guard(netip.MustParseAddrPort(addr)); (err == nil) != ok || err != nil && !egress.IsNotPermitted(err) {
			t.Errorf("dialling %s: %v, want allowed = %v", addr, err, ok)
		}
	}
	if called("https://speech.example/v1", "https://speech.example") != nil {
		t.Error("an https client is limited to loopback addresses")
	}
}

// An error of a call that reached the network, the endpoint or the secret store
// names neither the configured URL, the reference nor the token (P-202 (10) (3)).
func TestRemoteErrorsRepeatNothingConfigured(t *testing.T) {
	const ref, token, query = "secret://speech/key", "token-7f3a", "key=in-the-query"
	gone := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gone.Close)
	gone.Close()
	denies := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, r.Header.Get("Authorization")+r.URL.String(), http.StatusUnauthorized)
	}))
	t.Cleanup(denies.Close)
	for name, tc := range map[string]struct {
		url    string
		lookup error
		want   herr.Reason
		cause  herr.Reason
	}{
		"endpoint gone":       {url: gone.URL, want: speech.ReasonFailed},
		"endpoint refuses":    {url: denies.URL, want: speech.ReasonFailed},
		"secret not set":      {url: denies.URL, lookup: herr.New(secret.ReasonNotConfigured, ref+" is not configured"), want: speech.ReasonUnavailable, cause: secret.ReasonNotConfigured},
		"secret not readable": {url: denies.URL, lookup: errors.New("open " + ref), want: speech.ReasonUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			gate := sharing.New(shared(tc.url, true), nil)
			p, err := remote.New(remote.Options{Config: remote.Config{URL: tc.url + "/v1?" + query, Credential: ref}, Gate: gate, Egress: egress.New(egress.Config{}),
				Credential: func(context.Context, string) (string, error) { return token, tc.lookup }})
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Transcribe(t.Context(), wave.Silence(time.Second), speech.AutoLanguage)
			if outer(err) != tc.want || tc.cause != "" && !herr.Has(err, tc.cause) {
				t.Fatalf("Transcribe: %v, want %s over %q", err, tc.want, tc.cause)
			}
			for _, private := range []string{tc.url, ref, token, query} {
				if strings.Contains(err.Error(), private) {
					t.Errorf("the error repeats %q: %v", private, err)
				}
			}
			if n := gate.Live(); n != 0 {
				t.Errorf("the permit was kept: %d live", n)
			}
		})
	}
}

// broken is an endpoint that answers each request with the bytes answer gives for
// it, then ends the connection.
func broken(t *testing.T, answer func(*http.Request) string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if r, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
				io.Copy(io.Discard, r.Body)
				io.WriteString(c, answer(r))
			}
			c.Close()
		}
	}()
	return "http://" + ln.Addr().String()
}

// An answer net/http cannot parse is quoted in net/http's error. The provider's
// error, which reaches the log, repeats neither the transcript nor the token such
// an answer holds (P-202 (10) (3), (6)), and no connection is kept on which
// net/http would log what the endpoint sends later.
func TestRemoteErrorsRepeatNothingAnswered(t *testing.T) {
	const token, text = "token-7f3a", "meet me at noon"
	for name, answer := range map[string]string{
		"no blank line":     "HTTP/1.1 200 OK\r\n{\"text\": \"%[1]s\"}\r\n\r\n",
		"token echoed":      "HTTP/1.1 200 OK\r\n%[2]s\r\n\r\n",
		"status line":       "%[1]s %[2]s\r\n\r\n",
		"status code":       "HTTP/1.1 %[1]s\r\n\r\n",
		"content length":    "HTTP/1.1 200 OK\r\nContent-Length: %[1]s\r\n\r\n",
		"transfer encoding": "HTTP/1.1 200 OK\r\nTransfer-Encoding: %[2]s\r\n\r\n",
		"chunk size":        "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n%[1]s\r\n",
		"cut off":           "HTTP/1.1 200 OK\r\nContent-Length: 99\r\n\r\n{\"text\": \"%[1]s\"}",
		"not JSON":          "HTTP/1.1 200 OK\r\n\r\n%[1]s %[2]s",
	} {
		t.Run(name, func(t *testing.T) {
			var arrived, kept atomic.Bool
			endpoint := broken(t, func(r *http.Request) string {
				arrived.Store(true)
				if !r.Close {
					kept.Store(true)
				}
				return fmt.Sprintf(answer+"%[3]s", text, r.Header.Get("Authorization"), "")
			})
			gate := sharing.New(shared(endpoint, true), nil)
			p, err := remote.New(remote.Options{Config: remote.Config{URL: endpoint, Credential: "secret://speech/key"}, Gate: gate, Egress: egress.New(egress.Config{}),
				Credential: func(context.Context, string) (string, error) { return token, nil }})
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Transcribe(t.Context(), wave.Silence(time.Second), speech.AutoLanguage)
			if outer(err) != speech.ReasonFailed {
				t.Fatalf("Transcribe: %v, want speech/failed", err)
			}
			for _, private := range []string{token, "meet", "noon"} {
				if strings.Contains(err.Error(), private) {
					t.Errorf("the error repeats %q: %v", private, err)
				}
			}
			if !arrived.Load() || kept.Load() {
				t.Errorf("a request arrived: %v, asking to keep its connection: %v; want one that closes it", arrived.Load(), kept.Load())
			}
			if n := gate.Live(); n != 0 {
				t.Errorf("the permit was kept: %d live", n)
			}
		})
	}
}

func TestRemoteConfig(t *testing.T) {
	for _, u := range []string{"", "ftp://x", "not a url", "https://", "https://:443/v1", "https://user:hunter2@%zz/v1", "https://user:hunter2@speech.example/v1"} {
		if _, err := (remote.Config{URL: u}).WithDefaults(); err == nil || u != "" && strings.Contains(err.Error(), u) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("url %q: %v", u, err)
		}
	}
	c, err := remote.Config{URL: "https://speech.example/v1"}.WithDefaults()
	if err != nil || c.ID != "remote" || c.Timeout != 60*time.Second || len(c.Languages) != 1 {
		t.Errorf("defaults = %+v, %v", c, err)
	}
	if _, err := remote.New(remote.Options{Config: c}); err == nil {
		t.Error("no gate or egress accepted")
	}
	p, err := remote.New(remote.Options{Config: remote.Config{URL: c.URL, Credential: "x"}, Gate: sharing.New(shared("https://speech.example", true), nil), Egress: egress.New(egress.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	if st := p.Status(); st.State != speech.StateUnavailable {
		t.Errorf("a credential with no resolver: Status = %+v", st)
	}
}
