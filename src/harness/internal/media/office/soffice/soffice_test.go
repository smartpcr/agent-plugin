package soffice_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// recorder keeps what the engine published and observed.
type recorder struct {
	mu       sync.Mutex
	statuses []office.Status
	runs     []soffice.Run
}

func (r *recorder) publish(s office.Status) {
	r.mu.Lock()
	r.statuses = append(r.statuses, s)
	r.mu.Unlock()
}
func (r *recorder) observe(x soffice.Run) { r.mu.Lock(); r.runs = append(r.runs, x); r.mu.Unlock() }

func (r *recorder) last() (office.Status, soffice.Run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s office.Status
	var x soffice.Run
	if len(r.statuses) > 0 {
		s = r.statuses[len(r.statuses)-1]
	}
	if len(r.runs) > 0 {
		x = r.runs[len(r.runs)-1]
	}
	return s, x
}

// unconfined is the test plan: the helper kind is listed as unconfined, as an
// operator with confinement off would list it.
func unconfined() soffice.Planner {
	return soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff)
}

// scratch writes a source document into a new scratch directory.
func scratch(t *testing.T, name string) string {
	t.Helper()
	in := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(in, []byte("PK\x03\x04 not a real document"), 0o600); err != nil {
		t.Fatal(err)
	}
	return in
}

