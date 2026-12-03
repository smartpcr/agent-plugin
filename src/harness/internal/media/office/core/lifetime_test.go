package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// A result held across its eviction keeps its own file when the same key is
// made again: releasing the old hold must not remove the new entry's file.
func TestHeldResultSurvivesRegeneration(t *testing.T) {
	e := newEngine()
	s := newService(t, Config{MaxCachedEntries: 1}, e)
	var opens atomic.Int32
	a := source("a.docx", office.FormatDOCX, docx(t, 1, 0, "a"), fs.Version{}, &opens)
	old, err := s.PDF(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.PDF(t.Context(), source("b.docx", office.FormatDOCX, docx(t, 1, 0, "b"), fs.Version{}, &opens))
	if err != nil {
		t.Fatal(err)
	}
	b.Release()
	again, err := s.PDF(t.Context(), a)
	if err != nil || e.count() != 3 {
		t.Fatalf("regenerating an evicted key: %v, engine ran %d times, want 3", err, e.count())
	}
	if old.(*result).e.path == again.(*result).e.path {
		t.Fatal("two entries for one key share a file")
	}
	old.Release()
	if read(t, again) != fakesoffice.PDF {
		t.Fatal("releasing an evicted result removed the regenerated result's file")
	}
	again.Release()
}

// Every call checks the engine's freshness, cache hits included, so a new
// engine generation found by a reprobe drops the cache.
func TestCacheHitsCheckEngineFreshness(t *testing.T) {
	e := newEngine()
	s := newService(t, Config{}, e)
	var opens atomic.Int32
	src := source("doc.docx", office.FormatDOCX, docx(t, 1, 0, "fresh"), fs.Version{Meta: "v1"}, &opens)
	for range 3 {
		r, err := s.PDF(t.Context(), src)
		if err != nil {
			t.Fatal(err)
		}
		r.Release()
	}
	if e.count() != 1 || e.currents.Load() != 3 {
		t.Fatalf("engine ran %d times with %d freshness checks, want 1 and 3", e.count(), e.currents.Load())
	}
	st := e.Status()
	st.Engine.Version, st.Generation = "25.2.0", 2
	e.set(st)
	r, err := s.PDF(t.Context(), src)
	if err != nil || e.count() != 2 || r.Engine().Version != "25.2.0" {
		t.Fatalf("after an upgrade: %v, engine ran %d times, want a new run", err, e.count())
	}
	r.Release()
	e.set(office.Status{State: office.StateMissing, Generation: 3, Reason: "was not found on this machine"})
	if _, err := s.PDF(t.Context(), src); herr.Kind(err) != office.ReasonUnavailable {
		t.Fatalf("after a removal, a cached document = %v, want %s", err, office.ReasonUnavailable)
	}
}

// A job whose last reader left is no longer joinable: a new caller for the same
// document starts its own job, and the abandoned job's completion does not
// unregister the new one.
func TestAbandonedJobIsNotJoined(t *testing.T) {
	e := newEngine()
	e.gate, e.linger = make(chan struct{}), make(chan struct{})
	s := newService(t, Config{}, e)
	body := docx(t, 1, 0, "abandoned")
	var opens atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	spawn(t, func() {
		_, err := s.PDF(ctx, source("x.docx", office.FormatDOCX, body, fs.Version{}, &opens))
		first <- err
	})
	<-e.started
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller = %v", err)
	}
	until(t, e.canceled.Load) // the abandoned job is still finishing

	type answer struct {
		r   office.Result
		err error
	}
	answers := make(chan answer, 2)
	ask := func() {
		r, err := s.PDF(context.Background(), source("x.docx", office.FormatDOCX, body, fs.Version{}, &opens))
		answers <- answer{r, err}
	}
	spawn(t, ask)
	<-e.started // a second run: the retry did not join the abandoned job
	close(e.linger)
	until(t, func() bool { entries, _ := os.ReadDir(s.dir); return len(entries) == 2 })
	spawn(t, ask)
	until(t, s.locked(func() bool {
		n := 0
		for _, j := range s.jobs {
			n = j.readers
		}
		return len(s.jobs) == 1 && n == 2
	}))
	close(e.gate)
	for range 2 {
		got := <-answers
		if got.err != nil || read(t, got.r) != fakesoffice.PDF {
			t.Fatalf("retry = %v", got.err)
		}
		got.r.Release()
	}
	if e.count() != 2 {
		t.Fatalf("engine ran %d times, want the abandoned run and one shared retry", e.count())
	}
}

