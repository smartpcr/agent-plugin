package profile_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect/profile"
)

func local() bool  { return true }
func remote() bool { return false }

// readable fails unless b is a non-empty pprof: a gzipped protocol buffer.
func readable(t *testing.T, kind string, b []byte) {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("%s: %d bytes are no pprof: %v", kind, len(b), err)
	}
	if raw, err := io.ReadAll(z); err != nil || len(raw) == 0 {
		t.Fatalf("%s: %d raw bytes, %v", kind, len(raw), err)
	}
}

func TestEachKindIsTakenOnALocalHost(t *testing.T) {
	p := &profile.Profiler{Local: local}
	for _, kind := range profile.Kinds {
		b, err := p.Capture(t.Context(), kind, 1)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if kind != "trace" {
			readable(t, kind, b)
		} else if !bytes.HasPrefix(b, []byte("go 1.")) {
			t.Errorf("trace starts %.16q", b)
		}
	}
}

func TestProfileIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		p    *profile.Profiler
		kind string
		want herr.Reason
	}{
		"remote host":     {&profile.Profiler{Local: remote}, "cpu", profile.ReasonLocalOnly},
		"no listener":     {&profile.Profiler{}, "cpu", profile.ReasonLocalOnly},
		"command line":    {&profile.Profiler{Local: local}, "cmdline", "inspect/invalid-input"},
		"unlisted lookup": {&profile.Profiler{Local: local}, "threadcreate", "inspect/invalid-input"},
	} {
		if b, err := c.p.Capture(t.Context(), c.kind, 1); herr.Kind(err) != c.want || len(b) != 0 {
			t.Errorf("%s: %d bytes, %v; want %s", name, len(b), err, c.want)
		}
	}
}

// One profile is taken at a time; one whose context ends frees the slot at once, and
// none runs past the bound, whatever is asked. The captures wait on virtual time.
func TestOneProfileAtATimeWithinTheBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &profile.Profiler{Local: local}
		gone := errors.New("the client left")
		ctx, cancel := context.WithCancelCause(t.Context())
		t.Cleanup(func() { cancel(nil) })
		ended := make(chan error, 1)
		go func() {
			_, err := p.Capture(ctx, "block", 60)
			ended <- err
		}()
		synctest.Wait() // the capture holds the slot and waits for its minute
		if _, err := p.Capture(t.Context(), "goroutine", 0); herr.Kind(err) != profile.ReasonBusy {
			t.Errorf("a second capture = %v, want %s", err, profile.ReasonBusy)
		}
		cancel(gone)
		if err := <-ended; !errors.Is(err, gone) {
			t.Errorf("the ended capture = %v, want its context's cause", err)
		}
		if _, err := p.Capture(t.Context(), "goroutine", 0); err != nil {
			t.Errorf("after the ended capture: %v", err)
		}
		for maxSeconds, want := range map[int]time.Duration{0: profile.MaxSeconds * time.Second, 1: time.Second} {
			begun := time.Now()
			if _, err := (&profile.Profiler{Local: local, MaxSeconds: maxSeconds}).Capture(t.Context(), "mutex", 3600); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(begun); took != want {
				t.Errorf("an hour asked with maxSeconds %d took %s, want %s", maxSeconds, took, want)
			}
		}
	})
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

func TestRouteIsTheOwnersOnALocalHost(t *testing.T) {
	get := func(who access.Principal, isLocal func() bool, query string) (int, string, []byte) {
		t.Helper()
		root := cordis.New()
		root.Loggers().ClearExporters()
		t.Cleanup(root.Dispose)
		var srv *httptest.Server
		routes := web.New(web.Config{}, web.Options{Origin: func() string { return srv.URL },
			Peer: func(*http.Request) (listen.Peer, bool) { return peer{who}, true }})
		f, err := root.Apply("routes", func(ctx *cordis.Context) error {
			_, err := routes.Handle(ctx, profile.Route(&profile.Profiler{Local: isLocal}))
			return err
		})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
		srv = httptest.NewServer(routes)
		t.Cleanup(srv.Close)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+inspect.ProfilePath+query, nil)
		req.Header.Set("Accept", "application/json")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Disposition"), b
	}
	owner := access.OwnerPrincipal()
	if status, _, _ := get(access.Principal{Kind: access.KindShareViewer, ID: "v1"}, local, "?kind=heap"); status != http.StatusForbidden {
		t.Errorf("a share viewer = %d, want 403", status)
	}
	if status, _, b := get(owner, remote, "?kind=cpu&seconds=1"); status != http.StatusForbidden || !bytes.Contains(b, []byte(profile.ReasonLocalOnly)) {
		t.Errorf("on a remote host = %d %s", status, b)
	}
	if status, _, b := get(owner, local, "?kind=cmdline"); status != http.StatusBadRequest {
		t.Errorf("an unknown kind = %d %s", status, b)
	}
	status, name, b := get(owner, local, "?kind=cpu&seconds=1")
	if status != http.StatusOK || !bytes.Contains([]byte(name), []byte("cpu.pprof")) {
		t.Fatalf("the owner's profile = %d %q %s", status, name, b)
	}
	readable(t, "cpu", b)
}

type localListener struct{ listen.Listener }

func (localListener) Mode() listen.Mode { return listen.Local }

func TestProfilesAreOffWithoutTheirOwnSwitch(t *testing.T) {
	for _, on := range []bool{false, true} {
		root := cordis.New()
		root.Loggers().ClearExporters()
		t.Cleanup(root.Dispose)
		var srv *httptest.Server
		routes := web.New(web.Config{}, web.Options{Origin: func() string { return srv.URL },
			Peer: func(*http.Request) (listen.Peer, bool) { return peer{access.OwnerPrincipal()}, true }})
		services, err := root.Apply("services", func(ctx *cordis.Context) error {
			if _, err := listen.Key.Provide(ctx, listen.Listener(localListener{})); err != nil {
				return err
			}
			_, err := web.Key.Provide(ctx, routes)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := services.Wait(); err != nil {
			t.Fatal(err)
		}
		f, err := root.Use(profile.Component, profile.Config{Enabled: on})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatal(err)
		}
		srv = httptest.NewServer(routes)
		t.Cleanup(srv.Close)
		resp, err := srv.Client().Get(srv.URL + inspect.ProfilePath + "?kind=heap")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if want := map[bool]int{false: http.StatusNotFound, true: http.StatusOK}[on]; resp.StatusCode != want {
			t.Errorf("enabled %v: a heap profile = %d, want %d", on, resp.StatusCode, want)
		}
		for _, seconds := range []int{-1, profile.MaxSeconds + 1} {
			f, err := root.Use(profile.Component, profile.Config{Enabled: on, MaxSeconds: seconds})
			if err == nil {
				err = f.Wait()
			}
			if err == nil || !strings.Contains(err.Error(), "maxSeconds") {
				t.Errorf("maxSeconds %d = %v, want it refused", seconds, err)
			}
		}
	}
}