func newEngine(t *testing.T, o soffice.Options, rec *recorder) *soffice.Engine {
	t.Helper()
	if o.Home == "" {
		o.Home = t.TempDir()
	}
	if o.Locations == nil {
		o.Locations = []string{}
	}
	if o.LookPath == nil {
		o.LookPath = func(string, subprocess.Env) (string, error) { return "", errors.New("not on PATH") }
	}
	o.Publish, o.Observe = rec.publish, rec.observe
	e, err := soffice.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// Scenario: missing LibreOffice is a typed refusal (M4-C-17, DH-T-LIBREOFFICEKIT-3).
func TestMissingSofficeIsTypedRefusal(t *testing.T) {
	rec := &recorder{}
	e := newEngine(t, soffice.Options{Env: subprocess.Env{"PATH=" + t.TempDir()}, Plan: unconfined()}, rec)
	in := scratch(t, "source.docx")
	err := e.Convert(t.Context(), in, filepath.Join(filepath.Dir(in), "out.pdf"), office.FormatPDF, "")
	if herr.Kind(err) != office.ReasonUnavailable {
		t.Fatalf("Convert = %v, want %s", err, office.ReasonUnavailable)
	}
	for _, want := range []string{"cannot convert", "LibreOffice was not found on this machine", "soffice on PATH", "office.libreoffice.path", "do not substitute another converter"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if s, _ := rec.last(); s.State != office.StateMissing || s.Generation != 1 {
		t.Fatalf("published %+v, want state missing at generation 1", s)
	}
	if _, x := rec.last(); x.Argv != nil {
		t.Fatalf("a missing LibreOffice ran %v", x.Argv)
	}
}

func TestConfiguredPathMissingNamesIt(t *testing.T) {
	rec := &recorder{}
	p := filepath.Join(t.TempDir(), "soffice")
	e := newEngine(t, soffice.Options{Config: soffice.Config{Path: p}, Plan: unconfined()}, rec)
	if s := e.Probe(t.Context()); s.State != office.StateMissing || !strings.Contains(s.Reason, strconv.Quote(p)) {
		t.Fatalf("Probe = %+v, want missing naming %s", s, p)
	}
}

func TestParseVersion(t *testing.T) {
	for out, want := range map[string]string{
		"LibreOffice 24.2.0.3 420(Build:3)":                            "24.2.0",
		"LibreOffice 7.6.4.1 e19e193f88cd6c0525a17fb7a176ed8e6a3e2aa1": "7.6.4",
		"LibreOfficeDev 25.8.0.0.alpha0+":                              "25.8.0",
		"LibreOffice 7.0":                                              "7.0.0",
	} {
		if v, err := soffice.ParseVersion(out); err != nil || v.String() != want {
			t.Errorf("ParseVersion(%q) = %v, %v; want %s", out, v, err, want)
		}
	}
	if _, err := soffice.ParseVersion("OpenOffice 4.1.15"); err == nil {
		t.Error("ParseVersion accepted a non-LibreOffice banner")
	}
}

func TestNewRefusesBadConfig(t *testing.T) {
	for name, c := range map[string]soffice.Config{
		"confinement": {Confinement: "loose"},
		"minVersion":  {MinVersion: "7"},
		"path":        {Path: "soffice"},
	} {
		if _, err := soffice.New(soffice.Options{Config: c, Home: t.TempDir()}); err == nil {
			t.Errorf("%s: New accepted %+v", name, c)
		}
	}
}

// gone waits until every pid the fake recorded has exited.
func gone(t *testing.T, record string) {
	t.Helper()
	pids := fakesoffice.Pids(t, record)
	if len(pids) == 0 {
		t.Fatal("the fake recorded no start")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, pid := range pids {
		if procwait.Poll(ctx, func() bool { return !subprocesstest.Alive(pid) }) != nil {
			t.Fatalf("soffice %d outlived its call", pid)
		}
	}
}

// TestFakeSoffice runs the engine against service:fake-soffice (TC-23): the
// classified outcomes, a gone process tree and a bounded tail
// (DH-T-MEDIA-5, DH-T-LIBREOFFICEKIT-1).
func TestFakeSoffice(t *testing.T) {
	bin := fakesoffice.Build(t)
	engine := func(t *testing.T, fo fakesoffice.Options, o soffice.Options) (*soffice.Engine, *recorder, string) {
		rec := &recorder{}
		fo.Record = filepath.Join(t.TempDir(), "record")
		o.Config.Path, o.Env, o.Plan = bin, subprocess.Env(fo.Env()), unconfined()
		return newEngine(t, o, rec), rec, fo.Record
	}

	// Scenario: fake soffice conversion handled.
	t.Run("converts and keeps a bounded tail", func(t *testing.T) {
		e, rec, record := engine(t, fakesoffice.Options{Noise: 1 << 20}, soffice.Options{TailBytes: 2 << 10})
		in := scratch(t, "source.docx")
		out := filepath.Join(filepath.Dir(in), "result.pdf")
		if err := e.Convert(t.Context(), in, out, office.FormatPDF, ""); err != nil {
			t.Fatalf("Convert = %v", err)
		}
		if b, err := os.ReadFile(out); err != nil || string(b) != fakesoffice.PDF {
			t.Fatalf("output = %q, %v; want the fake's PDF", b, err)
		}
		gone(t, record)
		s, x := rec.last()
		if s.State != office.StateAvailable || s.Engine.Version != "24.2.0" || s.Engine.Path != bin {
			t.Fatalf("status = %+v", s)
		}
		if x.Written < 1<<20 || len(x.Tail) == 0 || len(x.Tail) > 2<<10 {
			t.Fatalf("kept %d of %d bytes, want a tail of at most %d", len(x.Tail), x.Written, 2<<10)
		}
		if !strings.Contains(strings.Join(x.Argv, " "), "--headless --norestore --nolockcheck -env:UserInstallation=file://") {
			t.Fatalf("argv = %v", x.Argv)
		}
		entries, _ := os.ReadDir(filepath.Dir(in))
		if len(entries) != 2 {
			t.Fatalf("scratch holds %d entries, want the source and the result", len(entries))
		}
	})

	t.Run("too old is a typed refusal", func(t *testing.T) {
		e, rec, _ := engine(t, fakesoffice.Options{Version: "LibreOffice 6.4.7.2 40(Build:2)"}, soffice.Options{})
		in := scratch(t, "source.xlsx")
		err := e.Recalculate(t.Context(), in, filepath.Join(filepath.Dir(in), "out.xlsx"), office.FormatXLSX)
		if herr.Kind(err) != office.ReasonUnavailable || !strings.Contains(err.Error(), "older than the supported minimum 7.0.0") {
			t.Fatalf("Recalculate = %v", err)
		}
		if s, _ := rec.last(); s.State != office.StateTooOld || s.Engine.Version != "6.4.7" {
			t.Fatalf("published %+v", s)
		}
	})

	t.Run("no sandbox is a typed refusal", func(t *testing.T) {
		rec := &recorder{}
		e := newEngine(t, soffice.Options{Config: soffice.Config{Path: bin}, Plan: soffice.SandboxPlanner(&sandboxtest.Resolver{}, nil, soffice.ConfinementRequired)}, rec)
		if s := e.Probe(t.Context()); s.State != office.StateNoSandbox || !strings.Contains(s.Reason, "no sandbox is available") {
			t.Fatalf("Probe = %+v", s)
		}
	})

	t.Run("a hung soffice times out and is gone", func(t *testing.T) {
		e, _, record := engine(t, fakesoffice.Options{Sleep: time.Minute}, soffice.Options{Timeout: 2 * time.Second})
		e.Probe(t.Context())
		in := scratch(t, "source.pptx")
		err := e.ToPDF(t.Context(), in, filepath.Join(filepath.Dir(in), "out.pdf"))
		if herr.Kind(err) != office.ReasonTimeout {
			t.Fatalf("ToPDF = %v, want %s", err, office.ReasonTimeout)
		}
		gone(t, record)
	})

	t.Run("office.service's run timeout replaces the engine's", func(t *testing.T) {
		e, _, record := engine(t, fakesoffice.Options{Sleep: time.Minute}, soffice.Options{Timeout: time.Minute})
		e.Probe(t.Context())
		in := scratch(t, "source.pptx")
		start := time.Now()
		err := e.ToPDF(office.WithRunTimeout(t.Context(), 2*time.Second), in, filepath.Join(filepath.Dir(in), "out.pdf"))
		if herr.Kind(err) != office.ReasonTimeout || !strings.Contains(err.Error(), "within 2s") {
			t.Fatalf("ToPDF = %v, want %s within 2s", err, office.ReasonTimeout)
		}
		if took := time.Since(start); took > 30*time.Second {
			t.Fatalf("ToPDF took %v, want the 2s run timeout plus the stop ladder", took)
		}
		gone(t, record)
	})

	// Unloading the engine mid-conversion: Close cancels the run, waits for
	// soffice to be gone, and then refuses new work, so the profiles can go.
	t.Run("closing cancels and waits for a running conversion", func(t *testing.T) {
		home := t.TempDir()
		e, _, record := engine(t, fakesoffice.Options{Sleep: time.Minute}, soffice.Options{Home: home, Timeout: time.Minute})
		in := scratch(t, "source.docx")
		answered := make(chan error, 1)
		ran := make(chan struct{})
		t.Cleanup(func() { <-ran })
		go func() {
			defer close(ran)
			answered <- e.ToPDF(context.Background(), in, filepath.Join(filepath.Dir(in), "out.pdf"))
		}()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if procwait.Poll(ctx, func() bool { b, _ := os.ReadFile(record); return strings.Contains(string(b), "convert ") }) != nil {
			t.Fatal("the conversion never started")
		}
		e.Close()
		// Close waits for the runs in flight, so every soffice it started is
		// already gone when it returns: checked at once, not polled. The
		// conversion's own answer is sent by the goroutine after ToPDF returns,
		// which may come just after Close returns, so it is awaited (bounded).
		pids := fakesoffice.Pids(t, record)
		if len(pids) == 0 {
			t.Fatal("the fake recorded no start")
		}
		for _, pid := range pids {
			if !subprocesstest.Exited(pid) {
				t.Fatalf("soffice %d still runs after Close returned", pid)
			}
		}
		select {
		case err := <-answered:
			if err == nil {
				t.Fatal("a conversion cut short by Close succeeded")
			}
		case <-ctx.Done():
			t.Fatal("the conversion cut short by Close never answered")
		}
		if err := os.RemoveAll(home); err != nil {
			t.Fatalf("removing the profiles after Close: %v", err)
		}
		err := e.ToPDF(t.Context(), in, filepath.Join(filepath.Dir(in), "again.pdf"))
		if herr.Kind(err) != office.ReasonUnavailable {
			t.Fatalf("ToPDF after Close = %v, want %s", err, office.ReasonUnavailable)
		}
		e.Close()
	})

	t.Run("a failing soffice logs a bounded tail and returns a stable error", func(t *testing.T) {
		var logged bytes.Buffer
		e, _, record := engine(t, fakesoffice.Options{Exit: 3, Noise: 256 << 10},
			soffice.Options{TailBytes: 1 << 10, Log: slog.New(slog.NewTextHandler(&logged, nil))})
		in := scratch(t, "source.odt")
		err := e.Convert(t.Context(), in, filepath.Join(filepath.Dir(in), "out.docx"), office.FormatDOCX, "")
		if herr.Kind(err) != office.ReasonFailed || !strings.Contains(err.Error(), "exited 3") {
			t.Fatalf("Convert = %.300v", err)
		}
		if strings.Contains(err.Error(), "failing as asked") || strings.Contains(err.Error(), "noise") {
			t.Fatalf("engine diagnostics reached the caller: %.300v", err)
		}
		if !strings.Contains(logged.String(), "failing as asked") || logged.Len() > 4<<10 {
			t.Fatalf("log kept %d bytes, want the bounded tail: %.300s", logged.Len(), logged.String())
		}
		gone(t, record)
	})

	t.Run("a CSV with no sheet named exports the first sheet to one file", func(t *testing.T) {
		e, rec, _ := engine(t, fakesoffice.Options{}, soffice.Options{})
		in := scratch(t, "book.xlsx")
		out := filepath.Join(filepath.Dir(in), "out.csv")
		if err := e.Convert(t.Context(), in, out, office.FormatCSV, ""); err != nil {
			t.Fatalf("Convert to csv = %v", err)
		}
		if _, x := rec.last(); !slices.Contains(x.Argv, "csv:Text - txt - csv (StarCalc):44,34,76,1,,0,false,true,false,false,false,1") {
			t.Fatalf("argv = %v", x.Argv)
		}
		if _, err := os.Stat(out); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a profile home with URL-reserved characters", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "a #b %41 c")
		e, _, _ := engine(t, fakesoffice.Options{}, soffice.Options{Home: home})
		in := scratch(t, "source.docx")
		if err := e.ToPDF(t.Context(), in, filepath.Join(filepath.Dir(in), "out.pdf")); err != nil {
			t.Fatalf("ToPDF = %v (the fake could not find the profile its URL names)", err)
		}
	})

	t.Run("same-family conversion, CSV sheet and recalculation", func(t *testing.T) {
		e, rec, _ := engine(t, fakesoffice.Options{}, soffice.Options{})
		in := scratch(t, "source.xlsx")
		dir := filepath.Dir(in)
		if err := e.Convert(t.Context(), in, filepath.Join(dir, "out.ods"), office.FormatODS, ""); err != nil {
			t.Fatalf("Convert to ods = %v", err)
		}
		if _, x := rec.last(); !slices.Contains(x.Argv, "ods:calc8") {
			t.Fatalf("argv = %v", x.Argv)
		}
		if err := e.Convert(t.Context(), in, filepath.Join(dir, "out.csv"), office.FormatCSV, "2"); err != nil {
			t.Fatalf("Convert to csv = %v", err)
		}
		if _, x := rec.last(); !slices.Contains(x.Argv, "csv:Text - txt - csv (StarCalc):44,34,76,1,,0,false,true,false,false,false,2") {
			t.Fatalf("argv = %v", x.Argv)
		}
		if err := e.Recalculate(t.Context(), in, filepath.Join(dir, "recalc.xlsx"), office.FormatXLSX); err != nil {
			t.Fatalf("Recalculate = %v", err)
		}
		if s := e.Status(); s.Generation != 1 || e.Info() != s.Engine {
			t.Fatalf("status %+v changed across calls, or Info %+v disagrees", s, e.Info())
		}

	})

	// Discovery order: configured path, standard locations, PATH (DH-T-MEDIA-3);
	// an engine installed after a missing probe is found once reprobeInterval
	// has passed, at a new generation (DH-T-LIBREOFFICEKIT-3).
	t.Run("discovery order and a newly installed engine", func(t *testing.T) {
		b, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		loc := filepath.Join(t.TempDir(), filepath.Base(bin))
		onPath := func(string, subprocess.Env) (string, error) { return bin, nil }
		now := time.Unix(0, 0)
		rec := &recorder{}
		e := newEngine(t, soffice.Options{Locations: []string{loc}, Plan: unconfined(), Now: func() time.Time { return now }}, rec)
		if s := e.Probe(t.Context()); s.State != office.StateMissing || !strings.Contains(s.Reason, "soffice on PATH, "+loc) {
			t.Fatalf("Probe = %+v", s)
		}
		if err := os.WriteFile(loc, b, 0o700); err != nil {
			t.Fatal(err)
		}
		in := scratch(t, "source.docx")
		out := filepath.Join(filepath.Dir(in), "out.pdf")
		if err := e.ToPDF(t.Context(), in, out); herr.Kind(err) != office.ReasonUnavailable {
			t.Fatalf("ToPDF before the interval = %v", err)
		}
		now = now.Add(soffice.DefaultReprobeInterval)
		if err := e.ToPDF(t.Context(), in, out); err != nil {
			t.Fatalf("ToPDF after the interval = %v", err)
		}
		if s, _ := rec.last(); s.State != office.StateAvailable || s.Engine.Path != loc || s.Generation != 2 {
			t.Fatalf("published %+v, want available at %s, generation 2", s, loc)
		}
		e = newEngine(t, soffice.Options{Locations: []string{loc}, LookPath: onPath, Plan: unconfined()}, rec)
		if s := e.Probe(t.Context()); s.Engine.Path != loc {
			t.Fatalf("a standard location lost to PATH: %+v", s)
		}
		e = newEngine(t, soffice.Options{Config: soffice.Config{Path: bin}, Locations: []string{loc}, Plan: unconfined()}, rec)
		if s := e.Probe(t.Context()); s.Engine.Path != bin {
			t.Fatalf("the configured path lost to a standard location: %+v", s)
		}
		e = newEngine(t, soffice.Options{LookPath: onPath, Plan: unconfined()}, rec)
		if s := e.Probe(t.Context()); s.Engine.Path != bin || s.State != office.StateAvailable {
			t.Fatalf("PATH was not searched: %+v", s)
		}
	})

	// Two concurrent jobs run in different slot profiles and scratch
	// directories (DH-T-LIBREOFFICEKIT-6).
	t.Run("concurrent jobs use their own profiles", func(t *testing.T) {
		e, rec, _ := engine(t, fakesoffice.Options{Sleep: 300 * time.Millisecond}, soffice.Options{})
		e.Probe(t.Context())
		var wg sync.WaitGroup
		for range 2 {
			in := scratch(t, "source.docx")
			wg.Go(func() {
				if err := e.ToPDF(t.Context(), in, filepath.Join(filepath.Dir(in), "out.pdf")); err != nil {
					t.Errorf("ToPDF = %v", err)
				}
			})
		}
		wg.Wait()
		profiles := map[string]bool{}
		for _, r := range rec.runs {
			for _, a := range r.Argv {
				if strings.HasPrefix(a, "-env:UserInstallation=") {
					profiles[a] = true
				}
			}
		}
		if len(rec.runs) != 2 || len(profiles) != 2 {
			t.Fatalf("%d runs used %d profiles, want 2 and 2", len(rec.runs), len(profiles))
		}
	})

	t.Run("an expired probe probes again", func(t *testing.T) {
		now := time.Unix(0, 0)
		e, rec, record := engine(t, fakesoffice.Options{}, soffice.Options{Now: func() time.Time { return now }, Config: soffice.Config{ReprobeInterval: time.Minute}})
		in := scratch(t, "source.docx")
		out := filepath.Join(filepath.Dir(in), "out.pdf")
		for _, step := range []time.Duration{0, time.Second, time.Minute} {
			now = now.Add(step)
			if err := e.ToPDF(t.Context(), in, out); err != nil {
				t.Fatalf("ToPDF = %v", err)
			}
		}
		var converts int
		for _, l := range fakesoffice.Records(t, record) {
			if strings.HasPrefix(l, "convert ") {
				converts++
			}
		}
		if probes := len(fakesoffice.Pids(t, record)) - converts; converts != 3 || probes != 2 {
			t.Fatalf("%d conversions and %d probes, want 3 and 2 (first call and after the interval)", converts, probes)
		}
		if s, _ := rec.last(); s.Generation != 1 {
			t.Fatalf("an unchanged probe published generation %d", s.Generation)
		}
	})

	t.Run("a cancelled call stops soffice", func(t *testing.T) {
		e, _, record := engine(t, fakesoffice.Options{Sleep: time.Minute}, soffice.Options{})
		e.Probe(t.Context())
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		in := scratch(t, "source.docx")
		if err := e.ToPDF(ctx, in, filepath.Join(filepath.Dir(in), "out.pdf")); err == nil {
			t.Fatal("a cancelled call succeeded")
		}
		gone(t, record)
	})

	t.Run("conversion across families is refused before a run", func(t *testing.T) {
		e, rec, _ := engine(t, fakesoffice.Options{}, soffice.Options{})
		in := scratch(t, "source.docx")
		if err := e.Convert(t.Context(), in, filepath.Join(filepath.Dir(in), "out.xlsx"), office.FormatXLSX, ""); herr.Kind(err) != office.ReasonUnsupportedFormat {
			t.Fatalf("Convert = %v", err)
		}
		if _, x := rec.last(); x.Argv != nil {
			t.Fatalf("ran %v", x.Argv)
		}
	})
}

// Requests the engine refuses before it looks for LibreOffice.
func TestRefusedRequests(t *testing.T) {
	e := newEngine(t, soffice.Options{Env: subprocess.Env{}}, &recorder{})
	in := scratch(t, "source.xlsx")
	dir := filepath.Dir(in)
	at := func(name string) string { return filepath.Join(dir, name) }
	for name, tc := range map[string]struct {
		err  error
		want herr.Reason
	}{
		"pdf with a sheet":     {e.Convert(t.Context(), in, at("o.pdf"), office.FormatPDF, "1"), office.ReasonInvalidRequest},
		"csv sheet by name":    {e.Convert(t.Context(), in, at("o.csv"), office.FormatCSV, "Totals"), office.ReasonInvalidRequest},
		"sheet for ods":        {e.Convert(t.Context(), in, at("o.ods"), office.FormatODS, "1"), office.ReasonInvalidRequest},
		"no filter for csv in": {e.Convert(t.Context(), scratch(t, "a.csv"), at("o.xls"), "numbers", ""), office.ReasonUnsupportedFormat},
		"recalculate to csv":   {e.Recalculate(t.Context(), in, at("o.csv"), office.FormatCSV), office.ReasonUnsupportedFormat},
		"recalculate a csv":    {e.Recalculate(t.Context(), scratch(t, "a.csv"), at("o.xlsx"), office.FormatXLSX), office.ReasonUnsupportedFormat},
		"render an image":      {e.ToPDF(t.Context(), scratch(t, "a.png"), at("o.pdf")), office.ReasonUnsupportedFormat},
		"output elsewhere":     {e.ToPDF(t.Context(), in, filepath.Join(t.TempDir(), "o.pdf")), office.ReasonInvalidRequest},
		"output over input":    {e.Convert(t.Context(), in, in, office.FormatXLSX, ""), office.ReasonInvalidRequest},
	} {
		if herr.Kind(tc.err) != tc.want {
			t.Errorf("%s: %v, want %s", name, tc.err, tc.want)
		}
	}
}

func TestLocations(t *testing.T) {
	win := soffice.Locations("windows", subprocess.Env{`ProgramFiles=C:\PF`})
	if len(win) != 1 || win[0] != filepath.Join(`C:\PF`, "LibreOffice", "program", "soffice.exe") {
		t.Errorf("windows = %v", win)
	}
	if mac := soffice.Locations("darwin", nil); len(mac) != 1 || !strings.HasPrefix(mac[0], "/Applications/LibreOffice.app") {
		t.Errorf("darwin = %v", mac)
	}
	if linux := soffice.Locations("linux", nil); !slices.Contains(linux, "/usr/bin/soffice") {
		t.Errorf("linux = %v", linux)
	}
}

func TestSandboxPlannerRefusesWithoutASandbox(t *testing.T) {
	argv, roots := []string{"/x/soffice"}, []string{t.TempDir()}
	for name, p := range map[string]soffice.Planner{
		"no resolver":             soffice.SandboxPlanner(nil, nil, soffice.ConfinementRequired),
		"no seam":                 soffice.SandboxPlanner(&sandboxtest.Resolver{}, nil, soffice.ConfinementStrict),
		"off but kind not listed": soffice.SandboxPlanner(&sandboxtest.Resolver{}, nil, soffice.ConfinementOff),
	} {
		if l, err := p(t.Context(), argv, roots); herr.Kind(err) != sandbox.CodeUnavailable || l.Valid() {
			t.Errorf("%s: %v, %v; want %s", name, l, err, sandbox.CodeUnavailable)
		}
	}
	r := &sandboxtest.Resolver{}
	soffice.SandboxPlanner(r, nil, soffice.ConfinementStrict)(t.Context(), argv, roots)
	if h := r.Helpers(); len(h) != 1 || h[0].Kind != soffice.HelperKind || h[0].Require != sandbox.RequireFull || h[0].Network || !slices.Equal(h[0].WriteRoots, roots) {
		t.Fatalf("asked for %+v", h)
	}
}

// netlessSeam is a backend that cannot deny the network, as the Windows
// restricted token: it refuses a network-denied policy and prepares any other.
type netlessSeam struct{ noSeam }

func (netlessSeam) Prepare(_ context.Context, p sandbox.Policy, _ []string) (sandbox.Launch, error) {
	if !p.Network() {
		return sandbox.Launch{}, herr.New(sandbox.CodeNetworkUnenforceable, "the policy denies the network")
	}
	return sandbox.Launch{}, nil
}

// required runs soffice with the network the backend cannot deny allowed, every
// other confinement kept; strict keeps the refusal.
func TestSandboxPlannerRequiredRunsWhereTheNetworkCannotBeDenied(t *testing.T) {
	argv, roots := []string{"/x/soffice"}, []string{t.TempDir()}
	r := &sandboxtest.Resolver{}
	if _, err := soffice.SandboxPlanner(r, netlessSeam{}, soffice.ConfinementRequired)(t.Context(), argv, roots); err != nil {
		t.Fatalf("required = %v, want a plan with the network allowed", err)
	}
	if h := r.Helpers(); len(h) != 2 || h[0].Network || !h[1].Network || h[1].Unconfined || !slices.Equal(h[1].WriteRoots, roots) {
		t.Fatalf("required asked for %+v, want the denied request then the same one with the network", h)
	}
	strict := &sandboxtest.Resolver{}
	if _, err := soffice.SandboxPlanner(strict, netlessSeam{}, soffice.ConfinementStrict)(t.Context(), argv, roots); herr.Kind(err) != sandbox.CodeNetworkUnenforceable {
		t.Fatalf("strict = %v, want %s", err, sandbox.CodeNetworkUnenforceable)
	}
	if h := strict.Helpers(); len(h) != 1 || h[0].Network {
		t.Fatalf("strict asked for %+v, want one network-denied request", h)
	}
}