// Close waits for a caller still reading its source, and that caller starts no
// job and keeps no file after shutdown; later calls are refused.
func TestCloseWaitsForSourcePreparation(t *testing.T) {
	e := newEngine()
	s := newService(t, Config{}, e)
	body := docx(t, 1, 0, "slow")
	reading, release := make(chan struct{}), make(chan struct{})
	slow := office.Source{Key: "slow.docx", Ext: office.FormatDOCX, Size: int64(len(body)),
		Open: func(context.Context) (io.ReadCloser, fs.Version, error) {
			close(reading)
			return io.NopCloser(&gated{r: bytes.NewReader(body), gate: release}), fs.Version{}, nil
		}}
	answered := make(chan error, 1)
	spawn(t, func() { _, err := s.PDF(context.Background(), slow); answered <- err })
	<-reading
	closed := make(chan struct{})
	spawn(t, func() { s.Close(); close(closed) })
	until(t, s.locked(func() bool { return s.closed }))
	close(release)
	<-closed
	select {
	case err := <-answered:
		if err == nil {
			t.Fatal("a call prepared during shutdown succeeded")
		}
	default:
		t.Fatal("Close returned while a caller was still preparing its source")
	}
	cached, _ := os.ReadDir(filepath.Join(s.dir, "cache"))
	if e.count() != 0 || len(cached) != 0 || !scratchless(s) {
		t.Fatalf("after Close: engine ran %d times, %d cached files, scratchless %v", e.count(), len(cached), scratchless(s))
	}
	var opens atomic.Int32
	_, err := s.PDF(t.Context(), source("late.docx", office.FormatDOCX, body, fs.Version{}, &opens))
	if err == nil || !strings.Contains(err.Error(), "shut down") || opens.Load() != 0 {
		t.Fatalf("a call after Close = %v (opened %d times)", err, opens.Load())
	}
}

// The freshness probe is part of an admitted call: Close cancels a probe in
// flight and waits for it, and a call after Close is refused before it probes.
func TestCloseCancelsAndWaitsForTheProbe(t *testing.T) {
	e := newEngine()
	e.probe, e.probing = make(chan struct{}), make(chan struct{}, 1)
	s := newService(t, Config{}, e)
	body := docx(t, 1, 0, "probe")
	var opens atomic.Int32
	answered := make(chan error, 1)
	spawn(t, func() {
		_, err := s.PDF(context.Background(), source("p.docx", office.FormatDOCX, body, fs.Version{}, &opens))
		answered <- err
	})
	<-e.probing
	if !s.locked(func() bool { return s.readers == 1 })() {
		t.Fatal("the probing call is not counted as admitted")
	}
	s.Close()
	select {
	case err := <-answered:
		if err == nil {
			t.Fatal("a call probed during shutdown succeeded")
		}
	default:
		t.Fatal("Close returned while a probe was still running")
	}
	if e.count() != 0 || opens.Load() != 0 {
		t.Fatalf("after a cancelled probe: engine ran %d times, source opened %d times", e.count(), opens.Load())
	}
	probes := e.currents.Load()
	_, err := s.PDF(t.Context(), source("late.docx", office.FormatDOCX, body, fs.Version{}, &opens))
	if err == nil || !strings.Contains(err.Error(), "shut down") || e.currents.Load() != probes {
		t.Fatalf("a call after Close = %v; probes %d -> %d", err, probes, e.currents.Load())
	}
}

// gated reads nothing until gate closes.
type gated struct {
	r    io.Reader
	gate chan struct{}
}

func (g *gated) Read(p []byte) (int, error) { <-g.gate; return g.r.Read(p) }
